package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/gh/ghtest"
	"github.com/badam1/personal-review-bot/internal/panics"
	"github.com/badam1/personal-review-bot/internal/store"
	"github.com/badam1/personal-review-bot/internal/update"
)

// caught counts the panics logged, from any goroutine.
type caught struct {
	mu sync.Mutex
	n  int
}

func (c *caught) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

func quietPanics(t *testing.T) *caught {
	t.Helper()
	c := &caught{}
	old := panics.Log
	panics.Log = func(string, ...any) { c.mu.Lock(); c.n++; c.mu.Unlock() }
	t.Cleanup(func() { panics.Log = old })
	return c
}

// A worker whose reviews panic marks each failed and takes the next; it counts none as running afterwards, so an
// update's restart isn't held back for good.
func TestWorkerSurvivesPanickingReviews(t *testing.T) {
	logged := quietPanics(t)
	u, st, _ := testUpdater(t, "v1.0.0")
	u.d.Cfg.MaxParallel = 1
	u.d.Log = func(string, ...any) { panic("boom") }
	a, _ := st.Insert(&store.Review{Repo: "o/r", Number: 1, Status: store.Queued})
	b, _ := st.Insert(&store.Review{Repo: "o/r", Number: 2, Status: store.Queued})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { worker(ctx, u.d, u, newFairQueue(), 0); close(done) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		ra, _ := st.Get(a)
		rb, _ := st.Get(b)
		if ra.Status == store.Failed && rb.Status == store.Failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reviews %s and %s, want both failed", ra.Status, rb.Status)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	if n := u.running.Load(); n != 0 {
		t.Errorf("%d review(s) still counted as running", n)
	}
	if logged.count() == 0 {
		t.Error("the panics weren't logged")
	}
}

// A panic in a turn of the worker itself (here, claiming) is caught: the worker goes on to its next turn.
func TestWorkerSurvivesAPanicInItsTurn(t *testing.T) {
	logged := quietPanics(t)
	u, _, _ := testUpdater(t, "v1.0.0")
	u.d.Cfg.MaxParallel = 1
	u.d.Store = nil // claiming reads the queue from a store that isn't there
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	worker(ctx, u.d, u, newFairQueue(), 0)
	if n := logged.count(); n < 2 {
		t.Errorf("logged %d panics in 4s, want the worker to have gone on after the first", n)
	}
	if n := u.running.Load(); n != 0 {
		t.Errorf("%d counted as running after a panicking claim", n)
	}
}

