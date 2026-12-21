package gh

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GitHub's rate limits, kept by every client. GitHub answers each API call with how many calls of its kind (core REST,
// GraphQL, search) are left and when that count resets. Once a fiftieth or less is left, the client stops calling for
// that kind until the reset, leaving the rest to you on the same account and sending nothing GitHub would refuse. A
// secondary limit (too many calls at once: 429, or 403 with Retry-After or GitHub's message) pauses every kind for as
// long as GitHub asks, or for a minute when it doesn't say, doubling on each repeat up to a quarter of an hour. A call
// made while its kind is paused fails at once with a *RateLimitError, unless the pause ends within a few seconds, which
// it waits out; a read a secondary limit refused with such a short Retry-After is sent once more. While nothing is near
// a limit, calls go through untouched.
const (
	inlineWait     = 5 * time.Second  // a pause this short is waited out in the call
	secondaryFirst = time.Minute      // GitHub: wait at least a minute when a secondary limit names no time
	secondaryMax   = 15 * time.Minute // the longest a repeated secondary limit pauses
	maxPause       = 65 * time.Minute // a reset further off than GitHub's hour is a broken header, not a reason to stop
	reserveShare   = 50               // pause once remaining <= limit/reserveShare
	allKinds       = "secondary"      // the pause a secondary limit puts on every kind of call
)

// RateLimitError is a call not sent because GitHub's rate limit for its kind is used up, or a secondary limit asked to
// wait, until Until.
type RateLimitError struct {
	Kind  string // core, graphql, search, … as GitHub names it, or "secondary"
	Until time.Time
}

func (e *RateLimitError) Error() string {
	what := "GitHub's " + e.Kind + " rate limit is used up"
	if e.Kind == allKinds {
		what = "GitHub asked to slow down (secondary rate limit)"
	}
	return fmt.Sprintf("%s: calls resume at %s", what, e.Until.Local().Format("15:04:05"))
}

type rateLimit struct {
	next  http.RoundTripper
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
	logf  func(format string, args ...any)

	mu      sync.Mutex
	until   map[string]time.Time // kind → no calls of it before then
	backoff time.Duration        // the next secondary pause when GitHub names no time
}

