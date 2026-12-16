package web

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/store"
)

// mapSite is a site with the Map on and the made-up example maps loaded (acme/infra and acme/payments).
func mapSite(t *testing.T) *site {
	t.Helper()
	s := newSite(t)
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
	s.srv.d.Cfg.Map, s.srv.d.Cfg.MapDB = true, path
	return s
}

func TestMapOffShowsNoMap(t *testing.T) {
	s := newSite(t)
	s.review(1, store.AwaitingYou, "1 need you")
	_, page := s.get("/?level=needs&view=map")
	for _, no := range []string{`class="vswitch"`, `id="stage"`, `src="/map.js"`, "Where it lands"} {
		if strings.Contains(page, no) {
			t.Errorf("the Map is off, yet the page has %q", no)
		}
	}
}

func TestMapView(t *testing.T) {
	s := mapSite(t)
	a := s.review(231, store.AwaitingYou, "1 need you")
	b := s.review(232, store.AwaitingYou, "1 need you")
	c := s.review(233, store.AwaitingYou, "1 need you")
	_ = s.st.SetFiles(a, []string{"deploy/workers.tf"})
	_ = s.st.SetFiles(b, []string{"k8s/api/deployment.yaml"})
	_ = s.st.SetFiles(c, []string{"docs/readme.md"})

	rec := s.response("/?level=needs&view=map")
	page := rec.Body.String()
	want(t, page, `class="vswitch"`, `id="stage"`, `src="/map.js"`, `data-id="qworkers"`, `class="mapnote">off the map`,
		`data-areas="workerpool,qworkers"`, `data-areas="api"`, `data-num="1"`, `data-num="2"`, `class="pinno"`)
	if strings.Contains(page, `data-num="3"`) {
		t.Error("the PR off the map got a pin number")
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "prb_view=map") {
		t.Errorf("asking for the map view doesn't remember it: %q", rec.Header().Get("Set-Cookie"))
	}

	_, list := s.get("/?level=needs&view=list")
	if strings.Contains(list, `id="stage"`) || !strings.Contains(list, `class="vswitch"`) {
		t.Error("the list view shows the canvas, or lost the switch")
	}

	// A repo without a map: its row says so, and it gets no pin.
	other, _ := s.st.Insert(&store.Review{Repo: "acme/mobile", Number: 9, Title: "PR 9", Author: "dev", HeadSHA: "aaa", Status: store.Running})
	_ = s.st.Finish(other, store.AwaitingYou, "1 need you", "", "")
	_, page = s.get("/?level=needs&view=map")
	want(t, page, `class="mapnote">no map`, "in repos without a map")
}

func TestPanelWhereItLands(t *testing.T) {
	s := mapSite(t)
	id := s.review(231, store.AwaitingYou, "1 need you")
	_, page := s.get("/?level=needs&open=" + itoa(id))
	want(t, page, "Where it lands", "reading the changed files")

	_ = s.st.SetFiles(id, []string{"deploy/workers.tf", "docs/runbook.md"})
	_, page = s.get("/?level=needs&open=" + itoa(id))
	want(t, page, "Where it lands", "Worker pool", "Queue workers", "Production › eu-west-1", "Downstream", "Secrets",
		"Not on the map: 1 file", "docs/runbook.md", "Runbook", `href="https://runbooks.example.com/queue-workers"`)

	// The panel of a repo without a map has no such section.
	other, _ := s.st.Insert(&store.Review{Repo: "acme/mobile", Number: 9, Title: "PR 9", Author: "dev", HeadSHA: "aaa", Status: store.Running})
	_ = s.st.Finish(other, store.AwaitingYou, "1 need you", "", "")
	_ = s.st.SetFiles(other, []string{"app/main.dart"})
	if _, page = s.get("/?level=needs&open=" + itoa(other)); strings.Contains(page, "Where it lands") {
		t.Error("a PR of a repo without a map got a Where it lands")
	}
}

