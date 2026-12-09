package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/spf13/cobra"

	"encoding/json"
	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/upgrade"
	"runtime"
)

// outpost upgrade — swap the running daemon's binary in place and ask
// it to re-exec on the new build. Replaces the prior multi-step
// scp/stop/mv/start/poll dance with one verb.
//
// Source: --local PATH (copy) or --from HTTPS-URL (download). Target
// path comes from the running daemon's reported BinaryPath, so the
// caller can drive an upgrade purely through MCP without having to
// guess where outpost is installed.
//
// Atomic swap: candidate lands at "<binary>.upgrading" next to the
// running binary (same filesystem → rename is atomic), gets chmod 0755,
// gets probed by exec-ing `<candidate> version --json` and parsing the
// BuildInfo. If the probe is malformed or the commit matches the live
// build (and --force wasn't passed), the candidate is removed without
// touching the live binary. Otherwise os.Rename swaps it in.
//
// Restart: by default calls outpost_restart over MCP and polls
// outpost://status until the reported Build.Commit matches the new
// binary's commit (30s timeout). --no-restart leaves the on-disk swap
// in place but doesn't touch the running daemon — useful for staging.
//
// Same path on every OS. Windows can't rename over a running .exe, so
// its swap renames the live binary aside first (see
// internal/agent/upgrade/swap_windows.go); unix swaps atomically in
// place. Either way the supervisor picks the new binary up on restart
// (init re-execs itself on a swap, spawning a detached successor on
// Windows) and the legacy-init handoff restarts a pre-swap init.
func upgradeCmd() *cobra.Command { return upgradeCommand(false) }

