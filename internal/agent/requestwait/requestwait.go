package requestwait

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qiangli/outpost/internal/bashypath"
	"github.com/qiangli/yoke/pkg/binmgr"
	"github.com/qiangli/yoke/pkg/weave"
)

// DrainFunc runs one gateway drain pass.
type DrainFunc func(ctx context.Context) error

// RunnerFunc runs an external command (bashy inbox / today).
type RunnerFunc func(ctx context.Context, name string, args ...string) error

// Waiter is one persistent outbound long-poll waiter.
type Waiter struct {
	HubURL   string
	Token    string
	StateDir string
	Workdir  string

	Drain  DrainFunc
	Runner RunnerFunc
	// AliveFile, when set, is touched after every healthy hub answer and
	// removed when stopped. Scheduled minute jobs skip their idle
	// render while it is fresh (Sprint 863 N4); a stale file brings them back.
	AliveFile string

	HTTPClient *http.Client
	Logf       func(format string, args ...any)

	WaitTimeoutSec int           // long-poll timeout sent to hub (default 25)
	PollInterval   time.Duration // fallback poll interval (default 5s)
	BackoffBase    time.Duration // default 1s
	BackoffCap     time.Duration // default 60s
	Limit          int           // drain limit (default 20)

	// Sleep waits d or until ctx done; returns false if ctx done. Injectable for tests.
	Sleep func(ctx context.Context, d time.Duration) bool
	// Jitter returns a duration in [0,d). Injectable; default random.
	Jitter func(d time.Duration) time.Duration
}

func (w *Waiter) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

