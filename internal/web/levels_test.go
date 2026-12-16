package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
)

// finding adds a finding with the given status to a review.
func (s *site) finding(review int64, agent, severity, title, status string) int64 {
	id, _ := s.st.AddFinding(&store.Finding{ReviewID: review, Agent: agent, Severity: severity, Path: "a.go", Line: 1,
		Title: title, Comment: title + ", in detail", Status: store.Candidate})
	_ = s.st.UpdateFinding(&store.Finding{ID: id, Line: 1, Comment: title + ", in detail", Confidence: 88, Status: status})
	return id
}

// Every review sits on one of the four levels, the pyramid counts them, and each level lists its own.
func TestLevels(t *testing.T) {
	s := newSite(t)
	needs := s.review(1, store.AwaitingYou, "1 need you")
	s.finding(needs, "logic", "high", "Nil map", store.Pending)
	clean := s.review(2, store.AwaitingYou, "no issues: approve?")
	_ = s.st.SetApproval(clean, 80, "Traced the retry loop.")
	_ = s.st.SetRisk(clean, 3, 5)
	held := s.review(3, store.Held, store.HeldOff)
	failed, _ := s.st.Insert(&store.Review{Repo: "acme/infra", Number: 4, Title: "PR 4", Status: store.Running})
	_ = s.st.Finish(failed, store.Failed, "failed", "", "fetch PR: HTTP 502")
	s.review(5, store.Running, "")
	_, _ = s.st.Insert(&store.Review{Repo: "acme/infra", Number: 6, Title: "PR 6", Status: store.Queued})
	bot := s.review(7, store.Done, "approved by the bot: score 80/100, nothing to post")
	s.review(8, store.Done, "you posted 1 and approved")
	s.review(9, store.Done, "superseded by review 99") // a re-review stands for it

	_, page := s.get("/")
	want(t, page, `<b class="n">2</b><span class="lb">Needs you</span>`, `<b class="n">2</b><span class="lb">Stuck</span>`,
		`<b class="n">2</b><span class="lb">In progress</span>`, `<b class="n">2</b><span class="lb">Handled today</span>`,
		"1 held · 1 failed", "1 running · 1 queued", "1 approved on its own",
		`<a class="tier t0 needs on hot" href="/?level=needs" data-level="needs" aria-current="page">`,
		"1 to decide", `<span class="c-score amber">70</span>`, `data-waiting`)
	if strings.Contains(page, "PR 3<") || strings.Contains(page, "PR 7<") {
		t.Error("Needs you lists only what waits for you")
	}

	_, page = s.get("/?level=stuck")
	want(t, page, `<h1 id="list-h">Stuck</h1>`, `<h2 id="held" class="h2">Held back <span class="count need">1</span></h2>`,
		`<h2 id="failed" class="h2">Failed · last 7 days <span class="count">1</span></h2>`, "fetch PR: HTTP 502",
		fmt.Sprintf(`<input type="hidden" name="id" value="%d">`, failed))
	_, page = s.get("/?level=handled")
	want(t, page, "Approved on its own", fmt.Sprintf(`data-id="%d"`, bot), `<span class="dot ok"></span><span>Approved</span>`)
	if strings.Contains(page, "superseded") {
		t.Error("a superseded review is not listed: the re-review stands for it")
	}
	_ = held
}

// With nothing that needs you, the page opens on the most urgent level that has something, then In progress.
func TestFirstLevel(t *testing.T) {
	s := newSite(t)
	_, page := s.get("/")
	want(t, page, `<h1 id="list-h">Needs you</h1>`, "Nothing waiting for you. The bot has it.")
	s.review(1, store.Running, "")
	_, page = s.get("/")
	want(t, page, `<h1 id="list-h">In progress</h1>`)
	s.review(2, store.Held, store.HeldOff)
	_, page = s.get("/")
	want(t, page, `<h1 id="list-h">Stuck</h1>`)
}