func newRateLimit(next http.RoundTripper) *rateLimit {
	return &rateLimit{next: next, now: time.Now, sleep: sleepCtx, logf: log.Printf, until: map[string]time.Time{},
		backoff: secondaryFirst}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// kindOf names the limit a call counts against, as GitHub's X-RateLimit-Resource will: GraphQL, search, or core.
func kindOf(req *http.Request) string {
	switch p := req.URL.Path; {
	case strings.HasSuffix(p, "/graphql"):
		return "graphql"
	case strings.Contains(p, "/search/"):
		return "search"
	}
	return "core"
}

// pausedUntil is when calls of kind may go again, and which pause holds them (kind's own, or a secondary limit's).
func (r *rateLimit) pausedUntil(kind string) (time.Time, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	until, by := r.until[kind], kind
	if all := r.until[allKinds]; all.After(until) {
		until, by = all, allKinds
	}
	return until, by
}

func (r *rateLimit) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := kindOf(req)
	if until, by := r.pausedUntil(kind); until.After(r.now()) {
		wait := until.Sub(r.now())
		if wait > inlineWait {
			return nil, &RateLimitError{Kind: by, Until: until}
		}
		if err := r.sleep(req.Context(), wait); err != nil {
			return nil, err
		}
	}
	resp, err := r.next.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	again := r.observe(kind, resp)
	if again <= 0 || again > inlineWait || (req.Method != http.MethodGet && req.Method != http.MethodHead) {
		return resp, nil // a write is never sent twice: the first may have done its work
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if err := r.sleep(req.Context(), again); err != nil {
		return nil, err
	}
	resp, err = r.next.RoundTrip(req)
	if err == nil {
		r.observe(kind, resp)
	}
	return resp, err
}

// observe reads GitHub's rate-limit headers off an answer and pauses what they say to pause. It returns how long a
// secondary limit asked to wait (0 when none did), for RoundTrip to decide whether to send a read again.
func (r *rateLimit) observe(kind string, resp *http.Response) time.Duration {
	h := resp.Header
	if k := h.Get("X-RateLimit-Resource"); k != "" {
		kind = k
	}
	remaining, hasRemaining := headerInt(h, "X-RateLimit-Remaining")
	limit, _ := headerInt(h, "X-RateLimit-Limit")
	resetAt, hasReset := headerInt(h, "X-RateLimit-Reset")
	reset := time.Unix(resetAt, 0)
	now := r.now()
	refused := resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests
	retryAfter := parseRetryAfter(h.Get("Retry-After"), now)
	secondary := refused && (retryAfter > 0 || resp.StatusCode == http.StatusTooManyRequests ||
		(!(hasRemaining && remaining == 0) && secondaryMessage(resp)))

	r.mu.Lock()
	defer r.mu.Unlock()
	if hasRemaining && hasReset && remaining <= limit/reserveShare {
		r.pause(kind, reset, now)
	}
	switch {
	case secondary && retryAfter > 0:
		r.pause(allKinds, now.Add(retryAfter), now)
		return retryAfter
	case secondary:
		wait := r.backoff
		r.backoff = min(2*r.backoff, secondaryMax)
		r.pause(allKinds, now.Add(wait), now)
		return wait
	case resp.StatusCode < 400:
		r.backoff = secondaryFirst
	}
	return 0
}

// pause holds calls of kind until then (never past maxPause), and logs it when a pause begins. r.mu is held.
func (r *rateLimit) pause(kind string, until, now time.Time) {
	if limit := now.Add(maxPause); until.After(limit) {
		until = limit
	}
	prev := r.until[kind]
	if !until.After(prev) {
		return
	}
	r.until[kind] = until
	if !prev.After(now) {
		r.logf("%s", (&RateLimitError{Kind: kind, Until: until}).Error())
	}
}

// headerInt reads an integer header.
func headerInt(h http.Header, name string) (int64, bool) {
	v, err := strconv.ParseInt(strings.TrimSpace(h.Get(name)), 10, 64)
	return v, err == nil
}

// parseRetryAfter reads Retry-After as seconds or as an HTTP date; 0 when absent or already past.
func parseRetryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.ParseInt(v, 10, 64); err == nil {
		return max(0, time.Duration(s)*time.Second)
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(0, t.Sub(now))
	}
	return 0
}

// secondaryMessage reports whether a refusal's body is GitHub's secondary-rate-limit message. It reads at most the
// first 4 KiB and puts them back, so the caller still reads the whole body.
func secondaryMessage(resp *http.Response) bool {
	if resp.Body == nil || resp.Body == http.NoBody {
		return false
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	return bytes.Contains(bytes.ToLower(head), []byte("secondary rate limit"))
}

// Paused reports whether the calls a review makes (REST and GraphQL) are held by a rate limit for longer than a call
// would wait it out, and until when. A nil client is never paused.
func (c *Client) Paused() (time.Time, bool) {
	if c == nil || c.rl == nil {
		return time.Time{}, false
	}
	core, _ := c.rl.pausedUntil("core")
	gql, _ := c.rl.pausedUntil("graphql")
	until := core
	if gql.After(until) {
		until = gql
	}
	return until, until.Sub(c.rl.now()) > inlineWait
}

// PausedClient is a client whose calls are held by a rate limit until until, as if GitHub had answered that none are
// left: for tests of what waits on a limit. It never reaches GitHub.
func PausedClient(login string, until time.Time) *Client {
	c, err := newClientWith(clientOpts{token: pausedAuth, login: login}, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("a paused test client sends nothing")
	}))
	if err != nil {
		panic(err) // no call is made: only a broken go-gh option could fail it
	}
	c.rl.logf = func(string, ...any) {}
	c.rl.mu.Lock()
	for _, kind := range []string{"core", "graphql", "search"} {
		c.rl.pause(kind, until, c.rl.now())
	}
	c.rl.mu.Unlock()
	return c
}

// pausedAuth stands in for the credential of a paused test client, which sends nothing.
const pausedAuth = "placeholder"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