// The PR state check goes on after a panic: the loop logs it and waits for its next turn.
func TestWatchPRsSurvivesAPanic(t *testing.T) {
	logged := quietPanics(t)
	u, st, _ := testUpdater(t, "v1.0.0")
	_, _ = st.Insert(&store.Review{Repo: "o/r", Number: 1, Status: store.AwaitingYou})
	d := u.d
	d.GH = nil // reading a PR's state through no client panics
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { watchPRs(ctx, d); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for logged.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if n := logged.count(); n != 1 {
		t.Errorf("logged %d panics, want 1", n)
	}
}

// While GitHub's rate limit holds, the PR state check stops quietly and leaves the rest unmarked, so they are first
// in line once it resets.
func TestCheckPRsStopsAtARateLimit(t *testing.T) {
	u, st, _ := testUpdater(t, "v1.0.0")
	a, _ := st.Insert(&store.Review{Repo: "o/r", Number: 1, Status: store.AwaitingYou})
	_, _ = st.Insert(&store.Review{Repo: "o/r", Number: 2, Status: store.AwaitingYou})
	asked := 0
	get := func(string, int) (gh.PR, error) {
		asked++
		return gh.PR{}, &gh.RateLimitError{Kind: "core", Until: time.Now().Add(time.Hour)}
	}
	checkPRs(u.d, get, time.Now())
	if asked != 1 {
		t.Errorf("asked %d times, want it to stop at the first rate limit", asked)
	}
	checkPRs(u.d, get, time.Now())
	if asked != 2 {
		t.Errorf("a PR held by the limit was marked checked: asked %d times in all, want 2", asked)
	}
	if r, _ := st.Get(a); r.Status != store.AwaitingYou {
		t.Errorf("review %s", r.Status)
	}
}

// A poll held by the rate limit fails quietly (the client logged the pause once, when it began) and is tried again.
func TestPollHeldByARateLimit(t *testing.T) {
	u, _, _ := testUpdater(t, "v1.0.0")
	d := u.d
	d.GH = ghtest.PausedClient("me", time.Now().Add(time.Hour))
	d.Cfg = config.Config{}
	if poll(d) {
		t.Error("a poll held by the rate limit said GitHub answered")
	}
	_, err := requested(d)
	var rl *gh.RateLimitError
	if !errors.As(err, &rl) {
		t.Errorf("requested = %v, want a RateLimitError", err)
	}
}

// One poll queues at most maxQueuedPerPoll reviews on its own, the most recently updated first; the rest aren't
// recorded, so the next polls queue them.
func TestQueueRequestedCap(t *testing.T) {
	u, st, _ := testUpdater(t, "v1.0.0")
	var buf strings.Builder
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	base := time.Now().Add(-time.Hour)
	var prs []gh.PR
	for n := 1; n <= maxQueuedPerPoll+5; n++ {
		prs = append(prs, gh.PR{Repo: "o/r", Number: n, HeadSHA: "abc", Author: "dev",
			UpdatedAt: base.Add(time.Duration(n) * time.Minute)})
	}
	queued := func() []int {
		active, _ := st.Active()
		var ns []int
		for _, r := range active {
			ns = append(ns, r.Number)
		}
		slices.Sort(ns)
		return ns
	}
	queueRequested(u.d, prs, time.Now())
	got := queued()
	if len(got) != maxQueuedPerPoll || got[0] != 6 {
		t.Fatalf("queued %v, want the %d most recently updated (#6 to #%d)", got, maxQueuedPerPoll, maxQueuedPerPoll+5)
	}
	if !strings.Contains(buf.String(), "the other 5 on the next polls") {
		t.Errorf("log %q: want the deferred count", buf.String())
	}
	queueRequested(u.d, prs, time.Now())
	if got := queued(); len(got) != maxQueuedPerPoll+5 {
		t.Errorf("after the next poll %d are queued, want all %d", len(got), maxQueuedPerPoll+5)
	}
}

// A poll doesn't ask GitHub while its limit holds new work; the background checks wait the same way.
func TestNewWorkWaitsForTheLimit(t *testing.T) {
	u, st, _ := testUpdater(t, "v1.0.0")
	d := u.d
	d.GH = ghtest.PausedClient("me", time.Now().Add(time.Hour))
	if poll(d) {
		t.Error("a poll while paused said GitHub answered")
	}
	if st.Meta("last_poll") != "" {
		t.Error("a poll while paused asked GitHub")
	}
	_, _ = st.Insert(&store.Review{Repo: "o/r", Number: 1, Status: store.AwaitingYou})
	asked := 0
	checkPRs(d, func(string, int) (gh.PR, error) { asked++; return gh.PR{}, nil }, time.Now())
	checkDownstream(d, func(string, int) ([]gh.Thread, error) { asked++; return nil, nil }, time.Now())
	if asked != 0 {
		t.Errorf("the background checks asked GitHub %d times while paused", asked)
	}
}

// The page is started again after a panic, a second later, then two, doubling up to a minute; an error, or the end
// of the daemon, stops it.
func TestServePageRestartsAfterAPanic(t *testing.T) {
	quietPanics(t)
	runs := 0
	var slept []time.Duration
	sleep := func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	servePage(context.Background(), func(ctx context.Context) error {
		if runs++; runs <= 8 {
			panic("page")
		}
		return nil
	}, sleep)
	want := "[1s 2s 4s 8s 16s 32s 1m0s 1m0s]"
	if runs != 9 || fmt.Sprint(slept) != want {
		t.Errorf("ran %d times, slept %v; want 9 runs and %s", runs, slept, want)
	}

	runs = 0
	servePage(context.Background(), func(context.Context) error { runs++; return errors.New("address in use") }, sleep)
	if runs != 1 {
		t.Errorf("an error started the page %d times, want once", runs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runs = 0
	servePage(ctx, func(context.Context) error { runs++; cancel(); panic("page") }, sleep)
	if runs != 1 {
		t.Errorf("after the daemon ended the page started %d times, want once", runs)
	}

	// Each try runs with a context of its own, ended with it.
	var tries []context.Context
	runs = 0
	servePage(context.Background(), func(ctx context.Context) error {
		tries = append(tries, ctx)
		if runs++; runs == 1 {
			panic("page")
		}
		return nil
	}, sleep)
	if len(tries) != 2 || tries[0].Err() == nil {
		t.Error("a try's context wasn't ended with it")
	}
}

// The hourly update check is new work too: it waits while GitHub's limit holds new work.
func TestUpdateCheckWaitsForTheLimit(t *testing.T) {
	u, st, _ := testUpdater(t, "v0.1.0-beta.1")
	u.d.Cfg.UpdateCheck = true
	u.d.GH = ghtest.PausedClient("me", time.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { u.loop(ctx); close(done) }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	<-done
	if c := update.Load(st); !c.Checked.IsZero() {
		t.Errorf("checked for releases at %v while paused", c.Checked)
	}
}
