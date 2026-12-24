package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/mesh"
	"github.com/qiangli/outpost/internal/agent/storeroute"

	"github.com/qiangli/yoke/pkg/hostguard"
)

// serveStoreRoute listens on 127.0.0.1:<storeroute.DefaultPort> and routes
// s3-<peer-id> buckets to that peer's `s3` mesh service (self → the local
// s3 backend). Mesh links prefer the direct LAN path on their own.
func serveStoreRoute(ctx context.Context, self string, local func() ([]admincore.MeshServiceView, error), fwd *mesh.Forwarder, resolve func(string) ([]admincore.MeshResolvedPeer, error)) error {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(storeroute.DefaultPort))
	if err != nil {
		slog.Warn("storeroute: listen failed", "err", err)
		return nil
	}
	serveStoreRouteOn(ctx, ln, self, local, fwd, resolve)
	return nil
}

// serveStoreRouteOn serves the store route on ln until ctx ends.
func serveStoreRouteOn(ctx context.Context, ln net.Listener, self string, local func() ([]admincore.MeshServiceView, error), fwd *mesh.Forwarder, resolve func(string) ([]admincore.MeshResolvedPeer, error)) {
	// Stand hostguard in front of the loopback s3 bucket router: it proxies to
	// the local s3 backend with signed URLs passing through, so only a request
	// made to this computer's own name, from no web page, may reach it. Local
	// s3 clients send no Origin and a loopback Host, so they pass.
	srv := &http.Server{Handler: hostguard.Wrap(hostguard.Options{}, storeRouteHandler(self, local, fwd, resolve)), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	_ = srv.Serve(ln)
}

func storeRouteHandler(self string, local func() ([]admincore.MeshServiceView, error), fwd *mesh.Forwarder, resolve func(string) ([]admincore.MeshResolvedPeer, error)) http.Handler {
	var mu sync.Mutex
	fwds := map[string]string{} // peer id → local forward addr
	return storeroute.Handler(func(_ context.Context, peer string) (string, error) {
		if strings.EqualFold(peer, self) {
			if fwd != nil {
				if a := fwd.Snapshot().Exposed["s3"]; a != "" {
					return a, nil
				}
			}
			services, err := local()
			if err != nil {
				return "", err
			}
			for _, service := range services {
				if service.Name == "s3" && service.Addr != "" {
					return service.Addr, nil
				}
			}
			return "", fmt.Errorf("local s3 service is not exposed")
		}
		if fwd == nil || resolve == nil {
			return "", fmt.Errorf("mesh not available")
		}
		peers, err := resolve("s3")
		if err != nil {
			return "", err
		}
		for _, p := range peers {
			if p.PeerID == "" || !(strings.EqualFold(p.Host, peer) || p.PeerID == peer) {
				continue
			}
			mu.Lock()
			defer mu.Unlock()
			if a, ok := fwds[p.PeerID]; ok {
				return a, nil
			}
			l, err := fwd.Listen("", p.PeerID, "s3")
			if err != nil {
				return "", err
			}
			fwds[p.PeerID] = l.Addr().String()
			return fwds[p.PeerID], nil
		}
		return "", storeroute.ErrUnknownPeer
	})
}
