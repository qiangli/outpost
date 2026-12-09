package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/outpost/internal/agent/sandbox"
)

func TestSandboxCheck(t *testing.T) {
	const allowed = "localhost/tiny:latest"
	for _, tc := range []struct {
		name      string
		images    string
		create    int
		remove    int
		wantSkip  bool
		wantError string
		wantCalls []string
	}{
		{
			name: "allow and clean up",
			images: `[{"RepoTags":["localhost/other:latest"],"Size":1024},
				{"RepoTags":["localhost/tiny:latest"],"Size":2048}]`,
			create: 201, remove: 204,
			wantCalls: []string{"list", "create", "remove"},
		},
		{
			name: "skip without a small allowed image",
			images: `[{"RepoTags":["localhost/other:latest"],"Size":1024},
				{"RepoTags":["localhost/tiny:latest"],"Size":100000000}]`,
			wantSkip: true, wantCalls: []string{"list"},
		},
		{
			name:   "podman create refusal fails check",
			images: `[{"RepoTags":["localhost/tiny:latest"],"Size":2048}]`,
			create: 403, wantError: "plain Podman create failed",
			wantCalls: []string{"list", "create"},
		},
		{
			name:   "cleanup failure fails check",
			images: `[{"RepoTags":["localhost/tiny:latest"],"Size":2048}]`,
			create: 201, remove: 500, wantError: "podman rm -v",
			wantCalls: []string{"list", "create", "remove"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			var name string
			backend := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1.41/images/json":
					calls = append(calls, "list")
					_, _ = w.Write([]byte(tc.images))
				case r.Method == http.MethodPost && r.URL.Path == "/v1.41/containers/create":
					calls = append(calls, "create")
					name = r.URL.Query().Get("name")
					var payload struct {
						Image      string
						HostConfig struct {
							Privileged bool
							Memory     int
						}
					}
					if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					if name == "" || payload.Image != allowed || payload.HostConfig.Privileged || payload.HostConfig.Memory != 64<<20 {
						t.Fatalf("wrong create request: name=%q payload=%+v", name, payload)
					}
					w.WriteHeader(tc.create)
				case r.Method == http.MethodDelete && r.URL.Path == "/v1.41/containers/"+name:
					calls = append(calls, "remove")
					w.WriteHeader(tc.remove)
				default:
					t.Fatalf("unexpected backend call %s %s", r.Method, r.URL)
				}
			})
			verdict, err := checkSandbox(t.Context(), sandbox.Policy{
				AllowedImages: []string{allowed}, MaxMemoryBytes: 64 << 20,
			}, backend)
			if err == nil && tc.wantError != "" || err != nil && (tc.wantError == "" || !strings.Contains(err.Error(), tc.wantError)) {
				t.Fatalf("error = %v, want %q", err, tc.wantError)
			}
			if verdict.Privileged.Status != 403 || !strings.Contains(verdict.Privileged.Reason, "privileged") ||
				verdict.Skipped != tc.wantSkip || verdict.Plain.Status != tc.create {
				t.Fatalf("unexpected verdict %+v", verdict)
			}
			if !slices.Equal(calls, tc.wantCalls) {
				t.Fatalf("backend calls = %v, want %v", calls, tc.wantCalls)
			}
		})
	}
}

func TestSandboxCheckRegistration(t *testing.T) {
	cmd, _, err := newRootCmd("test").Find([]string{"sandbox", "check"})
	if err != nil || cmd.CommandPath() != "outpost sandbox check" || cmd.Flags().Lookup("json") == nil {
		t.Fatalf("sandbox check --json missing: %v", err)
	}
}
