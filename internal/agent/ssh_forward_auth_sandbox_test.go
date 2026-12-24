package agent

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/ssh"
)

// TestSandboxSSHDirectTCPIPCallerAuth verifies caller authorization on /ssh
// direct-tcpip forwarding using synthetic owners, sharees, and loopback only.
func TestSandboxSSHDirectTCPIPCallerAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	// Synthetic loopback service mirroring webconsole requireLogin=false.
	svcLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	svc := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "admitted-as-loopback-owner remote=%s\n", r.RemoteAddr)
		}),
	}
	go func() { _ = svc.Serve(svcLn) }()
	defer func() { _ = svc.Close(); _ = svcLn.Close() }()

	dialSSHForward := func(t *testing.T, tsURL, role, user string) (int, string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wsURL := "ws" + strings.TrimPrefix(tsURL, "http") + "/ssh"
		hdr := http.Header{}
		if role != "" {
			hdr.Set("X-Periscope-Role", role)
		}
		if user != "" {
			hdr.Set("X-Periscope-User", user)
		}
		ws, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: hdr})
		if err != nil {
			if resp != nil {
				return resp.StatusCode, "", fmt.Errorf("ws upgrade HTTP %d: %w", resp.StatusCode, err)
			}
			return 0, "", err
		}
		defer ws.Close(websocket.StatusNormalClosure, "")
		nc := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		cfg := &ssh.ClientConfig{
			User:            "synthetic-user",
			HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		}
		cconn, chans, reqs, err := ssh.NewClientConn(nc, "sandbox", cfg)
		if err != nil {
			return 0, "", fmt.Errorf("ssh handshake: %w", err)
		}
		client := ssh.NewClient(cconn, chans, reqs)
		defer client.Close()

		conn, err := client.Dial("tcp", svcLn.Addr().String())
		if err != nil {
			return 0, "", fmt.Errorf("direct-tcpip dial: %w", err)
		}
		defer conn.Close()
		if _, err := conn.Write([]byte("GET / HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n")); err != nil {
			return 0, "", err
		}
		hresp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			return 0, "", err
		}
		defer hresp.Body.Close()
		line, _ := bufio.NewReader(hresp.Body).ReadString('\n')
		return hresp.StatusCode, strings.TrimSpace(line), nil
	}

	makeServer := func(grants *HostGrants) *httptest.Server {
		r := gin.New()
		h := sshHandler(sshHandlerDeps{
			HostKey:            hostKey,
			AllowLocalForward:  true,
			TrustPeriscopeRole: true,
			TrustLoopback:      func() bool { return true },
			Grants:             grants,
		})
		r.GET("/ssh", h)
		return httptest.NewServer(r)
	}

	// Case 1: Grants == nil (no local rule copy) must fail closed with HTTP 403.
	tsNil := makeServer(nil)
	defer tsNil.Close()
	code, body, err := dialSSHForward(t, tsNil.URL, "user", "stranger@example.com")
	t.Logf("DECISION grants=nil vouched stranger -> code=%d body=%q err=%v", code, body, err)
	if code != http.StatusForbidden {
		t.Fatalf("grants=nil vouched stranger: got HTTP %d (body=%q err=%v), want 403", code, body, err)
	}

	// Case 2: Grants != nil with owner only.
	gOwner := NewHostGrants("owner@example.com")
	tsOwner := makeServer(gOwner)
	defer tsOwner.Close()
	code, body, err = dialSSHForward(t, tsOwner.URL, "user", "stranger@example.com")
	t.Logf("DECISION grants=owner-only vouched stranger -> code=%d body=%q err=%v", code, body, err)
	if code != http.StatusForbidden {
		t.Fatalf("grants=owner-only vouched stranger: got HTTP %d, want 403", code)
	}
	code, body, err = dialSSHForward(t, tsOwner.URL, "user", "owner@example.com")
	t.Logf("DECISION grants=owner-only vouched owner -> code=%d body=%q err=%v", code, body, err)
	if code != http.StatusOK || err != nil {
		t.Fatalf("grants=owner-only vouched owner: got HTTP %d err=%v, want 200", code, err)
	}

	// Case 3: Grants != nil with explicit ssh grant for a non-member sharee.
	gSharee := NewHostGrants("owner@example.com")
	gSharee.mu.Lock()
	gSharee.copies = map[string]*GrantCopy{
		"cloudbox": {
			Owner: "owner@example.com",
			Apps: map[string][]GrantRule{
				"ssh": {{Emails: []string{"sharee@example.com"}}},
			},
		},
	}
	gSharee.mu.Unlock()
	tsSharee := makeServer(gSharee)
	defer tsSharee.Close()
	code, body, err = dialSSHForward(t, tsSharee.URL, "user", "sharee@example.com")
	t.Logf("DECISION grants=ssh-sharee vouched sharee -> code=%d body=%q err=%v", code, body, err)
	if code != http.StatusForbidden {
		t.Fatalf("grants=ssh-sharee non-member sharee: got HTTP %d, want 403", code)
	}
}
