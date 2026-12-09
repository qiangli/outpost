package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"syscall"
	"time"

	tunnelclient "github.com/fatedier/frp/client"
	"github.com/fatedier/frp/client/proxy"
	tunnelconfig "github.com/fatedier/frp/pkg/config"
	"github.com/fatedier/frp/pkg/config/source"
	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/samber/lo"

	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/recovery"
	"github.com/qiangli/outpost/internal/jitter"
)

// TunnelConfig is the minimal config for embedding the matrix-tunnel
// client (the underlying transport is fatedier/frp; we keep the import
// for the implementation but consistently refer to it as the matrix
// tunnel everywhere else).
type TunnelConfig struct {
	ServerAddr  string // required, e.g. "cloud.example.com"
	ServerPort  int    // default 7000
	Token       string // shared secret with the cloudbox matrix-tunnel server
	User        string // optional proxy-name prefix; sets ClientCommonConfig.User
	AccessToken string // this host's scoped bearer, sent only in login metadata

	// Protocol is the matrix-tunnel transport: "tcp" (default), "ws",
	// or "wss". When ws/wss is selected the agent dials cloudbox's HTTPS
	// port at the well-known path /~!frp (hardcoded by the underlying
	// tunnel library) and cloudbox's WS bridge pipes the upgraded conn
	// to the loopback tunnel server. Cloudflare/DO App Platform only
	// route HTTP(S) — wss is what makes the prod tunnel work.
	Protocol string
}

// TCPProxy declares one local TCP service that should be reachable from
// the matrix-tunnel server's loopback. RemotePort=0 lets the server
// auto-assign; we usually pin it.
type TCPProxy struct {
	Name       string
	LocalIP    string
	LocalPort  int
	RemotePort int
	// UnixPath, when set, delivers tunnel connections to this unix socket
	// (byte-for-byte, via the tunnel's unix_domain_socket plugin) instead
	// of LocalIP:LocalPort. outpost uses it so cloud-arrived requests reach
	// a private ingress no other local process can connect to.
	UnixPath string
}

// STCPProxy PUBLISHES a local service as frp's "secret TCP" — the
// publisher half of STCPVisitor below. A control-plane host uses this to
// offer its apiserver to workers: it publishes 127.0.0.1:6443 under a
// name + shared secret, and each worker's visitor binds that back onto
// its OWN loopback.
//
// That indirection is the reason the k3s agent needs no changes and no
// certificate work anywhere: whatever the placement, the agent dials
// 127.0.0.1, which is already an apiserver SAN. Publishing the apiserver
// at a routable address instead would require that address as a SAN and
// the cert re-issued every time a worker joined.
//
// Secret must match the visitor's; it is what authenticates consumer to
// publisher, independently of TunnelConfig.Token (which only gates
// logins to the tunnel server itself).
type STCPProxy struct {
	Name      string
	LocalIP   string
	LocalPort int
	Secret    string

	// AllowUsers names the tunnel users permitted to visit this service.
	// frp defaults to SAME-USER-ONLY, so leaving this empty means a
	// worker logged in under a different user is refused with
	// "visitor connection of [...] user [...] not allowed" — which is
	// correct behaviour and easy to mistake for a broken tunnel.
	//
	// A control plane publishing its apiserver must therefore list its
	// workers, or ["*"] for any authenticated client. This is a real
	// access control and the second gate after Secret: the secret proves
	// you know it, AllowUsers decides who may present it.
	AllowUsers []string
}

// STCPVisitor declares a "secret TCP" visitor — frp's reverse-direction
// primitive that opens a local listener and tunnels each accepted conn
// through the matrix-tunnel server to a service some OTHER frp client
// has published as an STCP proxy. Cloudbox uses this to expose its
// embedded apiserver to outposts (see hub/internal/tunnel/serverdial.go
// on the publisher side) so `k3s agent` can dial https://127.0.0.1:PORT
// from this outpost.
//
//   - ServerUser : the User the publisher registered under (cloudbox
//     publishes as "cloudbox"; outposts pass that here).
//   - ServerName : the Name of the published proxy (e.g. "k3s-apiserver").
//   - Secret     : shared-secret authenticating the visitor to the
//     publisher. Distinct from TunnelConfig.Token, which only gates
//     entry to the tunnel itself.
//   - BindAddr / BindPort : where to expose the visitor's local listener
//     for in-process clients on this outpost. 127.0.0.1 by default.
type STCPVisitor struct {
	Name       string
	ServerUser string
	ServerName string
	Secret     string
	BindAddr   string
	BindPort   int
}

// Reconnect tuning for the supervisor loop in Run. Exported as vars (not
// consts) so tests can shrink them; production paths shouldn't touch.
var (
	reconnectInitialBackoff = 2 * time.Second
	reconnectMaxBackoff     = 30 * time.Second
)

