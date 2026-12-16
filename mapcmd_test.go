package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/config"
)

func TestMapCmd(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Config{StateDir: filepath.Join(dir, "state")}
	file := filepath.Join(dir, "acme.json")
	if err := os.WriteFile(file, archmap.ExampleFile(), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		var b bytes.Buffer
		err := mapCmd(cfg, args, &b)
		return b.String(), err
	}
	if out, err := run("import", file); err != nil || !strings.Contains(out, "acme/payments: 6 zones, 9 nodes") || !strings.Contains(out, "The Map is off") {
		t.Fatalf("import: %q %v", out, err)
	}
	if _, err := run("import", file); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Errorf("a second import without --replace: %v", err)
	}
	if _, err := run("import", file, "--replace"); err != nil {
		t.Errorf("--replace: %v", err)
	}
	if out, _ := run("stats"); !strings.Contains(out, "acme/infra") || !strings.Contains(out, "acme.json") {
		t.Errorf("stats: %q", out)
	}
	if out, err := run("export", "acme/infra"); err != nil || !strings.Contains(out, `"repo": "acme/infra"`) || strings.Contains(out, "acme/payments") {
		t.Errorf("export one: %v %q", err, out)
	}
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := run("export", "-o", filepath.Join(repo, "map.diffcon-map.json")); err == nil {
		t.Error("export into a git repository was allowed")
	}
	if out, err := run("clear", "acme/infra"); err != nil || !strings.Contains(out, "Removed 1") {
		t.Errorf("clear: %q %v", out, err)
	}
	if out, _ := run("example"); !strings.Contains(out, "acme/payments") {
		t.Error("example prints the example")
	}
	if _, err := run("nope"); err == nil {
		t.Error("an unknown map command passed")
	}
}
