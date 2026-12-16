package archmap

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func payments(t *testing.T) *Map {
	t.Helper()
	for _, m := range Example() {
		if m.Repo == "acme/payments" {
			return m
		}
	}
	t.Fatal("the example has no acme/payments map")
	return nil
}

func TestExample(t *testing.T) {
	maps := Example()
	if len(maps) != 2 {
		t.Fatalf("example maps = %d, want 2", len(maps))
	}
	for _, m := range maps {
		if !strings.HasPrefix(m.Repo, "acme/") {
			t.Errorf("example map of %s: the example must stay the made-up acme org", m.Repo)
		}
	}
}

// A map written by another tool: keys in Go's default case, edges as [from, to] pairs, fields we don't know.
func TestParseOtherShape(t *testing.T) {
	src := `{"repo": "acme/web", "Extra": true,
	  "zones": [{"ID": "z", "Label": "Zone", "Kind": "cluster", "X": 0, "Y": 0, "W": 400, "H": 200}],
	  "nodes": [{"ID": "a", "Label": "A", "Zone": "z", "X": 100, "Y": 100}, {"ID": "b", "Label": "B", "Sub": "two", "Zone": "z", "X": 300, "Y": 100}],
	  "edges": [["a", "b"]],
	  "rules": [{"Path": "^src/a/", "Areas": ["a"]}, {"Path": "^src/", "Areas": ["z"]}]}`
	maps, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	m := maps[0]
	if len(m.Edges) != 1 || m.Edges[0] != (Edge{From: "a", To: "b"}) {
		t.Errorf("edges = %+v", m.Edges)
	}
	if got := m.Areas([]string{"src/a/x.go", "src/b/y.go"}); len(got) != 2 || got[0].ID != "a" || got[1].ID != "z" {
		t.Errorf("areas = %+v", got)
	}
}

