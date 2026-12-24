package mesh

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"

	"github.com/qiangli/outpost/internal/agent/peerstatus"
)

// TestSandboxForwardOwnerBoundary verifies the current authorization decision
// for mesh service forwards using synthetic owners and ephemeral in-process
// hosts only (no live outpost, hub, or external network).
func TestSandboxForwardOwnerBoundary(t *testing.T) {
	worker := newTestHost(t) // synthetic owner-a
	defer worker.Close()

	sameOwner := newTestHost(t) // synthetic owner-a peer
	defer sameOwner.Close()

	otherOwner := newTestHost(t) // synthetic owner-b peer (untrusted)
	defer otherOwner.Close()

	connectHosts(t, sameOwner, worker)

	// Simulate LAN mDNS discovery of worker by a different-owner peer.
	n := &mdnsNotifee{h: otherOwner.LibP2PHost(), log: silentLogger()}
	n.HandlePeerFound(peer.AddrInfo{
		ID:    worker.LibP2PHost().ID(),
		Addrs: worker.LibP2PHost().Addrs(),
	})

	// Synthetic loopback service mirroring yoke/pkg/webconsole/gate.go:
	// when requireLogin is false, direct loopback callers are admitted as owner.
	startLoopback := func(requireLogin bool) (string, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				host, _, _ := net.SplitHostPort(r.RemoteAddr)
				isLoopback := host == "127.0.0.1" || host == "::1"
				if !requireLogin && isLoopback {
					w.WriteHeader(http.StatusOK)
					fmt.Fprintf(w, "admitted-as-loopback-owner remote=%s\n", r.RemoteAddr)
					return
				}
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, "authentication required\n")
			}),
		}
		go func() { _ = srv.Serve(ln) }()
		return ln.Addr().String(), func() { _ = srv.Close(); _ = ln.Close() }
	}

	probe := func(client *Host, service string) (int, string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := client.LibP2PHost().NewStream(ctx, worker.LibP2PHost().ID(), ForwardProtocol)
		if err != nil {
			return 0, "", fmt.Errorf("NewStream: %w", err)
		}
		defer s.Close()
		if err := writeService(s, service); err != nil {
			return 0, "", fmt.Errorf("writeService: %w", err)
		}
		req := "GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n"
		if _, err := s.Write([]byte(req)); err != nil {
			return 0, "", fmt.Errorf("write request: %w", err)
		}
		resp, err := http.ReadResponse(bufio.NewReader(s), nil)
		if err != nil {
			return 0, "", fmt.Errorf("ReadResponse: %w", err)
		}
		defer resp.Body.Close()
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		return resp.StatusCode, strings.TrimSpace(line), nil
	}

	openAddr, stopOpen := startLoopback(false)
	defer stopOpen()
	closedAddr, stopClosed := startLoopback(true)
	defer stopClosed()

	worker.Forwarder().AllowPeer(sameOwner.LibP2PHost().ID())
	worker.Forwarder().Expose("console-open", openAddr)
	worker.Forwarder().Expose("console-login", closedAddr)

	// Record actual decisions and assert fail-closed owner boundary.
	cases := []struct {
		name           string
		client         *Host
		service        string
		wantStreamFail bool
		wantHTTP       int
	}{
		{"same-owner -> requireLogin=false", sameOwner, "console-open", false, http.StatusOK},
		{"other-owner (via mDNS) -> requireLogin=false", otherOwner, "console-open", true, 0},
		{"same-owner -> requireLogin=true", sameOwner, "console-login", false, http.StatusForbidden},
		{"other-owner (via mDNS) -> requireLogin=true", otherOwner, "console-login", true, 0},
	}

	for _, tc := range cases {
		code, body, err := probe(tc.client, tc.service)
		if err != nil {
			t.Logf("DECISION %s: REFUSED at stream (%v)", tc.name, err)
			if !tc.wantStreamFail {
				t.Fatalf("%s: unexpected stream refusal: %v", tc.name, err)
			}
			continue
		}
		t.Logf("DECISION %s: HTTP %d %q", tc.name, code, body)
		if tc.wantStreamFail {
			t.Fatalf("%s: expected stream refusal, got HTTP %d %q", tc.name, code, body)
		}
		if code != tc.wantHTTP {
			t.Fatalf("%s: got HTTP %d, want %d", tc.name, code, tc.wantHTTP)
		}
	}
}

