package requestwait

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qiangli/yoke/pkg/weave"
)

func noSleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	default:
		return true
	}
}

func recordSleep(sleeps *[]time.Duration, mu *sync.Mutex) func(context.Context, time.Duration) bool {
	return func(ctx context.Context, d time.Duration) bool {
		mu.Lock()
		*sleeps = append(*sleeps, d)
		mu.Unlock()
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
}

func baseWaiter(url string) *Waiter {
	return &Waiter{
		HubURL: url, Token: "tok",
		Drain:  func(ctx context.Context) error { return nil },
		Runner: func(ctx context.Context, name string, args ...string) error { return nil },
		Sleep:  noSleep, Jitter: func(d time.Duration) time.Duration { return 0 },
		PollInterval: time.Millisecond,
		BackoffBase:  time.Millisecond, BackoffCap: 10 * time.Millisecond,
	}
}

// pending=false loops without fetch (no drain/runner).
func TestRequestWaitPendingFalseLoopsWithoutFetch(t *testing.T) {
	var reqs atomic.Int32
	var drains, runs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqs.Add(1)
		if r.URL.Path != "/api/v1/outpost/requests/wait" {
			t.Errorf("path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		fmt.Fprintf(w, `{"pending":false,"cursor":"c%d"}`, n)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.Drain = func(ctx context.Context) error { drains.Add(1); return nil }
	wtr.Runner = func(ctx context.Context, name string, args ...string) error { runs.Add(1); return nil }
	ctx, cancel := context.WithCancel(context.Background())
	// Cancel after some loops via sleep hook counting.
	count := 0
	wtr.Sleep = func(c context.Context, d time.Duration) bool { return true }
	_ = count
	go func() {
		for reqs.Load() < 5 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	// Run needs ctx cancel to break the tight pending=false loop; the loop has no sleep on long-poll success, so cancel check at top works.
	done := make(chan struct{})
	go func() { _ = wtr.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop on cancel")
	}
	// One drain at the start finishes what an earlier process left; no more.
	if drains.Load() != 1 || runs.Load() != 0 {
		t.Fatalf("drain=%d run=%d want 1 and 0", drains.Load(), runs.Load())
	}
	if reqs.Load() < 5 {
		t.Fatalf("reqs %d want >=5", reqs.Load())
	}
}

func TestRequestWaitGatewayPendingCallsDrainOnce(t *testing.T) {
	var reqs, drains atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reqs.Add(1) == 1 {
			fmt.Fprint(w, `{"pending":true,"kinds":["gateway"],"cursor":"c1"}`)
		} else {
			fmt.Fprint(w, `{"pending":false,"cursor":"c2"}`)
		}
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	wtr.Drain = func(ctx context.Context) error { drains.Add(1); cancel(); return nil }
	if err := wtr.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if drains.Load() != 1 {
		t.Fatalf("drains %d want 1", drains.Load())
	}
}

func TestRequestWaitChatAndTodayCallRunners(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pending":true,"kinds":["chat","today"],"cursor":"c1"}`)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	wtr.Runner = func(ctx context.Context, name string, args ...string) error {
		mu.Lock()
		calls = append(calls, name+" "+strings.Join(args, " "))
		if len(calls) == 2 {
			cancel()
		}
		mu.Unlock()
		return nil
	}
	_ = wtr.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"bashy inbox --json", "bashy today push"}
	if len(calls) != 2 || calls[0] != want[0] || calls[1] != want[1] {
		t.Fatalf("calls %v want %v", calls, want)
	}
}

func TestRequestWaitCursorCarriedForward(t *testing.T) {
	var mu sync.Mutex
	var afters []string
	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		afters = append(afters, r.URL.Query().Get("after"))
		mu.Unlock()
		n := reqs.Add(1)
		fmt.Fprintf(w, `{"pending":false,"cursor":"cur%d"}`, n)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for reqs.Load() < 3 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	_ = wtr.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(afters) < 3 || afters[0] != "" || afters[1] != "cur1" || afters[2] != "cur2" {
		t.Fatalf("afters %v want [ cur1 cur2 ...]", afters)
	}
}

func TestRequestWait404StopsWaiter(t *testing.T) {
	var reqs atomic.Int32
	var logs []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		w.WriteHeader(404)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	if err := wtr.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reqs.Load() != 1 {
		t.Fatalf("reqs %d want 1 (stopped)", reqs.Load())
	}
	if len(logs) != 1 {
		t.Fatalf("logs %v want 1", logs)
	}
}

func TestRequestWaitDrainHubLacksStops(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pending":true,"kinds":["gateway"],"cursor":"c1"}`)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.Drain = func(ctx context.Context) error { return weave.ErrHubLacksRequestWait }
	if err := wtr.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestRequestWait429HonoursRetryAfter(t *testing.T) {
	var reqs atomic.Int32
	var mu sync.Mutex
	var sleeps []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	wtr.Sleep = func(c context.Context, d time.Duration) bool {
		mu.Lock()
		sleeps = append(sleeps, d)
		mu.Unlock()
		cancel()
		return false
	}
	_ = wtr.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	if len(sleeps) != 1 || sleeps[0] != 7*time.Second {
		t.Fatalf("sleeps %v want [7s]", sleeps)
	}
}

func TestRequestWait401BacksOffWithoutTightLoop(t *testing.T) {
	var reqs atomic.Int32
	var mu sync.Mutex
	var sleeps []time.Duration
	var logs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqs.Add(1)
		w.WriteHeader(401)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.BackoffCap = 42 * time.Second
	wtr.Logf = func(f string, a ...any) { mu.Lock(); logs = append(logs, fmt.Sprintf(f, a...)); mu.Unlock() }
	ctx, cancel := context.WithCancel(context.Background())
	wtr.Sleep = func(c context.Context, d time.Duration) bool {
		mu.Lock()
		sleeps = append(sleeps, d)
		n := len(sleeps)
		mu.Unlock()
		if n >= 2 {
			cancel()
			return false
		}
		return true
	}
	_ = wtr.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	if reqs.Load() > 3 {
		t.Fatalf("reqs %d tight loop", reqs.Load())
	}
	for _, s := range sleeps {
		if s != 42*time.Second {
			t.Fatalf("sleep %v want cap 42s", s)
		}
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "bashy outpost check") {
		t.Fatalf("logs %v want one with fix", logs)
	}
}

// A machine attached to a satellite keeps its hub pairing, and the hub queues
// approvals, chat and refreshes for it there. Nothing else collects them with
// default settings, so attached or not, the waiter does, and says it is alive.
func TestRequestWaitCollectsWhileSatelliteAttached(t *testing.T) {
	var reqs, drains, runs atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reqs.Add(1) == 1 {
			fmt.Fprint(w, `{"pending":true,"kinds":["gateway","chat","today"],"cursor":"c1"}`)
			return
		}
		cancel()
		fmt.Fprint(w, `{"pending":false,"cursor":"c1"}`)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.AliveFile = filepath.Join(t.TempDir(), "alive")
	alive := false
	wtr.Drain = func(context.Context) error {
		drains.Add(1)
		_, err := os.Stat(wtr.AliveFile)
		alive = err == nil
		return nil
	}
	wtr.Runner = func(context.Context, string, ...string) error { runs.Add(1); return nil }
	pauses := 0
	wtr.Sleep = func(context.Context, time.Duration) bool { pauses++; return pauses < 50 }
	_ = wtr.Run(ctx)
	if drains.Load() == 0 || runs.Load() != 2 || !alive {
		t.Fatalf("drains=%d other kinds=%d alive=%v, want at least 1, 2 and true", drains.Load(), runs.Load(), alive)
	}
}

// The hub kept the machine's acknowledgement but the answer was lost: the drain
// fails and the hub has nothing pending any more. The waiter still drains again.
func TestRequestWaitFailedDrainIsRepeatedWithoutPending(t *testing.T) {
	var reqs, drains atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if reqs.Add(1) == 1 {
			fmt.Fprint(w, `{"pending":true,"kinds":["gateway"],"cursor":"c1"}`)
			return
		}
		if reqs.Load() == 5 {
			cancel()
		}
		fmt.Fprint(w, `{"pending":false,"cursor":"c1"}`)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.Drain = func(context.Context) error {
		if drains.Add(1) == 1 {
			return errors.New("connection reset")
		}
		return nil
	}
	_ = wtr.Run(ctx)
	if drains.Load() != 2 {
		t.Fatalf("drains = %d, want the failed one and its repeat", drains.Load())
	}
}

func TestRequestWaitCancelStopsCleanly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pending":false,"cursor":"c1"}`)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- wtr.Run(ctx) }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not stop on cancel (goroutine leak)")
	}
}

