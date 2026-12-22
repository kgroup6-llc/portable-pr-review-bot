package daemon

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/gh/ghtest"
	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
)

func fairDeps(t *testing.T, channels ...string) (pipeline.Deps, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "reviews.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	d := pipeline.Deps{Store: st}
	for _, c := range channels {
		d.Channels = append(d.Channels, config.Channel{Name: c})
	}
	return d, st
}

func queue(t *testing.T, st *store.Store, channel, repo string, n, size int, source string) {
	t.Helper()
	if _, err := st.Insert(&store.Review{Repo: repo, Number: n, Status: store.Queued, Channel: channel,
		Additions: size, Source: source}); err != nil {
		t.Fatal(err)
	}
}

// claimAll takes reviews one at a time, each finished before the next, as one worker does, and lists them.
func claimAll(t *testing.T, q *fairQueue, d pipeline.Deps) []string {
	t.Helper()
	var got []string
	for {
		r, err := q.claim(d)
		if err != nil {
			t.Fatal(err)
		}
		if r == nil {
			return got
		}
		got = append(got, fmt.Sprintf("%s#%d", r.Repo, r.Number))
		_ = d.Store.Finish(r.ID, store.Done, "done", "", "")
	}
}

// With one channel and one org the queue runs in its own order, as before: what you asked for by hand, then the
// smallest PRs.
func TestFairQueueOneChannelKeepsTheOrder(t *testing.T) {
	d, st := fairDeps(t)
	queue(t, st, "", "acme/api", 1, 300, "auto")
	queue(t, st, "", "acme/api", 2, 10, "auto")
	queue(t, st, "", "acme/web", 3, 900, "manual")
	queue(t, st, "", "acme/web", 4, 50, "auto")
	got := fmt.Sprint(claimAll(t, newFairQueue(), d))
	if want := "[acme/web#3 acme/api#2 acme/web#4 acme/api#1]"; got != want {
		t.Errorf("claimed %s, want %s", got, want)
	}
}

// A burst in one channel doesn't hold up another: the channels take turns, and within a channel the orgs do.
func TestFairQueueTakesTurns(t *testing.T) {
	d, st := fairDeps(t, "team", "ops")
	for n := 1; n <= 4; n++ {
		queue(t, st, "team", "burst/repo", n, 10, "auto") // a burst of small PRs, first in line
	}
	queue(t, st, "ops", "infra/live", 9, 500, "auto")
	got := claimAll(t, newFairQueue(), d)
	if got[1] != "infra/live#9" {
		t.Errorf("claimed %v: the other channel's review waited behind the burst", got)
	}

	d, st = fairDeps(t)
	for n := 1; n <= 3; n++ {
		queue(t, st, "", "one/a", n, 10, "auto")
	}
	queue(t, st, "", "two/b", 7, 100, "auto")
	queue(t, st, "", "two/b", 8, 200, "auto")
	if got := fmt.Sprint(claimAll(t, newFairQueue(), d)); got != "[one/a#1 two/b#7 one/a#2 two/b#8 one/a#3]" {
		t.Errorf("claimed %s, want the two orgs in turn", got)
	}
}

// With several workers, the channel with the fewest reviews running goes first.
func TestFairQueuePrefersTheIdleChannel(t *testing.T) {
	d, st := fairDeps(t, "team", "ops")
	queue(t, st, "team", "burst/repo", 1, 10, "auto")
	queue(t, st, "team", "burst/repo", 2, 10, "auto")
	queue(t, st, "ops", "infra/live", 3, 900, "auto")
	q := newFairQueue()
	first, _ := q.claim(d) // left running
	second, _ := q.claim(d)
	if first == nil || second == nil || first.Channel != "team" || second.Channel != "ops" {
		t.Errorf("claimed %v then %v: with team's review running, ops' goes next", first, second)
	}
}

// What you asked for by hand still goes first, whichever channel it is in.
func TestFairQueueManualFirst(t *testing.T) {
	d, st := fairDeps(t, "team", "ops")
	queue(t, st, "team", "burst/repo", 1, 10, "auto")
	queue(t, st, "ops", "infra/live", 2, 900, "manual")
	if got := claimAll(t, newFairQueue(), d); got[0] != "infra/live#2" {
		t.Errorf("claimed %v, want the one asked for by hand first", got)
	}
}

// A channel whose GitHub identity is waiting out a rate limit keeps its reviews queued, and the others go on; so do
// untagged reviews while the default identity waits.
func TestFairQueueWaitsOutARateLimit(t *testing.T) {
	d, st := fairDeps(t, "team", "ops")
	d.Clients = map[string]*gh.Client{"team": ghtest.PausedClient("team-bot", time.Now().Add(time.Hour))}
	queue(t, st, "team", "burst/repo", 1, 10, "auto")
	queue(t, st, "ops", "infra/live", 2, 10, "auto")
	if got := fmt.Sprint(claimAll(t, newFairQueue(), d)); got != "[infra/live#2]" {
		t.Errorf("claimed %s, want only ops' review while team waits", got)
	}
	d.GH = ghtest.PausedClient("me", time.Now().Add(time.Hour))
	queue(t, st, "", "plain/repo", 3, 10, "auto")
	if r, _ := newFairQueue().claim(d); r != nil {
		t.Errorf("claimed %s#%d while every identity waits", r.Repo, r.Number)
	}
	d.Clients, d.GH = nil, nil
	if got := len(claimAll(t, newFairQueue(), d)); got != 2 {
		t.Errorf("after the limits reset %d reviews ran, want 2", got)
	}
}

// Reviews of channels this instance doesn't run stay for their own instance; untagged ones are anyone's.
func TestFairQueueChannelScope(t *testing.T) {
	d, st := fairDeps(t, "team")
	queue(t, st, "other", "x/y", 1, 10, "auto")
	queue(t, st, "", "x/y", 2, 10, "auto")
	queue(t, st, "team", "x/y", 3, 10, "auto")
	if got := fmt.Sprint(claimAll(t, newFairQueue(), d)); got != "[x/y#2 x/y#3]" {
		t.Errorf("claimed %s", got)
	}
}