func TestParseRefusesBrokenMaps(t *testing.T) {
	base := func(zones, nodes, edges, rules string) string {
		return `{"repo": "acme/web", "zones": [` + zones + `], "nodes": [` + nodes + `], "edges": [` + edges + `], "rules": [` + rules + `]}`
	}
	z := `{"id": "z", "label": "Z", "w": 100, "h": 100}`
	n := `{"id": "a", "label": "A", "zone": "z"}`
	for name, tc := range map[string]struct{ src, want string }{
		"not json":      {"hello", "not JSON"},
		"empty":         {"  ", "empty"},
		"bad repo":      {`{"repo": "no slash", "zones": [], "nodes": [], "edges": [], "rules": []}`, "owner/name"},
		"node zone":     {base(z, `{"id": "a", "label": "A", "zone": "nope"}`, "", ""), `zone "nope" is not a zone`},
		"edge end":      {base(z, n, `{"from": "a", "to": "ghost"}`, ""), "both ends must be nodes"},
		"rule area":     {base(z, n, "", `{"path": "^x/", "areas": ["ghost"]}`), `no zone or node "ghost"`},
		"rule regex":    {base(z, n, "", `{"path": "(", "areas": ["a"]}`), "rule 1"},
		"rule no areas": {base(z, n, "", `{"path": "^x/", "areas": []}`), "no areas"},
		"dup id":        {base(z, `{"id": "z", "label": "A", "zone": "z"}`, "", ""), "used twice"},
		"bad id":        {base(z, `{"id": "a b", "label": "A", "zone": "z"}`, "", ""), "letters, digits"},
		"link scheme":   {base(z, `{"id": "a", "label": "A", "zone": "z", "links": [{"label": "x", "url": "javascript:alert(1)"}]}`, "", ""), "not an http(s) address"},
		"criticality":   {base(z, `{"id": "a", "label": "A", "zone": "z", "criticality": "extreme"}`, "", ""), "criticality"},
		"parent loop":   {base(`{"id": "p", "label": "P", "parent": "q", "w": 1, "h": 1}, {"id": "q", "label": "Q", "parent": "p", "w": 1, "h": 1}`, "", "", ""), "loop"},
		"edge pair":     {base(z, n, `["a"]`, ""), "an edge as a list"},
		"two of a repo": {`[` + base(z, n, "", "") + `,` + base(z, n, "", "") + `]`, "two maps of acme/web"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	if _, err := Parse(make([]byte, MaxFile+1)); err == nil || !strings.Contains(err.Error(), "over") {
		t.Errorf("an oversize file: err = %v", err)
	}
}

func TestAreasCoverageDownstream(t *testing.T) {
	m := payments(t)
	files := []string{"internal/gateway/capture.go", "internal/gateway/client.go", "migrations/0042.sql", "docs/payments.md"}
	areas := m.Areas(files)
	var ids []string
	for _, a := range areas {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []string{"capture", "ledger"}) {
		t.Fatalf("areas = %v, want capture, ledger", ids)
	}
	if len(areas[0].Files) != 2 || areas[0].Criticality != "critical" {
		t.Errorf("capture area = %+v", areas[0])
	}
	matched, off := m.Coverage(files)
	if len(matched) != 3 || !slices.Equal(off, []string{"docs/payments.md"}) {
		t.Errorf("coverage = %v / %v", matched, off)
	}
	var down []string
	for _, n := range m.Downstream(areas) {
		down = append(down, n.ID)
	}
	slices.Sort(down)
	// capture → gateway, ledger (touched, left out), audit; nothing goes on from those.
	if !slices.Equal(down, []string{"audit", "gateway"}) {
		t.Errorf("downstream = %v, want audit, gateway", down)
	}
	// A zone touches every node inside it, nested zones included.
	zoneDown := m.Downstream([]Area{{ID: "k8s", Kind: "zone"}})
	for _, n := range zoneDown {
		if n.Zone == "k8s" {
			t.Errorf("downstream of the cluster lists its own node %s", n.ID)
		}
	}
	if got := m.Path("capture"); got != "Production › eu-west-1 › Payments VPC › payments cluster › Capture service" {
		t.Errorf("path = %q", got)
	}
}

func TestLanding(t *testing.T) {
	m := payments(t)
	got := m.Landing([]string{"internal/gateway/capture.go", "docs/x.md"})
	for _, want := range []string{"Capture service [critical]: internal/gateway/capture.go", "Downstream along the map's arrows:", "Not on the map: 1 of 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("landing lacks %q:\n%s", want, got)
		}
	}
	if m.Landing([]string{"docs/only.md"}) != "" {
		t.Error("nothing on the map should say nothing")
	}
}

func TestLayoutPlacesWhatHasNoPosition(t *testing.T) {
	maps, err := Parse([]byte(`{"repo": "acme/x", "zones": [{"id": "a", "label": "A"}, {"id": "b", "label": "B"}],
	  "nodes": [{"id": "n1", "label": "1", "zone": "a"}, {"id": "n2", "label": "2", "zone": "a"}, {"id": "n3", "label": "3", "zone": "b"}],
	  "edges": [], "rules": []}`))
	if err != nil {
		t.Fatal(err)
	}
	m := maps[0]
	for _, z := range m.Zones {
		if z.W == 0 || z.H == 0 {
			t.Errorf("zone %s has no size", z.ID)
		}
	}
	for _, n := range m.Nodes {
		z := m.zone(n.Zone)
		if n.X-NodeW/2 < z.X || n.X+NodeW/2 > z.X+z.W || n.Y-NodeH/2 < z.Y || n.Y+NodeH/2 > z.Y+z.H {
			t.Errorf("node %s at %d,%d lies outside zone %s %+v", n.ID, n.X, n.Y, z.ID, *z)
		}
	}
	if m.Zones[0].X == m.Zones[1].X && m.Zones[0].Y == m.Zones[1].Y {
		t.Error("two zones were laid on top of each other")
	}
}

func TestDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "map.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("map.db mode = %v (%v), want 0600", fi.Mode().Perm(), err)
	}
	for _, m := range Example() {
		if err := d.Import(m, "example", false); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.Import(payments(t), "again", false); !errors.Is(err, ErrExists) {
		t.Errorf("a second import without replace: err = %v, want ErrExists", err)
	}
	if err := d.Import(payments(t), "again", true); err != nil {
		t.Errorf("replace: %v", err)
	}
	stats, err := d.Stats()
	if err != nil || len(stats) != 2 || stats[1].Repo != "acme/payments" || stats[1].Nodes != 9 || stats[1].Source != "again" {
		t.Fatalf("stats = %+v, %v", stats, err)
	}
	book, err := d.Load()
	if err != nil {
		t.Fatal(err)
	}
	m := book.For("ACME/Payments")
	if m == nil || len(m.Rules) != 7 || len(m.Edges) != 10 || m.Nodes[1].Links[0].URL == "" {
		t.Fatalf("loaded map = %+v", m)
	}
	if got := m.Areas([]string{"internal/refunds/a.go"}); len(got) != 1 || got[0].ID != "refunds" {
		t.Errorf("areas after a round trip = %+v", got)
	}
	if n, err := d.Clear("acme/infra"); err != nil || n != 1 {
		t.Errorf("clear one: %d, %v", n, err)
	}
	if book, _ = d.Load(); len(book.Maps) != 1 {
		t.Errorf("maps after clearing one = %d", len(book.Maps))
	}
	if n, err := d.Clear(""); err != nil || n != 1 {
		t.Errorf("clear all: %d, %v", n, err)
	}
}

func TestCachedSeesChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "map.db")
	if b, err := Cached(path); err != nil || len(b.Maps) != 0 {
		t.Fatalf("no file: %+v, %v", b, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Error("reading created the file")
	}
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Import(payments(t), "", false); err != nil {
		t.Fatal(err)
	}
	d.Close()
	b, err := Cached(path)
	if err != nil || b.For("acme/payments") == nil {
		t.Fatalf("after an import: %+v, %v", b, err)
	}
	d, _ = Open(path)
	_, _ = d.Clear("")
	d.Close()
	if b, _ = Cached(path); b.For("acme/payments") != nil {
		t.Error("the cache kept a cleared map")
	}
}

func TestOpenRefusesARepo(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(repo, "sub", "map.db")); !errors.Is(err, ErrInRepo) {
		t.Errorf("err = %v, want ErrInRepo", err)
	}
	// A worktree or submodule has a .git file, not a directory.
	wt := t.TempDir()
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(wt, "map.db")); !errors.Is(err, ErrInRepo) {
		t.Errorf("in a worktree: err = %v, want ErrInRepo", err)
	}
}

func TestExportRoundTrip(t *testing.T) {
	out, err := Export(Example())
	if err != nil {
		t.Fatal(err)
	}
	maps, err := Parse(out)
	if err != nil || len(maps) != 2 {
		t.Fatalf("parse the export: %d maps, %v", len(maps), err)
	}
	one, _ := Export(Example()[:1])
	if maps, err := Parse(one); err != nil || len(maps) != 1 {
		t.Errorf("one map: %d, %v", len(maps), err)
	}
}