// The side panel leads with your move: the findings to tick (design questions unticked), then the buttons, which come
// back to the same PR if refused and go on to the next one when done. It tells the PR's story below.
func TestPanel(t *testing.T) {
	s := newSite(t)
	first := s.review(10, store.Done, "you posted 1")
	id := s.review(10, store.AwaitingYou, "2 need you")
	pending := s.finding(id, "logic", "medium", "Nil map", store.Pending)
	design := s.finding(id, "design", "medium", "The block lives in the page", store.Pending)
	s.finding(id, "security", "low", "Typo", store.AutoPosted)
	_ = first

	_, page := s.get(fmt.Sprintf("/?level=needs&open=%d", id))
	want(t, page, `<h3>Your move</h3>`, "Choose what to post", "1 of 2 ticked", "Send it",
		fmt.Sprintf(`name="f_%d" checked>`, pending), fmt.Sprintf(`name="f_%d">`, design),
		"A design question goes out only if you tick it", "The bot already posted 1 finding on its own.",
		`value="post_approve" data-act="pa">Post 1 &amp; approve</button>`, `value="post" data-act="p">Post 1, don’t approve</button>`,
		`value="approve" data-act="a">Approve without posting</button>`, `value="skip"`, `value="deep"`, `value="ignore"`,
		fmt.Sprintf(`<input type="hidden" name="back" value="/?level=needs&amp;open=%d">`, id),
		`<input type="hidden" name="then" value="/?level=needs&amp;open=next">`,
		"@dev asked you to review", "You posted 1", "Waiting for you", `<details class="fold" open><summary>Timeline`)
	// Enter in a checkbox presses the first working submit button: it has to be one that does nothing.
	if at, first := strings.Index(page, `value="post_approve"`), strings.Index(page, `formmethod="dialog"`); first < 0 || at < first {
		t.Error("the panel's form needs its dialog-method default button before any button that posts")
	}

	rec := s.response(fmt.Sprintf("/?level=needs&open=%d&frag=panel", id))
	if body := rec.Body.String(); rec.Code != http.StatusOK || strings.Contains(body, "<html") || !strings.Contains(body, "data-panel") {
		t.Errorf("the panel alone: %d, %d bytes", rec.Code, len(body))
	}
	if rec := s.response("/?level=needs&open=999&frag=panel"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown review's panel: %d", rec.Code)
	}

	// Nothing ticked and Post: the page refuses and comes back to the same PR, saying why.
	rec = s.post(fmt.Sprintf("/r/%d", id), url.Values{"action": {"post"}, "back": {fmt.Sprintf("/?level=needs&open=%d", id)},
		"then": {"/?level=needs&open=next"}})
	if loc := rec.Header().Get("Location"); loc != fmt.Sprintf("/?level=needs&open=%d&msg=Select+at+least+one+finding+or+reminder+to+post.", id) {
		t.Errorf("refused post: %q", loc)
	}
}

// A decision in the panel goes on to the next PR that needs you; once none is left it leads on to Stuck, the only
// other level that needs a person.
func TestPanelMovesOn(t *testing.T) {
	s := newSite(t)
	var sent []string
	s.srv.send = func(_ *store.Review, event string, _ []store.Finding, _ []pipeline.Reminder) (string, error) {
		sent = append(sent, event)
		return "https://github.com/acme/infra/pull/1#review", nil
	}
	a := s.review(1, store.AwaitingYou, "no issues: approve?")
	b := s.review(2, store.AwaitingYou, "no issues: approve?")
	held := s.review(3, store.Held, store.HeldOff)

	decide := func(id int64) string {
		rec := s.post(fmt.Sprintf("/r/%d", id), url.Values{"action": {"approve"}, "back": {fmt.Sprintf("/?level=needs&open=%d", id)},
			"then": {"/?level=needs&open=next"}})
		return rec.Header().Get("Location")
	}
	loc := decide(b)
	if !strings.HasPrefix(loc, "/?level=needs&open=next&msg=infra%232%3A+approved+by+you.") {
		t.Fatalf("after a decision: %q", loc)
	}
	_, page := s.get(loc)
	want(t, page, fmt.Sprintf(`<div class="sp-in" data-panel data-id="%d"`, a), "infra#2: approved by you.")

	loc = decide(a)
	_, page = s.get(loc)
	want(t, page, `<h1 id="list-h">Stuck</h1>`, fmt.Sprintf(`<div class="sp-in" data-panel data-id="%d" data-state="held"`, held),
		">Start review</button>")
	if len(sent) != 2 || sent[0] != "APPROVE" {
		t.Errorf("sent %v, want two approvals", sent)
	}

	// Starting the held one from its panel goes on with Stuck too.
	rec := s.post(fmt.Sprintf("/r/%d", held), url.Values{"action": {"start"}, "back": {fmt.Sprintf("/?level=stuck&open=%d", held)},
		"then": {"/?level=stuck&open=next"}})
	if loc := rec.Header().Get("Location"); loc != "/?level=stuck&open=next&msg=Started." {
		t.Errorf("start from the panel: %q", loc)
	}
}

