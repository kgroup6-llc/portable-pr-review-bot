package daemon

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
)

// freeAddr is a loopback address nothing listens on: never the page's usual port, which a running bot may hold.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// A daemon whose configuration has problems doesn't exit: it serves Settings in safe mode, with the problems listed,
// polls and reviews nothing (it doesn't even open its database), and starts again (ErrRestart) once a save fixes them.
func TestSafeMode(t *testing.T) {
	dir, state := t.TempDir(), t.TempDir()
	addr := freeAddr(t)
	env := "ADDR=" + addr + "\nSTATE_DIR=" + state + "\nAUTO_REVIEW=yes\n"
	if err := os.WriteFile(filepath.Join(dir, "config.env"), []byte(env), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Run(ctx, config.LoadFrom(dir)) }()

	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	base := "http://" + addr
	var page string
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := client.Get(base + "/settings")
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			page = string(b)
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the safe-mode page didn't come up: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, w := range []string{"Safe mode: the bot isn't polling or reviewing.", "config.env line 3: AUTO_REVIEW: must be 1 or 0"} {
		if !strings.Contains(page, w) {
			t.Errorf("the page is missing %q", w)
		}
	}
	resp, err := client.Get(base + "/")
	if err != nil || resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/settings" {
		t.Errorf("the main page in safe mode: %v %v; want it sent to Settings", resp, err)
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
	if resp, err := client.Get(base + "/settings"); err == nil {
		if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("the safe-mode page lacks the page's headers: %q", csp)
		}
		_ = resp.Body.Close()
	}
	retry, _ := http.NewRequest(http.MethodPost, base+"/retry", strings.NewReader("id=1"))
	retry.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if resp, err := client.Do(retry); err != nil || resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("a post other than Settings' in safe mode: %v %v; want it refused", resp, err)
	} else {
		_ = resp.Body.Close()
	}
	if _, err := os.Stat(filepath.Join(state, "reviews.db")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("safe mode opened the database: %v", err)
	}

	token := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindStringSubmatch(page)
	if token == nil {
		t.Fatal("no token on the page")
	}
	form := url.Values{"csrf": {token[1]}, "AUTO_REVIEW": {"1"}}
	req, _ := http.NewRequest(http.MethodPost, base+"/settings", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", base)
	resp, err = client.Do(req)
	if err != nil || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("the fixing save: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	if loc := resp.Header.Get("Location"); !strings.Contains(loc, "checks+out") {
		t.Errorf("redirected to %q; want it to say the configuration checks out", loc)
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrRestart) {
			t.Errorf("safe mode ended with %v, want ErrRestart", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("safe mode didn't end after the fixing save")
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		t.Error("the safe-mode page still holds its address after it ended")
	}
}

// A fix made by hand, outside Settings, ends safe mode too, at its next look at the configuration.
func TestSafeModeSeesAHandEdit(t *testing.T) {
	old := safeRecheck
	safeRecheck = 50 * time.Millisecond
	t.Cleanup(func() { safeRecheck = old })
	dir := t.TempDir()
	path := filepath.Join(dir, "config.env")
	_ = os.WriteFile(path, []byte("ADDR="+freeAddr(t)+"\nPARALEL=3\n"), 0o600)
	cfg := config.LoadFrom(dir)
	_, problems := config.ValidateDir(dir, config.Service)
	done := make(chan error, 1)
	go func() { done <- runSafe(context.Background(), cfg, problems) }()
	time.Sleep(200 * time.Millisecond)
	_ = os.WriteFile(path, []byte("ADDR="+cfg.WebAddr+"\nPARALLEL=3\n"), 0o600)
	select {
	case err := <-done:
		if !errors.Is(err, ErrRestart) {
			t.Errorf("safe mode ended with %v, want ErrRestart", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a fix by hand didn't end safe mode")
	}
}

// Safe mode serves the page on ADDR when it is an address on this computer, and on the default one otherwise.
func TestSafeAddr(t *testing.T) {
	def := config.Defaults["ADDR"]
	for addr, want := range map[string]string{
		"127.0.0.1:12399": "127.0.0.1:12399", "localhost:8080": "localhost:8080", "[::1]:9000": "[::1]:9000",
		"0.0.0.0:12346": def, "192.168.1.5:80": def, "nowhere": def, "127.0.0.1:0": def, "": def,
	} {
		if got := safeAddr(addr); got != want {
			t.Errorf("safeAddr(%q) = %q, want %q", addr, got, want)
		}
	}
}

// When its address is taken, safe mode doesn't exit: it tries again, and moves to the other address, saying so once;
// the re-check goes on meanwhile.
func TestSafeModeWhenItsAddressIsTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	fallback := freeAddr(t)
	oldFallback, oldTries := safeFallback, bindTriesEach
	safeFallback, bindTriesEach = func() string { return fallback }, 1
	t.Cleanup(func() { safeFallback, bindTriesEach = oldFallback, oldTries })

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("ADDR="+taken.Addr().String()+"\nPARALEL=3\n"), 0o600)
	cfg := config.LoadFrom(dir)
	_, problems := config.ValidateDir(dir, config.Service)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- runSafe(ctx, cfg, problems) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if resp, err := http.Get("http://" + fallback + "/settings"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("safe mode didn't move its page to the other address")
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("safe mode ended (%v) though only its address was taken", err)
	default:
	}
	cancel()
	<-done
}

// A fixed version installed while in safe mode (by hand, or by `personal-review-bot update`) takes over: safe mode
// sees its binary replaced and starts again.
func TestSafeModeStartsAReplacedBinary(t *testing.T) {
	oldCheck, oldExe := safeRecheck, executable
	bin := filepath.Join(t.TempDir(), "personal-review-bot")
	_ = os.WriteFile(bin, []byte("old"), 0o755)
	safeRecheck, executable = 50*time.Millisecond, func() (string, error) { return bin, nil }
	t.Cleanup(func() { safeRecheck, executable = oldCheck, oldExe })

	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("ADDR="+freeAddr(t)+"\nPARALEL=3\n"), 0o600)
	cfg := config.LoadFrom(dir)
	_, problems := config.ValidateDir(dir, config.Service)
	done := make(chan error, 1)
	go func() { done <- runSafe(context.Background(), cfg, problems) }()
	time.Sleep(200 * time.Millisecond)
	next := bin + ".new"
	_ = os.WriteFile(next, []byte("the fixed version"), 0o755)
	_ = os.Rename(next, bin) // as update.Install does
	select {
	case err := <-done:
		if !errors.Is(err, ErrRestart) {
			t.Errorf("safe mode ended with %v, want ErrRestart", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("a replaced binary didn't end safe mode")
	}
}
