package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/qiangli/outpost/internal/agent"
)

// ArtifactVerifier verifies a staged release artifact before installation.
type ArtifactVerifier interface {
	Verify(env Envelope, artifactPath string, build agent.BuildInfo) error
}

type releaseVerifier struct {
	ctx    context.Context
	source GitHubSource
	run    func(context.Context, ...string) error
}

var fullRevision = regexp.MustCompile(`^[a-f0-9]{40}$`)

func (v releaseVerifier) Verify(env Envelope, manifestPath string, _ agent.BuildInfo) error {
	tag, ctx := env.ReleaseID, v.ctx
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("read staged release manifest: %w; check temporary directory permissions and retry", err)
	}
	var response struct {
		Attestations *[]struct {
			Bundle json.RawMessage `json:"bundle"`
		} `json:"attestations"`
	}
	digest := sha256.Sum256(manifest)
	endpoint := v.source.base() + "/repos/" + DefaultRepo + "/attestations/sha256:" + fmt.Sprintf("%x", digest)
	err = v.source.getJSON(ctx, endpoint+"?predicate_type=provenance", &response)
	if err != nil {
		return fmt.Errorf("look up release provenance: %w; restore access to GitHub and retry", err)
	}
	if response.Attestations == nil {
		return fmt.Errorf("missing attestation listing; retry when GitHub returns a complete response")
	}
	if len(*response.Attestations) == 0 {
		return nil // Older releases publish HTTPS checksums only.
	}

	revision, err := v.source.resolveTagCommit(ctx, DefaultRepo, tag)
	if err != nil {
		return fmt.Errorf("look up source revision for %s: %w; restore access to its public source tag and retry", tag, err)
	}
	if !fullRevision.MatchString(revision) {
		return fmt.Errorf("invalid source revision for %s; point the public release tag at its source commit", tag)
	}
	dir, err := os.MkdirTemp("", "outpost-provenance-*")
	if err != nil {
		return fmt.Errorf("create provenance staging directory: %w; check temporary directory permissions and space", err)
	}
	defer os.RemoveAll(dir)
	bundlePath := filepath.Join(dir, "attestation.json")
	run := v.run
	if run == nil {
		// The build-identity check needs the GitHub CLI. Without it the
		// release is still accepted on the checks already passed (address
		// and checksum resolved from the public release over HTTPS, never
		// the hub's), so a machine without gh keeps upgrading; the gap is
		// logged with the fix.
		if _, err := exec.LookPath("gh"); err != nil {
			slog.Warn("upgrade: release build identity not checked: GitHub CLI not installed; accepted on the public release checksum",
				"release", tag, "fix", "install the GitHub CLI (gh) to also verify the release's build identity")
			return nil
		}
		run = func(ctx context.Context, args ...string) error {
			return exec.CommandContext(ctx, "gh", args...).Run()
		}
	}

	// Promotion copies the candidate manifest unchanged and points the
	// promoted tag at the same source revision.
	refs := []string{tag}
	if !strings.HasSuffix(tag, "-dev") {
		refs = append(refs, tag+"-dev")
	}
	ctx, cancel := context.WithTimeout(ctx, githubResolveTOut)
	defer cancel()
	verifyErr := errors.New("the listing contained no verification bundle")
	for _, entry := range *response.Attestations {
		if len(entry.Bundle) == 0 {
			continue
		}
		if err := os.WriteFile(bundlePath, entry.Bundle, 0o600); err != nil {
			return fmt.Errorf("stage provenance bundle: %w; check temporary directory permissions and space", err)
		}
		for _, ref := range refs {
			verifyErr = run(ctx, "attestation", "verify", manifestPath, "--bundle", bundlePath,
				"--repo", DefaultRepo, "--signer-workflow", DefaultRepo+"/.github/workflows/release.yml",
				"--source-ref", "refs/tags/"+ref, "--source-digest", revision, "--deny-self-hosted-runners", "--hostname", "github.com")
			if verifyErr == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("release %s build identity could not be verified; install or update GitHub CLI and retry, or select a release with valid provenance: %w", tag, verifyErr)
}
