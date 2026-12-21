package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/badam1/personal-review-bot/internal/config"
)

// `config check` says the configuration checks out, or names each problem, and notes a setting no longer used.
func TestConfigCheck(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) {
		if err := os.WriteFile(filepath.Join(dir, "config.env"), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ORG=acme\nHOLD_AT=90\n")
	var out bytes.Buffer
	if err := configCmd(config.LoadFrom(dir), []string{"check"}, &out); err != nil {
		t.Fatalf("a good config: %v", err)
	}
	if !strings.Contains(out.String(), "HOLD_AT: is no longer used") || !strings.Contains(out.String(), "check out") {
		t.Errorf("output %q", out.String())
	}

	write("ORG=acme\nTHRESHOLD=lots\nORG2=x\n")
	err := configCmd(config.LoadFrom(dir), []string{"check"}, &out)
	if err == nil || !strings.Contains(err.Error(), "config.env line 2: THRESHOLD: must be a whole number") ||
		!strings.Contains(err.Error(), "config.env line 3: ORG2: is not a setting") {
		t.Errorf("a bad config: %v", err)
	}
	if err := configCmd(config.LoadFrom(dir), nil, &out); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("no subcommand: %v", err)
	}
}

// A command that acts on the configuration doesn't run while it has a problem, and says how to check it again.
func TestWithValidConfig(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("PARALLEL=many\nORG=acme/x\n"), 0o600)
	ran := false
	err := withValidConfig(config.LoadFrom(dir), func() error { ran = true; return nil })
	if ran || err == nil || !strings.Contains(err.Error(), "PARALLEL") || !strings.Contains(err.Error(), "ORG") ||
		!strings.Contains(err.Error(), "config check") {
		t.Errorf("ran %v, err %v; want it stopped, naming PARALLEL and ORG together, and how to check again", ran, err)
	}
	_ = os.WriteFile(filepath.Join(dir, "config.env"), []byte("PARALLEL=30\n"), 0o600) // out of the page's range: a note
	if err := withValidConfig(config.LoadFrom(dir), func() error { ran = true; return nil }); err != nil || !ran {
		t.Errorf("a good config: ran %v, err %v", ran, err)
	}
}
