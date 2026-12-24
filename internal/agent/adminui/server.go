// Package adminui serves the local-only configuration web UI for outpost.
//
// The server binds its own loopback listener (default 127.0.0.1:17777,
// override via $OUTPOST_ADMIN_ADDR). It is intentionally not part of the
// main HTTP server that the matrix tunnel proxies — admin is local-only by
// design.
//
// On first run (no config file on disk yet) the admin API is unauthenticated:
// the listener is loopback-only, so any reachable caller is the OS user who
// just launched the binary. Once a config exists the gate engages and every
// API call must carry an outpost_admin session cookie minted by POST
// /api/login (which verifies the running OS user's password via hostauth).
//
// Business-logic operations (validate / mutate FileConfig / mutate live
// registries / debounce restart) live in internal/agent/admincore so the
// MCP server can share them. This package is now a thin HTTP layer:
// session-cookie auth, JSON binding, error→status mapping.
package adminui

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/hostauth"
	"github.com/qiangli/yoke/pkg/pagecontrol"
)

// DefaultAdminAddr is the loopback listener address the admin UI binds
// when neither $OUTPOST_ADMIN_ADDR nor --admin-addr is set.
const DefaultAdminAddr = "127.0.0.1:17777"

// LLMPoolStatusView is re-exported from admincore so existing callers
// (main.go, tests) keep working without an import shuffle.
type LLMPoolStatusView = admincore.LLMPoolStatusView

// Suggestion is re-exported from admincore for backward compat with
// tests that reference the name unqualified.
type Suggestion = admincore.Suggestion

// builtinView / clusterView aliases keep test reflection on these field
// types working after the move into admincore.
type builtinView = admincore.BuiltinView
type clusterView = admincore.ClusterView

// outboundUpsertReq + validateOutbound aliases keep the legacy
// outbound_validate_test.go calling shape green.
type outboundUpsertReq = admincore.OutboundParams

var validateOutbound = admincore.ValidateOutbound

// Deps is what main.go threads in when constructing the admin server.
//
// Two construction modes:
//
//  1. Production (main.go): supply Core, plus the HTTP-only fields
//     (ListenAddr, Auth, SessionKey). The admincore.Server is shared
//     with mcpapi so both surfaces see the same live state, the same
//     file-save mutex, and the same restart-debounce timer.
//
//  2. Test convenience: leave Core nil and supply the legacy
//     fields (ConfigPath, Apps, Outbound, ...). New() then
//     constructs an admincore.Server internally.
type Deps struct {
	// Core, when non-nil, is the shared admincore.Server that mutation
	// handlers dispatch into. When nil, New() builds one from the
	// legacy fields below — the test path.
	Core *admincore.Server

	// HTTP-layer concerns (always read directly by adminui):

	// ListenAddr is the loopback address+port the admin server binds.
	// Defaults to 127.0.0.1:17777 if empty.
	ListenAddr string
	// Auth verifies the running OS user's password on POST /api/login.
	Auth hostauth.Authenticator
	// SessionKey is the HMAC secret used to sign admin-UI session
	// cookies. Persisting it across restarts is what keeps the admin
	// logged in when a built-in toggle re-execs the binary.
	SessionKey []byte

	// MCPEndpoint is the URL the operator pastes into .mcp.json. Set
	// by main.go after constructing mcpapi. Empty when the MCP server
	// isn't wired (test paths).
	MCPEndpoint string
	// MCPToken returns the currently-accepted bearer (mcpapi rotates
	// it in memory; this closure always reads the live value).
	MCPToken func() string
	// RotateMCPToken mints a fresh token, persists it, swaps mcpapi's
	// in-memory copy, and returns the new value.
	RotateMCPToken func() (string, error)

	// OnShutdown, when set, is called once on context cancel right
	// before http.Server.Shutdown begins. Used by main.go to close
	// long-lived MCP SSE sessions so Shutdown doesn't have to wait
	// for them to drain (which would otherwise force `outpost stop`
	// into its SIGKILL fallback after 5 seconds). Synchronous; runs
	// in the Serve goroutine, so keep it bounded.
	OnShutdown func()

	// Legacy fields — forwarded into admincore.New() when Core is nil.
	// Production main.go leaves these empty and supplies Core.

	ConfigPath          string
	Apps                *agent.AppRegistry
	Outbound            *agent.OutboundManager
	Restart             func()
	CloudboxBase        string
	CloudboxAccessToken string
	AgentName           string
	LLMPoolStatus       func() LLMPoolStatusView
}

