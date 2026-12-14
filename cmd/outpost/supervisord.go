package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/recovery"
	"github.com/qiangli/outpost/internal/agent/supervisor"
	"github.com/qiangli/outpost/internal/agent/svcunit"
	"github.com/qiangli/outpost/internal/agent/upgrade"
)

// envSupervised is set to "1" in the daemon's env by the supervisor. The
// daemon reads it (execSelfStart) to choose exit-and-be-respawned over
// detached self-re-exec.
const envSupervised = "OUTPOST_SUPERVISED"

// supervisordCmd is the init half of the outpost binary: a tiny parent that
// keeps exactly the outpost daemon (`<self> start`) and `bashy supervisord`
// alive. The OS service (`outpost service install`) registers THIS command,
// so both control-plane processes survive a reboot.
//
// Per-unit processes belong exclusively to `bashy supervisord`, and outpost
// must never grow a second service monitor. It had two before this split —
// this command's agent.json `supervised` list, and a 30 s per-service poller
// inside the daemon — neither of which had a health check, a start limit, or
// any way to withdraw a dead service's published routes.
//
// The daemon is launched with OUTPOST_SUPERVISED=1 in its env, which flips
// its restart sites from self-re-exec (execSelfStart) to exit-and-let-the-
// supervisor-respawn — so a config change or a post-upgrade swap just exits
// the daemon and the supervisor brings the new one up under the same parent.
func supervisordCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "supervisord",
		Short: "Run init: keep the outpost daemon and the bashy service monitor alive (registered by `outpost service install`)",
		Long: `outpost supervisord is INIT. It is systemd's role in the split, and it has
exactly two children:

  outpost start        the outpost daemon
  bashy supervisord    the service monitor

It restarts either one with a capped backoff and is what the OS boot service
launches, so both survive a reboot. Run it in the foreground; the
launchd/systemd/Task-Scheduler entry 'outpost service install' creates keeps
it up.

It never watches an individual service. That is the OTHER supervisord:

  outpost supervisord  = init             (systemd)  — this command
  bashy supervisord    = service monitor  (inetd)    — owns every unit's
                                                       process, health,
                                                       restart policy and
                                                       start limits
  bashy service        = unit definitions (systemctl) — declare, configure,
                                                       enable, inspect

So a service is declared with 'bashy service', kept running by
'bashy supervisord', and the monitor itself is kept running by this command.
The outpost daemon neither starts nor polls a service; it publishes each
unit's declared app route and mesh names while the unit is active and
withdraws them when it is not ('outpost services' shows both halves).

A host without outpost runs 'bashy supervisord' under any init, or as a
container's PID 1 with --pid1.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runSupervisord(cmd.Context())
		},
	}
	cmd.AddCommand(supervisordStatusCmd())
	return cmd
}

// initSelf is the path init was launched from, captured before any swap: on
// Linux os.Executable() reports "<path> (deleted)" once the file is replaced,
// so the re-exec must use the path as it was.
var initSelf string

func runSupervisord(ctx context.Context) error {
	if err := protectDaemonLogs(); err != nil {
		return err
	}
	if err := claimSupervisordPidFile(); err != nil {
		return err
	}
	defer removeSupervisordPidFile()

	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve own path: %w", err)
	}
	initSelf = self

	// A boot is a fresh intent: the one-shot `outpost stop` marker
	// expires here. The persistent `outpost disable` marker survives
	// (the ShouldRun gate keeps honoring it) until `outpost enable`.
	clearStopIntent()

	// Heal the boot PATH before launching anything: a Task Scheduler
	// or bare launchd/systemd session hands us almost nothing, and
	// the children (daemon, bashy monitor, unit processes) inherit
	// whatever we set here.
	ensureBootPATH()

	// Translate SIGINT/SIGTERM into a context cancel so the supervisor
	// gracefully stops the daemon before we exit.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Init must follow an upgrade: a swap of its own binary (or the bashy
	// monitor's) stops both children and re-execs init onto the new code.
	// Before this, an init started before the init/monitor split kept its old
	// code forever and never brought bashy supervisord up.
	return runInitLoop(ctx, func(ctx context.Context) (bool, error) {
		return superviseOnce(ctx, self)
	}, func() error {
		recovery.Record("daemon", "restarting", "upgrade_reexec")
		return reexecInit()
	})
}

// attachWatchdog arms the auto-rollback watchdog on the daemon program:
// while running, a missed confirm deadline stops the child; before each
// (re)launch, the supervisor reverts a binary that failed to confirm healthy.
// Always on, no flag. No-op without a
// pending upgrade. Extracted so tests can prove the boot chain
// (OS service → `outpost supervisord` → here) always carries the hook,
// on every platform.
func attachWatchdog(programs []*supervisor.Program, cacheDir string) {
	if len(programs) == 0 {
		return
	}
	programs[0].PreStart = watchdogPreStart(cacheDir)
	programs[0].RestartWhen = watchdogDeadline(upgrade.PendingConfirmPath(cacheDir))
}

// superviseOnce resolves the children and supervises them until ctx ends or
// one of their binaries is replaced (swapped=true).
func superviseOnce(ctx context.Context, self string) (bool, error) {
	// The daemon's stdout/stderr land in a log next to its pidfile so the
	// supervisor's own OS-service log stays uncluttered.
	logPath := ""
	if dir, derr := conf.DefaultCacheDir(); derr == nil {
		logPath = filepath.Join(dir, "daemon.log")
	}

	// bashy supervisord is the sole monitor for every declared service unit.
	// Resolve it once before entering Manager.Run: it is a required peer of the
	// daemon, so silently omitting it would make this init look healthy while
	// every enabled unit was abandoned.
	bashy, err := bashyResolver.Path(ctx)
	if err != nil {
		return false, fmt.Errorf("resolve bashy supervisord: %w", err)
	}
	bashyLogPath := ""
	if dir, derr := conf.DefaultCacheDir(); derr == nil {
		bashyLogPath = filepath.Join(dir, "bashy-supervisord.log")
	}
	programs := supervisordPrograms(self, bashy, logPath, bashyLogPath)
	if dir, derr := conf.DefaultCacheDir(); derr == nil {
		attachWatchdog(programs, dir)
	}

	slog.Info("supervisord: starting", "binary", self, "daemon_log", logPath,
		"bashy_supervisord_log", bashyLogPath)
	mgr := supervisor.New(programs...)
	swapped, err := superviseUntilSwap(ctx, mgr.Run, func(ctx context.Context) bool {
		return watchBinarySwap(ctx, []string{self, bashy}, binarySwapInterval, fileIdentity)
	})
	slog.Info("supervisord: stopped", "binary_swapped", swapped)
	return swapped, err
}

// supervisordPrograms is deliberately closed over two processes. The helper
// makes that invariant inexpensive to test and prevents future callers from
// slipping individual service units back under outpost's init.
func supervisordPrograms(self, bashy, daemonLogPath, bashyLogPath string) []*supervisor.Program {
	// The service monitor passes this inherited value to the Apps console.
	// Only the host's authenticated pairing may name a remote operator.
	env := os.Environ()
	appEnv := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, "BASHY_APP_OPERATOR=") {
			appEnv = append(appEnv, item)
		}
	}
	if path, err := conf.DefaultConfigPath(); err == nil {
		if fc, err := conf.LoadFile(path); err == nil && fc.CloudboxPaired() {
			if owner := strings.TrimSpace(fc.Cloudbox.OwnerEmail); owner != "" {
				appEnv = append(appEnv, "BASHY_APP_OPERATOR="+owner)
			}
		}
	}
	return []*supervisor.Program{
		{
			Name:    "outpost",
			Path:    self,
			Args:    []string{"start"},
			Env:     append(os.Environ(), envSupervised+"=1"),
			LogPath: daemonLogPath,
			// Only an explicit stop/disable intent parks the
			// daemon; a kill -9 or crash restarts with backoff.
			ShouldRun:        daemonShouldRun,
			OnUnexpectedExit: func() { recovery.Record("daemon", "down", "process_exit_unknown") },
		},
		{
			Name:    "bashy-supervisord",
			Path:    bashy,
			Args:    []string{"supervisord"},
			Env:     appEnv,
			LogPath: bashyLogPath,
			// The monitor's units are its children. On Windows a stop,
			// an upgrade re-exec or the task ending would otherwise orphan
			// them, still holding files (adapter scripts in the source
			// checkout) and running beside the next monitor.
			KillTree: true,
		},
	}
}

// supervisordStatusCmd reports whether INIT is running (via discoverInit —
// the same discovery the upgrade handoff uses).
// Per-SERVICE state is not here and should not be: ask the monitor, through
// `outpost services` or `bashy service status`.
func supervisordStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Report whether outpost init is running (for per-service state use `outpost services`)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			probe, found, reason := discoverInit()
			if !found {
				fmt.Printf("supervisord: not running (%s)\n", reason)
				return nil
			}
			fmt.Printf("supervisord: running (pid %d, from %s)\n", probe.pid, probe.source)
			mon := &svcunit.Monitor{Run: svcunit.ExecRunner(bashyResolver.Path)}
			_, merr := mon.Statuses(cmd.Context())
			for _, w := range initStatusWarnings(probe.reexecs, merr) {
				fmt.Println(w)
			}
			return nil
		},
	}
}

// supervisordPidFilePath mirrors pidFilePath() but for the supervisor, so the
// two single-instance guards never collide.
func supervisordPidFilePath() (string, error) {
	dir, err := conf.DefaultCacheDir()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return filepath.Join(dir, "supervisord.pid"), nil
}

func claimSupervisordPidFile() error {
	p, err := supervisordPidFilePath()
	if err != nil {
		return err
	}
	// An exec-in-place re-exec keeps our pid, so the pidfile naming it is ours.
	if oldPid, _, err := readSupervisordPidFile(); err == nil && oldPid > 0 && oldPid != os.Getpid() && processAlive(oldPid) && pidIsOutpost(oldPid) {
		return fmt.Errorf("outpost supervisord is already running (pid %d)", oldPid)
	}
	return os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())+"\n"+initReexecMarker+"\n"), 0o600)
}

// pidIsOutpost reports whether a live pid from a stale pidfile is still an
// outpost process. After a reboot the pid is often reused by an unrelated
// program (seen: ollama), and treating that as "already running" keeps the
// supervisor from ever starting under launchd/systemd. When the identity
// cannot be read, keep the conservative answer: assume it is ours.
func pidIsOutpost(pid int) bool {
	name, err := processName(pid)
	if err != nil || name == "" {
		return true
	}
	return sameExecutableName(name)
}

func sameExecutableName(name string) bool {
	trim := func(n string) string {
		return strings.TrimSuffix(strings.ToLower(filepath.Base(n)), ".exe")
	}
	self, err := os.Executable()
	if err == nil && trim(self) == trim(name) {
		return true
	}
	return strings.HasPrefix(trim(name), "outpost")
}

// removeSupervisordPidFile removes the pidfile only while it still names this
// process, so a successor init that already claimed it keeps it.
func removeSupervisordPidFile() {
	p, err := supervisordPidFilePath()
	if err != nil {
		return
	}
	if pid, _, err := readSupervisordPidFile(); err == nil && pid != os.Getpid() {
		return
	}
	_ = os.Remove(p)
}
