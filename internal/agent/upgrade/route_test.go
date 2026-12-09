package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/qiangli/outpost/internal/agent"
)

// routeHarness mounts the /admin/upgrade handler with a controllable
// worker and returns an httptest.Server in front of it.
type routeHarness struct {
	t      *testing.T
	server *httptest.Server
	worker *Worker
	state  StateSnapshot
}

func newRouteHarness(t *testing.T) *routeHarness {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "outpost")
	if err := writeFile(bin, "old"); err != nil {
		t.Fatal(err)
	}
	h := &routeHarness{
		t: t,
		state: StateSnapshot{
			CurrentCommit:  "abc1234",
			CurrentVersion: "v1.0.0",
			BinaryPath:     bin,
		},
	}
	w, err := NewWorker(Options{
		State:   func() StateSnapshot { return h.state },
		Restart: func() {},
		Ledger:  NewLedger(filepath.Join(dir, "upgrade.log")),
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	h.worker = w

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	MountRoute(engine.Group("/"), w)
	h.server = httptest.NewServer(engine)
	t.Cleanup(h.server.Close)
	return h
}

func (h *routeHarness) post(body any) *http.Response {
	h.t.Helper()
	buf, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, h.server.URL+"/admin/upgrade", bytes.NewReader(buf))
	if err != nil {
		h.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func TestRoute_RejectsInvalidEnvelope(t *testing.T) {
	h := newRouteHarness(t)
	resp := h.post(Envelope{ReleaseID: "r1"}) // invalid public tag
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 400, got %d: %s", resp.StatusCode, body)
	}
}

func TestRoute_DispatchesAndMapsStatus(t *testing.T) {
	h := newRouteHarness(t)
	// The notification names the running release.
	resp := h.post(Envelope{
		ReleaseID: "v1.0.0",
		URL:       "https://example.com/x",
		SHA256:    "deadbeef",
		Commit:    "abc1234",
	})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("expected 304, got %d: %s", resp.StatusCode, body)
	}
}

func TestRoute_RejectsBadJSON(t *testing.T) {
	h := newRouteHarness(t)
	req, _ := http.NewRequest(http.MethodPost, h.server.URL+"/admin/upgrade", strings.NewReader("not-json"))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400, got %d", resp.StatusCode)
	}
}

func writeFile(path, contents string) error {
	return os.WriteFile(path, []byte(contents), 0o755)
}

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func releaseResponse(body []byte) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}
}

func TestRouteRejectsOlderAndForcedNotifications(t *testing.T) {
	h := newRouteHarness(t)
	h.worker.publicRelease.HTTPClient = &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request to %s", req.URL)
		return nil, fmt.Errorf("unexpected request")
	})}
	for _, test := range []struct {
		env    Envelope
		status int
	}{
		{Envelope{ReleaseID: "v0.9.0"}, http.StatusConflict},
		{Envelope{ReleaseID: "v1.0.0-dev"}, http.StatusConflict},
		{Envelope{ReleaseID: "v9.0.0", Force: true}, http.StatusBadRequest},
	} {
		resp := h.post(test.env)
		resp.Body.Close()
		if resp.StatusCode != test.status {
			t.Errorf("%+v: got %d, want %d", test.env, resp.StatusCode, test.status)
		}
	}
}

