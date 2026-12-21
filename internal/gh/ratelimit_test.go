package gh

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// credentials numbers the test credentials handed out.
var credentials atomic.Int64

// testCredential is a credential for a test's clients, put together at run time and different on every call (a test
// run again with -count included), so clients of different tests or runs never share a rate-limit state.
func testCredential(t *testing.T) string {
	return fmt.Sprintf("credential-of-%s-%d", t.Name(), credentials.Add(1))
}

// fakeGitHub answers each call with the first of its answers, taking it off unless it is the last, and counts the
// calls that reached it.
type fakeGitHub struct {
	answers []answer
	sent    int
	methods []string
}

type answer struct {
	status  int
	headers map[string]string
	body    string
}

func (f *fakeGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	a := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	f.sent++
	f.methods = append(f.methods, req.Method)
	h := http.Header{}
	for k, v := range a.headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), Request: req}, nil
}

// clock is the limiter's time: sleeping moves it on.
type clock struct {
	t      time.Time
	slept  []time.Duration
	cancel bool
}

func (c *clock) now() time.Time { return c.t }
func (c *clock) sleep(ctx context.Context, d time.Duration) error {
	if c.cancel {
		return context.Canceled
	}
	c.slept = append(c.slept, d)
	c.t = c.t.Add(d)
	return nil
}

func limited(answers ...answer) (*rateLimit, *fakeGitHub, *clock) {
	f := &fakeGitHub{answers: answers}
	c := &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	r := newRateLimit(f)
	r.now, r.sleep, r.logf, r.ids = c.now, c.sleep, func(string, ...any) {}, newIdentities()
	return r, f, c
}

// holding is until when r refuses calls of kind, and by what.
func holding(r *rateLimit, kind string) (time.Time, string) {
	st := r.current()
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.holds(kind)
}

func headers(remaining, limit int, reset time.Time, kind string) map[string]string {
	return map[string]string{"X-RateLimit-Remaining": strconv.Itoa(remaining), "X-RateLimit-Limit": strconv.Itoa(limit),
		"X-RateLimit-Reset": strconv.FormatInt(reset.Unix(), 10), "X-RateLimit-Resource": kind}
}

func call(t *testing.T, r *rateLimit, method, path string) (*http.Response, error) {
	t.Helper()
	req, _ := http.NewRequest(method, "https://api.github.com"+path, nil)
	resp, err := r.RoundTrip(req)
	if resp != nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	return resp, err
}

// While plenty is left, every call goes through untouched, and nothing pauses.
func TestRateLimitPlentyLeft(t *testing.T) {
	r, f, c := limited(answer{status: 200, headers: headers(4000, 5000, time.Date(2026, 3, 1, 13, 0, 0, 0, time.UTC), "core")})
	for range 5 {
		if _, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/1"); err != nil {
			t.Fatal(err)
		}
	}
	if f.sent != 5 || len(c.slept) != 0 {
		t.Errorf("sent %d, slept %v; want 5 sent and no wait", f.sent, c.slept)
	}
}

// Below the reserve (a fiftieth or less left), nothing is refused: reads and writes of work under way go through. Only
// new work waits (Paused) until the reset, and only for the REST and GraphQL counts.
func TestRateLimitReserveHoldsOnlyNewWork(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	r, f, c := limited(answer{status: 200, headers: headers(100, 5000, reset, "core")})
	cl := &Client{rl: r}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete, http.MethodGet} {
		if _, err := call(t, r, m, "/repos/o/r/pulls/1"); err != nil {
			t.Fatalf("%s below the reserve: %v", m, err)
		}
	}
	if f.sent != 5 || len(c.slept) != 0 {
		t.Errorf("sent %d of 5, slept %v: the reserve refused or delayed work under way", f.sent, c.slept)
	}
	if until, paused := cl.Paused(); !paused || !until.Equal(reset) {
		t.Errorf("Paused = %v, %v; want new work held until the reset", until, paused)
	}
	if cl.held() != nil {
		t.Errorf("held = %v: the reserve isn't GitHub saying no", cl.held())
	}
	c.t = reset.Add(time.Second)
	if _, paused := cl.Paused(); paused {
		t.Error("still paused after the reset")
	}
}

