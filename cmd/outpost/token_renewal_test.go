package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qiangli/outpost/internal/agent/conf"
)

func renewalJWT(exp time.Time) string {
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf(`{"exp":%d}`, exp.Unix()))) + ".sig"
}

func TestRenewAccessToken(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name                       string
		status                     int
		remaining                  time.Duration
		wantCall, wantErr, wantNew bool
	}{
		{"success", 200, 24 * time.Hour, true, false, true},
		{"revoked", 401, 24 * time.Hour, true, true, false},
		{"old hub", 404, 24 * time.Hour, true, false, false},
		{"old hub bad request", 400, 24 * time.Hour, true, false, false},
		{"not due", 200, 31 * 24 * time.Hour, false, false, false},
		{"boundary", 200, 30 * 24 * time.Hour, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := renewalJWT(now.Add(tc.remaining))
			next := renewalJWT(now.Add(365 * 24 * time.Hour))
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/api/register/reattach" || r.Header.Get("Authorization") != "Bearer "+old {
					t.Error("wrong request")
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 || body["refresh_host"] != "paired" {
					t.Errorf("wrong body: %v", body)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": next, "expires_at": now.Add(365 * 24 * time.Hour).Unix()})
			}))
			defer server.Close()
			got, err := renewAccessToken(context.Background(), server.URL, "paired", old, now)
			if (err != nil) != tc.wantErr || (got == next) != tc.wantNew || (calls == 1) != tc.wantCall {
				t.Fatalf("got new=%v calls=%d err=%v", got == next, calls, err)
			}
		})
	}
	for _, token := range []string{"", "opaque", "e30.e30.sig", "a.!.b"} {
		if _, ok := accessTokenExpiry(token); ok {
			t.Error("accepted invalid expiry")
		}
	}
}

func TestRenewHostCredentialsAtomic(t *testing.T) {
	now := time.Now()
	old := renewalJWT(now.Add(time.Hour))
	next := renewalJWT(now.Add(365 * 24 * time.Hour))
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": next})
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "agent.json")
	fc := &conf.FileConfig{AgentName: "primary", ServerAddr: strings.TrimPrefix(server.URL, "http://"), AccessToken: old, Attachments: []conf.SatelliteAttachment{
		{Endpoint: server.URL, Host: "satellite", Token: old, Tunnel: &conf.AttachmentTunnel{AgentName: "satellite", AccessToken: old}},
		{Endpoint: server.URL, Host: "empty"},
	}}
	if err := conf.SaveFile(path, fc); err != nil {
		t.Fatal(err)
	}
	before, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer before.Close()
	if !renewHostCredentials(context.Background(), path, now) {
		t.Fatal("no renewal")
	}
	got, err := conf.LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 3 || got.AccessToken != next || got.Attachments[0].Token != next || got.Attachments[0].Tunnel.AccessToken != next || got.AgentName != "primary" {
		t.Fatal("credentials/settings not preserved")
	}
	var prior conf.FileConfig
	if err := json.NewDecoder(before).Decode(&prior); err != nil || prior.AccessToken != old {
		t.Fatal("original inode was modified")
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatalf("mode %v", info.Mode())
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".agent-*.tmp"))
	if len(files) != 0 {
		t.Fatal("temporary file leaked")
	}
	if renewHostCredentials(context.Background(), path, now) || calls != 3 {
		t.Fatal("renewed fresh credentials")
	}
}

func TestRenewHostCredentialsFailurePreservesConfig(t *testing.T) {
	for _, status := range []int{401, 404, 400, 500, 200} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"access_token":"invalid"}`))
			}))
			defer server.Close()
			path := filepath.Join(t.TempDir(), "agent.json")
			fc := &conf.FileConfig{AgentName: "paired", ServerAddr: strings.TrimPrefix(server.URL, "http://"), AccessToken: renewalJWT(time.Now().Add(time.Hour))}
			if err := conf.SaveFile(path, fc); err != nil {
				t.Fatal(err)
			}
			before, _ := os.ReadFile(path)
			if renewHostCredentials(context.Background(), path, time.Now()) {
				t.Fatal("unexpected write")
			}
			after, _ := os.ReadFile(path)
			if string(before) != string(after) {
				t.Fatal("failure changed config")
			}
		})
	}
}
