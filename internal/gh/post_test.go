package gh

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// postGitHub plays GitHub for PostReviewWithReplies: each step answers as told, and every call that reached it is
// recorded, so a test can say what was sent, and that no write went twice.
type postGitHub struct {
	start, reply, submit answer   // the pending review, a GraphQL reply, the submit
	deletes              []answer // the clean-up's answers, in turn
	calls                []string
}

func (g *postGitHub) RoundTrip(req *http.Request) (*http.Response, error) {
	call := req.Method + " " + req.URL.Path
	g.calls = append(g.calls, call)
	var a answer
	switch {
	case call == "POST /repos/o/r/pulls/1/reviews":
		a = g.start
	case call == "POST /graphql":
		a = g.reply
	case call == "POST /repos/o/r/pulls/1/reviews/77/events":
		a = g.submit
	case call == "DELETE /repos/o/r/pulls/1/reviews/77":
		a = answer{status: http.StatusNoContent}
		if len(g.deletes) > 0 {
			a, g.deletes = g.deletes[0], g.deletes[1:]
		}
	default:
		return nil, fmt.Errorf("unexpected call %s", call)
	}
	h := http.Header{"Content-Type": {"application/json"}}
	for k, v := range a.headers {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body)), Request: req}, nil
}

// count is how many times call was sent.
func (g *postGitHub) count(call string) int {
	n := 0
	for _, c := range g.calls {
		if c == call {
			n++
		}
	}
	return n
}

// onceEach fails if a write other than the clean-up's one retry went twice.
func (g *postGitHub) onceEach(t *testing.T) {
	t.Helper()
	seen := map[string]int{}
	for _, c := range g.calls {
		if seen[c]++; seen[c] > 1 && !strings.HasPrefix(c, "DELETE ") && c != "POST /graphql" {
			t.Errorf("%s was sent %d times", c, seen[c])
		}
	}
}

var (
	started   = answer{status: 200, body: `{"id":77,"node_id":"PRR_77"}`}
	replied   = answer{status: 200, body: `{"data":{"addPullRequestReviewThreadReply":{"comment":{"id":"C_1"}}}}`}
	submitted = answer{status: 200, body: `{"html_url":"https://github.com/o/r/pull/1#pullrequestreview-77"}`}
)

// postClient is a client over g with the test's clock and its own rate-limit state; logs go to logged.
func postClient(t *testing.T, g *postGitHub) (*Client, *clock, *[]string) {
	c, clk, logged, _ := postClientAs(t, g)
	return c, clk, logged
}

// postClientAs is postClient, also saying the client's credential.
func postClientAs(t *testing.T, g *postGitHub) (*Client, *clock, *[]string, string) {
	t.Helper()
	credential := testCredential(t)
	c, err := newClientWith(clientOpts{token: credential, login: "bot"}, g)
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	var logged []string
	c.rl.now, c.rl.sleep, c.rl.ids = clk.now, clk.sleep, newIdentities()
	c.rl.logf = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	return c, clk, &logged, credential
}

func post(c *Client) (string, error) {
	return c.PostReviewWithReplies("o/r", 1, "abc", "COMMENT", "review", []Comment{{Path: "a.go", Line: 1, Side: "RIGHT", Body: "x"}},
		[]Reply{{ThreadID: "T_1", Body: "still open"}})
}

func limits(remaining, limit int, reset time.Time) map[string]string {
	return headers(remaining, limit, reset, "core")
}

// A post that began below the reserve is completed: the reserve holds only new work, never a post under way.
func TestPostBelowTheReserveIsCompleted(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	g := &postGitHub{start: answer{status: 200, headers: limits(50, 5000, reset), body: started.body},
		reply: replied, submit: answer{status: 200, headers: limits(48, 5000, reset), body: submitted.body}}
	c, _, _ := postClient(t, g)
	url, err := post(c)
	if err != nil || !strings.HasSuffix(url, "pullrequestreview-77") {
		t.Fatalf("post = %q, %v", url, err)
	}
	if g.count("POST /repos/o/r/pulls/1/reviews/77/events") != 1 || g.count("DELETE /repos/o/r/pulls/1/reviews/77") != 0 {
		t.Errorf("calls %v: want the review submitted, nothing deleted", g.calls)
	}
	if _, paused := c.Paused(); !paused {
		t.Error("below the reserve, new work isn't held")
	}
	g.onceEach(t)
}

// With none left mid-post, GitHub would refuse the submit, so it isn't sent; the pending review is deleted all the
// same, so nothing is left behind.
func TestPostUsedUpMidwayIsCleanedUp(t *testing.T) {
	reset := time.Date(2026, 3, 1, 12, 40, 0, 0, time.UTC)
	g := &postGitHub{start: answer{status: 200, headers: limits(0, 5000, reset), body: started.body}, reply: replied,
		submit: submitted}
	c, _, _ := postClient(t, g)
	_, err := post(c)
	var rl *RateLimitError
	if !errors.As(err, &rl) || rl.Kind != "core" {
		t.Fatalf("post = %v, want the submit's RateLimitError", err)
	}
	if g.count("POST /repos/o/r/pulls/1/reviews/77/events") != 0 || g.count("DELETE /repos/o/r/pulls/1/reviews/77") != 1 {
		t.Errorf("calls %v: want no submit, and the pending review deleted", g.calls)
	}
	g.onceEach(t)
}

