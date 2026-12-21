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

// Commit emails: a range whose commits use anything but a GitHub noreply address fails without printing the address
// (CI logs of a public repo are public), an address allowed on purpose passes, and --identity stops a commit before it
// is made with a work address.
func TestLeakGuardEmails(t *testing.T) {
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
	repo, none := t.TempDir(), filepath.Join(t.TempDir(), "none.txt")
	const work, noreply = "dev@madeupcorp.example", "1+dev@users.noreply.github.com"
	commit := func(email, file string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, file), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"add", file}, {"commit", "-qm", "add " + file}} {
			cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=" + email, "-c", "core.hooksPath=/dev/null"}, args...)...)
			cmd.Dir = repo
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
	}
	guard := func(env []string, args ...string) (int, string) {
		t.Helper()
		cmd := exec.Command("bash", append([]string{script}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(append(os.Environ(), "LEAK_DENYLIST="+none, "LEAK_ALLOWED_EMAILS="), env...)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	if out, err := exec.Command("git", "-C", repo, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	commit(noreply, "a.txt")
	commit(work, "b.txt")
	code, out := guard(nil, "--range", "HEAD~1..HEAD")
	if code != 1 || !strings.Contains(out, "author email is not a GitHub noreply address") {
		t.Errorf("a work address in the range: %d %s", code, out)
	}
	if strings.Contains(out, work) || strings.Contains(out, "madeupcorp") {
		t.Errorf("the failure printed the address: %s", out)
	}
	if code, out := guard([]string{"LEAK_ALLOWED_EMAILS=someone@else.example, " + work}, "--range", "HEAD~1..HEAD"); code != 0 {
		t.Errorf("an address allowed on purpose: %d %s", code, out)
	}
	commit(noreply, "c.txt")
	if code, out := guard(nil, "--range", "HEAD~1..HEAD"); code != 0 {
		t.Errorf("a noreply commit: %d %s", code, out)
	}
	as := func(email string) []string {
		return []string{"GIT_AUTHOR_NAME=t", "GIT_COMMITTER_NAME=t", "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_EMAIL=" + email}
	}
	if code, out := guard(as(work), "--identity"); code != 1 || strings.Contains(out, work) {
		t.Errorf("--identity with a work address: %d %s", code, out)
	}
	if code, out := guard(as(noreply), "--identity"); code != 0 {
		t.Errorf("--identity with a noreply address: %d %s", code, out)
	}
	if code, out := guard(as("noreply@github.com"), "--identity"); code != 0 {
		t.Errorf("GitHub's own merges: %d %s", code, out)
	}
}

// Secret-shaped text: a private key or a well-known token in an added line fails, staged or in a range, without a
// denylist, and the failure names the file and the kind but never the value. Every fixture here is built at runtime,
// so this file itself holds nothing a scanner would flag.
func TestLeakGuardSecrets(t *testing.T) {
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
	const noreply = "1+dev@users.noreply.github.com"
	// secret is the part that must never be printed.
	cases := []struct{ name, secret, text, kind string }{
		{"key.go", strings.Repeat("Q", 64), "", "a private key"},
		{"gh.go", strings.Repeat("Z", 36), "", "a GitHub token"},
		{"pat.go", strings.Repeat("Y", 70), "", "a GitHub token"},
		{"aws.go", strings.Repeat("W", 16), "", "an AWS access key"},
		{"ant.go", strings.Repeat("v", 30), "", "an Anthropic key"},
		{"slack.go", strings.Repeat("1", 20), "", "a Slack token"},
	}
	for i, c := range cases {
		switch c.name {
		case "key.go":
			cases[i].text = "var k = `-----BEGIN " + "RSA PRIVATE KEY-----\n" + c.secret + "\n-----END " + "RSA PRIVATE KEY-----`\n"
		case "gh.go":
			cases[i].text = "token := \"" + "gh" + "p_" + c.secret + "\"\n"
		case "pat.go":
			cases[i].text = "t := \"" + "github" + "_pat_" + c.secret + "\"\n"
		case "aws.go":
			cases[i].text = "id := \"" + "AK" + "IA" + c.secret + "\"\n"
		case "ant.go":
			cases[i].text = "k := \"" + "sk-" + "ant-" + c.secret + "\"\n"
		case "slack.go":
			cases[i].text = "s := \"" + "xo" + "xb-" + c.secret + "\"\n"
		}
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			repo, none := t.TempDir(), filepath.Join(t.TempDir(), "none.txt")
			git := func(args ...string) {
				t.Helper()
				cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=" + noreply, "-c", "core.hooksPath=/dev/null"}, args...)...)
				cmd.Dir = repo
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			guard := func(args ...string) (int, string) {
				t.Helper()
				cmd := exec.Command("bash", append([]string{script}, args...)...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "LEAK_DENYLIST="+none, "LEAK_ALLOWED_EMAILS=")
				out, err := cmd.CombinedOutput()
				if ee, ok := err.(*exec.ExitError); ok {
					return ee.ExitCode(), string(out)
				}
				if err != nil {
					t.Fatal(err)
				}
				return 0, string(out)
			}
			git("init", "-q")
			if err := os.WriteFile(filepath.Join(repo, "ok.go"), []byte("package ok\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			git("add", "ok.go")
			git("commit", "-qm", "init")
			if err := os.WriteFile(filepath.Join(repo, c.name), []byte(c.text), 0o644); err != nil {
				t.Fatal(err)
			}
			git("add", c.name)
			code, out := guard()
			if code != 1 || !strings.Contains(out, c.name+": "+c.kind) {
				t.Errorf("staged: %d %s", code, out)
			}
			if strings.Contains(out, c.secret) {
				t.Errorf("the value was printed: %s", out)
			}
			git("commit", "-qm", "add")
			if code, out := guard("--range", "HEAD~1..HEAD"); code != 1 || !strings.Contains(out, c.kind) {
				t.Errorf("in a range: %d %s", code, out)
			}
		})
	}
	// Built at runtime, the same values pass: the concatenation is what the repo's own tests use.
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		_ = cmd.Run()
	}
	if err := os.WriteFile(filepath.Join(repo, "t.go"), []byte(`pem := "-----BEGIN " + "RSA PRIVATE KEY-----"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-c", "core.hooksPath=/dev/null", "add", "t.go")
	cmd.Dir = repo
	_ = cmd.Run()
	run := exec.Command("bash", script)
	run.Dir = repo
	run.Env = append(os.Environ(), "LEAK_DENYLIST="+filepath.Join(t.TempDir(), "none.txt"))
	if out, err := run.CombinedOutput(); err != nil {
		t.Errorf("a value built at runtime was refused: %v %s", err, out)
	}
}
