package agent

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestProfileVariantTunnelGate(t *testing.T) {
	proxied := make(chan *http.Request, 10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied <- r.Clone(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	reg := NewAppRegistry()
	const secret = "synthetic profile mount secret"
	if err := reg.RegisterWithMeta("profile", upstream.URL+"/profile", AppMeta{
		RequireLogin: true, TrustCloudIdentity: true, ProfileVariants: true, SSOSecret: secret,
	}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register("ordinary", upstream.URL+"/ordinary"); err != nil {
		t.Fatal(err)
	}
	cloud := httptest.NewServer(newTestRouter(reg))
	defer cloud.Close()
	local := gin.New()
	local.Any("/app/:name/*p", reg.handler())
	localServer := httptest.NewServer(local)
	defer localServer.Close()
	reg.SetTrustLoopback(true)
	for _, tc := range []struct {
		name, method, path string
		base               string
		stamped            bool
		code               int
	}{
		{"issue", http.MethodPost, "/app/profile/variant/read", cloud.URL, true, 200},
		{"redeem", http.MethodGet, "/app/profile/variant/object", cloud.URL, true, 200},
		{"no stamp", http.MethodPost, "/app/profile/variant/read", cloud.URL, false, 404},
		{"local forged stamp", http.MethodGet, "/app/profile/variant/object", localServer.URL, true, 404},
		{"different method", http.MethodGet, "/app/profile/variant/read", cloud.URL, true, 404},
		{"query", http.MethodGet, "/app/profile/variant/object?reference=placeholder", cloud.URL, true, 404},
		{"unrelated route", http.MethodGet, "/app/profile/other", cloud.URL, true, 403},
		{"unrelated app", http.MethodPost, "/app/ordinary/variant/read", cloud.URL, true, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := http.NewRequest(tc.method, tc.base+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("X-Forwarded-Prefix", "/matrix/h/owner-host/app/profile")
			r.Header.Set("X-Outpost-Identity-Sig", "caller-supplied")
			if tc.stamped {
				r.Header.Set(profileServingHeader, profileServingStamp)
			}
			resp, err := cloud.Client().Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tc.code {
				t.Fatalf("got %d, want %d", resp.StatusCode, tc.code)
			}
		})
	}
	if len(proxied) != 2 {
		t.Fatalf("proxied %d requests, want 2", len(proxied))
	}
	for _, path := range []string{"/profile/variant/read", "/profile/variant/object"} {
		r := <-proxied
		sig := r.Header.Get("X-Outpost-Identity-Sig")
		ts := r.Header.Get("X-Outpost-Identity-Ts")
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(profileServingStamp + "\n" + r.Method + "\n" + path + "\n" + r.Header.Get("X-Forwarded-Prefix") + "\n" + ts))
		if r.URL.Path != path || r.Header.Get(profileServingHeader) != profileServingStamp ||
			ts == "" || sig != hex.EncodeToString(mac.Sum(nil)) || r.Header.Get("Remote-User") != "" || r.Header.Get("Remote-Groups") != "" {
			t.Fatalf("incorrect upstream request for %s", path)
		}
	}
}