// With none left, GitHub refuses the calls of that kind until its reset: they fail here at once, nothing sent, and
// the other kinds go on.
func TestRateLimitUsedUpHoldsItsKind(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	r, f, c := limited(answer{status: 200, headers: headers(0, 5000, reset, "core")})
	if _, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/1"); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		_, err := call(t, r, m, "/repos/o/r/pulls/2")
		var rl *RateLimitError
		if !errors.As(err, &rl) || rl.Kind != "core" || !rl.Until.Equal(reset) || !strings.Contains(rl.Error(), "used up") {
			t.Fatalf("a core %s with none left = %v, want a core RateLimitError until the reset", m, err)
		}
	}
	if f.sent != 1 {
		t.Errorf("sent %d calls, want the refused ones not sent", f.sent)
	}
	f.answers = []answer{{status: 200, headers: headers(4900, 5000, reset, "graphql")}}
	if _, err := call(t, r, http.MethodPost, "/graphql"); err != nil {
		t.Errorf("GraphQL was held by core's count: %v", err)
	}
	c.t = reset.Add(time.Second)
	f.answers = []answer{{status: 200, headers: headers(5000, 5000, reset.Add(time.Hour), "core")}}
	if _, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/3"); err != nil {
		t.Errorf("core didn't resume after the reset: %v", err)
	}
}

// A refusal with none left (403 or 429 with X-RateLimit-Remaining: 0) is the count running out, not a secondary limit:
// only its kind waits, until the reset or Retry-After, whichever is later.
func TestRateLimitUsedUpIsNotSecondary(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests} {
		h := headers(0, 5000, reset, "core")
		h["Retry-After"] = "3600" // later than the reset: it wins
		r, _, c := limited(answer{status: status, headers: h})
		_, _ = call(t, r, http.MethodGet, "/repos/o/r")
		if until, by := holding(r, "core"); by != "core" || !until.Equal(c.t.Add(time.Hour)) {
			t.Errorf("%d with none left: core held until %v by %q, want an hour by core", status, until, by)
		}
		if until, _ := holding(r, "graphql"); !until.IsZero() {
			t.Errorf("%d with none left held GraphQL until %v, as a secondary limit would", status, until)
		}
	}
	r, _, c := limited(answer{status: http.StatusTooManyRequests,
		headers: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "90"}})
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if until, by := holding(r, "core"); by != "core" || !until.Equal(c.t.Add(90*time.Second)) {
		t.Errorf("429, none left, Retry-After 90, no reset: held until %v by %q", until, by)
	}
}

// A pause ending within a few seconds is waited out in the call, rather than failing it.
func TestRateLimitShortPauseWaits(t *testing.T) {
	r, f, c := limited(answer{status: 200, headers: headers(0, 30, time.Date(2026, 3, 1, 12, 0, 3, 0, time.UTC), "search")})
	_, _ = call(t, r, http.MethodGet, "/search/issues")
	if _, err := call(t, r, http.MethodGet, "/search/issues"); err != nil {
		t.Fatalf("a 3-second pause failed the call: %v", err)
	}
	if len(c.slept) != 1 || c.slept[0] != 3*time.Second || f.sent != 2 {
		t.Errorf("slept %v, sent %d; want one 3s wait, then the call", c.slept, f.sent)
	}
}

