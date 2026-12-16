package pipeline

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/config"
)

func TestLanding(t *testing.T) {
	path := filepath.Join(t.TempDir(), "map.db")
	d, err := archmap.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range archmap.Example() {
		if err := d.Import(m, "example", false); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
	files := []string{"internal/gateway/capture.go"}
	on := config.Config{Map: true, MapContext: true, MapDB: path}
	if got := landing(on, "acme/payments", files); !strings.Contains(got, "Capture service") {
		t.Errorf("on, mapped repo: %q", got)
	}
	for name, cfg := range map[string]config.Config{
		"map off":     {Map: false, MapContext: true, MapDB: path},
		"context off": {Map: true, MapContext: false, MapDB: path},
	} {
		if got := landing(cfg, "acme/payments", files); got != "" {
			t.Errorf("%s: the reviewers were told %q", name, got)
		}
	}
	if got := landing(on, "acme/unmapped", files); got != "" {
		t.Errorf("a repo without a map: %q", got)
	}
	if got := landing(config.Config{Map: true, MapContext: true, MapDB: filepath.Join(t.TempDir(), "none.db")}, "acme/payments", files); got != "" {
		t.Errorf("no map database yet: %q", got)
	}
}