func (w *Waiter) sleep(ctx context.Context, d time.Duration) bool {
	if w.Sleep != nil {
		return w.Sleep(ctx, d)
	}
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (w *Waiter) defaults() {
	if w.WaitTimeoutSec <= 0 || w.WaitTimeoutSec > 25 {
		w.WaitTimeoutSec = 25
	}
	if w.PollInterval <= 0 {
		w.PollInterval = 5 * time.Second
	}
	if w.BackoffBase <= 0 {
		w.BackoffBase = time.Second
	}
	if w.BackoffCap <= 0 {
		w.BackoffCap = 60 * time.Second
	}
	if w.Limit <= 0 {
		w.Limit = 20
	}
	if w.HTTPClient == nil {
		tr := &http.Transport{MaxIdleConns: 2, MaxIdleConnsPerHost: 2, IdleConnTimeout: 90 * time.Second}
		w.HTTPClient = &http.Client{Transport: tr}
	}
	if w.Drain == nil {
		hub, tok, sd, wd, lim := w.HubURL, w.Token, w.StateDir, w.Workdir, w.Limit
		w.Drain = func(ctx context.Context) error {
			_, err := weave.DrainGatewayRequests(ctx, weave.DrainOptions{HubURL: hub, Token: tok, StateDir: sd, Workdir: wd, Limit: lim})
			return err
		}
	}
	if w.Runner == nil {
		w.Runner = func(ctx context.Context, name string, args ...string) error {
			// The daemon's PATH is often the service manager's, which omits
			// the user's install dir, so bashy is resolved the way the rest
			// of the daemon pairs it — never by bare name on PATH alone.
			bin := name
			if strings.EqualFold(name, "bashy") || strings.EqualFold(name, "bashy.exe") {
				resolved, _, err := bashypath.Find(nil)
				if err != nil {
					return err
				}
				bin = resolved
			}
			cmd := binmgr.Command(ctx, bin, args...)
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			return cmd.Run()
		}
	}
}

// DefaultDrain builds the production drain for tests/callers.
func DefaultDrain(hub, token, stateDir, workdir string, limit int) DrainFunc {
	return func(ctx context.Context) error {
		_, err := weave.DrainGatewayRequests(ctx, weave.DrainOptions{HubURL: hub, Token: token, StateDir: stateDir, Workdir: workdir, Limit: limit})
		return err
	}
}

type waitResponse struct {
	Pending bool     `json:"pending"`
	Kinds   []string `json:"kinds"`
	Cursor  string   `json:"cursor"`
}

// Run loops until ctx cancelled, hub returns 404, or drain reports hub lacks support. It always returns nil on clean stop.
func (w *Waiter) Run(ctx context.Context) error {
	w.defaults()
	if strings.TrimSpace(w.HubURL) == "" || strings.TrimSpace(w.Token) == "" {
		return nil
	}
	cursor := ""
	backoff := w.BackoffBase
	logged401 := false
	logged404 := false
	longPoll := true
	timeoutStreak := 0
	// The hub counts a request it saw acknowledged as taken and does not report
	// it again. So a failed drain, and one an earlier process left unfinished,
	// is repeated without waiting for the hub to ask.
	redrain := true

	resetBackoff := func() { backoff = w.BackoffBase }
	nextBackoff := func() time.Duration {
		d := backoff
		j := w.jitter(d / 4)
		backoff *= 2
		if backoff > w.BackoffCap {
			backoff = w.BackoffCap
		}
		return d + j
	}

	defer w.clearAlive()
	for {
		if ctx.Err() != nil {
			return nil
		}
		timeoutSec := 0
		if longPoll && !redrain {
			timeoutSec = w.WaitTimeoutSec
		}
		status, retryAfter, resp, err := w.doWait(ctx, cursor, timeoutSec)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			// Fallback: proxy cutting long polls -> switch to timeout=0 polling.
			if longPoll && isTimeoutErr(err) {
				timeoutStreak++
				if timeoutStreak >= 2 {
					longPoll = false
					w.logf("requestwait: long poll cut by proxy, falling back to polling every %s", w.PollInterval)
				}
			}
			if !w.sleep(ctx, nextBackoff()) {
				return nil
			}
			if !longPoll {
				// In fallback mode the sleep above is backoff; also honour poll interval on success path below.
				_ = retryAfter
			}
			continue
		}
		switch status {
		case http.StatusOK:
			w.touchAlive()
			timeoutStreak = 0
			if resp.Cursor != "" {
				cursor = resp.Cursor
			}
			kinds := resp.Kinds
			if redrain && !slices.Contains(kinds, "gateway") {
				kinds = append(slices.Clone(kinds), "gateway")
			}
			// Handle kinds in order given.
			stopped, failed, handled := false, false, false
			for _, k := range kinds {
				var herr error
				switch k {
				case "gateway":
					herr = w.Drain(ctx)
					redrain = herr != nil
				case "chat":
					herr = w.Runner(ctx, "bashy", "inbox", "--json")
				case "today":
					herr = w.Runner(ctx, "bashy", "today", "push")
				default:
					continue
				}
				handled = handled || slices.Contains(resp.Kinds, k)
				if errors.Is(herr, weave.ErrHubLacksRequestWait) {
					if !logged404 {
						w.logf("requestwait: hub does not support request wait; keeping legacy behaviour")
						logged404 = true
					}
					stopped = true
					break
				}
				if herr != nil && ctx.Err() == nil {
					w.logf("requestwait: handle %s: %v", k, herr)
					failed = true
				}
			}
			if stopped {
				return nil
			}
			if !handled && resp.Pending {
				w.logf("requestwait: this outpost knows none of the pending kinds %q; a newer one does (`bashy outpost upgrade --direct`)", resp.Kinds)
			}
			if failed || !handled && resp.Pending {
				// The work is still there, so the hub would answer at once.
				pause := nextBackoff()
				if redrain {
					// One gateway request that keeps failing must not hold
					// back chat, today and the requests that come after it.
					pause = min(pause, w.PollInterval)
				}
				if !w.sleep(ctx, pause) {
					return nil
				}
				continue
			}
			resetBackoff()
			if !resp.Pending && !longPoll && !w.sleep(ctx, w.PollInterval) {
				return nil
			}
			// Wait again at once.
			continue
		case http.StatusNotFound:
			if !logged404 {
				w.logf("requestwait: hub does not support request wait (404); keeping legacy behaviour")
			}
			return nil
		case http.StatusUnauthorized:
			if !logged401 {
				w.logf("requestwait: hub returned 401 (pairing revoked/invalid); run `bashy outpost check` and re-pair if needed")
				logged401 = true
			}
			// Back off to the cap: sleep at cap, never tight loop.
			if !w.sleep(ctx, w.BackoffCap) {
				return nil
			}
			continue
		case http.StatusForbidden:
			if !logged401 {
				w.logf("requestwait: hub returned 403 (access changed); run `bashy outpost check` and re-pair if needed")
				logged401 = true
			}
			if !w.sleep(ctx, w.BackoffCap) {
				return nil
			}
			continue
		case http.StatusTooManyRequests:
			d := retryAfter
			if d <= 0 {
				d = nextBackoff()
			}
			if !w.sleep(ctx, d) {
				return nil
			}
			continue
		case http.StatusRequestTimeout, http.StatusGatewayTimeout:
			if longPoll {
				longPoll = false
				w.logf("requestwait: long poll timed out at proxy (status %d), falling back to polling every %s", status, w.PollInterval)
			}
			if !w.sleep(ctx, w.PollInterval) {
				return nil
			}
			continue
		default:
			if !w.sleep(ctx, nextBackoff()) {
				return nil
			}
			continue
		}
	}
}

