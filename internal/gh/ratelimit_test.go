package gh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// placeholder stands in for a token: the fake GitHub doesn't read it.
const placeholder = "placeholder"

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
	r.now, r.sleep, r.logf = c.now, c.sleep, func(string, ...any) {}
	return r, f, c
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

// Once a fiftieth or less of a kind is left, calls of that kind stop until the reset (failing at once, nothing sent),
// and other kinds go on.
func TestRateLimitLowPausesItsKind(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	r, f, c := limited(answer{status: 200, headers: headers(100, 5000, reset, "core")})
	if _, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/1"); err != nil {
		t.Fatal(err)
	}
	_, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/2")
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.Kind != "core" || !rl.Until.Equal(reset) {
		t.Fatalf("a core call while core is low = %v, want a core RateLimitError until the reset", err)
	}
	if f.sent != 1 {
		t.Errorf("sent %d calls, want the paused one not sent", f.sent)
	}
	f.answers = []answer{{status: 200, headers: headers(4900, 5000, reset, "graphql")}}
	if _, err := call(t, r, http.MethodPost, "/graphql"); err != nil {
		t.Errorf("GraphQL was held by core's limit: %v", err)
	}
	c.t = reset.Add(time.Second)
	f.answers = []answer{{status: 200, headers: headers(5000, 5000, reset.Add(time.Hour), "core")}}
	if _, err := call(t, r, http.MethodGet, "/repos/o/r/pulls/3"); err != nil {
		t.Errorf("core didn't resume after the reset: %v", err)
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
		if _, err := call(t, r, http.MethodGet, path); !errors.As(err, &rl) || rl.Kind != allKinds {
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
		until, _ := r.pausedUntil("core")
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
	if until, _ := r.pausedUntil("core"); until.Sub(start) != time.Minute {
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
	if until, by := r.pausedUntil("core"); !until.Equal(reset) || by != "core" {
		t.Errorf("core paused until %v by %q, want the reset", until, by)
	}
	if until, _ := r.pausedUntil("graphql"); !until.IsZero() {
		t.Errorf("GraphQL paused until %v by core's limit", until)
	}
}

// A reset further off than GitHub's hour is a broken header: the pause is capped.
func TestRateLimitCapsAPause(t *testing.T) {
	r, _, c := limited(answer{status: 200, headers: headers(0, 5000, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), "core")})
	_, _ = call(t, r, http.MethodGet, "/repos/o/r")
	if until, _ := r.pausedUntil("core"); until.Sub(c.t) != maxPause {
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

// Paused says whether a review's calls (REST, GraphQL) are held past a short wait; a search pause doesn't count, and
// a client built without the limiter, or none, is never paused.
func TestClientPaused(t *testing.T) {
	r, _, c := limited(answer{status: 200, headers: headers(0, 30, time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC), "search")})
	cl := &Client{rl: r}
	_, _ = call(t, r, http.MethodGet, "/search/issues")
	if _, paused := cl.Paused(); paused {
		t.Error("a search pause held a review's calls")
	}
	reset := time.Date(2026, 3, 1, 12, 20, 0, 0, time.UTC)
	r.mu.Lock()
	r.pause("graphql", reset, c.t)
	r.mu.Unlock()
	if until, paused := cl.Paused(); !paused || !until.Equal(reset) {
		t.Errorf("Paused = %v, %v; want paused until %v", until, paused, reset)
	}
	c.t = reset.Add(-inlineWait)
	if _, paused := cl.Paused(); paused {
		t.Error("a pause short enough to wait out in the call still held the review")
	}
	var none *Client
	if _, paused := none.Paused(); paused {
		t.Error("a nil client is paused")
	}
	if _, paused := (&Client{}).Paused(); paused {
		t.Error("a client without the limiter is paused")
	}
}

// Every client keeps the limits: the limiter sits under go-gh, so it sees the call as sent, token and all.
func TestClientsKeepTheLimit(t *testing.T) {
	reset := time.Now().Add(30 * time.Minute)
	rt := &fakeGitHub{answers: []answer{{status: 200, headers: headers(10, 5000, reset, "core"),
		body: `{"login":"acme-bot"}`}}}
	c, err := newClientWith(clientOpts{token: placeholder}, rt)
	if err != nil {
		t.Fatal(err)
	}
	if _, paused := c.Paused(); !paused {
		t.Fatal("a client whose GET /user said 10 of 5000 left isn't paused")
	}
	var rl *RateLimitError
	if _, err := c.GetPR("o/r", 1); !errors.As(err, &rl) {
		t.Errorf("GetPR while paused = %v, want a RateLimitError", err)
	}
	if rt.sent != 1 {
		t.Errorf("sent %d calls, want only GET /user", rt.sent)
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
	c, err := newClientWith(clientOpts{token: placeholder, login: "me"}, rt)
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
