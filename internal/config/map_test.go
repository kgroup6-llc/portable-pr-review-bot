package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMapSettings(t *testing.T) {
	dir := t.TempDir()
	c := LoadFrom(dir)
	if c.Map || c.MapContext || c.MapDB != "" {
		t.Errorf("the map is off by default: %+v", c)
	}
	if got, want := c.MapDBPath(), filepath.Join(c.StateDir, "map.db"); got != want {
		t.Errorf("MapDBPath = %q, want %q", got, want)
	}
	home, _ := os.UserHomeDir()
	if got := (Config{MapDB: "~/x/map.db"}).MapDBPath(); got != filepath.Join(home, "x", "map.db") {
		t.Errorf("~ expands: %q", got)
	}
	for _, v := range []string{"0", "1"} {
		if err := Check("MAP", v); err != nil {
			t.Errorf("MAP=%s: %v", v, err)
		}
	}
	if Check("MAP_CONTEXT", "yes") == nil {
		t.Error("MAP_CONTEXT takes 1 or 0")
	}
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	for value, want := range map[string]string{
		"":                                   "",
		filepath.Join(t.TempDir(), "map.db"): "",
		"~/.local/state/personal-review-bot/map.db": "",
		"relative/map.db":                        "full path",
		filepath.Join(t.TempDir(), "map.sqlite"): "full path",
		filepath.Join(repo, "data", "map.db"):    "git repository",
	} {
		err := Check("MAP_DB", value)
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("MAP_DB=%q: err = %v, want %q", value, err, want)
		}
	}
}