// Sprint 863 N4: the alive file is fresh while the hub answers and gone once
// the waiter stops, so the minute jobs resume on their own.
func TestRequestWaitAliveFileTracksHealth(t *testing.T) {
	alive := filepath.Join(t.TempDir(), "requestwait.alive")
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) >= 3 {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", "application/json")
		_, _ = rw.Write([]byte(`{"pending":false,"cursor":"c1"}`))
	}))
	defer srv.Close()
	seen := false
	w := &Waiter{HubURL: srv.URL, Token: "tok", AliveFile: alive,
		Sleep:  func(ctx context.Context, d time.Duration) bool { return ctx.Err() == nil },
		Drain:  func(context.Context) error { return nil },
		Runner: func(context.Context, string, ...string) error { return nil },
		Logf: func(string, ...any) {
			if _, err := os.Stat(alive); err == nil {
				seen = true
			}
		}}
	if err := w.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !seen {
		t.Fatal("alive file was not present while the hub answered")
	}
	if _, err := os.Stat(alive); !os.IsNotExist(err) {
		t.Fatalf("alive file left behind after the waiter stopped: %v", err)
	}
}

// failingWaiter runs a waiter against a hub that always has work of these kinds. handle says
// how the drain of each pass ends. It returns the sleeps, and how often the hub
// was asked and the second kind was run, after maxSleeps sleeps or 50 requests.
func failingWaiter(t *testing.T, kinds string, maxSleeps int, handle func(pass int) error) (sleeps []time.Duration, requests, others int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests >= 50 {
			cancel()
		}
		fmt.Fprintf(w, `{"pending":true,"kinds":[%s],"cursor":"c1"}`, kinds)
	}))
	defer srv.Close()
	wtr := baseWaiter(srv.URL)
	wtr.BackoffBase, wtr.BackoffCap, wtr.PollInterval = 0, 0, 0 // the defaults: 1 s, 60 s and 5 s
	pass := 0
	wtr.Drain = func(context.Context) error { pass++; return handle(pass) }
	wtr.Runner = func(context.Context, string, ...string) error { others++; return nil }
	wtr.Sleep = func(_ context.Context, d time.Duration) bool {
		sleeps = append(sleeps, d)
		if len(sleeps) == maxSleeps {
			cancel()
			return false
		}
		return true
	}
	if err := wtr.Run(ctx); err != nil {
		t.Fatal(err)
	}
	srv.Close() // waits for the last request, so the counts are final
	return sleeps, requests, others
}