// A secondary limit with Retry-After pauses every kind for that long; a read is sent once more after a short one,
// a write never is.
func TestRateLimitSecondaryRetryAfter(t *testing.T) {
	r, f, c := limited(answer{status: 403, headers: map[string]string{"Retry-After": "2"}, body: `{"message":"slow down"}`},
		answer{status: 200})
	resp, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/1/files")
	if err != nil || resp.StatusCode != 200 || f.sent != 2 || len(c.slept) != 1 || c.slept[0] != 2*time.Second {
		t.Fatalf("a read refused with Retry-After 2: %v, %v, sent %d, slept %v; want it sent again after 2s", resp, err, f.sent, c.slept)
	}

	r, f, _ = limited(answer{status: 429, headers: map[string]string{"Retry-After": "2"}}, answer{status: 200})
	resp, _ = call(t, r, http.MethodPost, "/repos/o/r/pulls/1/reviews")
	if resp.StatusCode != 429 || f.sent != 1 {
		t.Errorf("a refused write was sent %d times (answer %d); want once, the refusal returned", f.sent, resp.StatusCode)
	}

	r, f, c = limited(answer{status: 429, headers: map[string]string{"Retry-After": "120"}})
	resp, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if resp.StatusCode != 429 || f.sent != 1 {
		t.Fatalf("a long Retry-After: answer %d, sent %d; want the 429 returned, not waited out", resp.StatusCode, f.sent)
	}
	var rl *RateLimitError
	for _, path := range []string{"/repos/o/r", "/graphql", "/search/issues"} {
		if _, err := call(t, r, http.MethodGet, path); !errors.As(err, &rl) || rl.Kind != secondaryKind {
			t.Errorf("%s during a secondary pause = %v, want a secondary RateLimitError", path, err)
		}
	}
	if f.sent != 1 {
		t.Errorf("sent %d during the pause, want none", f.sent-1)
	}
	if !strings.Contains(rl.Error(), "secondary rate limit") {
		t.Errorf("message %q", rl.Error())
	}
	c.t = c.t.Add(121 * time.Second)
	f.answers = []answer{{status: 200}}
	if _, err := call(t, r, http.MethodGet, "/repos/o/r"); err != nil {
		t.Errorf("calls didn't resume after Retry-After: %v", err)
	}
}

// A secondary limit that names no time pauses a minute, then twice as long on each repeat up to 15 minutes, and a
// call that goes through starts again from a minute.
func TestRateLimitSecondaryBackoff(t *testing.T) {
	msg := answer{status: 403, body: `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes."}`}
	r, f, c := limited(msg)
	var waits []time.Duration
	for range 6 {
		start := c.t
		_, _ = call(t, r, http.MethodGet, "/repos/o/r")
		until, _ := holding(r, "core")
		waits = append(waits, until.Sub(start))
		c.t = until
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	if fmt.Sprint(waits) != fmt.Sprint(want) {
		t.Errorf("pauses %v, want %v", waits, want)
	}
	f.answers = []answer{{status: 200}, msg}
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	start := c.t
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if until, _ := holding(r, "core"); until.Sub(start) != time.Minute {
		t.Errorf("after a call went through, the next pause was %v, want a minute", until.Sub(start))
	}
	if f.sent != 8 {
		t.Errorf("sent %d", f.sent)
	}
}

// A 403 that is no rate limit (no permission) pauses nothing; a primary limit used up (403, none left) pauses its
// kind until the reset, not every kind.
func TestRateLimitPlainForbidden(t *testing.T) {
	r, f, _ := limited(answer{status: 403, body: `{"message":"Resource not accessible by integration"}`})
	for range 3 {
		if resp, err := call(t, r, http.MethodGet, "/repos/o/r"); err != nil || resp.StatusCode != 403 {
			t.Fatalf("a plain 403 = %v, %v", resp, err)
		}
	}
	if f.sent != 3 {
		t.Errorf("sent %d, want every call: a 403 without a limit pauses nothing", f.sent)
	}

	reset := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	r, _, _ = limited(answer{status: 403, headers: headers(0, 5000, reset, "core"),
		body: `{"message":"API rate limit exceeded for user. (But here's the good news: …)"}`})
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if until, by := holding(r, "core"); !until.Equal(reset) || by != "core" {
		t.Errorf("core paused until %v by %q, want the reset", until, by)
	}
	if until, _ := holding(r, "graphql"); !until.IsZero() {
		t.Errorf("GraphQL paused until %v by core's limit", until)
	}
}

// A reset further off than GitHub's hour is a broken header: the pause is capped.
func TestRateLimitCapsAPause(t *testing.T) {
	r, _, c := limited(answer{status: 200, headers: headers(0, 5000, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), "core")})
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if until, _ := holding(r, "core"); until.Sub(c.t) != maxPause {
		t.Errorf("paused %v, want at most %v", until.Sub(c.t), maxPause)
	}
}

// A call waiting out a short pause ends when its context does.
func TestRateLimitWaitEndsWithTheCall(t *testing.T) {
	r, f, c := limited(answer{status: 200, headers: headers(0, 30, time.Date(2026, 3, 1, 12, 0, 2, 0, time.UTC), "search")})
	_, _ = call(t, r, http.MethodGet, "/search/issues")
	c.cancel = true
	if _, err := call(t, r, http.MethodGet, "/search/issues"); !errors.Is(err, context.Canceled) || f.sent != 1 {
		t.Errorf("err %v, sent %d; want the call's own end, nothing sent", err, f.sent)
	}
}

