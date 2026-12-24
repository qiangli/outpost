package mesh

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/outpost/internal/agent/peerstatus"
)

// Exercise normal discovery and the public listener without seeding the
// connection, peer mapping or permissions directly. Only the directory and
// the destination service are fixtures.
func TestSandboxSameOwnerConnection(t *testing.T) {
	hosts := map[string]*Host{"client": newTestHostNamed(t, "client"), "server": newTestHostNamed(t, "server")}
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/peers":
			json.NewEncoder(w).Encode(map[string]any{"peers": []peerstatus.Peer{
				{Host: "client", Owned: true, Online: true}, {Host: "server", Owned: true, Online: true},
			}})
		case "/api/v1/peer/connect":
			var q struct {
				To string `json:"to_host"`
			}
			if json.NewDecoder(r.Body).Decode(&q) != nil || hosts[q.To] == nil {
				http.Error(w, "unknown host", 400)
				return
			}
			remote := hosts[q.To]
			var candidates []string
			for _, a := range remote.LibP2PHost().Addrs() {
				if strings.HasPrefix(a.String(), "/ip4/127.0.0.1/") {
					candidates = append(candidates, a.String())
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"peer": map[string]any{"host": q.To, "peer_id": remote.PeerID(), "candidates": candidates}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer directory.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var client *Rendezvous
	for _, name := range []string{"server", "client"} {
		h := hosts[name]
		rdv := NewRendezvous(h, name, directory.URL, "fixture", silentLogger())
		h.Forwarder().SetAuthorizer(rdv.AuthorizeForward)
		rdv.discoverAndDial(ctx)
		if name == "client" {
			client = rdv
		}
	}
	id := client.PeerIDForHost("server")
	if id != hosts["server"].PeerID() || !hosts["client"].HasDirectConn(id) {
		t.Fatal("discovery did not establish a direct connection")
	}
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "reply to "+r.URL.Path) }))
	defer service.Close()
	hosts["server"].Forwarder().Expose("sample", service.Listener.Addr().String())
	ln, err := hosts["client"].Forwarder().Listen("127.0.0.1:0", id, "sample")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ln.Addr().String()+"/check", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := service.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != http.StatusOK || string(body) != "reply to /check" {
		t.Fatalf("response %d %q: %v", res.StatusCode, body, err)
	}
}