// upload posts a map file to Settings › Map › Import, as the page's form does.
func (s *site) upload(name string, data []byte, token bool, extra url.Values) *httptest.ResponseRecorder {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if token {
		_ = w.WriteField("csrf", "secret")
	}
	for k, vs := range extra {
		for _, v := range vs {
			_ = w.WriteField(k, v)
		}
	}
	f, _ := w.CreateFormFile("file", name)
	_, _ = f.Write(data)
	_ = w.Close()
	req := httptest.NewRequest(http.MethodPost, "http://localhost:12346/settings/map/import", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return rec
}

func TestMapImportExportClear(t *testing.T) {
	s, _ := newSettingsSite(t)
	tiny := []byte(`{"repo": "acme/web", "zones": [{"id": "app", "label": "Website"}],
	  "nodes": [{"id": "shared", "label": "Shared", "zone": "app"}], "edges": [], "rules": [{"path": "^src/shared/", "areas": ["shared"]}]}`)
	msg := func(rec *httptest.ResponseRecorder) string {
		u, _ := url.Parse(rec.Header().Get("Location"))
		return u.Query().Get("msg")
	}
	if rec := s.upload("acme-web.json", tiny, true, nil); !strings.Contains(msg(rec), "Imported acme/web (1 zones, 1 nodes, 0 edges, 1 rules)") {
		t.Fatalf("import: %d %q", rec.Code, msg(rec))
	}
	if rec := s.upload("acme-web.json", tiny, true, nil); !strings.Contains(msg(rec), "has a map already") {
		t.Errorf("a second import without Replace: %q", msg(rec))
	}
	if rec := s.upload("acme-web.json", tiny, true, url.Values{"replace": {"1"}}); !strings.Contains(msg(rec), "Imported") {
		t.Errorf("replace: %q", msg(rec))
	}
	broken := []byte(`{"repo": "acme/web", "zones": [], "nodes": [{"id": "a", "label": "A", "zone": "nope"}], "edges": [], "rules": []}`)
	if rec := s.upload("bad.json", broken, true, nil); !strings.Contains(msg(rec), `Not imported`) || !strings.Contains(msg(rec), `"nope" is not a zone`) {
		t.Errorf("a broken map: %q", msg(rec))
	}
	if rec := s.upload("acme-web.json", tiny, false, nil); rec.Code != http.StatusForbidden {
		t.Errorf("an import without the page's token: %d, want 403", rec.Code)
	}
	if rec := s.upload("big.json", bytes.Repeat([]byte(" "), maxBody+1), true, nil); rec.Code != http.StatusForbidden {
		t.Errorf("an upload over the cap: %d, want it refused before it is read", rec.Code)
	}
	// A file of several maps lands whole or not at all.
	pair := []byte(`[{"repo": "acme/web", "zones": [{"id": "z", "label": "Z"}], "nodes": [], "edges": [], "rules": []},
	  {"repo": "acme/new", "zones": [{"id": "z", "label": "Z"}], "nodes": [], "edges": [], "rules": []}]`)
	if rec := s.upload("pair.json", pair, true, nil); !strings.Contains(msg(rec), "has a map already") {
		t.Errorf("a pair with one existing: %q", msg(rec))
	}

	_, page := s.get("/settings")
	want(t, page, `id="h-map"`, `<b class="mono">acme/web</b>`, `form="map-import"`, `name="MAP"`, `name="MAP_DB"`, `name="MAP_CONTEXT"`)
	if strings.Contains(page, "acme/new") {
		t.Error("half of a refused pair was imported")
	}

	rec := s.post("/settings/map/export", url.Values{"repo": {"acme/web"}})
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `acme-web.diffcon-map.json`) || !strings.Contains(rec.Body.String(), `"repo": "acme/web"`) {
		t.Errorf("export: %q %q", cd, rec.Body.String())
	}
	if rec := s.post("/settings/map/clear", url.Values{"repo": {"acme/web"}}); !strings.Contains(msg(rec), "Removed the map of acme/web") {
		t.Errorf("clear: %q", msg(rec))
	}
	if rec := s.post("/settings/map/example", url.Values{}); !strings.Contains(msg(rec), "acme/payments and acme/infra") {
		t.Errorf("example: %q", msg(rec))
	}
}

func TestMapSettingsSave(t *testing.T) {
	s, dir := newSettingsSite(t)
	if rec := s.post("/settings", url.Values{"MAP": {"1"}, "MAP_CONTEXT": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	if c := config.LoadFrom(dir); !c.Map || !c.MapContext {
		t.Errorf("saved: Map %v, MapContext %v", c.Map, c.MapContext)
	}
	repo := t.TempDir()
	if err := mkGit(repo); err != nil {
		t.Fatal(err)
	}
	if rec := s.post("/settings", url.Values{"MAP_DB": {filepath.Join(repo, "map.db")}}); !strings.Contains(rec.Body.String(), "git repository") {
		t.Errorf("a map database inside a repo was accepted: %d", rec.Code)
	}
}

func TestFileFill(t *testing.T) {
	var mu sync.Mutex
	saved := map[int64][]string{}
	reads := 0
	f := newFileFill(func(repo string, n int) ([]gh.File, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if n == 2 {
			return nil, errors.New("GitHub said no")
		}
		return []gh.File{{Path: "a.go"}, {Path: "b.go"}}, nil
	}, func(id int64, paths []string) error {
		mu.Lock()
		defer mu.Unlock()
		saved[id] = paths
		return nil
	})
	f.gap = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.run(ctx)
	f.want(store.Review{ID: 1, Repo: "acme/web", Number: 1})
	f.want(store.Review{ID: 1, Repo: "acme/web", Number: 1}) // asked twice: read once
	f.want(store.Review{ID: 2, Repo: "acme/web", Number: 2})
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		done := reads >= 2
		mu.Unlock()
		if done || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads != 2 || len(saved[1]) != 2 || saved[2] != nil {
		t.Errorf("reads %d, saved %v", reads, saved)
	}
	var none *fileFill
	none.want(store.Review{ID: 3}) // the page without a GitHub client: nothing happens
}

func itoa(id int64) string { return strconv.FormatInt(id, 10) }

// mkGit makes dir look like a git work tree.
func mkGit(dir string) error { return os.Mkdir(filepath.Join(dir, ".git"), 0o755) }
