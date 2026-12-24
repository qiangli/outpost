package agent

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/qiangli/outpost/internal/agent/conf"
)

// A local app may answer only to this computer's own names, so the relay must
// address it by its registered target, never by the name the visitor typed.
func TestProxy_AddressesAppByItsTarget(t *testing.T) {
	var host, forwarded string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, forwarded = r.Host, r.Header.Get("X-Forwarded-Host")
		if r.Header.Get("Upgrade") != "" {
			if c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true}); err == nil {
				c.CloseNow()
			}
		}
	}))
	defer upstream.Close()
	target := strings.TrimPrefix(upstream.URL, "http://")
	front := hostTestFront(t, target)
	check := func(kind string) {
		t.Helper()
		if host != target || forwarded != "front.example" {
			t.Errorf("%s: Host %q (want %q), X-Forwarded-Host %q", kind, host, target, forwarded)
		}
		host, forwarded = "", ""
	}
	resp := hostTestGet(t, front+"/app/meet/api/rooms")
	resp.Body.Close()
	check("http")
	c, _, err := websocket.Dial(t.Context(), front+"/app/meet/observe", &websocket.DialOptions{Host: "front.example", HTTPHeader: http.Header{"X-Forwarded-Host": {"front.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	c.CloseNow()
	check("socket")
}

func hostTestFront(t *testing.T, target string) string {
	t.Helper()
	h, p, _ := net.SplitHostPort(target)
	port, _ := strconv.Atoi(p)
	reg := NewAppRegistry()
	if err := reg.RegisterFromConfig(conf.AppConfig{Name: "meet", Scheme: "http", Host: h, Port: port, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(newTestRouter(reg))
	t.Cleanup(srv.Close)
	return srv.URL
}

func hostTestGet(t *testing.T, u string) *http.Response {
	t.Helper()
	r, _ := http.NewRequest("GET", u, nil)
	r.Host = "front.example"
	r.Header.Set("X-Forwarded-Host", "front.example")
	r.Header.Set("X-Forwarded-Prefix", "/h/host-a/app/meet")
	r.Header.Set("X-Forwarded-Proto", "https")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