func (w *Waiter) jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	if w.Jitter != nil {
		return w.Jitter(d)
	}
	return time.Duration(rand.Int63n(int64(d)))
}

func isTimeoutErr(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}

func (w *Waiter) doWait(ctx context.Context, cursor string, timeoutSec int) (int, time.Duration, *waitResponse, error) {
	base := strings.TrimRight(w.HubURL, "/")
	u := base + "/api/v1/outpost/requests/wait?after=" + url.QueryEscape(cursor) + "&timeout=" + strconv.Itoa(timeoutSec)
	// Give the HTTP request a deadline slightly beyond the hub long-poll timeout.
	reqCtx := ctx
	if timeoutSec > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second+15*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return 0, 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+w.Token)
	resp, err := w.HTTPClient.Do(req)
	if err != nil {
		return 0, 0, nil, err
	}
	defer resp.Body.Close()
	var retryAfter time.Duration
	if h := resp.Header.Get("Retry-After"); h != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(h)); err == nil {
			retryAfter = time.Duration(secs) * time.Second
		} else if t, err := http.ParseTime(h); err == nil {
			retryAfter = time.Until(t)
			if retryAfter < 0 {
				retryAfter = 0
			}
		}
	}
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, retryAfter, nil, nil
	}
	var out waitResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return resp.StatusCode, retryAfter, nil, fmt.Errorf("decode wait response: %w", err)
	}
	return resp.StatusCode, retryAfter, &out, nil
}

func (w *Waiter) touchAlive() {
	if w.AliveFile == "" {
		return
	}
	now := time.Now()
	if err := os.Chtimes(w.AliveFile, now, now); err != nil {
		_ = os.WriteFile(w.AliveFile, []byte("request waiter healthy\n"), 0o600)
	}
}

func (w *Waiter) clearAlive() {
	if w.AliveFile != "" {
		_ = os.Remove(w.AliveFile)
	}
}

// RunAttachedToday polls only the attachment's owner-chat endpoint. It
// never invokes the command runner or changes primary waiter health.
func RunAttachedToday(ctx context.Context, endpoint, token, host string) error {
	return runAttachedToday(ctx, func(ctx context.Context) error {
		return weave.DrainAttachedToday(ctx, endpoint, token, host)
	})
}

func runAttachedToday(ctx context.Context, drain DrainFunc) error {
	delay := time.Second
	for ctx.Err() == nil {
		if drain(ctx) != nil {
			delay = min(2*delay, time.Minute)
		} else {
			delay = time.Second
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
	return nil
}
