package web

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/update"
)

// safeSite is a settings site in safe mode, its configuration with one problem the page can't fix.
func safeSite(t *testing.T) (*site, string) {
	t.Helper()
	s, dir := newSettingsSite(t)
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("PARALEL=2\n"), 0o600)
	s.srv.safe = &safeMode{recheck: func() bool { return false }}
	s.srv.service = true
	return s, dir
}

// In safe mode the bar doesn't say a level (nothing runs, so no level means anything): it shows "!" in the alert
// colour, named for what it is. The switches show paused and can't be used, and the account isn't asked for.
func TestSafeModeBar(t *testing.T) {
	s, _ := safeSite(t)
	code, page := s.get("/settings")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want(t, page, `aria-label="DIFFCON: safe mode — the bot is not running"`, `<span class="lvl lsafe" aria-hidden="true">!</span>`,
		`<b>Safe mode</b>`, `aria-pressed="false" disabled aria-disabled="true" title="Paused in safe mode"><span class="trk"></span>Auto-review`,
		`aria-pressed="false" disabled aria-disabled="true" title="Paused in safe mode"><span class="trk"></span>Auto-approve`,
		"Account: not checked in safe mode", "config.env line 1: PARALEL: is not a setting")
	for _, not := range []string{`class="lvl l4"`, "Acting as @", "DIFFCON level"} {
		if strings.Contains(page, not) {
			t.Errorf("the safe-mode page shows %q", not)
		}
	}
}

// Safe mode serves only Settings and the page's own files, exactly: another page sends you to Settings, another file
// or a post elsewhere is refused, before the token is even read, with an answer `personal-review-bot update` can tell.
func TestSafeModeServesOnlySettings(t *testing.T) {
	s, _ := safeSite(t)
	for path, want := range map[string]int{"/settings": 200, "/hud.js": 200, "/favicon.png": 200, "/fonts/Inter.woff2": 200,
		"/": 303, "/history": 303, "/r/1": 303, "/evil.js": 303, "/fonts/other.woff2": 303, "/active.json": 303} {
		if rec := s.response(path); rec.Code != want {
			t.Errorf("GET %s in safe mode: %d, want %d", path, rec.Code, want)
		}
	}
	for _, path := range []string{"/update", "/retry", "/r/1", "/settings/map/import"} {
		rec := s.postWithoutToken(path, url.Values{})
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get(update.SafeModeHeader) == "" {
			t.Errorf("POST %s in safe mode: %d, header %q; want 503 marked safe mode", path, rec.Code,
				rec.Header().Get(update.SafeModeHeader))
		}
	}
	if rec := s.postWithoutToken("/settings", url.Values{"THRESHOLD": {"90"}}); rec.Code != http.StatusForbidden {
		t.Errorf("a Settings post without the token in safe mode: %d, want it refused as ever", rec.Code)
	}
}

// Outside safe mode, a save into a configuration that already has problems is written but not applied, and says so.
func TestSaveIntoAConfigWithProblems(t *testing.T) {
	s, dir := newSettingsSite(t)
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("PARALEL=2\n"), 0o600)
	rec := s.post("/settings", url.Values{"THRESHOLD": {"85"}})
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(loc, "but+not+applied") || strings.Contains(loc, "applies+from") {
		t.Errorf("status %d, redirected to %q; want it to say the save wasn't applied", rec.Code, loc)
	}
	if s.srv.cfg().Threshold == 85 {
		t.Error("the save was applied")
	}
}

// The page answers what it was asked before it stops: listen returns once the answers under way are sent, so the
// reply to the save that ends safe mode reaches the browser before the daemon starts again.
func TestListenFinishesAnswersBeforeItReturns(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	answered := make(chan time.Time, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel() // the save that ends safe mode stops the page while its answer is still being written
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "saved")
		answered <- time.Now()
	})
	returned := make(chan time.Time, 1)
	go func() { _ = listen(ctx, addr, handler); returned <- time.Now() }()
	var resp *http.Response
	for range 100 {
		if resp, err = http.Get("http://" + addr + "/"); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "saved" {
		t.Errorf("the answer was %q", body)
	}
	if at, back := <-answered, <-returned; back.Before(at) {
		t.Error("listen returned before the answer under way was sent")
	}
}

// A token pasted where a variable's name belongs is listed as a problem in the banner, never shown.
func TestBannerNeverShowsAPastedSecret(t *testing.T) {
	s, dir := safeSite(t)
	secret := strings.Repeat("e9", 20) // a classic 40-hex token, put together at run time
	_ = os.MkdirAll(filepath.Join(dir, "channels"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "channels", "ops.env"), []byte("ORG=acme\nGITHUB_TOKEN_ENV="+secret+"\n"), 0o600)
	_, page := s.get("/settings")
	want(t, page, "channels/ops.env line 2: GITHUB_TOKEN_ENV: holds what looks like the secret itself")
	if strings.Contains(page, secret) {
		t.Error("the banner shows the pasted token")
	}
}