func TestFleetUpgradeUsesPublicRelease(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses the Unix release archive format")
	}
	const tag = "v2.0.0"
	const commit = "abcdef0"
	bin, sidecar, _ := releaseAssetNames(tag, runtime.GOOS, runtime.GOARCH)
	archive := "bashy-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	releaseBase := "https://github.com/" + DefaultRepo + "/releases/download/" + tag + "/"
	binary := []byte("published outpost executable")
	var bundle bytes.Buffer
	gz := gzip.NewWriter(&bundle)
	tw := tar.NewWriter(gz)
	for _, name := range ProductMembers() {
		content := []byte("published " + name)
		if name == productName("outpost") {
			content = binary
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	for _, mode := range []string{"push", "pull", "wrong-binary", "wrong-archive"} {
		t.Run(mode, func(t *testing.T) {
			h := newRouteHarness(t)
			publishedBinary := binary
			publishedArchive := bundle.Bytes()
			if mode == "wrong-binary" {
				publishedBinary = []byte("wrong artifact")
			}
			if mode == "wrong-archive" {
				publishedArchive = []byte("wrong archive")
			}
			hint := Envelope{
				ReleaseID: tag, URL: "https://untrusted.invalid/outpost", SHA256: "untrusted",
				Commit: "wrong", BuildTime: "wrong", MinFrom: "wrong",
				Companions: []Companion{{Name: productName("bashy"), URL: "https://untrusted.invalid/bashy"}},
			}
			client := &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
				switch {
				case req.URL.Host == "fleet.invalid":
					data, _ := json.Marshal(hint)
					return releaseResponse(data), nil
				case req.URL.Host == "api.github.com" && strings.HasSuffix(req.URL.Path, "/releases/tags/"+tag):
					return releaseResponse(fmt.Appendf(nil, `{"tag_name":%q,"assets":[{"name":%q,"browser_download_url":%q},{"name":%q,"browser_download_url":%q}]}`, tag, bin, releaseBase+bin, sidecar, releaseBase+sidecar)), nil
				case req.URL.Host == "api.github.com" && strings.HasSuffix(req.URL.Path, "/contents/.sibling-pins"):
					pin := base64.StdEncoding.EncodeToString([]byte("outpost=" + commit + strings.Repeat("0", 33)))
					return releaseResponse(fmt.Appendf(nil, `{"encoding":"base64","content":%q}`, pin)), nil
				case req.URL.Host == "api.github.com" && strings.Contains(req.URL.Path, "/attestations/sha256:"):
					return releaseResponse([]byte(`{"attestations":[]}`)), nil
				case strings.HasSuffix(req.URL.Path, "/contents/go.mod"):
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
				case req.URL.String() == releaseBase+sidecar:
					return releaseResponse(fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(binary), bin)), nil
				case req.URL.String() == releaseBase+bin:
					return releaseResponse(publishedBinary), nil
				case req.URL.String() == releaseBase+"checksums.txt":
					return releaseResponse(fmt.Appendf(nil, "%x  %s\n", sha256.Sum256(bundle.Bytes()), archive)), nil
				case req.URL.String() == releaseBase+archive:
					return releaseResponse(publishedArchive), nil
				default:
					t.Errorf("unexpected request to %s", req.URL)
					return nil, fmt.Errorf("unexpected request")
				}
			})}
			h.worker.client = client
			h.worker.publicRelease.HTTPClient = client
			wrong := strings.HasPrefix(mode, "wrong-")
			h.worker.repairs = &RepairLedger{Path: filepath.Join(filepath.Dir(h.state.BinaryPath), "heals.jsonl")}
			h.worker.automatic = func() bool { return wrong }
			if mode == "pull" || mode == "wrong-binary" {
				PullerConfig{CloudboxBase: "https://fleet.invalid", AccessToken: "test", Worker: h.worker, HTTPClient: client}.checkOnce(t.Context())
			} else {
				resp := h.post(hint)
				defer resp.Body.Close()
				if resp.StatusCode != http.StatusAccepted {
					body, _ := io.ReadAll(resp.Body)
					t.Fatalf("got %d: %s", resp.StatusCode, body)
				}
			}
			if wrong {
				waitForInFlight(t, h.worker, false, 10*time.Second)
				rows, err := h.worker.ledger.Tail(10)
				if err != nil || len(rows) == 0 {
					t.Fatalf("missing worker result: %v", err)
				}
				last := rows[len(rows)-1]
				staged, err := os.ReadFile(h.state.BinaryPath)
				if err != nil || last.Step != "stage_failed" || !strings.Contains(last.Error, "sha256 mismatch") || string(staged) != "old" {
					t.Fatalf("checksum mismatch was not refused: %+v, %v", rows, err)
				}
				return
			}
			rows, err := agent.ReadHealRecords(h.worker.repairs.Path)
			if err != nil || len(rows) != 1 {
				t.Fatalf("public release was not accepted for approval: %+v, %v", rows, err)
			}
			evidence, err := repairEvidence(rows[0])
			if err != nil || evidence.Target.URL != releaseBase+bin || evidence.Target.Commit != commit ||
				evidence.Target.SHA256 != fmt.Sprintf("%x", sha256.Sum256(binary)) || len(evidence.Target.Companions) != 0 {
				t.Fatalf("unexpected accepted target: %+v, %v", evidence.Target, err)
			}
			path, members, cleanup, err := StageReleasePair(t.Context(), evidence.Target.URL, h.state.BinaryPath, client, "")
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			extracted, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(extracted, binary) {
				t.Fatalf("staged outpost is incorrect: %v", err)
			}
			for _, name := range ProductMembers() {
				if name == productName("outpost") {
					continue
				}
				content, err := os.ReadFile(members[name])
				if err != nil || string(content) != "published "+name {
					t.Errorf("staged companion %s is incorrect: %q %v", name, content, err)
				}
			}
		})
	}
}
