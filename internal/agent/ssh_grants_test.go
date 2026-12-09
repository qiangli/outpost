package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/ssh"

	"github.com/qiangli/outpost/internal/agent/peerticket"
)

func TestSSHVouchedCallerUsesOwnerRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	grants := NewHostGrants("owner@example.com")
	grants.Update("fake", &GrantCopy{
		Owner: "owner@example.com", Revision: 1,
		Members: []GrantMember{{Email: "member@example.com"}},
		Apps:    map[string][]GrantRule{"ssh": {{Emails: []string{"member@example.com"}}}},
	})
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		if c.GetHeader("X-Test-Tunnel") == "yes" {
			c.Request = c.Request.WithContext(TunnelIngressConnContext(c.Request.Context(), nil))
		}
		c.Next()
	})
	engine.GET("/ssh", sshHandler(sshHandlerDeps{
		HostKey: signer, Grants: grants, TrustPeriscopeRole: true,
		TicketVerifier: peerticket.NewVerifier(16), TicketPubkey: pub,
		TicketAudience: "outpost:target", TicketScope: "ssh",
	}))
	srv := httptest.NewServer(engine)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ssh"
	for _, path := range []string{"role", "ticket"} {
		for _, tc := range []struct {
			caller  string
			allowed bool
		}{
			{"owner@example.com", true}, {"member@example.com", true}, {"other@example.com", false}, {"", false},
		} {
			t.Run(path+"/"+tc.caller, func(t *testing.T) {
				h := http.Header{}
				if path == "role" {
					h.Set("X-Test-Tunnel", "yes")
					h.Set("X-Periscope-Role", "admin")
					h.Set("X-Periscope-User", tc.caller)
				} else {
					claims := jwt.MapClaims{"sub": tc.caller, "aud": []string{"outpost:target"}, "scope": []string{"ssh"}, "role": "user", "exp": time.Now().Add(time.Minute).Unix(), "jti": fmt.Sprintf("%s-%s", path, tc.caller)}
					tok, err := jwt.NewWithClaims(jwt.SigningMethodEdDSA, claims).SignedString(priv)
					if err != nil {
						t.Fatal(err)
					}
					h.Set("Authorization", "Bearer "+tok)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPHeader: h})
				if tc.allowed {
					if err != nil {
						t.Fatalf("admitted caller refused: %v", err)
					}
					conn.CloseNow()
				} else if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
					if conn != nil {
						conn.CloseNow()
					}
					t.Fatalf("stranger: response=%v error=%v, want 403", resp, err)
				} else {
					body, _ := io.ReadAll(resp.Body)
					resp.Body.Close()
					if !strings.Contains(string(body), "ask the owner to grant ssh access") {
						t.Fatalf("refusal omits fix: %q", body)
					}
				}
			})
		}
	}
}