// Tunnel wraps a matrix-tunnel client. Call Run, then Close.
//
// The embedded FRP Service is one-shot — once its Run returns, its
// internal goroutines are torn down and it cannot be restarted. The
// library has its own reconnect loop, but we've observed it give up
// silently on yamux "session shutdown" (FRP client/control.go:130),
// leaving the outpost process alive with no tunnel. Tunnel.Run wraps
// svc.Run in a supervisor that rebuilds the service whenever it exits
// before ctx is canceled.
type Tunnel struct {
	cfg      TunnelConfig
	proxies  []TCPProxy
	visitors []STCPVisitor
	stcps    []STCPProxy

	mu  sync.Mutex
	svc *tunnelclient.Service
}

// NewTunnel builds the matrix-tunnel client with the given proxies (and
// optional STCP visitors) pre-registered via the in-memory ConfigSource —
// no config-file path involved. Pass nil for visitors when only legacy
// outbound-proxy behavior is needed.
func NewTunnel(tc TunnelConfig, proxies []TCPProxy, visitors []STCPVisitor, stcps []STCPProxy) (*Tunnel, error) {
	svc, err := newTunnelService(tc, proxies, visitors, stcps)
	if err != nil {
		return nil, err
	}
	return &Tunnel{cfg: tc, proxies: proxies, visitors: visitors,
		stcps: stcps, svc: svc}, nil
}

// newTunnelService builds a fresh FRP Service from the same config — used
// both at first New and by the Run supervisor when the previous Service
// exited.
func newTunnelService(tc TunnelConfig, proxies []TCPProxy, visitors []STCPVisitor, stcps []STCPProxy) (*tunnelclient.Service, error) {
	// LoginFailExit defaults to true, which makes the agent exit if the
	// matrix-tunnel server isn't reachable on the first dial. For a
	// long-running home-host agent that needs to survive cloud restarts
	// (and `make start` race conditions), false + the tunnel library's
	// built-in retry is what we want.
	loginFailExit := false

	common := &v1.ClientCommonConfig{
		ServerAddr:    tc.ServerAddr,
		ServerPort:    orDefaultInt(tc.ServerPort, conf.DefaultServerPort),
		User:          tc.User,
		LoginFailExit: &loginFailExit,
		Auth: v1.AuthClientConfig{
			Method: v1.AuthMethodToken,
			Token:  tc.Token,
		},
	}
	if tc.AccessToken != "" {
		common.Metadatas = map[string]string{"outpost_token": tc.AccessToken}
	}
	switch tc.Protocol {
	case "websocket", "wss":
		// Disable the tunnel's app-layer TLS — Cloudflare / DO App
		// Platform already terminates TLS at the edge, and double-
		// wrapping breaks the wss handshake. HeartbeatInterval=30 is
		// mandatory: Cloudflare reaps idle WebSockets at ~100 s, App
		// Platform at ~60 s, and the tunnel library's default heartbeat
		// is disabled (-1) which kills the control conn.
		common.Transport.Protocol = tc.Protocol
		common.Transport.TLS.Enable = lo.ToPtr(false)
		common.Transport.HeartbeatInterval = 30
	case "", "tcp":
		// Default raw-TCP transport; nothing to set.
	default:
		return nil, fmt.Errorf("unsupported matrix-tunnel protocol %q (expected tcp/websocket/wss)", tc.Protocol)
	}
	if err := common.Complete(); err != nil {
		return nil, fmt.Errorf("matrix-tunnel client common: %w", err)
	}

	configurers := make([]v1.ProxyConfigurer, 0, len(proxies))
	for _, p := range proxies {
		pc := &v1.TCPProxyConfig{
			ProxyBaseConfig: v1.ProxyBaseConfig{
				Name: p.Name,
				Type: "tcp",
				ProxyBackend: v1.ProxyBackend{
					LocalIP:   orDefault(p.LocalIP, "127.0.0.1"),
					LocalPort: p.LocalPort,
				},
			},
			RemotePort: p.RemotePort,
		}
		if p.UnixPath != "" {
			pc.Plugin = v1.TypedClientPluginOptions{
				Type:                v1.PluginUnixDomainSocket,
				ClientPluginOptions: &v1.UnixDomainSocketPluginOptions{Type: v1.PluginUnixDomainSocket, UnixPath: p.UnixPath},
			}
		}
		configurers = append(configurers, pc)
	}
	for _, p := range stcps {
		sc := &v1.STCPProxyConfig{
			ProxyBaseConfig: v1.ProxyBaseConfig{
				Name: p.Name,
				Type: "stcp",
				ProxyBackend: v1.ProxyBackend{
					LocalIP:   orDefault(p.LocalIP, "127.0.0.1"),
					LocalPort: p.LocalPort,
				},
			},
			Secretkey:  p.Secret,
			AllowUsers: p.AllowUsers,
		}
		configurers = append(configurers, sc)
	}
	configurers = tunnelconfig.CompleteProxyConfigurers(configurers)

	visitorConfigurers := make([]v1.VisitorConfigurer, 0, len(visitors))
	for _, v := range visitors {
		vc := &v1.STCPVisitorConfig{
			VisitorBaseConfig: v1.VisitorBaseConfig{
				Name:       v.Name,
				Type:       "stcp",
				ServerUser: v.ServerUser,
				ServerName: v.ServerName,
				SecretKey:  v.Secret,
				BindAddr:   orDefault(v.BindAddr, "127.0.0.1"),
				BindPort:   v.BindPort,
			},
		}
		visitorConfigurers = append(visitorConfigurers, vc)
	}
	visitorConfigurers = tunnelconfig.CompleteVisitorConfigurers(visitorConfigurers)

	cs := source.NewConfigSource()
	if err := cs.ReplaceAll(configurers, visitorConfigurers); err != nil {
		return nil, fmt.Errorf("matrix-tunnel client proxies: %w", err)
	}
	agg := source.NewAggregator(cs)

	svc, err := tunnelclient.NewService(tunnelclient.ServiceOptions{
		Common:                 common,
		ConfigSourceAggregator: agg,
	})
	if err != nil {
		return nil, fmt.Errorf("matrix-tunnel client new: %w", err)
	}
	return svc, nil
}