// An error that lasts must not make the waiter ask again without a pause. The
// other kinds of the same answer are handled all the same.
func TestRequestWaitLastingHandlerErrorBacksOff(t *testing.T) {
	sleeps, requests, others := failingWaiter(t, `"gateway","chat"`, 8, func(int) error { return errors.New("no access") })
	want := []time.Duration{1, 2, 4, 5, 5, 5, 5, 5}
	for i := range want {
		want[i] *= time.Second
	}
	if !slices.Equal(sleeps, want) || requests != len(want) || others != len(want) {
		t.Fatalf("sleeps %v, %d requests, other kind run %d times; want %v and %d of each", sleeps, requests, others, want, len(want))
	}
}

// Only a pass without an error ends the backoff, and it is followed by no pause.
func TestRequestWaitHandlerBackoffEndsWithACleanPass(t *testing.T) {
	sleeps, requests, _ := failingWaiter(t, `"gateway","chat"`, 4, func(pass int) error {
		if pass == 3 || pass == 4 {
			return nil
		}
		return errors.New("no access")
	})
	want := []time.Duration{time.Second, 2 * time.Second, time.Second, 2 * time.Second}
	if !slices.Equal(sleeps, want) || requests != 6 {
		t.Fatalf("sleeps %v after %d requests, want %v after 6", sleeps, requests, want)
	}
}