func upgradeCommand(repair bool, targets ...upgrade.Envelope) *cobra.Command {
	var (
		repairID  string
		fromURL   string
		localPath string
		sha256Hex string
		direct    bool
		repo      string
		force     bool
		noRestart bool
		waitFor   time.Duration
	)
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Swap the running daemon's binary in place and re-exec",
		Long: `outpost upgrade replaces the running daemon's binary atomically and
asks it to re-exec on the new build.

Source modes (mutually exclusive):
  --local PATH    copy a local candidate binary
  --from URL      download a candidate from an HTTPS URL
  --direct        resolve + download the latest GitHub release for this
                  host's platform (no cloudbox/fleet involved)

With no source flag the behavior depends on pairing:
  - UNPAIRED host: defaults to --direct (GitHub is the only authority
    available — there is no fleet to pull from).
  - PAIRED host: refuses, because automatic upgrades for paired hosts
    are governed by the cloudbox fleet (canary→fleet rollout fences,
    min_from). Pass --direct to override and pull from GitHub anyway.

Examples:
  outpost upgrade --local ./bin/outpost
  outpost upgrade --from https://releases.example.com/outpost-darwin-arm64
  outpost upgrade --from https://... --sha256 <hex>      # verify download
  outpost upgrade --direct                               # latest GitHub release
  outpost upgrade --local ./bin/outpost --no-restart     # swap only

The candidate binary is verified by exec'ing "<candidate> version --json"
before the swap. Same-commit upgrades are a no-op unless --force is passed.
--direct honors $GITHUB_TOKEN / $GIT_TOKEN to lift the GitHub API rate limit.

Never-downgrade: on every source mode the candidate must be strictly newer
than the running build (semver + prerelease-base + build-time ordering);
an older candidate is refused, naming both versions. --force only excuses
a same-commit reinstall and never allows a downgrade. A deliberate
downgrade stays possible only through "outpost rollback", which restores
the retained <binary>.previous.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			sources := 0
			for _, set := range []bool{fromURL != "", localPath != "", direct} {
				if set {
					sources++
				}
			}
			if sources > 1 {
				return errors.New("--from, --local, and --direct are mutually exclusive")
			}
			if repairID != "" {
				if sources != 0 || force || noRestart || sha256Hex != "" {
					return errors.New("--repair cannot be combined with source, force, checksum or no-restart flags")
				}
				path, err := conf.DefaultConfigPath()
				if err != nil {
					return err
				}
				ledger := upgrade.RepairLedger{Path: filepath.Join(filepath.Dir(path), "heals.jsonl")}
				bashyRepair, err := resolveBashyRepair(cmd.Context(), ledger.Path, repairID)
				if err != nil {
					return err
				}
				return ledger.Approve(cmd.Context(), repairID, func(ctx context.Context, env upgrade.Envelope) error {
					if !bashyRepair {
						resolved, err := (upgrade.GitHubSource{
							Platform: runtime.GOOS + "_" + runtime.GOARCH,
							Token:    githubUpgradeToken(),
						}).ResolveTag(ctx, env.ReleaseID)
						if err != nil {
							return fmt.Errorf("resolve repair release: %w; retry with a published GitHub release for this platform", err)
						}
						env = resolved
					}
					inner := upgradeCommand(true, env)
					inner.SetArgs([]string{"--from", env.URL, "--sha256", env.SHA256, "--wait", waitFor.String()})
					return inner.ExecuteContext(ctx)
				})
			}
			ctx := cmd.Context()
			expectedCommit := ""
			if len(targets) > 0 {
				expectedCommit = targets[0].Commit
			}

			// Phase 1: ask the daemon what it is and where it lives.
			before, err := readStatus(ctx)
			if err != nil {
				return err
			}
			if before.BinaryPath == "" {
				return errors.New("daemon did not report binary_path — running an older outpost that predates `outpost upgrade`; please update by hand once")
			}
			if repair {
				cache, err := conf.ResolveCacheDir()
				if err != nil {
					return err
				}
				if cache == "" {
					return errors.New("repair requires rollback state directory")
				}
			}
			fmt.Printf("running:  %s at %s\n", before.Build.Short(), before.BinaryPath)

			// No source flag: an unpaired host defaults to the GitHub
			// direct path (there is no fleet to govern it); a paired host
			// is told to use the fleet, with --direct as the override.
			if sources == 0 {
				if before.Configured {
					return errors.New("this host is paired — automatic upgrades come from the cloudbox fleet; pass --direct to pull the latest GitHub release now, or --from/--local for a specific build")
				}
				direct = true
			}

			// --direct: resolve the newest GitHub release strictly newer
			// than the running build for this platform into a download
			// URL + sha256, then fall through to the same staging/probe/
			// swap path --from uses. GitHub's "latest" pointer is never
			// used: it ignores prereleases and once resolved an older
			// stable over a newer rc, bricking the host.
			if direct {
				platform := before.Build.OS + "_" + before.Build.Arch
				fmt.Printf("resolving: newest release newer than %s for %s from %s\n", before.Build.Version, platform, repoOrDefault(repo))
				env, rerr := upgrade.GitHubSource{
					Repo:     repo,
					Platform: platform,
					Token:    githubUpgradeToken(),
					Current:  before.Build,
				}.Resolve(ctx)
				if rerr != nil {
					return fmt.Errorf("resolve latest release: %w", rerr)
				}
				fmt.Printf("latest:   %s (%s)\n", env.ReleaseID, env.Commit)
				if !force && env.Commit != "" && env.Commit == before.Build.ShortCommit() && !upgrade.IsPairedReleaseURL(env.URL) {
					return fmt.Errorf("already at the latest release %s (%s) — pass --force to re-install", env.ReleaseID, env.Commit)
				}
				expectedCommit = env.Commit
				fromURL = env.URL
				sha256Hex = env.SHA256
			}

			// Phase 2: stage the candidate at "<binary>.upgrading" on the same
			// filesystem as the target so the final rename is atomic.
			candidate := before.BinaryPath + ".upgrading"
			if err := stageCLICandidate(ctx, candidate, fromURL, localPath, sha256Hex); err != nil {
				_ = os.Remove(candidate)
				return err
			}
			defer os.Remove(candidate)
			// From here on, remove the candidate on any error.
			swapped := false
			defer func() {
				if !swapped {
					_ = os.Remove(candidate)
				}
			}()

			companions := map[string]string{}
			if binmgr.IsArchive(candidate) {
				paired, members, cleanup, err := upgrade.StageArchive(candidate, before.BinaryPath)
				if err != nil {
					return err
				}
				defer cleanup()
				candidate = paired
				companions = members
			} else if fromURL != "" {
				paired, members, cleanup, err := upgrade.StageReleasePair(ctx, fromURL, before.BinaryPath, nil, githubUpgradeToken())
				if err != nil {
					return err
				}
				defer cleanup()
				if paired != "" {
					candidate = paired
					companions = members
				}
			}

			// Phase 3: probe the candidate. This is the gate that keeps a
			// cross-arch or wholly unrelated binary from clobbering the live
			// one. CLI doesn't pre-commit to a sha, so pass "".
			newBuild, err := upgrade.Probe(candidate, expectedCommit)
			if err != nil {
				return fmt.Errorf("verify candidate: %w", err)
			}
			if len(targets) > 0 && strings.TrimSuffix(newBuild.Version, "-dev") != strings.TrimSuffix(targets[0].ReleaseID, "-dev") {
				return fmt.Errorf("repair candidate version %s does not match recorded target %s", newBuild.Version, targets[0].ReleaseID)
			}
			fmt.Printf("candidate: %s (%s)\n", newBuild.Short(), newBuild.GoVersion)

			// Never-downgrade guard (every source mode): the probed
			// candidate must be strictly newer than the running build.
			// --force below only excuses a same-commit reinstall and
			// never allows a downgrade; deliberate rollback stays
			// available only through `outpost rollback`.
			if decline, reason := upgrade.ShouldDeclineCandidate(before.Build, newBuild.Version, newBuild.VCSTime); decline && !(repair && len(companions) > 0 && newBuild.Commit != "" && newBuild.Commit == before.Build.Commit && newBuild.Version == before.Build.Version) {
				return fmt.Errorf("%s", reason)
			}

			if newBuild.Commit != "" && newBuild.Commit == before.Build.Commit && !force && len(companions) == 0 {
				return fmt.Errorf("candidate is the same commit as the running daemon (%s) — pass --force to upgrade anyway", before.Build.Short())
			}

			previous := before.BinaryPath + ".previous"
			if len(companions) > 0 {
				if _, err := upgrade.ApplyPair(ctx, before.BinaryPath, candidate, companions, upgrade.PairOptions{ConfirmPath: func() string { cache, _ := conf.ResolveCacheDir(); return upgrade.PendingConfirmPath(cache) }(), ReleaseID: newBuild.Version, FromSHA: before.Build.Commit}); err != nil {
					return err
				}
			} else {
				if err := upgrade.RetainPrevious(before.BinaryPath, previous); err != nil {
					if repair {
						return fmt.Errorf("retain rollback target: %w", err)
					}
					fmt.Printf("previous: WARN couldn't retain rollback target: %v\n", err)
				}
				if repair {
					cache, err := conf.ResolveCacheDir()
					if err != nil {
						return err
					}
					if cache == "" {
						return errors.New("repair requires rollback state directory")
					}
					if err := upgrade.WritePendingConfirm(upgrade.PendingConfirmPath(cache), upgrade.NewPendingConfirm(newBuild.Version, before.Build.Commit, newBuild.Commit, before.BinaryPath, previous)); err != nil {
						return err
					}
				}
				if err := upgrade.SwapAtomic(before.BinaryPath, candidate); err != nil {
					if repair {
						cache, _ := conf.ResolveCacheDir()
						_ = os.Remove(upgrade.PendingConfirmPath(cache))
					}
					return fmt.Errorf("swap binary into place: %w", err)
				}
				_ = os.Remove(before.BinaryPath + ".pair-rollback.json")
			}

			swapped = true
			fmt.Printf("swapped:  %s → %s\n", before.Build.Short(), newBuild.Short())

			// Append a ledger entry so `outpost upgrade history` reflects
			// CLI-driven swaps alongside cloudbox-pushed ones. Cache dir
			// resolution mirrors the daemon's wiring in main.go.
			if cacheDir, err := conf.ResolveCacheDir(); err == nil && cacheDir != "" {
				if err := upgrade.WritePendingConfirm(upgrade.PendingConfirmPath(cacheDir), upgrade.NewPendingConfirm(newBuild.Version, before.Build.Commit, newBuild.Commit, before.BinaryPath, previous)); err != nil {
					return fmt.Errorf("write upgrade confirmation marker: %w", err)
				}
				_ = upgrade.NewLedger(filepath.Join(cacheDir, "upgrade.log")).Append(upgrade.LedgerEntry{
					Step:    "swap_done",
					FromSHA: before.Build.Short(),
					ToSHA:   newBuild.Short(),
					Detail:  "outpost upgrade (CLI)",
				})
			}

			if noRestart {
				fmt.Println("--no-restart set; daemon still running old build. Run `outpost restart` when ready.")
				return nil
			}

			// Phase 5: trigger re-exec.
			if err := restartViaMCP(ctx); err != nil {
				return fmt.Errorf("trigger restart: %w", err)
			}
			fmt.Println("restart:  scheduled")

			// Phase 6: poll until the daemon comes back on the new build.
			after, err := waitForBuildVersion(ctx, newBuild.Commit, newBuild.Version, waitFor)
			if err != nil {
				return fmt.Errorf("waiting for daemon to come back: %w (binary is swapped — investigate with `outpost status`)", err)
			}
			fmt.Printf("ready:    %s at %s\n", after.Build.Short(), after.BinaryPath)
			// The daemon follows the swap; an init too old to re-exec itself
			// does not, and without the new init bashy supervisord never runs.
			for _, line := range handOffLegacyInit(before.BinaryPath) {
				fmt.Println(line)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&repairID, "repair", "", "Approve and apply a verified upgrade heal record")
	cmd.Flags().StringVar(&fromURL, "from", "", "HTTPS URL to download the candidate binary from")
	cmd.Flags().StringVar(&localPath, "local", "", "Local path to a paired release archive or legacy outpost binary")
	cmd.Flags().StringVar(&sha256Hex, "sha256", "", "Expected sha256 (hex) of the candidate — required-recommended for --from")
	cmd.Flags().BoolVar(&direct, "direct", false, "Resolve + download the latest GitHub release for this platform (default on an unpaired host)")
	cmd.Flags().StringVar(&repo, "repo", "", "GitHub owner/name to resolve --direct releases from (default "+upgrade.DefaultRepo+")")
	cmd.Flags().BoolVar(&force, "force", false, "Swap even when candidate commit matches the running build")
	cmd.Flags().BoolVar(&noRestart, "no-restart", false, "Swap binary on disk but do not trigger restart")
	cmd.Flags().DurationVar(&waitFor, "wait", 30*time.Second, "Max time to wait for the daemon to come back on the new build")
	cmd.AddCommand(upgradeHistoryCmd(), upgradeApplyCmd(), upgradeUnquarantineCmd())
	return cmd
}

// upgradeUnquarantineCmd clears releases the auto-rollback watchdog reverted
// on this host. Operates directly on the local quarantine file (no daemon
// needed) — the Worker re-reads it on every Apply, so a running daemon picks
// up the change immediately. With no args it lists the quarantine.
func upgradeUnquarantineCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:   "unquarantine [release_id]",
		Short: "Clear an auto-reverted release from this host's quarantine (so it can be applied again)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			dir, err := conf.DefaultCacheDir()
			if err != nil {
				return err
			}
			q := upgrade.NewQuarantine(upgrade.QuarantinePath(dir))
			switch {
			case all:
				if err := q.ClearAll(); err != nil {
					return err
				}
				fmt.Println("Cleared all quarantined releases.")
			case len(args) == 1:
				if err := q.Clear(args[0]); err != nil {
					return err
				}
				fmt.Printf("Cleared %q from quarantine.\n", args[0])
			default:
				list, err := q.List()
				if err != nil {
					return err
				}
				if len(list) == 0 {
					fmt.Println("No quarantined releases.")
					return nil
				}
				fmt.Println("Quarantined releases (auto-reverted on this host):")
				for _, e := range list {
					fmt.Printf("  %s  commit=%s  reverted=%s  reason=%s\n",
						e.ReleaseID, e.Commit, e.RevertedAt.Format(time.RFC3339), e.Reason)
				}
				fmt.Println("Clear one with `outpost upgrade unquarantine <release_id>`, or all with --all.")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "clear all quarantined releases")
	return cmd
}

// repoOrDefault echoes the --repo override for log lines, falling back
// to the package default so the resolving message is always concrete.
func repoOrDefault(repo string) string {
	if strings.TrimSpace(repo) != "" {
		return repo
	}
	return upgrade.DefaultRepo
}

// githubUpgradeToken reads an optional GitHub token from the environment
// to lift the unauthenticated API rate limit. Same env vars `outpost
// git` consults for HTTPS auth, so an operator who set one already gets
// it here for free.
func githubUpgradeToken() string {
	for _, k := range []string{"GITHUB_TOKEN", "GIT_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
	}
	return ""
}

// readStatus is a thin one-shot wrapper: dial MCP, read
// outpost://status, close. Each phase of upgrade opens its own session
// because the restart phase intentionally tears the connection down.
func readStatus(ctx context.Context) (admincore.StatusView, error) {
	session, err := dialMCP(ctx)
	if err != nil {
		return admincore.StatusView{}, err
	}
	defer session.close()
	var st admincore.StatusView
	if err := session.readResource(ctx, "outpost://status", &st); err != nil {
		return admincore.StatusView{}, err
	}
	return st, nil
}

func restartViaMCP(ctx context.Context) error {
	session, err := dialMCP(ctx)
	if err != nil {
		return err
	}
	defer session.close()
	return session.callTool(ctx, "outpost_restart", map[string]any{}, nil)
}

// stageCLICandidate picks between the two CLI source modes (HTTPS URL
// vs local path) and delegates to the corresponding upgrade-package
// helper. The daemon worker never touches this — it only stages from
// URLs delivered via the wire envelope.
func stageCLICandidate(ctx context.Context, dst, fromURL, localPath, expectedSHA string) error {
	switch {
	case fromURL != "":
		return upgrade.StageFromURL(ctx, dst, fromURL, expectedSHA, nil)
	case localPath != "":
		return upgrade.StageFromLocal(localPath, dst, expectedSHA)
	}
	return errors.New("internal: stageCLICandidate called with neither source")
}

// waitForBuild polls outpost://status until the reported Build.Commit
// matches `want` or the deadline elapses. Errors and connection
// refusals during the restart window are expected — we keep retrying.
func waitForBuild(ctx context.Context, want string, max time.Duration) (admincore.StatusView, error) {
	return waitForBuildVersion(ctx, want, "", max)
}
func waitForBuildVersion(ctx context.Context, want, version string, max time.Duration) (admincore.StatusView, error) {
	deadline := time.Now().Add(max)
	// Brief grace period so the parent has time to start the child
	// before we probe — saves a couple of noisy retries.
	time.Sleep(300 * time.Millisecond)
	for {
		if time.Now().After(deadline) {
			return admincore.StatusView{}, fmt.Errorf("timed out after %s", max)
		}
		st, err := readStatus(ctx)
		if err == nil && st.Build.Commit == want && (version == "" || st.Build.Version == version) {
			return st, nil
		}
		select {
		case <-ctx.Done():
			return admincore.StatusView{}, ctx.Err()
		case <-time.After(400 * time.Millisecond):
		}
	}
}

// A reconcile can fail before the release service supplies its checksum. Resolve
// that same pinned companion target on approval, then use the recorded pair.
func resolveBashyRepair(ctx context.Context, path, id string) (bool, error) {
	rows, err := agent.ReadHealRecords(path)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.ID != id || row.App != "bashy" {
			continue
		}
		var evidence upgrade.RepairEvidence
		b, err := json.Marshal(row.Evidence)
		if err != nil {
			return true, err
		}
		if err = json.Unmarshal(b, &evidence); err != nil {
			return true, err
		}
		if upgrade.ValidateRepairTarget(evidence.Target) == nil {
			return true, nil
		}
		tool, err := resolveBashyTool(ctx, bashyResolveOptions{Version: evidence.Target.ReleaseID})
		if err != nil {
			return true, err
		}
		asset := tool.Assets[runtime.GOOS+"/"+runtime.GOARCH]
		evidence.Target.URL = asset.URL
		evidence.Target.SHA256 = asset.SHA256
		if err := upgrade.ValidateRepairTarget(evidence.Target); err != nil {
			return true, err
		}
		return true, agent.UpdateHeal(path, id, func(saved *agent.HealRecord) error {
			if saved.Result == "repairing" || saved.Result == "healed" {
				return errors.New("repair already running or healed")
			}
			saved.Evidence = evidence
			return nil
		})
	}
	return false, nil
}