// Run blocks until ctx is canceled. If the underlying FRP service exits
// early (e.g. yamux session shutdown that its own retry loop swallows),
// rebuild it and try again with exponential backoff. Only ctx
// cancellation terminates the loop.
func (t *Tunnel) Run(ctx context.Context) error {
	backoff := reconnectInitialBackoff
	var state tunnelRecovery
	proxyName := t.recoveryProxy()
	for {
		t.mu.Lock()
		svc := t.svc
		t.mu.Unlock()

		observeCtx, stopObserving := context.WithCancel(ctx)
		observed := make(chan struct{})
		go func() {
			defer close(observed)
			state.observe(observeCtx, svc.StatusExporter(), proxyName)
		}()
		runErr := svc.Run(ctx)
		stopObserving()
		<-observed
		if ctx.Err() != nil {
			return nil
		}
		reason := "tunnel_service_exit"
		if errors.Is(runErr, syscall.ENETDOWN) || errors.Is(runErr, syscall.ENETUNREACH) {
			reason = "network_unreachable"
		}
		state.down(reason)
		if runErr != nil {
			slog.Warn("matrix-tunnel exited; reconnecting", "err", runErr, "backoff", backoff)
		} else {
			slog.Warn("matrix-tunnel exited unexpectedly; reconnecting", "backoff", backoff)
		}

		rebuildFailed := false
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			next, err := newTunnelService(t.cfg, t.proxies, t.visitors, t.stcps)
			backoff = jitter.Backoff(backoff, reconnectInitialBackoff, reconnectMaxBackoff)
			if err != nil {
				if !rebuildFailed {
					slog.Error("matrix-tunnel rebuild failed", "err", err)
					recovery.Record("tunnel", "down", "tunnel_rebuild_failed")
					rebuildFailed = true
				}
				continue // Keep rebuilding rather than rerunning the spent FRP service.
			}
			t.mu.Lock()
			t.svc = next
			t.mu.Unlock()
			break
		}
	}
}

func (t *Tunnel) recoveryProxy() string {
	if len(t.proxies) > 0 {
		return t.proxies[0].Name
	}
	if len(t.stcps) > 0 {
		return t.stcps[0].Name
	}
	return ""
}

type tunnelRecovery struct {
	wasRunning bool
	reason     string
}

func (s *tunnelRecovery) down(reason string) {
	if s.reason == "" {
		s.reason = reason
		recovery.Record("tunnel", "down", reason)
	}
}

func (s *tunnelRecovery) observe(ctx context.Context, exporter tunnelclient.StatusExporter, name string) {
	if name == "" {
		return
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if ctx.Err() != nil {
				return
			}
			status, ok := exporter.GetProxyStatus(name)
			if ok && status.Phase == proxy.ProxyPhaseRunning {
				s.wasRunning = true
				if s.reason != "" {
					recovery.Record("tunnel", "recovered", s.reason)
					s.reason = ""
				}
			} else if s.wasRunning {
				s.down("transport_lost")
			}
		}
	}
}

// Close releases client resources.
func (t *Tunnel) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.svc.Close()
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func orDefaultInt(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}