// Server is the admin HTTP server. Construct with New, then call Serve.
type Server struct {
	deps   Deps
	core   *admincore.Server
	engine *gin.Engine
	pages  *pagecontrol.Hub

	listener net.Listener
	sessions *sessionStore
	srv      *http.Server

	// loopbackOnly is true when the bound listener address resolved to a
	// loopback IP (127.0.0.0/8 or ::1). When false, the admin UI is reachable
	// from the LAN, which disables the first-run "no config yet → no auth"
	// bypass in requireSession.
	loopbackOnly bool

	// loginRL throttles POST /api/login by client IP — defense in depth
	// against LAN brute-force attempts now that the listener can bind
	// non-loopback. Pre-existing PAM rate-limiting is also in play.
	loginRL *loginLimiter

	// muLocalProxy serializes NoRoute lookups; kept for backwards-compat
	// with previous structure (not strictly required since the registries
	// are concurrent-safe on their own).
	muLocalProxy sync.Mutex
}

// isLoopbackAddr reports whether addr (the resolved bound address) is on
// a loopback interface.
func isLoopbackAddr(addr net.Addr) bool {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	return ip.IsLoopback()
}

// New builds the admin server and binds its listener. The returned Server
// is not yet serving — call Serve.
func New(deps Deps) (*Server, error) {
	if deps.Auth == nil {
		deps.Auth = hostauth.DefaultAuthenticator()
	}
	if deps.Apps == nil && deps.Core == nil {
		deps.Apps = agent.NewAppRegistry()
	}
	if deps.ListenAddr == "" {
		deps.ListenAddr = DefaultAdminAddr
	}

	// Production callers thread a shared admincore.Server through Deps.Core
	// so adminui and mcpapi share live state. Test callers leave Core nil;
	// we build one here from the legacy fields.
	if deps.Core == nil {
		if deps.ConfigPath == "" {
			return nil, errors.New("adminui: ConfigPath required (or supply Deps.Core)")
		}
		core, err := admincore.New(admincore.Deps{
			ConfigPath:          deps.ConfigPath,
			Apps:                deps.Apps,
			Outbound:            deps.Outbound,
			Restart:             deps.Restart,
			CloudboxBase:        deps.CloudboxBase,
			CloudboxAccessToken: deps.CloudboxAccessToken,
			AgentName:           deps.AgentName,
			LLMPoolStatus:       deps.LLMPoolStatus,
		})
		if err != nil {
			return nil, err
		}
		deps.Core = core
	}
	// Mirror the core's deps into adminui.Deps so backward-compat
	// accessors (s.deps.Apps, s.deps.ConfigPath) used by the middleware
	// and by existing tests keep resolving without ferrying every
	// access through s.core.Deps().
	cd := deps.Core.Deps()
	if deps.ConfigPath == "" {
		deps.ConfigPath = cd.ConfigPath
	}
	if deps.Apps == nil {
		deps.Apps = cd.Apps
	}
	if deps.Outbound == nil {
		deps.Outbound = cd.Outbound
	}
	if deps.AgentName == "" {
		deps.AgentName = cd.AgentName
	}
	if deps.CloudboxBase == "" {
		deps.CloudboxBase = cd.CloudboxBase
	}
	if deps.CloudboxAccessToken == "" {
		deps.CloudboxAccessToken = cd.CloudboxAccessToken
	}
	if deps.LLMPoolStatus == nil {
		deps.LLMPoolStatus = cd.LLMPoolStatus
	}

	gin.SetMode(gin.ReleaseMode)
	eng := gin.New()
	eng.Use(gin.Recovery())

	s := &Server{
		deps:     deps,
		core:     deps.Core,
		engine:   eng,
		sessions: newSessionStore(time.Hour, deps.SessionKey),
		loginRL:  newLoginLimiter(5, 12*time.Second),
	}
	s.registerRoutes()

	ln, err := net.Listen("tcp", deps.ListenAddr)
	if err != nil {
		return nil, err
	}
	s.listener = ln
	s.loopbackOnly = isLoopbackAddr(ln.Addr())
	if !s.loopbackOnly {
		slog.Warn("outpost admin UI is reachable from the network — login is always required",
			"bind", ln.Addr().String())
	}
	s.srv = &http.Server{
		Handler:           s.guard(eng),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// Addr returns the bound loopback address.
func (s *Server) Addr() string {
	if s.listener == nil {
		return ""
	}
	return s.listener.Addr().String()
}

// Engine returns the underlying gin engine. mcpapi mounts its handler
// at /mcp/* here so MCP and admin UI share one loopback listener (one
// URL the operator copy-pastes, one port the firewall sees). The
// bearer-token middleware lives inside mcpapi — adminui doesn't see
// /mcp/* traffic; the route is registered after adminui's own routes,
// so admin's session-cookie middleware never inspects it.
func (s *Server) Engine() *gin.Engine { return s.engine }

// SetMCPEndpoint backfills the URL the SPA's "Show .mcp.json snippet"
// panel renders. main.go calls this after the listener is bound (the
// URL isn't known earlier because :0 may resolve to a random port).
func (s *Server) SetMCPEndpoint(url string) { s.deps.MCPEndpoint = url }

// URL is a convenience for the message printed to the console.
func (s *Server) URL() string {
	return "http://" + s.Addr()
}

// Serve runs until ctx is canceled, then shuts the HTTP server down.
func (s *Server) Serve(ctx context.Context) error {
	errCh := make(chan error, 1)
	go func() {
		err := s.srv.Serve(s.listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errCh <- err
	}()
	select {
	case <-ctx.Done():
		// Notify any held-open subsystems first (MCP closes its
		// protocol sessions cleanly so clients see end-of-stream
		// rather than a torn TCP socket).
		if s.pages != nil {
			s.pages.Close()
		}
		if s.deps.OnShutdown != nil {
			s.deps.OnShutdown()
		}
		// Use Close() rather than Shutdown(): Shutdown does not
		// close hijacked / streaming connections (HTTP doc:
		// "Shutdown does not attempt to close nor wait for
		//  hijacked connections such as WebSockets"), so the MCP
		// SSE long-poll keeps the listener alive until the
		// timeout. Close() drops all conns immediately — fine
		// for a daemon being told to stop; the admin UI is not
		// long-running-request territory.
		_ = s.srv.Close()
		return <-errCh
	case err := <-errCh:
		return err
	}
}

// outboundEnabled reports whether the OutboundManager was wired (only
// then do we register the outbound sub-routes).
func (s *Server) outboundEnabled() bool {
	return s.core.Deps().Outbound != nil
}

func (s *Server) registerRoutes() {
	s.engine.GET("/healthz", func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	// Static SPA + assets.
	s.mountUI()

	// Provisioning relay — outside the session cookie gate (per-app
	// bearer auth lives in agent.RegisterProvisionRoutes).
	cd := s.core.Deps()
	agent.RegisterProvisionRoutes(s.engine, agent.ProvisionDeps{
		Apps:         cd.Apps,
		CloudboxBase: cd.CloudboxBase,
		AccessToken:  cd.CloudboxAccessToken,
		AgentName:    cd.AgentName,
	})

	// Login lives outside the gate.
	s.engine.POST("/api/login", s.handleLogin)

	api := s.engine.Group("/api", s.requireSession())
	s.mountPageControl(api)
	api.GET("/status", s.handleStatus)
	api.POST("/logout", s.handleLogout)
	api.GET("/config", s.handleGetConfig)
	api.POST("/config/register", s.handleRegister)
	api.POST("/config/builtins", s.handleBuiltins)
	api.GET("/services", s.handleServices)
	api.POST("/config/networking", s.handleSetNetworking)
	api.GET("/apps", s.handleListApps)
	api.GET("/apps/suggestions", s.handleListSuggestions)
	api.POST("/apps", s.handleUpsertApp)
	api.DELETE("/apps/:name", s.handleDeleteApp)
	api.POST("/apps/:name/provisioning-token/rotate", s.denyBearer(), s.handleRotateProvisioningToken)
	api.POST("/restart", s.handleRestart)
	// Update tab: consolidated build + source + ledger payload, plus
	// the two operator-driven actions (apply pending / rollback).
	api.GET("/upgrade", s.handleUpgradeOverview)
	api.POST("/upgrade/apply", s.handleApplyPendingUpgrade)
	api.POST("/upgrade/rollback", s.handleRollbackUpgrade)
	// POST /cluster/kubeconfig (bring-your-own paste) is gone —
	// outposts only join their owning cloudbox's cluster; for any
	// other cluster, pair a second outpost. DELETE survives for the
	// "Leave cluster" UI affordance.
	api.DELETE("/cluster/kubeconfig", s.handleClearClusterKubeconfig)
	// User-facing kubectl kubeconfig — separate concern from the
	// agent-internal credentials that vkpodman uses. GET returns
	// the on-disk file status; POST re-fetches + rewrites.
	api.GET("/cluster/user-kubeconfig", s.handleClusterKubeconfigStatus)
	api.POST("/cluster/user-kubeconfig/refresh", s.handleClusterKubeconfigRefresh)

	// Control-plane placement — whether this host HOSTS the apiserver
	// (dhnt/docs/dks-control-plane-on-sphere.md). The token lives on its
	// own path so a status read never puts a credential on screen.
	api.GET("/cluster/control-plane", s.handleGetControlPlane)
	api.POST("/cluster/control-plane", s.handleSetControlPlane)
	api.GET("/cluster/control-plane/token", s.denyBearer(), s.handleRevealControlPlaneToken)
	api.POST("/cluster/control-plane/token/rotate", s.denyBearer(), s.handleRotateControlPlaneToken)

	// Karmada federation — host publish + status, member join/leave; the token reveals join
	// credentials so it is interactive-login only.
	api.GET("/cluster/federation", s.handleGetFederation)
	api.POST("/cluster/federation", s.handleSetFederation)
	api.GET("/cluster/federation/token", s.denyBearer(), s.handleFederationToken)
	api.POST("/cluster/federation/join", s.handleFederationJoin)
	api.POST("/cluster/federation/leave", s.handleFederationLeave)

	// Peer-plane JOIN — which control plane this host is a node OF, when that
	// is not the cloudbox-hosted one. The mirror image of the block above:
	// GET is redacted (has_* flags only), POST carries the credentials in,
	// DELETE reverts to the cloudbox plane.
	api.GET("/cluster/join", s.handleGetClusterJoin)
	api.POST("/cluster/join", s.handleSetClusterJoin)
	api.DELETE("/cluster/join", s.handleClearClusterJoin)

	// Backup tab — folder-watcher scheduler. GET/POST config; manual
	// fire; ledger tail. App-opaque: the cooperating app produces
	// backup artifacts in one of the configured folders on its own
	// cadence, outpost picks the newest by mtime and (Phase 3) ships
	// off-host.
	api.GET("/backup/config", s.handleGetBackup)
	api.POST("/backup/config", s.handleSetBackup)
	api.POST("/backup/run", s.handleRunBackup)
	api.GET("/backup/history", s.handleBackupHistory)

	// MCP credentials — the SPA's Pair tab renders the endpoint URL
	// and bearer token so the operator can paste them into an agent
	// tool's .mcp.json. Only available when main.go threaded the
	// closures in (skipped on test paths).
	if s.deps.MCPToken != nil {
		api.GET("/mcp/credentials", s.denyBearer(), s.handleMCPCredentials)
		if s.deps.RotateMCPToken != nil {
			api.POST("/mcp/token/rotate", s.denyBearer(), s.handleRotateMCPToken)
		}
	}

	if s.outboundEnabled() {
		api.GET("/outbound", s.handleListOutbound)
		api.GET("/outbound/suggestions", s.handleOutboundSuggestions)
		api.POST("/outbound", s.handleAddOutbound)
		api.DELETE("/outbound/:path", s.handleDeleteOutbound)
		api.POST("/outbound/:path/connect", s.handleConnectOutbound)
		api.POST("/outbound/:path/disconnect", s.handleDisconnectOutbound)
	}

	// Local-access proxy via NoRoute fallback (session-gated, cookie only).
	s.engine.NoRoute(s.handleLocalAppProxy)
}

// handleLocalAppProxy is the NoRoute fallback. Strips the first path
// segment as the app/outbound name and forwards to the corresponding
// registry. Requires a valid admin session cookie.
func (s *Server) handleLocalAppProxy(c *gin.Context) {
	p := strings.TrimPrefix(c.Request.URL.Path, "/")
	if p == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	name, rest, hasRest := strings.Cut(p, "/")
	if name == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	cd := s.core.Deps()
	outboundMatch := cd.Outbound != nil && cd.Outbound.Has(name)
	localMatch := cd.Apps != nil && cd.Apps.LookupTarget(name) != nil
	if !outboundMatch && !localMatch {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	// The host bearer is never accepted here and never forwarded: an app
	// behind this proxy must not receive the admin credential.
	if s.bearerMatches(c.Request) {
		c.Request.Header.Del("Authorization")
	}
	if cookie, err := c.Cookie(cookieName); err != nil || cookie == "" {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "login required"})
		return
	} else if _, ok := s.sessions.Validate(cookie); !ok {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "session expired"})
		return
	}
	upstreamPath := "/"
	if hasRest {
		upstreamPath = "/" + rest
	}
	if outboundMatch {
		cd.Outbound.ProxyTo(c, name, upstreamPath)
		return
	}
	cd.Apps.ProxyTo(c, name, upstreamPath)
}
