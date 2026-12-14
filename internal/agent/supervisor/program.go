// Package supervisor is a minimal process supervisor: it keeps a fixed set of
// child Programs alive — start them, restart on exit with capped backoff, and
// gracefully stop them on shutdown. It is the engine behind the
// `outpost supervisord` mode.
//
// This pass supervises exactly one program — the outpost daemon
// (`<self> start`) — but the API is list-shaped so a later pass can add
// managed routed apps (classgo, …) without restructuring. Ideas are borrowed
// from supervisord (per-program autorestart + startsecs healthy gate) and
// overseer (a persistent parent owning the child), but the implementation is
// deliberately small and dependency-free beyond the stdlib + errgroup.
package supervisor

import (
	"os"
	"time"
)

// Defaults for a Program's restart tuning.
const (
	DefaultStartSecs  = 5 * time.Second
	DefaultMinBackoff = 1 * time.Second
	DefaultMaxBackoff = 30 * time.Second
)

// Program is one supervised child process.
type Program struct {
	// Name identifies the program in logs and `supervisord status`.
	Name string
	// Path is the executable; Args are the arguments after it.
	Path string
	Args []string
	// Dir is the child's working directory. Empty = inherit the
	// supervisor's (load-bearing for apps that read assets relative to
	// CWD — e.g. classgo's templates/static, in a later pass).
	Dir string
	// Env is the full child environment. Nil = inherit os.Environ().
	Env []string
	// LogPath, when set, receives the child's combined stdout+stderr
	// (appended). Empty = inherit the supervisor's stdout/stderr.
	LogPath string

	// PreStart, when set, runs in the supervisor process immediately before
	// each launch of the child. It's the injection point for the
	// auto-rollback watchdog: inspect/repair on-disk state (e.g. revert a
	// binary that failed to confirm healthy) before the next boot. A
	// non-nil error is logged and the launch proceeds anyway — PreStart is
	// advisory, never a gate that could wedge the daemon down.
	PreStart func() error

	// RestartWhen is checked while the child is running. A true result
	// stops and reaps the child before returning to the normal PreStart
	// and restart path. Nil disables polling.
	RestartWhen func() bool
	// RestartCheckInterval defaults to 30 seconds.
	RestartCheckInterval time.Duration

	// ShouldRun, when non-nil, gates every launch: while it reports
	// false the supervisor parks the program — no launch, no backoff
	// growth — rechecking every MinBackoff. This is how `outpost stop`
	// parks the daemon without stopping the supervisor (or the bashy
	// service monitor): only an explicit stop/disable intent parks;
	// any other exit (kill -9, crash) restarts with backoff. Nil =
	// always run.
	ShouldRun func() bool
	// OnUnexpectedExit observes an exit while this program is still wanted.
	OnUnexpectedExit func()

	// KillTree makes the child's descendants share its lifetime. Windows
	// never kills a process's children when the process ends, so a stop
	// (or the supervisor itself ending, e.g. its scheduled task ended)
	// orphans every descendant, and the next launch runs beside them. With
	// KillTree the child runs in a job object the supervisor owns: a stop
	// terminates the whole job, and the job's last handle closing (the
	// child's exit, or the supervisor's) kills what is left. A descendant
	// started with CREATE_BREAKAWAY_FROM_JOB still leaves on purpose.
	// On other platforms a stop signals the child alone, as before.
	KillTree bool

	// StartSecs: a child that stays up at least this long is a healthy
	// start and resets the restart backoff. Zero = DefaultStartSecs.
	StartSecs time.Duration
	// MinBackoff / MaxBackoff bound the restart delay after a crash.
	// Zero = the Default* constants.
	MinBackoff time.Duration
	MaxBackoff time.Duration
}

func (p *Program) startSecs() time.Duration {
	if p.StartSecs > 0 {
		return p.StartSecs
	}
	return DefaultStartSecs
}

func (p *Program) minBackoff() time.Duration {
	if p.MinBackoff > 0 {
		return p.MinBackoff
	}
	return DefaultMinBackoff
}

func (p *Program) maxBackoff() time.Duration {
	if p.MaxBackoff > 0 {
		return p.MaxBackoff
	}
	return DefaultMaxBackoff
}

func (p *Program) env() []string {
	if p.Env != nil {
		return p.Env
	}
	return os.Environ()
}