// TestSandboxRendezvousAuthorizesOwnedPeersOnly exercises the cmd/outpost
// wiring (Forwarder.SetAuthorizer(meshRdv.AuthorizeForward)) against a fake
// loopback rendezvous server:
//   - unknown/empty peer set fails closed for everyone
//   - Owned && !Shared peer gets through
//   - Shared peer and mDNS-only peer are refused at the stream
//   - revoking ownership in a subsequent fetch evicts the peer immediately
func TestSandboxRendezvousAuthorizesOwnedPeersOnly(t *testing.T) {
	worker := newTestHost(t)
	defer worker.Close()
	ownedPeer := newTestHost(t)
	defer ownedPeer.Close()
	sharedPeer := newTestHost(t)
	defer sharedPeer.Close()
	mdnsPeer := newTestHost(t)
	defer mdnsPeer.Close()

	connectHosts(t, ownedPeer, worker)
	connectHosts(t, sharedPeer, worker)
	connectHosts(t, mdnsPeer, worker)

	// Fake loopback HTTP service behind the forwarder.
	svcLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			fmt.Fprintln(w, "ok")
		}),
	}
	go func() { _ = srv.Serve(svcLn) }()
	defer func() { _ = srv.Close(); _ = svcLn.Close() }()
	worker.Forwarder().Expose("console-open", svcLn.Addr().String())

	// Fake rendezvous server returning synthetic peer rows.
	var mu sync.Mutex
	var peerRows []peerstatus.Peer
	peerIDs := map[string]string{
		"owned-box":  ownedPeer.PeerID(),
		"shared-box": sharedPeer.PeerID(),
	}
	fakeRdv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/peers":
			mu.Lock()
			rows := append([]peerstatus.Peer(nil), peerRows...)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"peers": rows})
		case "/api/v1/peer/connect":
			var req struct {
				ToHost string `json:"to_host"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer": map[string]any{
					"host":       req.ToHost,
					"peer_id":    peerIDs[req.ToHost],
					"candidates": []string{},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fakeRdv.Close()

	rdv := NewRendezvous(worker, "worker-box", fakeRdv.URL, "fake-token", silentLogger())
	worker.Forwarder().SetAuthorizer(rdv.AuthorizeForward)

	probe := func(client *Host) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := client.LibP2PHost().NewStream(ctx, worker.LibP2PHost().ID(), ForwardProtocol)
		if err != nil {
			return 0, err
		}
		defer s.Close()
		if err := writeService(s, "console-open"); err != nil {
			return 0, err
		}
		if _, err := s.Write([]byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
			return 0, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(s), nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}

	// 1. Unknown/empty peer set: nil rendezvous and unpopulated rendezvous fail closed.
	var nilRdv *Rendezvous
	if nilRdv.AuthorizeForward(ownedPeer.LibP2PHost().ID(), "console-open") {
		t.Fatal("nil rendezvous must fail closed")
	}
	for name, c := range map[string]*Host{"owned-before-fetch": ownedPeer, "shared-before-fetch": sharedPeer, "mdns-before-fetch": mdnsPeer} {
		if code, err := probe(c); err == nil {
			t.Fatalf("%s: expected refusal when owner set unknown, got HTTP %d", name, code)
		}
	}

	// 2. Populate authoritative peer list: owned-box gets through, shared & mDNS refused.
	mu.Lock()
	peerRows = []peerstatus.Peer{
		{Host: "owned-box", Owned: true, Shared: false, Online: true},
		{Host: "shared-box", Owned: false, Shared: true, Online: true},
	}
	mu.Unlock()
	rdv.discoverAndDial(context.Background())

	if code, err := probe(ownedPeer); err != nil || code != http.StatusOK {
		t.Fatalf("owned-box after fetch: got code=%d err=%v, want 200", code, err)
	}
	for name, c := range map[string]*Host{"shared-box": sharedPeer, "mdns-only": mdnsPeer} {
		if code, err := probe(c); err == nil {
			t.Fatalf("%s: expected stream refusal, got HTTP %d", name, code)
		}
	}

	// 3. Revoke ownership on subsequent fetch: owned-box is refused immediately.
	mu.Lock()
	peerRows = []peerstatus.Peer{
		{Host: "owned-box", Owned: false, Shared: true, Online: true},
	}
	mu.Unlock()
	rdv.discoverAndDial(context.Background())

	if code, err := probe(ownedPeer); err == nil {
		t.Fatalf("owned-box after revocation: expected stream refusal, got HTTP %d", code)
	}
}

// TestSandboxUnownedPeerBlockedFromShardCtlAndModelBlobs verifies that a
// non-owned peer cannot reach either unauthenticated mesh-exposed service
// ("shard-ctl" or "model-blobs") while an owned peer still can.
func TestSandboxUnownedPeerBlockedFromShardCtlAndModelBlobs(t *testing.T) {
	worker := newTestHost(t)
	defer worker.Close()
	ownedPeer := newTestHost(t)
	defer ownedPeer.Close()
	otherPeer := newTestHost(t)
	defer otherPeer.Close()

	connectHosts(t, ownedPeer, worker)
	connectHosts(t, otherPeer, worker)

	startStub := func(label string) (string, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, label)
			}),
		}
		go func() { _ = srv.Serve(ln) }()
		return ln.Addr().String(), func() { _ = srv.Close(); _ = ln.Close() }
	}

	shardAddr, stopShard := startStub("shard-ctl-ok")
	defer stopShard()
	blobsAddr, stopBlobs := startStub("model-blobs-ok")
	defer stopBlobs()

	worker.Forwarder().Expose("shard-ctl", shardAddr)
	worker.Forwarder().Expose("model-blobs", blobsAddr)
	worker.Forwarder().AllowPeer(ownedPeer.LibP2PHost().ID())

	probeService := func(client *Host, service, path string) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := client.LibP2PHost().NewStream(ctx, worker.LibP2PHost().ID(), ForwardProtocol)
		if err != nil {
			return 0, err
		}
		defer s.Close()
		if err := writeService(s, service); err != nil {
			return 0, err
		}
		req := fmt.Sprintf("GET %s HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", path)
		if _, err := s.Write([]byte(req)); err != nil {
			return 0, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(s), nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}

	for _, tc := range []struct{ service, path string }{
		{"shard-ctl", "/status"},
		{"model-blobs", "/has?model=test"},
	} {
		if code, err := probeService(ownedPeer, tc.service, tc.path); err != nil || code != http.StatusOK {
			t.Fatalf("owned peer -> %s%s: got code=%d err=%v, want 200", tc.service, tc.path, code, err)
		}
		if code, err := probeService(otherPeer, tc.service, tc.path); err == nil {
			t.Fatalf("non-owned peer -> %s%s: expected stream refusal, got HTTP %d", tc.service, tc.path, code)
		}
	}
}

// TestSandboxPreTickAndBidirectionalOwnedPeers verifies that:
//   - a peer dialing immediately after a restart (before any periodic tick)
//     triggers a single-flight on-demand refresh and succeeds in both directions
//   - an unowned/shared peer is still refused after the same refresh
func TestSandboxPreTickAndBidirectionalOwnedPeers(t *testing.T) {
	leader := newTestHost(t)
	defer leader.Close()
	worker := newTestHost(t)
	defer worker.Close()
	stranger := newTestHost(t)
	defer stranger.Close()

	connectHosts(t, leader, worker)
	connectHosts(t, stranger, worker)

	startStub := func(label string) (string, func()) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{
			Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				fmt.Fprintln(w, label)
			}),
		}
		go func() { _ = srv.Serve(ln) }()
		return ln.Addr().String(), func() { _ = srv.Close(); _ = ln.Close() }
	}
	wAddr, wStop := startStub("worker-ok")
	defer wStop()
	lAddr, lStop := startStub("leader-ok")
	defer lStop()
	worker.Forwarder().Expose("shard-ctl", wAddr)
	leader.Forwarder().Expose("shard-ctl", lAddr)

	peerIDs := map[string]string{
		"leader-box": leader.PeerID(),
		"worker-box": worker.PeerID(),
	}
	fakeRdv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/peers":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peers": []peerstatus.Peer{
					{Host: "leader-box", Owned: true, Shared: false, Online: true},
					{Host: "worker-box", Owned: true, Shared: false, Online: true},
				},
			})
		case "/api/v1/peer/connect":
			var req struct {
				ToHost string `json:"to_host"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"peer": map[string]any{
					"host":       req.ToHost,
					"peer_id":    peerIDs[req.ToHost],
					"candidates": []string{},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer fakeRdv.Close()

	// Neither host has run discoverAndDial yet (simulates first minute after restart).
	lRdv := NewRendezvous(leader, "leader-box", fakeRdv.URL, "fake-token", silentLogger())
	wRdv := NewRendezvous(worker, "worker-box", fakeRdv.URL, "fake-token", silentLogger())
	leader.Forwarder().SetAuthorizer(lRdv.AuthorizeForward)
	worker.Forwarder().SetAuthorizer(wRdv.AuthorizeForward)

	probe := func(from, to *Host) (int, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := from.LibP2PHost().NewStream(ctx, to.LibP2PHost().ID(), ForwardProtocol)
		if err != nil {
			return 0, err
		}
		defer s.Close()
		if err := writeService(s, "shard-ctl"); err != nil {
			return 0, err
		}
		if _, err := s.Write([]byte("GET /status HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
			return 0, err
		}
		resp, err := http.ReadResponse(bufio.NewReader(s), nil)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		return resp.StatusCode, nil
	}

	// Both directions succeed immediately before any periodic tick.
	if code, err := probe(leader, worker); err != nil || code != http.StatusOK {
		t.Fatalf("leader->worker pre-tick: got code=%d err=%v, want 200", code, err)
	}
	if code, err := probe(worker, leader); err != nil || code != http.StatusOK {
		t.Fatalf("worker->leader pre-tick: got code=%d err=%v, want 200", code, err)
	}
	// Stranger is still refused after refresh.
	if code, err := probe(stranger, worker); err == nil {
		t.Fatalf("stranger->worker pre-tick: expected stream refusal, got HTTP %d", code)
	}
}
