package daemon

import (
	"strings"
	"sync"

	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
)

// fairQueue picks the queued review a worker takes next. One queue and one pool of workers serve every channel, and
// the queue's own order (what you asked for by hand first, then the smallest PRs) let a burst of PRs in one channel, or
// one org, hold up all the others until it had run. So among the reviews this instance may take it prefers, in turn:
// what you asked for by hand; the channel with the fewest reviews running, then the one served longest ago; within
// it, the org likewise; then the queue's own order. With one channel and one org that is the queue's order, as before.
// A review whose GitHub identity is waiting out a rate limit stays queued until the limit resets (see Claimable).
type fairQueue struct {
	mu   sync.Mutex
	seq  uint64
	last map[string]uint64 // channel, or channel and org → when it was last served (0: not since the start)
}

func newFairQueue() *fairQueue { return &fairQueue{last: map[string]uint64{}} }

// claim takes the next review fairly, and returns it running (nil when there is none to take).
func (f *fairQueue) claim(d pipeline.Deps) (*store.Review, error) {
	names, untagged := d.Claimable()
	if len(names) == 0 && !untagged {
		return nil, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	active, err := d.Store.Active()
	if err != nil {
		return nil, err
	}
	var queued, running []store.Review
	for _, r := range active {
		switch {
		case r.Status == store.Running:
			running = append(running, r)
		case r.Status == store.Queued && claimable(r.Channel, names, untagged):
			queued = append(queued, r)
		}
	}
	// Another worker or instance may take the one picked first; then the next in line is tried.
	for len(queued) > 0 {
		i := f.pick(queued, running)
		r, err := d.Store.Claim(queued[i].ID)
		if err != nil || r != nil {
			if r != nil {
				f.seq++
				f.last[chanKey(*r)], f.last[orgKey(*r)] = f.seq, f.seq
			}
			return r, err
		}
		queued = append(queued[:i], queued[i+1:]...)
	}
	return nil, nil
}

// claimable says whether a review of channel is this instance's to run now: untagged ones while the default identity
// may call GitHub, and those of the channels named.
func claimable(channel string, names []string, untagged bool) bool {
	if channel == "" {
		return untagged
	}
	for _, n := range names {
		if n == channel {
			return true
		}
	}
	return false
}

// pick is the index in queued (the queue's own order) of the review to take next, given the reviews running.
func (f *fairQueue) pick(queued, running []store.Review) int {
	load := map[string]int{}
	for _, r := range running {
		load[chanKey(r)]++
		load[orgKey(r)]++
	}
	rank := func(r store.Review) [5]uint64 {
		manual := uint64(1)
		if r.Source == "manual" {
			manual = 0
		}
		return [5]uint64{manual, uint64(load[chanKey(r)]), f.last[chanKey(r)], uint64(load[orgKey(r)]), f.last[orgKey(r)]}
	}
	best := 0
	for i := 1; i < len(queued); i++ {
		if less(rank(queued[i]), rank(queued[best])) {
			best = i
		}
	}
	return best
}

func less(a, b [5]uint64) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false // equal: the earlier in the queue's order stays first
}

func chanKey(r store.Review) string { return "c\x00" + r.Channel }

func orgKey(r store.Review) string {
	org, _, _ := strings.Cut(r.Repo, "/")
	return "o\x00" + r.Channel + "\x00" + strings.ToLower(org)
}
