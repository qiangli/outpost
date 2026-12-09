package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/qiangli/outpost/internal/agent/localsock"
	"github.com/qiangli/outpost/internal/agent/sandbox"
	"github.com/qiangli/yoke/pkg/fleet"
	"github.com/qiangli/yoke/pkg/service"
	"github.com/spf13/cobra"
)

const sandboxCheckAPI = "/v1.41"

type sandboxCheckStep struct {
	Status int    `json:"status,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type sandboxCheckVerdict struct {
	OK         bool             `json:"ok"`
	Privileged sandboxCheckStep `json:"privileged"`
	Plain      sandboxCheckStep `json:"plain"`
	Skipped    bool             `json:"skipped"`
	Image      string           `json:"image,omitempty"`
	Error      string           `json:"error,omitempty"`
}

func sandboxCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "sandbox", Short: "Inspect the local container sandbox"}
	var asJSON bool
	check := &cobra.Command{
		Use:   "check",
		Short: "Check the sandbox filter against the local Podman socket",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			verdict, err := checkHostSandbox(cmd.Context())
			verdict.OK = err == nil
			if err != nil {
				verdict.Error = err.Error()
			}
			if asJSON {
				if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(verdict); writeErr != nil {
					return fmt.Errorf("write sandbox verdict: %w; rerun outpost sandbox check --json with writable stdout", writeErr)
				}
			} else {
				if _, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "Privileged create: %d %s\nPlain create: %d %s\n",
					verdict.Privileged.Status, verdict.Privileged.Reason, verdict.Plain.Status, verdict.Plain.Reason); writeErr != nil {
					return fmt.Errorf("write sandbox verdict: %w; rerun outpost sandbox check with writable stdout", writeErr)
				}
			}
			return err
		},
	}
	check.Flags().BoolVar(&asJSON, "json", false, "Print the verdict as JSON")
	cmd.AddCommand(check)
	return cmd
}

func checkHostSandbox(ctx context.Context) (sandboxCheckVerdict, error) {
	units, err := serviceStore().All()
	if err != nil {
		return sandboxCheckVerdict{}, fmt.Errorf("read sandbox service settings: %w; run bashy service list", err)
	}
	var selected fleet.Service
	for _, unit := range units {
		if unit.IsRetired() || unit.ProviderName() != fleet.ServiceProviderInternal || unit.Capability != capSandbox {
			continue
		}
		if selected.Enabled && unit.Enabled {
			return sandboxCheckVerdict{}, fmt.Errorf("multiple enabled sandbox units; run bashy service list to identify them")
		}
		if unit.Enabled || (unit.Name == "sandbox" && !selected.Enabled) {
			selected = unit
		}
	}
	cfg := service.ConfigOf(selected, service.Runtime{})
	bt, err := (&sandboxCapability{}).resolve(cfg)
	if err != nil {
		next := "podman machine start"
		if runtime.GOOS == "linux" {
			next = "systemctl --user start podman.socket"
		}
		return sandboxCheckVerdict{}, fmt.Errorf("%w; run %s or bashy service set sandbox --set settings.socket=<path>", err, next)
	}

	transport := &http.Transport{DialContext: localsock.DialFunc(bt.Socket)}
	defer transport.CloseIdleConnections()
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "podman"})
	proxy.Transport = transport
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return checkSandbox(ctx, sandboxPolicy(cfg), proxy)
}

func checkSandbox(ctx context.Context, policy sandbox.Policy, backend http.Handler) (sandboxCheckVerdict, error) {
	verdict := sandboxCheckVerdict{
		Plain: sandboxCheckStep{Reason: "not run"},
	}
	svc := sandbox.NewService(policy)
	// A regression must fail the check without creating a privileged container.
	reachedBackend := false
	guard := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reachedBackend = true
		w.WriteHeader(http.StatusInternalServerError)
	})
	denied := sandboxCheckRequest(ctx, svc.WrapProxy(guard), http.MethodPost,
		"/containers/create", `{"HostConfig":{"Privileged":true}}`)
	verdict.Privileged = sandboxCheckResult(denied)
	if reachedBackend || denied.Code != http.StatusForbidden || !strings.Contains(verdict.Privileged.Reason, "privileged") {
		return verdict, fmt.Errorf("sandbox filter failed to refuse privileged create (HTTP %d); run outpost version to identify the candidate", denied.Code)
	}

	filtered := svc.WrapProxy(backend)
	list := sandboxCheckRequest(ctx, filtered, http.MethodGet, "/images/json", "")
	if list.Code != http.StatusOK {
		return verdict, fmt.Errorf("list cached Podman images: HTTP %d (%s); run podman info and check settings.socket", list.Code, sandboxCheckResult(list).Reason)
	}
	var images []struct {
		RepoTags    []string
		RepoDigests []string
		Size        int64
	}
	if err := json.Unmarshal(list.Body.Bytes(), &images); err != nil {
		return verdict, fmt.Errorf("decode cached Podman images: %w; run podman images", err)
	}
	const maxImageSize = 32 << 20
	var smallest int64
	for _, image := range images {
		if image.Size <= 0 || image.Size > maxImageSize || (smallest > 0 && image.Size >= smallest) {
			continue
		}
		for _, ref := range append(image.RepoTags, image.RepoDigests...) {
			if ref != "" && ref != "<none>:<none>" && policy.ImageAllowed(ref) {
				verdict.Image, smallest = ref, image.Size
				break
			}
		}
	}
	if verdict.Image == "" {
		verdict.Skipped = true
		verdict.Plain.Reason = "skipped: no cached allowed image of 32 MiB or smaller"
		return verdict, nil
	}

	// Podman's Docker-compatible create looks up the image in local storage.
	// Use a unique name so cleanup can also handle a lost create response.
	name := "outpost-sandbox-check-" + strings.ToLower(rand.Text())
	body, _ := json.Marshal(struct {
		Image string
		Cmd   []string
	}{Image: verdict.Image, Cmd: []string{"/bin/true"}})
	created := sandboxCheckRequest(ctx, filtered, http.MethodPost,
		"/containers/create?name="+name, string(body))
	verdict.Plain = sandboxCheckResult(created)
	if created.Code == http.StatusCreated || created.Code >= 500 {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		removed := sandboxCheckRequest(cleanupCtx, filtered, http.MethodDelete, "/containers/"+name+"?v=true", "")
		if removed.Code != http.StatusNoContent && removed.Code != http.StatusNotFound {
			return verdict, fmt.Errorf("remove sandbox check container: HTTP %d (%s); run podman rm -v %s", removed.Code, sandboxCheckResult(removed).Reason, name)
		}
	}
	if created.Code != http.StatusCreated {
		return verdict, fmt.Errorf("plain Podman create failed: HTTP %d (%s); run podman info and podman images", created.Code, verdict.Plain.Reason)
	}
	verdict.Plain.Reason = "allowed and cleaned up"
	return verdict, nil
}

func sandboxCheckRequest(ctx context.Context, handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, method, sandboxCheckAPI+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func sandboxCheckResult(w *httptest.ResponseRecorder) sandboxCheckStep {
	var response struct{ Message string }
	_ = json.Unmarshal(w.Body.Bytes(), &response)
	if response.Message == "" {
		response.Message = http.StatusText(w.Code)
	}
	return sandboxCheckStep{Status: w.Code, Reason: response.Message}
}