// A refusal's body is still there in full for the caller after the limiter read the start of it.
func TestRateLimitKeepsTheBody(t *testing.T) {
	body := `{"message":"Must have admin rights to Repository."}` + strings.Repeat(" ", 10000)
	r, _, _ := limited(answer{status: 403, body: body})
	req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r/hooks", nil)
	resp, err := r.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	if string(got) != body {
		t.Errorf("the body came back %d bytes, want %d", len(got), len(body))
	}
}

// Paused says whether new work should wait: the REST or GraphQL count below the reserve or used up, or a secondary
// limit, past a short wait. A search pause doesn't count, nor does a client that hasn't called, or none.
func TestClientPaused(t *testing.T) {
	r, _, c := limited(answer{status: 200, headers: headers(0, 30, time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC), "search")})
	cl := &Client{rl: r}
	if _, paused := cl.Paused(); paused {
		t.Error("a client that hasn't called is paused")
	}
	_, _ = call(t, r, http.MethodGet, "/search/issues")
	if _, paused := cl.Paused(); paused {
		t.Error("a search pause held new reviews")
	}
	reset := time.Date(2026, 3, 1, 12, 20, 0, 0, time.UTC)
	st := r.current()
	st.mu.Lock()
	st.low["graphql"] = reset
	st.mu.Unlock()
	if until, paused := cl.Paused(); !paused || !until.Equal(reset) {
		t.Errorf("Paused = %v, %v; want paused until %v", until, paused, reset)
	}
	c.t = reset.Add(-inlineWait)
	if _, paused := cl.Paused(); paused {
		t.Error("a pause short enough to wait out in the call still held new work")
	}
	var none *Client
	if _, paused := none.Paused(); paused {
		t.Error("a nil client is paused")
	}
	if _, paused := (&Client{}).Paused(); paused {
		t.Error("a client without the limiter is paused")
	}
}

// Every client keeps the limits: the limiter sits under go-gh, so it sees the call as sent. Below the reserve a review
// still reads its PR; with none left, it doesn't try.
func TestClientsKeepTheLimit(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute)
	pr := `{"number":1,"state":"open","head":{"sha":"abc"},"base":{"ref":"main"},"user":{"login":"dev"}}`
	rt := &fakeGitHub{answers: []answer{{status: 200, headers: headers(10, 5000, reset, "core"), body: `{"login":"acme-bot"}`},
		{status: 200, headers: headers(9, 5000, reset, "core"), body: pr},
		{status: 200, headers: headers(0, 5000, reset, "core"), body: pr}}}
	c, err := newClientWith(clientOpts{token: testCredential(t)}, rt)
	if err != nil {
		t.Fatal(err)
	}
	c.rl.logf = func(string, ...any) {}
	if _, paused := c.Paused(); !paused {
		t.Fatal("a client whose GET /user said 10 of 5000 left doesn't hold new work")
	}
	if _, err := c.GetPR("o/r", 1); err != nil {
		t.Errorf("GetPR below the reserve = %v, want it read", err)
	}
	_, _ = c.GetPR("o/r", 1) // answered with none left
	var rl *RateLimitError
	if _, err := c.GetPR("o/r", 1); !errors.As(err, &rl) {
		t.Errorf("GetPR with none left = %v, want a RateLimitError", err)
	}
	if rt.sent != 3 {
		t.Errorf("sent %d calls, want 3 (the last refused here)", rt.sent)
	}
}

// The kind of a call is read from the start of its path, so a repo or owner named "search" or "graphql" is core.
func TestKindOf(t *testing.T) {
	for path, want := range map[string]string{
		"/graphql": "graphql", "/api/graphql": "graphql", "/search/issues": "search", "/api/v3/search/code": "search",
		"/repos/o/r/pulls/1": "core", "/repos/search/graphql": "core", "/repos/o/search/pulls": "core",
		"/repos/graphql/r/graphql": "core", "/orgs/search/repos": "core", "/api/v3/repos/o/search": "core",
	} {
		req, _ := http.NewRequest(http.MethodGet, "https://api.github.com"+path, nil)
		if got := kindOf(req); got != want {
			t.Errorf("kindOf(%s) = %s, want %s", path, got, want)
		}
	}
}

