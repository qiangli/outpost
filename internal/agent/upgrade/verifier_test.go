package upgrade

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qiangli/outpost/internal/agent"
)

func TestReleaseVerifier(t *testing.T) {
	const tag = "v2.0.0"
	revision := strings.Repeat("a", 40)
	manifest := []byte("release checksum manifest")
	path := filepath.Join(t.TempDir(), "checksums.txt")
	if err := os.WriteFile(path, manifest, 0600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		list    string
		status  int
		valid   bool
		wantRun bool
		wantErr bool
	}{
		{name: "no provenance", list: `{"attestations":[]}`, status: 200},
		{name: "verified promoted build", list: `{"attestations":[{"bundle":{"fixture":true}}]}`, status: 200, valid: true, wantRun: true},
		{name: "invalid provenance", list: `{"attestations":[{"bundle":{"fixture":true}}]}`, status: 200, wantRun: true, wantErr: true},
		{name: "malformed listing", list: `{}`, status: 200, wantErr: true},
		{name: "unavailable listing", status: 503, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ran := false
			v := releaseVerifier{
				ctx: t.Context(),
				source: GitHubSource{HTTPClient: &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case fmt.Sprintf("/repos/%s/attestations/sha256:%x", DefaultRepo, sha256.Sum256(manifest)):
						return &http.Response{StatusCode: test.status, Body: io.NopCloser(strings.NewReader(test.list))}, nil
					case "/repos/" + DefaultRepo + "/git/ref/tags/" + tag:
						return releaseResponse(fmt.Appendf(nil, `{"object":{"type":"commit","sha":%q}}`, revision)), nil
					default:
						t.Errorf("unexpected request: %s", req.URL)
						return nil, errors.New("unexpected request")
					}
				})}},
				run: func(_ context.Context, args ...string) error {
					ran = true
					want := []string{"attestation", "verify", path, "--bundle", args[4],
						"--repo", DefaultRepo, "--signer-workflow", DefaultRepo + "/.github/workflows/release.yml",
						"--source-ref", args[10], "--source-digest", revision, "--deny-self-hosted-runners", "--hostname", "github.com"}
					if !slices.Equal(args, want) {
						t.Errorf("unexpected verifier arguments: %q", args)
					}
					data, err := os.ReadFile(args[4])
					if err != nil || string(data) != `{"fixture":true}` {
						t.Errorf("incorrect verification bundle %q: %v", data, err)
					}
					if test.valid && args[10] == "refs/tags/"+tag+"-dev" {
						return nil
					}
					return errors.New("signature or source ref mismatch")
				},
			}
			err := v.Verify(Envelope{ReleaseID: tag}, path, agent.BuildInfo{})
			if (err != nil) != test.wantErr || ran != test.wantRun {
				t.Fatalf("Verify returned %v, invoked verifier %v", err, ran)
			}
		})
	}
}
