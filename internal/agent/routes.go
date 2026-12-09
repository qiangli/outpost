// Package agent runs on the home host, dials cloudbox over the matrix
// tunnel, and exposes local apps (ycode, shell, desktop, plus
// user-defined LAN services).
package agent

import (
	"crypto/ed25519"
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"

	"github.com/qiangli/outpost/internal/agent/hostauth"
	"github.com/qiangli/outpost/internal/agent/peerhosts"
	"github.com/qiangli/outpost/internal/agent/peerticket"
)

func sessionProofGate(deps Deps) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Direct SSH still has its own OS-password or local-key authentication.
		if !ViaTunnelIngress(c.Request.Context()) {
			c.Next()
			return
		}
		proof := c.GetHeader(sessionProofHeader)
		strict := deps.StrictMode != nil && deps.StrictMode()
		if !strict {
			if proof == "" {
				slog.Warn("session proof absent", "route", c.FullPath(), "fix", "sign in again to refresh the session proof; enable strict mode to require it")
			}
			c.Next()
			return
		}
		if err := verifySessionProof(deps.SessionProofKey, proof, c.GetHeader("X-Periscope-User"), time.Now()); err != nil {
			slog.Warn("session proof refused", "route", c.FullPath(), "err", err, "fix", "sign in again with the machine OS password")
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "session proof required; sign in again with the machine OS password"})
			return
		}
		c.Next()
	}
}