// Clients that act with the same credential share their limits; another credential has its own. The state is kept
// by a hash of the credential, which is never logged.
func TestRateLimitPerIdentity(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	one, two := "token "+strings.Repeat("q", 24), "token "+strings.Repeat("z", 24)
	ids := newIdentities()
	var logged []string
	mk := func(answers ...answer) (*rateLimit, *fakeGitHub) {
		r, f, _ := limited(answers...)
		r.ids, r.now = ids, func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }
		r.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
		return r, f
	}
	send := func(r *rateLimit, credential, method string) error {
		req, _ := http.NewRequest(method, "https://api.github.com/repos/o/r", nil)
		req.Header.Set("Authorization", credential)
		resp, err := r.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	}
	a, _ := mk(answer{status: 200, headers: headers(0, 5000, reset, "core")})
	b, fb := mk(answer{status: 200})
	_ = send(a, one, http.MethodGet)
	if err := send(b, one, http.MethodGet); err == nil || fb.sent != 0 {
		t.Errorf("a second client with the same credential = %v, sent %d: want it held too", err, fb.sent)
	}
	if err := send(b, two, http.MethodGet); err != nil || fb.sent != 1 {
		t.Errorf("another credential = %v, sent %d: want its own limits", err, fb.sent)
	}
	for k := range ids.m {
		if strings.Contains(string(k[:]), "qqqq") {
			t.Error("the state is kept by the credential itself")
		}
	}
	for _, l := range logged {
		if strings.Contains(l, "qqqq") || strings.Contains(l, "zzzz") {
			t.Errorf("logged a credential: %q", l)
		}
	}
	if len(logged) == 0 {
		t.Error("the pause wasn't logged")
	}
}

// Identities with nothing paused are let go once there are many (an App's token changes every hour).
func TestIdentitiesLetGo(t *testing.T) {
	ids := newIdentities()
	old := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	now := old.Add(2 * time.Hour)
	busy := ids.of("busy", old)
	busy.low["core"] = now.Add(time.Hour)
	recent := ids.of("recent", now.Add(-time.Minute))
	for i := range maxIdentities + 10 {
		ids.of(fmt.Sprint("idle-", i), old)
	}
	ids.of("newcomer", now)
	if len(ids.m) > maxIdentities {
		t.Errorf("%d identities kept, want at most %d", len(ids.m), maxIdentities)
	}
	if ids.of("busy", now) != busy {
		t.Error("an identity with a pause under way was let go")
	}
	if ids.of("recent", now) != recent {
		t.Error("an identity used within the hour was let go")
	}
}

// The request search reads page after page until GitHub says there are no more, so a poll across many orgs, or all
// of them, no longer drops the requests past the first 50; a PR that turns up on two pages counts once.
func TestRequestedFromMePages(t *testing.T) {
	node := func(n int) string {
		return fmt.Sprintf(`{"url":"https://github.com/o/r/pull/%d","number":%d,"title":"t","headRefOid":"abc",`+
			`"author":{"login":"dev"},"repository":{"nameWithOwner":"o/r"},"timelineItems":{"nodes":[]}}`, n, n)
	}
	page := func(more bool, cursor string, nums ...int) string {
		var nodes []string
		for _, n := range nums {
			nodes = append(nodes, node(n))
		}
		return fmt.Sprintf(`{"data":{"search":{"issueCount":4,"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}`,
			more, cursor, strings.Join(nodes, ","))
	}
	var afters []string
	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		var answer string
		switch {
		case strings.Contains(string(body), `"after":null`):
			answer = page(true, "c1", 1, 2)
		case strings.Contains(string(body), `"after":"c1"`):
			answer = page(true, "c2", 2, 3)
		case strings.Contains(string(body), `"after":"c2"`):
			answer = page(false, "", 4)
		default:
			t.Fatalf("unexpected query: %s", body)
		}
		if i := strings.Index(string(body), `"after":`); i >= 0 {
			afters = append(afters, string(body[i:min(len(body), i+12)]))
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(answer)), Request: r}, nil
	})
	c, err := newClientWith(clientOpts{token: testCredential(t), login: "me"}, rt)
	if err != nil {
		t.Fatal(err)
	}
	prs, total, err := c.RequestedFromMe(nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, pr := range prs {
		got = append(got, pr.Number)
	}
	if fmt.Sprint(got) != "[1 2 3 4]" || total != 4 || len(afters) != 3 {
		t.Errorf("PRs %v of %d in %d pages; want [1 2 3 4] of 4 in 3", got, total, len(afters))
	}
	// It stops at the page limit, however many GitHub says there are.
	afters = nil
	if prs, _, _ := c.requestedFromMe(nil, 1); len(prs) != 2 || len(afters) != 1 {
		t.Errorf("one page read %d PRs in %d calls", len(prs), len(afters))
	}
}