// A running review's panel shows its live line and steps, and the steps still to come in its timeline.
func TestPanelRunning(t *testing.T) {
	s := newSite(t)
	id := s.review(7, store.Running, "")
	_ = s.st.SetStage(id, "reviewing (6 reviewers)")
	_, page := s.get(fmt.Sprintf("/?level=progress&open=%d", id))
	want(t, page, "Nothing for you yet", fmt.Sprintf(`class="running" data-id="%d" data-status="running"`, id),
		fmt.Sprintf(`data-steps-for="%d"`, id), `<li class="live">`, "Review · reviewing (6 reviewers)", `<li class="next">`,
		`value="stop"`)
}

// History opens a review beside its list the same way, and its rows still link the review's page.
func TestHistoryPanel(t *testing.T) {
	s := newSite(t)
	id := s.review(4, store.Done, "you approved")
	_, page := s.get(fmt.Sprintf("/history?open=%d", id))
	want(t, page, `<div class="hgrid has-panel">`, fmt.Sprintf(`<div class="sp-in" data-panel data-id="%d" data-state="done"`, id),
		fmt.Sprintf(`<tr data-open="%d" class="on">`, id), fmt.Sprintf(`href="/r/%d"`, id), `<h3>Done</h3>`, "You approved.")
	rec := s.response(fmt.Sprintf("/history?open=%d&frag=panel", id))
	if strings.Contains(rec.Body.String(), "<html") || !strings.Contains(rec.Body.String(), "data-panel") {
		t.Error("History serves the panel alone for hud.js")
	}
}

// The bar's switches save one setting each and come back to the page they were flipped on; approving on its own asks
// first.
func TestBarSwitches(t *testing.T) {
	s, _ := newSettingsSite(t)
	_, page := s.get("/history")
	want(t, page, `<input type="hidden" name="back" value="/history">`, `name="AUTO_REVIEW" value="0"`, "Auto-review</button>",
		"Auto-approve ≥ 80</button>")
	rec := s.post("/settings", url.Values{"AUTO_REVIEW": {"0"}, "back": {"/history"}})
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "/history?msg=Saved+Review+on+its+own") {
		t.Fatalf("switch: %d to %q", rec.Code, loc)
	}
	if s.srv.cfg().AutoReview {
		t.Error("Auto-review is still on")
	}
	_, page = s.get("/")
	want(t, page, `name="AUTO_REVIEW" value="1"`, `aria-pressed="false"`)
	if rec := s.post("/settings", url.Values{"AUTO_REVIEW": {"0"}, "back": {"//evil.example"}}); !strings.HasPrefix(rec.Header().Get("Location"), "/settings?") {
		t.Errorf("a back address off this site: %q", rec.Header().Get("Location"))
	}
}

// The stats page sorts the week's reviews into the pyramid's levels by where they ended.
func TestWeekMix(t *testing.T) {
	rs := []store.Review{{Status: store.AwaitingYou}, {Status: store.Done, Decision: "you posted 2 and approved"},
		{Status: store.Done, Decision: "approved by the bot: score 81/100, nothing to post"}, {Status: store.Failed},
		{Status: store.Held}, {Status: store.Done, Decision: store.MergedFirst}, {Status: store.Done, Decision: store.StoppedByYou},
		{Status: store.Done, Decision: "superseded by review 4"}, {Status: store.Running}}
	mix, total := weekMix(rs)
	got := []int{mix[0].Count, mix[1].Count, mix[2].Count, mix[3].Count}
	if fmt.Sprint(got) != "[2 2 2 1]" || total != 7 {
		t.Errorf("mix = %v of %d, want [2 2 2 1] of 7", got, total)
	}
	if mix[0].Sub != "1 decided · 1 waiting" {
		t.Errorf("needed you: %q", mix[0].Sub)
	}
}

func TestWaited(t *testing.T) {
	for d, want := range map[time.Duration]string{30 * time.Second: "30s", 18 * time.Minute: "18m", 5 * time.Hour: "5h", 72 * time.Hour: "3d"} {
		if got := waited(time.Now().Add(-d)); got != want {
			t.Errorf("waited(%v) = %q, want %q", d, got, want)
		}
	}
	if withParam("/", "msg", "a b") != "/?msg=a+b" || withParam("/?level=x", "open", "3") != "/?level=x&open=3" {
		t.Error("withParam")
	}
}
