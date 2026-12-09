package agent

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/qiangli/outpost/internal/agent/hostauth"
)

func TestSessionProofGate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	key := []byte(strings.Repeat("k", 32))
	now := time.Now()
	proof, err := issueSessionProof(key, "os-user", "owner@example.test", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		strict        bool
		proof, caller string
		want          int
	}{
		{"default missing proof", false, "", "owner@example.test", 200},
		{"strict missing proof", true, "", "owner@example.test", 403},
		{"strict valid proof", true, proof, "owner@example.test", 200},
		{"strict changed caller", true, proof, "other@example.test", 403},
		{"strict forged proof", true, proof + "x", "owner@example.test", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := gin.New()
			r.GET("/shell", sessionProofGate(Deps{SessionProofKey: key, StrictMode: func() bool { return tc.strict }}), func(c *gin.Context) { c.Status(200) })
			req := httptest.NewRequest(http.MethodGet, "/shell", nil)
			req = req.WithContext(TunnelIngressConnContext(req.Context(), nil))
			req.Header.Set("X-Periscope-User", tc.caller)
			req.Header.Set(sessionProofHeader, tc.proof)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
	if err := verifySessionProof(key, proof, "owner@example.test", now.Add(16*time.Minute)); err == nil {
		t.Fatal("expired proof accepted")
	}
}

func TestOSPasswordIssuesSessionProof(t *testing.T) {
	user, err := hostauth.CurrentUser()
	if err != nil || user == "" {
		t.Skip("current OS user unavailable")
	}
	key := []byte(strings.Repeat("p", 32))
	r := gin.New()
	RegisterRoutes(r.Group("/"), Deps{Auth: hostauth.StubAuth{Want: map[string]string{user: "password"}}, SessionProofKey: key})
	code, response, detail := postAuth(t, r, map[string]string{"user": user, "password": "password"}, map[string]string{"X-Periscope-User": "owner@example.test"})
	if code != 200 || response.SessionProof == "" {
		t.Fatalf("auth code %d, proof missing: %s", code, detail)
	}
	if err := verifySessionProof(key, response.SessionProof, "owner@example.test", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, response, _ = postAuth(t, r, map[string]string{"user": user, "password": "wrong"}, map[string]string{"X-Periscope-User": "owner@example.test"})
	if code == 200 || response.SessionProof != "" {
		t.Fatal("wrong password issued proof")
	}
}
