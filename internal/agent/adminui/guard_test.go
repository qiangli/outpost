package adminui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"github.com/qiangli/outpost/internal/agent"
	"github.com/qiangli/outpost/internal/agent/admincore"
	"github.com/qiangli/outpost/internal/agent/conf"
	"github.com/qiangli/outpost/internal/agent/hostauth"
)

const guardToken = "guard-test-token"

// guardServer serves the whole admin listener as production does, with an
// /mcp route that wants the token and one app that takes sockets.
func guardServer(t *testing.T, paired bool) (*Server, *int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.json")
	if paired {
		if err := conf.SaveFile(path, &conf.FileConfig{AgentName: "box"}); err != nil {
			t.Fatal(err)
		}
	}
	apps := agent.NewAppRegistry()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			c, err := (&websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}).Upgrade(w, r, nil)
			if err == nil {
				_ = c.Close()
			}
			return
		}
		_, _ = io.WriteString(w, "app "+r.Method)
	}))
	t.Cleanup(app.Close)
	if err := apps.Register("probe", app.URL); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	core, err := admincore.New(admincore.Deps{ConfigPath: path, Apps: apps, Restart: func() { restarts++ }})
	if err != nil {
		t.Fatal(err)
	}
	user, _ := hostauth.CurrentUser()
	s, err := New(Deps{Core: core, ListenAddr: "127.0.0.1:0", Auth: hostauth.StubAuth{Want: map[string]string{user: "pw"}},
		SessionKey: []byte("0123456789abcdef0123456789abcdef"), MCPToken: func() string { return guardToken },
		RotateMCPToken: func() (string, error) { return guardToken, nil }})
	if err != nil {
		t.Fatal(err)
	}
	s.Engine().Any("/mcp/*p", func(c *gin.Context) {
		if !s.bearerMatches(c.Request) {
			c.Status(http.StatusUnauthorized)
			return
		}
		c.String(http.StatusOK, "mcp")
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, &restarts
}

func ask(t *testing.T, s *Server, method, path, body string, hdr map[string]string) (int, string, *http.Response) {
	t.Helper()
	r, err := http.NewRequest(method, s.URL()+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp
}

func TestGuardRefusesOtherPages(t *testing.T) {
	for _, paired := range []bool{false, true} {
		s, restarts := guardServer(t, paired)
		_, port, _ := strings.Cut(s.Addr(), ":")
		foreign := "site.example:" + port
		for _, p := range []string{"/", "/healthz", "/api/status", "/api/config", "/api/mcp/credentials", "/api/mcp/credentials?token=" + guardToken, "/mcp/", "/probe/", "/page-control.js", "/_periscope/apps/probe/users"} {
			for name, h := range map[string]map[string]string{
				"foreign name":             {"Host": foreign},
				"foreign name, own origin": {"Host": foreign, "Origin": "http://" + foreign},
				"forwarded headers lie":    {"Host": foreign, "X-Forwarded-Host": "127.0.0.1:" + port, "X-Forwarded-For": "127.0.0.1"},
				"other site":               {"Origin": "https://site.example"},
				"null origin":              {"Origin": "null"},
				"another localhost port":   {"Origin": "http://127.0.0.1:3000"},
				"wrong token":              {"Host": foreign, "Authorization": "Bearer nope"},
			} {
				code, body, _ := ask(t, s, "GET", p, "", h)
				if code != http.StatusForbidden || strings.Contains(body, guardToken) || !strings.Contains(body, "error") {
					t.Errorf("paired=%v GET %s, %s = %d %.80s", paired, p, name, code, body)
				}
			}
		}
		if code, _, _ := ask(t, s, "GET", "/api/mcp/credentials", "", map[string]string{"Sec-Fetch-Site": "cross-site"}); code != http.StatusForbidden {
			t.Errorf("paired=%v cross-site GET = %d", paired, code)
		}
		app := `{"name":"x","scheme":"http","host":"127.0.0.1","port":9,"enabled":true}`
		for _, p := range []string{"/api/apps", "/api/restart", "/api/config/register", "/api/login", "/api/mcp/token/rotate", "/probe/"} {
			for name, h := range map[string]map[string]string{
				"foreign name":            {"Host": foreign, "Origin": "http://" + foreign, "Content-Type": "application/json"},
				"other site, text":        {"Origin": "https://site.example", "Content-Type": "text/plain"},
				"other site, form":        {"Origin": "https://site.example", "Content-Type": "application/x-www-form-urlencoded"},
				"null origin":             {"Origin": "null", "Content-Type": "text/plain"},
				"another localhost port":  {"Origin": "http://localhost:3000", "Content-Type": "application/json"},
				"token in the address":    {"Host": foreign, "Content-Type": "application/json", "Referer": "http://x/?token=" + guardToken},
				"a token that is not one": {"Origin": "https://site.example", "Authorization": "Bearer "},
			} {
				if code, body, _ := ask(t, s, "POST", p+"?token="+guardToken, app, h); code != http.StatusForbidden {
					t.Errorf("paired=%v POST %s, %s = %d %.80s", paired, p, name, code, body)
				}
			}
		}
		for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded"} {
			h := map[string]string{}
			if ct != "" {
				h["Content-Type"] = ct
			}
			if code, _, _ := ask(t, s, "POST", "/api/apps", app, h); code != http.StatusUnsupportedMediaType {
				t.Errorf("paired=%v POST /api/apps as %q = %d, want 415", paired, ct, code)
			}
		}
		for name, h := range map[string]http.Header{
			"foreign name": {"Host": {foreign}, "Origin": {"http://" + foreign}},
			"other site":   {"Origin": {"https://site.example"}},
			"no origin":    {"Sec-Fetch-Site": {"cross-site"}},
		} {
			for _, p := range []string{"/probe/ws", "/api/page/console/events"} {
				c, resp, err := websocket.DefaultDialer.Dial("ws://"+s.Addr()+p, h)
				if err == nil {
					c.Close()
				}
				if resp == nil || resp.StatusCode != http.StatusForbidden {
					t.Errorf("paired=%v socket %s, %s: %v %v", paired, p, name, resp, err)
				}
			}
		}
		if *restarts != 0 {
			t.Errorf("paired=%v: %d restarts got through", paired, *restarts)
		}
	}
}

func TestGuardLetsOwnCallersThrough(t *testing.T) {
	s, _ := guardServer(t, false)
	_, port, _ := strings.Cut(s.Addr(), ":")
	own := map[string]string{"Origin": s.URL(), "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"}
	host, _ := os.Hostname()
	for _, h := range []string{"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port, "192.0.2.7:" + port, host + ":" + port, "127.0.0.1:22749"} {
		if code, body, _ := ask(t, s, "GET", "/api/mcp/credentials", "", map[string]string{"Host": h}); code != http.StatusOK || !strings.Contains(body, guardToken) {
			t.Errorf("first-run page by %s = %d", h, code)
		}
	}
	// The page before pairing: it saves an app, and its empty-body actions work.
	if code, body, _ := ask(t, s, "POST", "/api/apps", `{"name":"x","scheme":"http","host":"127.0.0.1","port":9,"enabled":true}`, own); code != http.StatusOK {
		t.Errorf("own page adds an app = %d %s", code, body)
	}
	if code, body, _ := ask(t, s, "POST", "/api/mcp/token/rotate", "", map[string]string{"Origin": s.URL()}); code != http.StatusOK {
		t.Errorf("own page, no body = %d %s", code, body)
	}
	// The command line: no Origin; a JSON body or none.
	if code, body, _ := ask(t, s, "POST", "/api/logout", "", nil); code != http.StatusOK {
		t.Errorf("command line, no body = %d %s", code, body)
	}

	// Paired: password sign-in, then an app and its socket through the page.
	p, _ := guardServer(t, true)
	user, _ := hostauth.CurrentUser()
	login, _ := json.Marshal(map[string]string{"user": user, "password": "pw"})
	code, body, resp := ask(t, p, "POST", "/api/login", string(login), map[string]string{"Content-Type": "application/json", "Origin": p.URL()})
	if code != http.StatusOK || len(resp.Cookies()) == 0 {
		t.Fatalf("login = %d %s", code, body)
	}
	cookie := cookieName + "=" + resp.Cookies()[0].Value
	if code, _, _ := ask(t, p, "GET", "/api/status", "", map[string]string{"Cookie": cookie}); code != http.StatusOK {
		t.Errorf("status with a session = %d", code)
	}
	// An app's own form is not JSON; that is the app's business.
	if code, body, _ := ask(t, p, "POST", "/probe/", "a=b", map[string]string{"Cookie": cookie, "Origin": p.URL(), "Content-Type": "application/x-www-form-urlencoded"}); code != http.StatusOK || body != "app POST" {
		t.Errorf("an app's own form = %d %s", code, body)
	}
	c, _, err := websocket.DefaultDialer.Dial("ws://"+p.Addr()+"/probe/ws", http.Header{"Cookie": {cookie}, "Origin": {p.URL()}})
	if err != nil {
		t.Errorf("an app's socket: %v", err)
	} else {
		c.Close()
	}

	// The token proves the caller under any name: remote command line and MCP
	// clients, and the console that fronts this page for a phone or the relay.
	tok := map[string]string{"Authorization": "Bearer " + guardToken, "Host": "box.example:17777", "Origin": "https://console.example", "Content-Type": "application/json", "X-Forwarded-Host": "console.example"}
	for _, r := range [][2]string{{"GET", "/mcp/"}, {"POST", "/mcp/"}, {"GET", "/api/status"}, {"POST", "/api/apps"}} {
		if code, body, _ := ask(t, p, r[0], r[1], `{"name":"y","scheme":"http","host":"127.0.0.1","port":9,"enabled":true}`, tok); code != http.StatusOK {
			t.Errorf("%s %s with the token = %d %s", r[0], r[1], code, body)
		}
	}
	// It still never reveals itself.
	if code, body, _ := ask(t, p, "GET", "/api/mcp/credentials", "", tok); code != http.StatusForbidden || strings.Contains(body, guardToken) {
		t.Errorf("credentials with the token = %d %s", code, body)
	}
}