// A secondary limit on a reply ends the post, and the pending review is deleted though every call is paused.
func TestPostSecondaryMidwayIsCleanedUp(t *testing.T) {
	g := &postGitHub{start: started, reply: answer{status: 429, headers: map[string]string{"Retry-After": "30"},
		body: `{"message":"You have exceeded a secondary rate limit"}`}, submit: submitted}
	c, _, _ := postClient(t, g)
	if _, err := post(c); err == nil {
		t.Fatal("a post whose reply was refused succeeded")
	}
	if g.count("POST /graphql") != 1 || g.count("DELETE /repos/o/r/pulls/1/reviews/77") != 1 ||
		g.count("POST /repos/o/r/pulls/1/reviews/77/events") != 0 {
		t.Errorf("calls %v: want the reply once, no submit, the pending review deleted", g.calls)
	}
	g.onceEach(t)
}

// The clean-up refused by a rate limit goes once more after Retry-After, at most a minute later.
func TestPostCleanupRetriedOnce(t *testing.T) {
	refused := answer{status: 403, headers: map[string]string{"Retry-After": "2"}, body: `{"message":"secondary rate limit"}`}
	g := &postGitHub{start: started, reply: answer{status: 502, body: `{"message":"bad gateway"}`}, submit: submitted,
		deletes: []answer{refused}}
	c, clk, _ := postClient(t, g)
	if _, err := post(c); err == nil || strings.Contains(err.Error(), "couldn't be deleted") {
		t.Fatalf("post = %v, want the reply's error and the clean-up done", err)
	}
	if g.count("DELETE /repos/o/r/pulls/1/reviews/77") != 2 || fmt.Sprint(clk.slept) != "[2s]" {
		t.Errorf("calls %v, slept %v: want the DELETE again after 2s", g.calls, clk.slept)
	}

	refused.headers["Retry-After"] = "600"
	g = &postGitHub{start: started, reply: answer{status: 502, body: `{}`}, submit: submitted,
		deletes: []answer{refused, refused}}
	c, clk, logged := postClient(t, g)
	_, err := post(c)
	if err == nil || !strings.Contains(err.Error(), "pending review 77") {
		t.Errorf("post = %v, want it to name the pending review left", err)
	}
	if g.count("DELETE /repos/o/r/pulls/1/reviews/77") != 2 || fmt.Sprint(clk.slept) != "[1m0s]" {
		t.Errorf("calls %v, slept %v: want two DELETEs a minute apart (Retry-After capped)", g.calls, clk.slept)
	}
	found := false
	for _, l := range *logged {
		found = found || strings.Contains(l, "o/r#1") && strings.Contains(l, "pending review 77") && strings.Contains(l, "by hand")
	}
	if !found {
		t.Errorf("logged %q: want the PR and the review to delete by hand", *logged)
	}
}

// While GitHub has said no (a count used up, or a secondary limit), a post doesn't start: nothing is sent, so no
// pending review is made into a known pause.
func TestPostDoesNotStartIntoAPause(t *testing.T) {
	for _, kind := range []string{"core", "graphql", secondaryKind} {
		g := &postGitHub{start: started, reply: replied, submit: submitted}
		c, clk, _, credential := postClientAs(t, g)
		st := c.rl.ids.of(authHeader(credential), clk.now())
		st.used[kind] = clk.now().Add(10 * time.Minute)
		c.rl.last = st
		_, err := post(c)
		var rl *RateLimitError
		if !errors.As(err, &rl) || !strings.Contains(err.Error(), "not started") {
			t.Errorf("%s: post = %v, want it refused up front", kind, err)
		}
		if len(g.calls) != 0 {
			t.Errorf("%s: sent %v", kind, g.calls)
		}
	}
	// The reserve alone doesn't stop it: a post is part of a review under way.
	g := &postGitHub{start: started, reply: replied, submit: submitted}
	c, clk, _, credential := postClientAs(t, g)
	st := c.rl.ids.of(authHeader(credential), clk.now())
	st.low["core"] = clk.now().Add(10 * time.Minute)
	c.rl.last = st
	if _, err := post(c); err != nil {
		t.Errorf("below the reserve: post = %v, want it posted", err)
	}
}

// A missing pending review (already gone) is no failure of the clean-up.
func TestPostCleanupOfAGoneReview(t *testing.T) {
	g := &postGitHub{start: started, reply: answer{status: 502, body: `{}`}, submit: submitted,
		deletes: []answer{{status: 404, body: `{"message":"Not Found"}`}}}
	c, _, logged := postClient(t, g)
	if _, err := post(c); err == nil || strings.Contains(err.Error(), "couldn't be deleted") {
		t.Errorf("post = %v", err)
	}
	if len(*logged) != 0 {
		t.Errorf("logged %q", *logged)
	}
}
