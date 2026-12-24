package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/qiangli/outpost/internal/agent/admincore"
)

// The store route as the daemon serves it, on its own listener.
func TestStoreRouteGuard(t *testing.T) {
	var reached atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer backend.Close()
	local := func() ([]admincore.MeshServiceView, error) {
		return []admincore.MeshServiceView{{Name: "s3", Addr: strings.TrimPrefix(backend.URL, "http://")}}, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); serveStoreRouteOn(ctx, ln, "self", local, nil, nil) }()
	defer func() { stop(); <-done }()
	for _, c := range []struct {
		name, method, host, origin string
		want                       int
	}{
		{"storage client", "PUT", "", "", 200},
		{"download link", "GET", "", "", 200},
		{"foreign name", "GET", "outside.example", "", 403},
		{"other site", "POST", "", "https://outside.example", 403},
	} {
		before := reached.Load()
		r, err := http.NewRequest(c.method, "http://"+ln.Addr().String()+"/s3-self/key", nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.host != "" {
			r.Host = c.host
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != c.want || (reached.Load() != before) != (c.want == 200) {
			t.Errorf("%s: %d, store reached %v", c.name, resp.StatusCode, reached.Load() != before)
		}
	}
}
