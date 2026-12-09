package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/qiangli/outpost/internal/agent/conf"
)

// Expiry is only a scheduling hint. The hub authenticates the bearer.
func accessTokenExpiry(token string) (time.Time, bool) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}, false
	}
	return time.Unix(claims.Exp, 0), true
}

var oldRefreshHubs sync.Map

func renewAccessToken(ctx context.Context, base, host, token string, now time.Time) (string, error) {
	expiry, ok := accessTokenExpiry(token)
	if !ok || host == "" || base == "" || expiry.Sub(now) >= 30*24*time.Hour {
		return "", nil
	}
	body, _ := json.Marshal(map[string]string{"refresh_host": host})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/api/register/reattach", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("invalid renewal endpoint")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("renewal request failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound:
		if _, loaded := oldRefreshHubs.LoadOrStore(base, true); !loaded {
			slog.Debug("token renewal: hub does not support refresh_host", "host", host)
		}
		return "", nil
	case http.StatusUnauthorized:
		return "", fmt.Errorf("credential expired or revoked; recover or re-pair this host")
	case http.StatusOK:
	default:
		return "", fmt.Errorf("renewal returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		AccessToken string `json:"access_token"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result) != nil {
		return "", fmt.Errorf("invalid renewal response")
	}
	nextExpiry, ok := accessTokenExpiry(result.AccessToken)
	if !ok || !nextExpiry.After(now) || !nextExpiry.After(expiry) {
		return "", fmt.Errorf("renewal response has no extended token expiry")
	}
	return result.AccessToken, nil
}

// Reload for each pass so daily renewal uses current credentials and settings.
// The caller restarts after a daily change: long-lived clients copy credentials.
func renewHostCredentials(ctx context.Context, path string, now time.Time) bool {
	fc, err := conf.LoadFile(path)
	if err != nil || fc == nil {
		return false
	}
	var renewedExpiries []time.Time
	renew := func(base, host string, token *string) {
		next, err := renewAccessToken(ctx, base, host, *token, now)
		if err != nil {
			slog.Warn("token renewal failed", "host", host, "err", err)
			return
		}
		if next != "" {
			*token = next
			expiry, _ := accessTokenExpiry(next)
			renewedExpiries = append(renewedExpiries, expiry)
		}
	}
	renew(cloudboxHTTPBase(fc), fc.AgentName, &fc.AccessToken)
	if fc.Cloudbox != nil {
		renew(fc.Cloudbox.PortalURL, fc.Cloudbox.Host, &fc.Cloudbox.Token)
	}
	for i := range fc.Attachments {
		a := &fc.Attachments[i]
		host := a.Host
		if host == "" && a.Tunnel != nil {
			host = a.Tunnel.AgentName
		}
		renew(a.Endpoint, host, &a.Token)
		if a.Tunnel != nil {
			renew(a.Endpoint, a.Tunnel.AgentName, &a.Tunnel.AccessToken)
		}
	}
	if len(renewedExpiries) == 0 {
		return false
	}
	if err := conf.SaveFile(path, fc); err != nil {
		slog.Warn("token renewal: saving config failed", "err", err)
		return false
	}
	for _, expiry := range renewedExpiries {
		slog.Info("token renewal: credential saved", "expires_at", expiry.UTC().Format(time.RFC3339))
	}
	return true
}

func runTokenRenewal(ctx context.Context, path string, restart func()) error {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			if renewHostCredentials(ctx, path, now) {
				restart()
				return nil
			}
		}
	}
}
