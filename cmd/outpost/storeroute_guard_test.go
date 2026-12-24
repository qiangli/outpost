package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qiangli/outpost/internal/agent/storeroute"
	"github.com/qiangli/yoke/pkg/hostguard"
)

// guards serveStoreRoute's listener: the same wrap it puts in front of the
// s3-<peer> bucket router.
func TestStoreRouteGuard(t *testing.T) {
	inner := storeroute.Handler(func(context.Context, string) (string, error) { return "", storeroute.ErrUnknownPeer })
	g := hostguard.Wrap(hostguard.Options{}, inner)
	call := func(method, host, origin string) int {
		r := httptest.NewRequest(method, "http://127.0.0.1:31890/s3-peer/bucket/key", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w.Code
	}
	// own name, no Origin (s3 client): passes the guard, reaches the router
	if got := call(http.MethodGet, "127.0.0.1:31890", ""); got == http.StatusForbidden {
		t.Errorf("own-name s3 GET was refused by the guard (%d)", got)
	}
	if got := call(http.MethodGet, "evil.example:31890", ""); got != http.StatusForbidden {
		t.Errorf("foreign host = %d, want 403", got)
	}
	if got := call(http.MethodPost, "127.0.0.1:31890", "https://evil.example"); got != http.StatusForbidden {
		t.Errorf("foreign origin write = %d, want 403", got)
	}
}