// Deps is what `matrix-agent` (or a future host application) supplies to
// the agent's local HTTP routes.
//
// AuthURL switches /auth between two strategies:
//   - empty  → host-OS path. Submitted username must match the agent's
//     own OS user; password is verified via hostauth (PAM / dscl /
//     LogonUserW). Role defaults to admin; Admins, when non-empty,
//     downgrades emails not in the list to user.
//   - set    → delegate to an external endpoint. The agent POSTs
//     {user,password} and trusts the returned {user,role}. Admins is
//     ignored on this path.
type Deps struct {
	AgentName       string
	Apps            *AppRegistry
	Auth            hostauth.Authenticator
	Admins          AdminSet
	AuthURL         string
	SessionProofKey []byte
	StrictMode      func() bool
	VNCAddr         string // default 127.0.0.1:5900

	// Built-in route toggles. Zero value = enabled, so callers that don't
	// care about toggling keep the old default-on behavior.
	ShellDisabled     bool
	DesktopDisabled   bool
	ClipboardDisabled bool
	SSHDisabled       bool

	// SSHAllowLocalForward gates whether the SSH server accepts
	// `direct-tcpip` channels (stock `ssh -L` / `ssh -D`). Zero value
	// (false) means rejected — callers must opt in. main.go threads
	// `fc.SSHAllowLocalForwardOn()` here, which defaults to true on
	// fresh + legacy configs.
	SSHAllowLocalForward bool

	// SSHAllowRemoteForward gates whether the SSH server honors
	// `tcpip-forward` global requests (stock `ssh -R`). Same opt-in /
	// loopback-bind story as SSHAllowLocalForward.
	SSHAllowRemoteForward bool

	// SSHAllowAgentForward gates whether the SSH server accepts
	// `auth-agent-req@openssh.com` channel-requests (stock `ssh -A`).
	// Default off here; main.go threads `fc.SSHAllowAgentForwardOn()`
	// which is default-on. Per-session Unix socket lives in a 0700
	// tempdir, set as SSH_AUTH_SOCK in the runner env.
	SSHAllowAgentForward bool

	// SFTPEnabled gates whether the SSH server accepts the "sftp"
	// subsystem request — required for modern openssh `scp` (8.8+) and
	// for `sftp` itself. Zero value (false) means rejected; callers must
	// opt in. Disabling forces clients to use legacy `scp -O` (the exec
	// channel) which is also supported but slower.
	SFTPEnabled bool

	// SSHHostKey is the persistent host identity for the embedded SSH
	// server reached at /ssh. Nil means /ssh will not mount even if
	// SSHDisabled is false — callers pass a key loaded via
	// LoadOrCreateHostKey() at boot.
	SSHHostKey ssh.Signer

	// SSHAuthorizedKeysFile is the install-time authorized_keys file for
	// the LAN SSH listener. Empty selects ~/.ssh/authorized_keys of the
	// daemon user. It is deliberately a file, rather than an admin API:
	// enrollment stays an operator-controlled install action.
	SSHAuthorizedKeysFile string

	// PeerHosts widens the SSH `direct-tcpip` destination allowlist to
	// any hostname registered as a paired outpost in this cloudbox
	// account, on top of the always-allowed loopback set. Nil → only
	// loopback destinations (the pre-existing posture). Constructed in
	// main.go from fc.AccessToken + cloudbox endpoint, so unpaired
	// outposts pass nil and keep the tight default.
	PeerHosts *peerhosts.Registry

	// SSHForwardSockets extends the unix-socket allowlist for
	// `direct-streamlocal@openssh.com` channel-opens — the primitive
	// behind `podman --connection=<host>`. The built-in defaults
	// (podman + canonical docker sockets) always apply on top of this
	// list; entries here are exact-matched after filepath.Clean.
	SSHForwardSockets []string

	// SelfName is the agent's own AgentName, forwarded to the SSH
	// handler so peer-tunneled dials can stamp X-Outpost-Peer-Origin
	// for cloudbox's audit log. Empty string is harmless — cloudbox
	// just records "unknown" as the origin.
	SelfName string

	// CloudboxBase + CloudboxProtocol + AccessToken jointly enable the
	// peer-tunneled direct-tcpip path (`ssh -J peerA peerB`). When set
	// and the dial target is a paired peer (not loopback) on port 22,
	// the SSH server routes the bytes through cloudbox's
	// /h/<peerB>/ssh WSS endpoint instead of attempting a LAN net.Dial
	// that would usually fail on DNS. Empty fields keep the dial path
	// loopback-only-plus-LAN-DNS.
	CloudboxBase     string
	CloudboxProtocol string
	AccessToken      string

	// SSHTicketPubkey, SSHTicketVerifier, and SSHTicketAudience
	// configure the peer-ticket auth path for the LAN-WS SSH
	// listener. Threaded from cmd/outpost/main.go where the
	// FileConfig and AgentName are known. nil/empty disables the
	// path: an unpaired outpost or one without a configured pubkey
	// can still serve a LAN-WS listener, it just won't accept any
	// connections passwordlessly.
	SSHTicketPubkey   ed25519.PublicKey
	SSHTicketVerifier *peerticket.Verifier
	SSHTicketAudience string

	// MountUpgradeRoute, if non-nil, is invoked once during
	// RegisterRoutes with the root gin.RouterGroup so an external
	// package can attach POST /admin/upgrade. Decoupled this way to
	// avoid an import cycle: the upgrade package imports agent for
	// BuildInfo, so agent can't import upgrade directly. The route
	// itself relies on tunnel-as-auth-boundary (same as /apps); no
	// bearer is required at the HTTP layer.
	MountUpgradeRoute func(rg *gin.RouterGroup)

	// MountWarmRoute, if non-nil, is invoked during RegisterRoutes with
	// the root group so the warm-serving package can attach
	// POST /admin/warm (cloudbox-driven load/shard/unload of warm
	// models). Same trust model as MountUpgradeRoute — tunnel-as-auth-
	// boundary, no bearer at the HTTP layer — and mounted only on paired
	// hosts. Decoupled as a closure so agent doesn't import the warm
	// package.
	MountWarmRoute func(rg *gin.RouterGroup)

	// MountRepairRoute, if non-nil, is invoked during RegisterRoutes with
	// the root group so the CI-repair package can attach POST /admin/repair
	// (cloudbox-driven trigger to start a band-escalating self-fix on this
	// host). Same trust model as MountWarmRoute — tunnel-as-auth-boundary,
	// no bearer at the HTTP layer — and mounted only on paired hosts.
	// Decoupled as a closure so agent doesn't import the repair package.
	MountRepairRoute func(rg *gin.RouterGroup)

	// SystemInfo is the closure /apps calls to surface this host's
	// capability snapshot (cpu count, memory, disk, arch, model).
	// Cloudbox stores the latest reading on HostEntry and renders
	// it in the cluster view; the data also feeds future LB
	// heuristics (e.g. prefer hosts with more memory for
	// memory-heavy workloads). nil → field omitted; cloudbox
	// shows "—" for unknown.
	SystemInfo func() any

	// ClusterInfo, when non-nil, contributes a `cluster` block to
	// the /apps poll response. Cloudbox's host_poller consumes it
	// to reconcile the per-host kubelet_port in the hosts table
	// (a desync the outpost is the source of truth for — the port
	// is what its k3s-agent --kubelet-arg=port + in-container frpc
	// publish). Returning an empty map is fine; cloudbox treats zero
	// KubeletProxyPort as "no port allocated."
	ClusterInfo func() any
}

