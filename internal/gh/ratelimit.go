package gh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/badam1/personal-review-bot/internal/gh/internal/testhook"
)

// GitHub's rate limits, kept per identity: every client that acts with the same credential shares one state, so two
// channels with one token, or a channel whose token is the default login's, see the same pauses. GitHub answers each
// API call with how many calls of its kind (core REST, GraphQL, search) are left and when that count resets.
//
//   - Below the reserve (a fiftieth or less left): no new work starts (a review, a poll, a background check; see
//     Paused) until the reset, so the rest is left for you on the same account and for the work already under way.
//     Nothing is refused for it: a review that has started finishes, and a post that has begun is completed.
//   - Used up (none left): calls of that kind are refused here until the reset, since GitHub would refuse them.
//   - A secondary limit (too many calls at once: 429, or 403 with Retry-After or GitHub's message, while the count
//     isn't used up) pauses every kind for as long as GitHub asks, or for a minute when it doesn't say, doubling on
//     each repeat up to a quarter of an hour.
//
// A call refused here fails at once with a *RateLimitError, unless the pause ends within a few seconds, which it
// waits out. A read refused by GitHub with such a short wait is sent once more; a write never is. The clean-up of a
// failed post is sent whatever the pause (see sendAnyway). While nothing is near a limit, calls go through untouched.
const (
	inlineWait     = 5 * time.Second  // a pause this short is waited out in the call
	secondaryFirst = time.Minute      // GitHub: wait at least a minute when a secondary limit names no time
	secondaryMax   = 15 * time.Minute // the longest a repeated secondary limit pauses
	maxPause       = 65 * time.Minute // a reset further off than GitHub's hour is a broken header, not a reason to stop
	reserveShare   = 50               // below the reserve once remaining <= limit/reserveShare
	secondaryKind  = "secondary"      // the pause a secondary limit puts on every kind of call
	reserveKind    = "reserve"        // a multi-step post refused up front below the reserve (see PostReviewWithReplies)
)

// RateLimitError is a call not sent because GitHub has said no to it for now: its kind's count is used up until its
// reset, or a secondary limit asked to wait.
type RateLimitError struct {
	Kind  string // core, graphql, search, … as GitHub names it, or "secondary"
	Until time.Time
}

func (e *RateLimitError) Error() string {
	switch e.Kind {
	case reserveKind:
		return fmt.Sprintf("GitHub's hourly allowance is nearly used; try again after %s", e.Until.Local().Format("15:04"))
	case secondaryKind:
		return fmt.Sprintf("GitHub asked to slow down (secondary rate limit): calls resume at %s", e.Until.Local().Format("15:04:05"))
	}
	return fmt.Sprintf("GitHub's %s rate limit is used up: calls resume at %s", e.Kind, e.Until.Local().Format("15:04:05"))
}

// limitState is one identity's rate limits.
type limitState struct {
	mu      sync.Mutex
	used    map[string]time.Time // kind, or secondaryKind → GitHub said no: no calls of it before then
	low     map[string]time.Time // kind → below the reserve: no new work of it before then
	backoff time.Duration        // the next secondary pause when GitHub names no time

	// Kept by identities, under its lock: a state is let go only when no call is using it and none has for a while, so
	// what a call learns on its way back is never written into a state nobody reads any more.
	inflight int
	lastUsed time.Time
}

func newLimitState() *limitState {
	return &limitState{used: map[string]time.Time{}, low: map[string]time.Time{}, backoff: secondaryFirst}
}

// holds is until when calls of kind are refused, and by what (kind's own count, or a secondary limit). st.mu is held.
func (st *limitState) holds(kind string) (time.Time, string) {
	until, by := st.used[kind], kind
	if s := st.used[secondaryKind]; s.After(until) {
		until, by = s, secondaryKind
	}
	return until, by
}

// startAfter is until when new work calling kinds should wait: a hold, or the reserve. st.mu is held.
func (st *limitState) startAfter(kinds ...string) time.Time {
	until := st.used[secondaryKind]
	for _, k := range kinds {
		until = later(until, later(st.used[k], st.low[k]))
	}
	return until
}

// idle reports whether nothing is paused any more. st.mu is held.
func (st *limitState) idle(now time.Time) bool {
	for _, m := range []map[string]time.Time{st.used, st.low} {
		for _, t := range m {
			if t.After(now) {
				return false
			}
		}
	}
	return true
}

// identities holds each identity's state, keyed by a hash: of the credential a call carries for a token or the ambient
// login (never the credential itself, which is neither kept nor logged), or of the App and installation for an App,
// whose token changes every hour while its limits stay.
type identities struct {
	mu sync.Mutex
	m  map[[sha256.Size]byte]*limitState
}

// everyone is the identities of this process's clients.
var everyone = newIdentities()

func newIdentities() *identities { return &identities{m: map[[sha256.Size]byte]*limitState{}} }

