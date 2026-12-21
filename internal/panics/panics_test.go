package panics

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func quiet(t *testing.T) *[]string {
	t.Helper()
	var logged []string
	old := Log
	Log = func(format string, args ...any) { logged = append(logged, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { Log = old })
	return &logged
}

func boom() { panic("index out of range [3] with length 3") }

// A panic comes back as an error naming it, logged under the PR with where it broke, and the caller goes on.
func TestDoCatchesAPanic(t *testing.T) {
	logged := quiet(t)
	err := Do("acme/api#12", func() error { boom(); return nil })
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("Do = %v, want a *panics.Error", err)
	}
	if pe.Error() != "panic: index out of range [3] with length 3" {
		t.Errorf("Error() = %q", pe.Error())
	}
	if len(*logged) != 1 || !strings.HasPrefix((*logged)[0], "acme/api#12: recovered from a panic: index out of range") {
		t.Fatalf("logged %q", *logged)
	}
	if len(pe.Stack) == 0 || !strings.HasPrefix(pe.Stack[0], "panics.boom (panics_test.go:") {
		t.Errorf("the stack should start where it panicked, got %q", pe.Stack)
	}
	for _, f := range pe.Stack {
		if strings.Contains(f, "/") || strings.Contains(f, "0x") || strings.Contains(f, "debug.Stack") {
			t.Errorf("frame %q carries a directory, a value or the recovery itself", f)
		}
	}
	if len(pe.Stack) > maxFrames {
		t.Errorf("%d frames, want at most %d", len(pe.Stack), maxFrames)
	}
}

// Without a panic, Do is f: its error, or nil, and nothing logged.
func TestDoWithoutAPanic(t *testing.T) {
	logged := quiet(t)
	want := errors.New("GitHub said no")
	if err := Do("poll", func() error { return want }); err != want {
		t.Errorf("Do = %v, want f's own error", err)
	}
	if err := Do("poll", func() error { return nil }); err != nil {
		t.Errorf("Do = %v, want nil", err)
	}
	if len(*logged) != 0 {
		t.Errorf("logged %q without a panic", *logged)
	}
}

// A panic with an error value, or a runtime error, is caught as well.
func TestDoCatchesRuntimeErrors(t *testing.T) {
	quiet(t)
	err := Do("worker 0", func() error {
		var m map[string]int
		m["x"] = 1
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "assignment to entry in nil map") {
		t.Errorf("Do = %v", err)
	}
}

// fakeSecrets are credential-shaped test values, put together at run time so that no literal in the source looks like
// a credential to a secret scanner. Each one's filler is a run of one letter, which Clean must not leave behind.
func fakeSecrets() (values, fillers []string) {
	fill := func(c string, n int) string {
		fillers = append(fillers, strings.Repeat(c, 8))
		return strings.Repeat(c, n)
	}
	pem := func(kind string) string { return "-----" + kind + " RSA " + "PRIVATE" + " KEY-----" }
	values = []string{
		"token " + "gh" + "p_" + fill("a", 36),
		"github" + "_pat_" + fill("b", 40),
		"key " + "sk" + "-ant-" + fill("c", 30),
		"Authorization: " + "Bear" + "er " + fill("d", 16),
		"GITHUB_TOK" + "EN=" + fill("e", 11),
		"pass" + "word: " + fill("f", 14),
		"https://user:" + fill("g", 10) + "@example.com/x",
		"ey" + "J" + fill("h", 20) + "." + "ey" + "J" + fill("i", 20) + "." + fill("j", 10),
		pem("BEGIN") + "\n" + fill("k", 64) + "\n" + pem("END"),
	}
	return values, fillers
}

// What it panicked with is logged without credentials, on one line and cut short.
func TestCleanMasksCredentials(t *testing.T) {
	values, fillers := fakeSecrets()
	for _, s := range values {
		got := Clean(s)
		for _, leak := range fillers {
			if strings.Contains(got, leak) {
				t.Errorf("Clean(%q) = %q: still shows %q", s, got, leak)
			}
		}
		if !strings.Contains(got, "[redacted]") {
			t.Errorf("Clean(%q) = %q: nothing masked", s, got)
		}
	}
	if got := Clean("a\nb\t c"); got != "a b c" {
		t.Errorf("Clean put %q on one line as %q", "a\nb\t c", got)
	}
	if got := Clean(strings.Repeat("x", 1000)); len([]rune(got)) != maxValue+1 {
		t.Errorf("Clean kept %d runes of 1000, want %d and an ellipsis", len([]rune(got)), maxValue)
	}
	if got := Clean("nil pointer dereference"); got != "nil pointer dereference" {
		t.Errorf("Clean changed a plain message: %q", got)
	}
}