// RegisterRoutes attaches all matrix-agent routes onto rg. Always mounted
// at the root in the standalone binary; the routes are loopback-only and
// reached from cloudbox through the matrix tunnel.
func RegisterRoutes(rg *gin.RouterGroup, deps Deps) {
	rg.GET("/healthz", func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	rg.GET(signatureDirectoryPath, serveSignatureDirectory)
	rg.HEAD(signatureDirectoryPath, serveSignatureDirectory)

	// Build provenance is captured once at startup — the binary's identity
	// doesn't change at runtime.
	build := ReadBuildInfo()
	rg.GET("/version", func(c *gin.Context) {
		c.JSON(http.StatusOK, build)
	})

	apps := deps.Apps
	if apps == nil {
		apps = NewAppRegistry()
	}
	auth := deps.Auth
	if auth == nil {
		auth = hostauth.DefaultAuthenticator()
	}

	rg.GET("/apps", func(c *gin.Context) {
		// `version` is the short identifier (semver tag for tagged
		// releases, e.g. "v0.2.0"; 7-char commit otherwise) so cloudbox
		// can show "update available" without a separate roundtrip.
		// `os`/`arch` tell cloudbox's fleet-upgrade dispatcher which
		// release artifact to push to this host. `commit` exposes the
		// full sha for hosts running pre-tag builds (the cloudbox UI
		// falls back to commit-comparison when Version is empty).
		// Older outposts omit `builtins`, `os`, `arch`; cloudbox treats
		// missing fields as legacy / unknown.
		payload := gin.H{
			"agent":             deps.AgentName,
			"version":           build.Short(),
			"commit":            build.Commit,
			"os":                build.OS,
			"arch":              build.Arch,
			"os_version":        build.OSVersion,
			"build_time":        build.VCSTime,
			"binary_size":       build.BinarySize,
			"installed_at":      build.InstalledAt,
			"daemon_started_at": build.DaemonStartedAt,
			"apps":              apps.Entries(),
			"builtins": gin.H{
				"shell":     !deps.ShellDisabled,
				"desktop":   !deps.DesktopDisabled,
				"clipboard": !deps.ClipboardDisabled,
				"ssh":       !deps.SSHDisabled && deps.SSHHostKey != nil,
				"sftp":      !deps.SSHDisabled && deps.SSHHostKey != nil && deps.SFTPEnabled,
			},
		}
		// System info — host capability snapshot for the cloudbox
		// UI + future LB heuristics (preferentially place
		// CPU-heavy pods on outposts with more cores, etc.).
		// Collected per-poll so memory/disk changes propagate
		// without a daemon restart. Cheap on all platforms
		// (sysctl + statfs).
		if deps.SystemInfo != nil {
			payload["system"] = deps.SystemInfo()
		}
		if deps.ClusterInfo != nil {
			payload["cluster"] = deps.ClusterInfo()
		}
		c.JSON(http.StatusOK, payload)
	})

	// Credential check (cloud's /h/:host/elevate proxies here). When
	// deps.AuthURL is set the agent delegates to it; otherwise it falls
	// back to OS auth via hostauth. See Deps doc for the full contract.
	rg.POST("/auth", authHandler(auth, deps.Admins, deps.AuthURL, deps.SessionProofKey))

	// Cloudbox-pushed self-upgrade. Only mounted when the daemon is
	// paired (has an AccessToken — which is the universal "cloudbox
	// has acknowledged this host" signal) and main.go threaded a
	// mount closure carrying the upgrade.Worker. No bearer check at
	// the route level — trusts the tunnel as auth boundary, same as
	// /apps and /healthz. See upgrade.MountRoute for the rationale.
	// Every cloud-driven route below trusts cloudbox's upstream gate, so it
	// is served only through the tunnel ingress (see ingress.go).
	tunnel := rg.Group("", tunnelOnly(apps))
	if deps.MountUpgradeRoute != nil && deps.AccessToken != "" {
		deps.MountUpgradeRoute(tunnel)
	}

	// Cloudbox-driven warm-serving control (POST /admin/warm). Same
	// tunnel-as-auth-boundary model + paired-only gate as the upgrade
	// route above.
	if deps.MountRepairRoute != nil && deps.AccessToken != "" {
		deps.MountRepairRoute(tunnel)
	}
	if deps.MountWarmRoute != nil && deps.AccessToken != "" {
		deps.MountWarmRoute(tunnel)
	}

	// Tier-3 interactive shell. WS upgrade; the cloud also gates on
	// RequireElevation before proxying. Disabled via the admin UI.
	if !deps.ShellDisabled {
		tunnel.GET("/shell", sessionProofGate(deps), shellHandler())
	}

	// Tier-3 remote desktop. Binary WS ↔ TCP 5900.
	if !deps.DesktopDisabled {
		tunnel.GET("/desktop", desktopHandler(deps.VNCAddr))
	}

	// Tier-3 clipboard bridge. GET returns the host's clipboard text
	// (pbpaste on macOS), POST replaces it (pbcopy). Bypasses RFB
	// clipboard so it works on plain-HTTP origins and works around
	// macOS Screen Sharing's non-standard clipboard protocol.
	if !deps.ClipboardDisabled {
		tunnel.GET("/clipboard", sessionProofGate(deps), clipboardHandler())
		tunnel.POST("/clipboard", sessionProofGate(deps), clipboardHandler())
	}

	// Real SSH endpoint reached over WebSocket through the matrix tunnel.
	// Unlike /shell (browser PTY wired to the in-process qiangli/sh) this
	// is an actual SSH server: clients use standard `ssh`/`scp`/`rsync`
	// via the local `outpost ssh-proxy` ProxyCommand helper. Auth gate is
	// the OS password (same hostauth path as /auth).
	if !deps.SSHDisabled && deps.SSHHostKey != nil {
		// Off the ingress /ssh stays reachable (ssh-proxy) but falls to
		// the OS-password gate; a browser origin is refused.
		rg.GET("/ssh", localOriginGuard, sessionProofGate(deps), sshHandler(sshHandlerDeps{
			HostKey:            deps.SSHHostKey,
			Grants:             sshGrants(apps),
			Auth:               auth,
			AuthURL:            deps.AuthURL,
			AllowLocalForward:  deps.SSHAllowLocalForward,
			AllowRemoteForward: deps.SSHAllowRemoteForward,
			AllowAgentForward:  deps.SSHAllowAgentForward,
			SFTPEnabled:        deps.SFTPEnabled,
			Peers:              deps.PeerHosts,
			ForwardSockets:     deps.SSHForwardSockets,
			CloudboxBase:       deps.CloudboxBase,
			CloudboxProtocol:   deps.CloudboxProtocol,
			AccessToken:        deps.AccessToken,
			SelfName:           deps.SelfName,
			// Trusted only on requests that arrived through the tunnel
			// ingress (or under the escape hatch): anywhere else the
			// header is forgeable by a local process.
			TrustPeriscopeRole: true,
			TrustLoopback:      apps.TrustLoopback,
		}))
	}

	// Reverse-proxy every method (GET/POST/WS upgrades included).
	rg.Any("/app/:name", apps.handler())
	rg.Any("/app/:name/*p", apps.handler())
}