// maxIdentities is how many states are kept before old ones are let go, and idleFor how long one must have gone
// unused, with no call under way and nothing paused, to be let go.
const (
	maxIdentities = 64
	idleFor       = time.Hour
)

// acquire is the state of the identity keyed key, for a call starting now; release it when the call is done.
func (ids *identities) acquire(key [sha256.Size]byte, now time.Time) *limitState {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	st := ids.m[key]
	if st == nil {
		if len(ids.m) >= maxIdentities {
			ids.sweep(now)
		}
		st = newLimitState()
		ids.m[key] = st
	}
	st.inflight++
	st.lastUsed = now
	return st
}

// release ends a call's use of st.
func (ids *identities) release(st *limitState, now time.Time) {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	st.inflight--
	st.lastUsed = now
}

// sweep lets go of the states no call is using, none has used for idleFor, and with nothing paused. ids.mu is held.
func (ids *identities) sweep(now time.Time) {
	for k, st := range ids.m {
		if st.inflight > 0 || now.Sub(st.lastUsed) < idleFor {
			continue
		}
		st.mu.Lock()
		idle := st.idle(now)
		st.mu.Unlock()
		if idle {
			delete(ids.m, k)
		}
	}
}

// of is the state keyed by credential, looked up and marked used now (for tests and a paused test client).
func (ids *identities) of(credential string, now time.Time) *limitState {
	st := ids.acquire(sha256.Sum256([]byte(credential)), now)
	ids.release(st, now)
	return st
}

type rateLimit struct {
	next     http.RoundTripper
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	logf     func(format string, args ...any)
	ids      *identities
	identity string // an App installation's: its key, in place of the credential, which changes every hour ("": none)

	mu   sync.Mutex
	last *limitState // the identity this client's calls last carried (nil: none yet)
}

func newRateLimit(next http.RoundTripper) *rateLimit {
	return &rateLimit{next: next, now: time.Now, sleep: sleepCtx, logf: log.Printf, ids: everyone}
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

// sendAnywayKey marks a call the limiter sends whatever pause it knows of.
type sendAnywayKey struct{}

// sendAnyway marks the calls made with ctx to be sent whatever pause the limiter knows of: the clean-up of a failed
// post, which would otherwise leave a pending review on GitHub.
func sendAnyway(ctx context.Context) context.Context {
	return context.WithValue(ctx, sendAnywayKey{}, true)
}

// kindOf names the limit a call counts against, as GitHub's X-RateLimit-Resource will: GraphQL, search, or core. The
// path is matched from its start (github.com, or a GitHub Enterprise server's /api/v3 and /api/graphql), so an owner
// or repo named "search" or "graphql" is still core.
func kindOf(req *http.Request) string {
	p := req.URL.Path
	switch {
	case p == "/graphql" || p == "/api/graphql":
		return "graphql"
	case strings.HasPrefix(strings.TrimPrefix(p, "/api/v3"), "/search/"):
		return "search"
	}
	return "core"
}

// key is what the identity req acts as is kept by: the App installation, or a hash of the credential req carries.
func (r *rateLimit) key(req *http.Request) [sha256.Size]byte {
	if r.identity != "" {
		return sha256.Sum256([]byte("app\x00" + r.identity))
	}
	return sha256.Sum256([]byte(req.Header.Get("Authorization")))
}

// state is the identity req acts as, which becomes this client's, held for the call: release it when it is done.
func (r *rateLimit) state(req *http.Request) *limitState {
	st := r.ids.acquire(r.key(req), r.now())
	r.mu.Lock()
	r.last = st
	r.mu.Unlock()
	return st
}

// current is the identity this client last acted as (nil: it hasn't called yet).
func (r *rateLimit) current() *limitState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

func (r *rateLimit) RoundTrip(req *http.Request) (*http.Response, error) {
	kind := kindOf(req)
	st := r.state(req)
	defer func() { r.ids.release(st, r.now()) }()
	if anyway, _ := req.Context().Value(sendAnywayKey{}).(bool); !anyway {
		st.mu.Lock()
		until, by := st.holds(kind)
		st.mu.Unlock()
		if wait := until.Sub(r.now()); wait > 0 {
			if wait > inlineWait {
				return nil, &RateLimitError{Kind: by, Until: until}
			}
			if err := r.sleep(req.Context(), wait); err != nil {
				return nil, err
			}
		}
	}
	resp, err := r.next.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	again := r.observe(st, kind, resp)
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
		r.observe(st, kind, resp)
	}
	return resp, err
}

