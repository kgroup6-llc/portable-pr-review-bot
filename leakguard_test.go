package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The leak guard on a throwaway repository: a database or map export never gets in, and with a denylist neither does
// a denylisted term, in a change, a commit range or a commit message.
func TestLeakGuard(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	script, err := filepath.Abs("scripts/leak-guard.sh")
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	deny := filepath.Join(t.TempDir(), "denylist.txt")
	if err := os.WriteFile(deny, []byte("# private\nmadeupcorp\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "core.hooksPath=/dev/null"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	guard := func(denylist string, args ...string) (int, string) {
		t.Helper()
		cmd := exec.Command("bash", append([]string{script}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "LEAK_DENYLIST="+denylist)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	write("a.go", "package a\n")
	git("add", "a.go")
	if code, out := guard(deny); code != 0 {
		t.Fatalf("a clean change: %d %s", code, out)
	}
	git("commit", "-qm", "init")

	write("map.db", "x")
	git("add", "-f", "map.db")
	if code, out := guard(deny); code != 1 || !strings.Contains(out, "map.db") {
		t.Errorf("a staged database: %d %s", code, out)
	}
	git("rm", "-q", "--cached", "map.db")

	write("b.go", "// MadeUpCorp runs this\n")
	git("add", "b.go")
	if code, out := guard(deny); code != 1 || !strings.Contains(out, "madeupcorp") {
		t.Errorf("a denylisted term, any case: %d %s", code, out)
	}
	if code, _ := guard(filepath.Join(t.TempDir(), "none.txt")); code != 0 {
		t.Error("without a denylist only the file types are checked, as in CI")
	}
	git("commit", "-qm", "add b")
	if code, out := guard(deny, "--range", "HEAD~1..HEAD"); code != 1 || !strings.Contains(out, "madeupcorp") {
		t.Errorf("a commit range: %d %s", code, out)
	}
	msg := filepath.Join(t.TempDir(), "msg")
	_ = os.WriteFile(msg, []byte("feat: something for MADEUPCORP\n"), 0o600)
	if code, _ := guard(deny, "--message", msg); code != 1 {
		t.Error("a commit message with a denylisted term passed")
	}
	write("x.diffcon-map.json", "{}")
	git("add", "-f", "x.diffcon-map.json")
	git("commit", "-qm", "oops")
	if code, out := guard(filepath.Join(t.TempDir(), "none.txt")); code != 1 || !strings.Contains(out, "x.diffcon-map.json") {
		t.Errorf("a tracked map export: %d %s", code, out)
	}
}