// A newer hub may send a kind this outpost does not know. When nothing in the
// answer could be handled, the work stays and the waiter must pause; a known
// kind beside it is handled as always, without a pause.
func TestRequestWaitUnknownKinds(t *testing.T) {
	ok := func(int) error { return nil }
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	for _, kinds := range []string{`"later"`, `"later","more"`, ``} {
		if sleeps, requests, others := failingWaiter(t, kinds, 3, ok); !slices.Equal(sleeps, want) || requests != 3 || others != 0 {
			t.Errorf("kinds [%s]: sleeps %v after %d requests, %d handled; want %v after 3, 0 handled", kinds, sleeps, requests, others, want)
		}
	}
	if sleeps, requests, others := failingWaiter(t, `"later","chat"`, 3, ok); len(sleeps) != 0 || requests != 50 || others < 49 {
		t.Errorf("known kind beside an unknown one: sleeps %v, %d requests, %d handled; want no sleep and each handled", sleeps, requests, others)
	}
}

// A gateway request that fails for good keeps the hub answering at once. Chat
// and today, also those that come later, are handled within the poll interval.
func TestRequestWaitGatewayErrorDoesNotHoldBackTheOthers(t *testing.T) {
	sleeps, requests, others := failingWaiter(t, `"gateway","chat"`, 12, func(int) error { return errors.New("refused") })
	for _, d := range sleeps {
		if d <= 0 || d > 5*time.Second {
			t.Errorf("chat waits %s for a gateway error; want a pause of at most 5s", d)
		}
	}
	if others != requests {
		t.Errorf("chat handled in %d of %d passes", others, requests)
	}
}

// The failed drain is owed, the hub has only chat pending: chat runs first.
func TestRequestWaitOwedDrainDoesNotSkipChat(t *testing.T) {
	sleeps, requests, others := failingWaiter(t, `"chat"`, 6, func(int) error { return errors.New("refused") })
	if others != requests || others == 0 {
		t.Errorf("chat handled in %d of %d passes (sleeps %v)", others, requests, sleeps)
	}
}

func TestAttachedTodayStopsWithDaemon(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls := 0
	err := runAttachedToday(ctx, func(ctx context.Context) error {
		calls++
		cancel()
		return errors.New("offline")
	})
	if calls != 1 || err != nil {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}

// The default runner must not exec bashy by bare name: a service-started
// outpost has the service manager's PATH, which omits the user's install
// dir. It resolves the paired bashy the way the rest of the daemon does.
func TestDefaultRunnerResolvesBashyNotByName(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	script := "#!/bin/sh\nprintf done > " + marker + "\n"
	bin := filepath.Join(dir, "bashy")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OUTPOST_BASHY_BIN", bin)
	w := &Waiter{}
	w.defaults()
	if err := w.Runner(context.Background(), "bashy", "inbox", "--json"); err != nil {
		t.Fatalf("Runner: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("runner did not exec the resolved bashy")
	}
}

// Bashy nowhere on a narrow PATH: the runner fails loudly with the real fix
// instead of exec's bare "not found in $PATH".
func TestDefaultRunnerBashyMissingNamesTheFix(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OUTPOST_BASHY_BIN", "")
	w := &Waiter{}
	w.defaults()
	err := w.Runner(context.Background(), "bashy", "today", "push")
	if err == nil || !strings.Contains(err.Error(), "bashy executable missing") {
		t.Fatalf("err = %v; want the loud missing-bashy error", err)
	}
}