// observe reads GitHub's rate-limit headers off an answer and records what they say. It returns how long GitHub asked
// to wait before the call could go again (0 when it didn't refuse it), for RoundTrip to decide whether to resend a read.
func (r *rateLimit) observe(st *limitState, kind string, resp *http.Response) time.Duration {
	h := resp.Header
	if k := h.Get("X-RateLimit-Resource"); k != "" {
		kind = k
	}
	remaining, hasRemaining := headerInt(h, "X-RateLimit-Remaining")
	limit, _ := headerInt(h, "X-RateLimit-Limit")
	resetAt, hasReset := headerInt(h, "X-RateLimit-Reset")
	now := r.now()
	refused := resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests
	retryAfter := parseRetryAfter(h.Get("Retry-After"), now)
	usedUp := hasRemaining && remaining == 0
	// A refusal with none left is the count running out, whatever its status; only otherwise is it a secondary limit.
	secondary := refused && !usedUp && (retryAfter > 0 || resp.StatusCode == http.StatusTooManyRequests || secondaryMessage(resp))

	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case usedUp:
		until := now.Add(secondaryFirst) // no reset named: try again in a minute
		if hasReset {
			until = time.Unix(resetAt, 0)
		}
		if retryAfter > 0 {
			until = later(until, now.Add(retryAfter))
		}
		until = r.pause(st.used, kind, until, now, "")
		if refused {
			return until.Sub(now)
		}
		return 0
	case hasRemaining && hasReset && remaining <= limit/reserveShare:
		r.pause(st.low, kind, time.Unix(resetAt, 0), now, fmt.Sprintf("%d of %d left", remaining, limit))
	}
	switch {
	case secondary && retryAfter > 0:
		r.pause(st.used, secondaryKind, now.Add(retryAfter), now, "")
		return retryAfter
	case secondary:
		wait := st.backoff
		st.backoff = min(2*st.backoff, secondaryMax)
		r.pause(st.used, secondaryKind, now.Add(wait), now, "")
		return wait
	case resp.StatusCode < 400:
		st.backoff = secondaryFirst
	}
	return 0
}

// pause records in m that kind is paused until then (never past maxPause), and logs it when a pause begins: as the
// reserve when left says how much is left, else as a hold. It returns the pause as recorded. st.mu is held.
func (r *rateLimit) pause(m map[string]time.Time, kind string, until, now time.Time, left string) time.Time {
	if limit := now.Add(maxPause); until.After(limit) {
		until = limit
	}
	prev := m[kind]
	if !until.After(prev) {
		return prev
	}
	m[kind] = until
	switch {
	case prev.After(now): // a pause under way, made longer: logged when it began
	case left != "":
		r.logf("GitHub's %s rate limit is below the reserve (%s): no new reviews, polls or background checks until %s; "+
			"work under way goes on", kind, left, until.Local().Format("15:04:05"))
	default:
		r.logf("%s", (&RateLimitError{Kind: kind, Until: until}).Error())
	}
	return until
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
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

// Paused reports whether new work that calls GitHub as this client (a review to start, a poll, a background check)
// should wait, and until when: its REST or GraphQL count is below the reserve or used up, or a secondary limit asked
// to wait, for longer than a call would wait it out. Work already under way is never held by the reserve. A nil
// client, or one that hasn't called GitHub yet, is never paused.
func (c *Client) Paused() (time.Time, bool) {
	if c == nil || c.rl == nil {
		return time.Time{}, false
	}
	st := c.rl.current()
	if st == nil {
		return time.Time{}, false
	}
	st.mu.Lock()
	until := st.startAfter("core", "graphql")
	st.mu.Unlock()
	return until, until.Sub(c.rl.now()) > inlineWait
}

// held is the pause GitHub has put on this client's REST or GraphQL calls (a count used up, or a secondary limit),
// when it lasts longer than a call waits out; nil when there is none. The reserve doesn't count: it holds only new work.
func (c *Client) held() *RateLimitError {
	if c == nil || c.rl == nil {
		return nil
	}
	st := c.rl.current()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	now := c.rl.now()
	for _, kind := range []string{"core", "graphql"} {
		if until, by := st.holds(kind); until.Sub(now) > inlineWait {
			return &RateLimitError{Kind: by, Until: until}
		}
	}
	return nil
}

// pausedClient is a client whose calls GitHub has refused until until, as if it had answered that none are left, for
// tests of what waits on a limit (see internal/gh/ghtest). It never reaches GitHub, and its state is its own.
func pausedClient(login string, until time.Time) *Client {
	c, err := newClientWith(clientOpts{token: pausedAuth, login: login}, roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("a paused test client sends nothing")
	}))
	if err != nil {
		panic(err) // no call is made: only a broken go-gh option could fail it
	}
	c.rl.logf, c.rl.ids = func(string, ...any) {}, newIdentities()
	st := c.rl.ids.of(authHeader(pausedAuth), c.rl.now())
	for _, kind := range []string{"core", "graphql", "search"} {
		st.used[kind] = until
	}
	c.rl.last = st
	return c
}

func init() {
	testhook.PausedClient = func(login string, until time.Time) any { return pausedClient(login, until) }
}

// authHeader is the Authorization header go-gh sends with a token, which the limiter keys an identity by.
func authHeader(token string) string { return "token " + token }

// pausedAuth stands in for the credential of a paused test client, which sends nothing.
const pausedAuth = "placeholder"

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
