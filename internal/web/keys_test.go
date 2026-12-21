package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/badam1/personal-review-bot/internal/store"
)

// The number beside DIFFCON is the live level on every page: the narrowest level of the pyramid that holds anything.
func TestLiveLevel(t *testing.T) {
	s := newSite(t)
	level := func(path string) string {
		t.Helper()
		s.srv.lvl.forget()
		_, page := s.get(path)
		return page
	}
	want(t, level("/"), `class="lvl l4"`, `aria-label="DIFFCON level 4: all quiet. Home"`, `>4</span>`)

	s.review(1, store.Running, "")
	want(t, level("/"), `class="lvl l3"`, "level 3: reviews are running")

	s.review(2, store.Failed, "failed: the diff was too large")
	want(t, level("/"), `class="lvl l2"`, "level 2: something is stuck")

	s.review(3, store.AwaitingYou, "1 need you")
	for _, path := range []string{"/", "/history", "/stats", "/settings"} {
		want(t, level(path), `class="lvl l1"`, "DIFFCON level 1: something needs you")
	}
	// The tab title still carries the count of what waits.
	want(t, level("/"), "<title>(1) DIFFCON</title>")
}

// The level is kept for a few seconds, and a post (a decision, a retry, a setting) reads it anew, so the page a
// decision lands on never shows the level from before it.
func TestLiveLevelAfterAPost(t *testing.T) {
	s := newSite(t)
	s.srv.lvl.forget()
	s.get("/")
	s.review(3, store.AwaitingYou, "1 need you")
	if _, page := s.get("/"); !strings.Contains(page, `class="lvl l4"`) {
		t.Error("the level was read again within its few seconds")
	}
	s.post("/settings", url.Values{"AUTO_REVIEW": {"1"}, "back": {"/"}})
	if _, page := s.get("/"); !strings.Contains(page, `class="lvl l1"`) {
		t.Error("a post didn't make the page read the level anew")
	}
}

// ⌘↵ presses the main action: the script that does it comes with every page, the list says so, and the main buttons it
// presses are the ones that glow, never Stop.
func TestMainActionKey(t *testing.T) {
	s := newSite(t)
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost:12346/hud.js", nil))
	body, _ := io.ReadAll(rec.Body)
	for _, w := range []string{`"Meta+Enter"`, `"Control+Enter"`, `#sp .move .btn.primary`, `.card.decision .btn.primary`,
		`dialog[open]`, `e.repeat`, `typing(e.target)`} {
		if !strings.Contains(string(body), w) {
			t.Errorf("hud.js is missing %q", w)
		}
	}

	id := s.review(4, store.AwaitingYou, "no issues: approve?")
	_, page := s.get("/?level=needs&open=" + itoa(id))
	want(t, page, `<kbd data-mod>⌘</kbd><kbd>↵</kbd> does your move`, `src="/hud.js"`, `class="btn primary"`)

	_, full := s.get("/r/" + itoa(id))
	want(t, full, `class="card decision"`, `src="/hud.js"`)

	run := s.review(5, store.Running, "")
	_, panel := s.get("/?level=progress&open=" + itoa(run))
	if i := strings.Index(panel, `class="move`); i < 0 || strings.Contains(panel[i:i+min(len(panel)-i, 2500)], "btn primary") {
		t.Error("a running review's move card has a main action, so ⌘↵ could stop it")
	}
}