// syncClock is a clock safe to read from a call under way while the test moves it.
type syncClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *syncClock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *syncClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// A state isn't let go while a call is using it, or soon after: what that call learns on its way back (here a
// secondary limit's ten minutes) holds the next call, though a sweep ran in between. One long unused, with nothing
// paused, is let go.
func TestIdentityInUseOutlivesASweep(t *testing.T) {
	clk := &syncClock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	arrived, answer := make(chan struct{}), make(chan struct{})
	sent := 0
	var sentMu sync.Mutex
	rt := rtFunc(func(req *http.Request) (*http.Response, error) {
		sentMu.Lock()
		sent++
		sentMu.Unlock()
		arrived <- struct{}{}
		<-answer
		return &http.Response{StatusCode: 403, Header: http.Header{"Retry-After": {"600"}}, Body: http.NoBody, Request: req}, nil
	})
	r := newRateLimit(rt)
	r.now, r.logf, r.ids = clk.now, func(string, ...any) {}, newIdentities()
	r.sleep = func(context.Context, time.Duration) error { return nil }
	credential := "token " + strings.Repeat("w", 24)
	send := func() error {
		req, _ := http.NewRequest(http.MethodPost, "https://api.github.com/repos/o/r/pulls/1/reviews", nil)
		req.Header.Set("Authorization", credential)
		resp, err := r.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	}
	done := make(chan error, 1)
	go func() { done <- send() }()
	<-arrived

	stale := clk.now()
	clk.add(2 * time.Hour)
	for i := range maxIdentities { // old, idle identities fill the registry
		r.ids.of(fmt.Sprint("old-", i), stale)
	}
	r.ids.acquire(sha256.Sum256([]byte("newcomer")), clk.now()) // and one more starts a sweep
	if _, kept := r.ids.m[sha256.Sum256([]byte(credential))]; !kept {
		t.Fatal("the sweep let go of a state a call was using")
	}
	if len(r.ids.m) > maxIdentities {
		t.Errorf("%d states after the sweep, want the idle ones let go", len(r.ids.m))
	}
	close(answer)
	<-done
	var rl *RateLimitError
	if err := send(); !errors.As(err, &rl) {
		t.Errorf("the next call = %v, want it held by what the first one learned", err)
	}
	if sent != 1 {
		t.Errorf("sent %d calls, want the second held", sent)
	}
}

// An App installation's limits are kept by the installation, not its token, which renews every hour: a pause and the
// secondary limit's backoff carry over to the new token.
func TestAppIdentityOutlivesItsToken(t *testing.T) {
	r, f, c := limited(answer{status: 403, body: `{"message":"You have exceeded a secondary rate limit"}`})
	r.identity = "app 12 installation 34"
	send := func(token string) error {
		req, _ := http.NewRequest(http.MethodGet, "https://api.github.com/repos/o/r", nil)
		req.Header.Set("Authorization", "token "+token)
		resp, err := r.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		return err
	}
	first, second := strings.Repeat("a", 30), strings.Repeat("b", 30)
	_ = send(first) // a minute's pause, with the next one two
	var rl *RateLimitError
	if err := send(second); !errors.As(err, &rl) || f.sent != 1 {
		t.Fatalf("after the token renewed: %v, sent %d; want the pause kept", err, f.sent)
	}
	c.t = c.t.Add(time.Minute + time.Second)
	start := c.t
	_ = send(second)
	if until, _ := holding(r, "core"); until.Sub(start) != 2*time.Minute {
		t.Errorf("the next pause was %v, want the backoff kept (2m)", until.Sub(start))
	}
}
