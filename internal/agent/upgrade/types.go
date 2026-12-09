// Package upgrade carries the self-upgrade machinery shared by the CLI
// (`outpost upgrade`, `outpost rollback`) and the cloudbox-pushed
// daemon route (POST /admin/upgrade).
//
// The resolved Envelope describes the published artifacts. The worker
// (Worker) owns serialized in-process state — one upgrade at a time,
// last-release-id dedup, a JSONL ledger of every attempt. The Stage /
// Probe helpers are the deterministic file-level steps both the CLI
// and the worker reuse.
package upgrade

import (
	"errors"
	"fmt"
	"strings"
)

// Envelope describes an artifact after source resolution. Fleet notifications
// supply a release tag; the public release supplies the artifact metadata.
type Envelope struct {
	Companions []Companion `json:"companions,omitempty"`
	ReleaseID  string      `json:"release_id"`
	URL        string      `json:"url"`
	SHA256     string      `json:"sha256"`
	// Commit is the outpost source revision expected by the candidate probe.
	Commit string `json:"commit"`
	// MinFrom optionally constrains "this upgrade only applies to
	// hosts already running at least this commit." The daemon
	// returns 412 if its current commit is older. Useful when a
	// release requires migration state from a prior version.
	MinFrom string `json:"min_from,omitempty"`

	// Force records local operator approval. Fleet notifications cannot set it.
	Force bool `json:"force,omitempty"`

	// BuildTime is the RFC3339 timestamp of the target artifact's
	// build (vcs.time). Optional; when present the puller declines
	// a target whose time is not strictly newer than the running
	// binary's VCSTime, preventing a semver-newer but time-older
	// build from replacing a newer development build.
	BuildTime string `json:"build_time,omitempty"`
}

// Validate enforces non-empty required fields. Schema-level validity
// only — does not contact the network or filesystem.
func (e Envelope) Validate() error {
	if strings.TrimSpace(e.ReleaseID) == "" {
		return errors.New("release_id is required")
	}
	if strings.TrimSpace(e.URL) == "" {
		return errors.New("url is required")
	}
	if !strings.HasPrefix(strings.ToLower(e.URL), "https://") {
		return errors.New("url must be https://")
	}
	if strings.TrimSpace(e.SHA256) == "" {
		return errors.New("sha256 is required")
	}
	if strings.TrimSpace(e.Commit) == "" {
		return errors.New("commit is required")
	}
	seen := map[string]bool{}
	for _, c := range e.Companions {
		if !allowedCompanion(c.Name) || seen[c.Name] {
			return fmt.Errorf("invalid companion name %q", c.Name)
		}
		seen[c.Name] = true
		if !strings.HasPrefix(c.URL, "https://") || len(c.SHA256) != 64 {
			return fmt.Errorf("companion %s requires HTTPS and sha256", c.Name)
		}
	}
	return nil
}

// Status enumerates the outcomes Apply can return. The HTTP route
// layer maps these to status codes — keep the mapping in one place
// (see HTTPStatus below) so adding a new outcome doesn't require
// editing the gin handler.
type Status string

const (
	StatusResolutionFailed Status = "release_resolution_failed"
	StatusAccepted         Status = "accepted"       // upgrade queued; worker goroutine running
	StatusReplay           Status = "replay"         // same release_id we just handled; idempotent no-op
	StatusInFlight         Status = "in_flight"      // another upgrade is currently running
	StatusSameCommit       Status = "same_commit"    // current daemon is already on this commit
	StatusDisabled         Status = "disabled"       // refused: dirty build or package-manager-owned binary
	StatusMinFrom          Status = "min_from"       // current commit is older than envelope.min_from
	StatusPendingManual    Status = "pending_manual" // verified target recorded, awaiting operator approval
	StatusQuarantined      Status = "quarantined"    // release was auto-reverted on this host; refuse re-apply
	StatusDowngrade        Status = "downgrade"      // candidate is not strictly newer than the running build; deliberate rollback only via `outpost rollback`
)

// HTTPStatus maps an Apply outcome to the wire HTTP status. 202
// Accepted covers both "work is happening async" (StatusAccepted)
// and "envelope was persisted, awaiting operator" (StatusPendingManual);
// the body's status field disambiguates. The rest are terminal
// refusals with a human-readable reason.
func (s Status) HTTPStatus() int {
	switch s {
	case StatusResolutionFailed:
		return 502
	case StatusAccepted, StatusPendingManual:
		return 202
	case StatusReplay:
		return 200
	case StatusInFlight:
		return 409
	case StatusSameCommit:
		return 304
	case StatusDisabled:
		return 403
	case StatusMinFrom:
		return 412
	case StatusQuarantined:
		return 409
	case StatusDowngrade:
		return 409
	}
	return 500
}

// Result is what Apply returns over the wire. Status carries the
// outcome; Detail is a short human-readable explanation; Commit (when
// set) lets cloudbox correlate the response against its release
// metadata.
type Result struct {
	Status    Status `json:"status"`
	Detail    string `json:"detail,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
	Commit    string `json:"commit,omitempty"`
}

// ErrShortCommit is returned by the Probe step when the candidate's
// self-reported commit doesn't match the envelope. This is the last
// defense against URL/SHA collisions or operator typos — we refuse
// to swap a binary that doesn't identify as the release we expected.
var ErrShortCommit = errors.New("candidate binary does not self-report the expected commit")

// ErrPlatformMismatch is returned by Probe when the candidate's
// self-reported os/arch (its compile-time runtime.GOOS/GOARCH, in
// version --json) doesn't match the running host's. This is the
// definitive cross-platform guard: it rejects a wrong-platform binary
// even when the arch can still EXEC (e.g. a darwin-amd64 build running
// under Rosetta on darwin-arm64), which the incidental "exec format
// error" check cannot. Both sides are compile-time-baked truth, so a
// genuine binary can never misreport.
var ErrPlatformMismatch = errors.New("candidate binary is built for a different platform than this host")

func shortCommit(full string) string {
	if len(full) > 7 {
		return full[:7]
	}
	return full
}

// envelopeMismatch builds the diagnostic shown when the envelope's
// Commit doesn't match the probed binary. Probe passes normalized short shas.
func envelopeMismatch(want, got string) error {
	return fmt.Errorf("%w: envelope said %s, candidate says %s; commit must be the candidate's outpost commit (version --json), not the bashy/product release commit", ErrShortCommit, want, got)
}
