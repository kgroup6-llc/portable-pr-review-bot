package web

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/panics"
	"github.com/badam1/personal-review-bot/internal/store"
)

// The Map: the main page's second view of a level. A repo's map (zones, components, arrows) is drawn on a canvas you
// can pan and zoom, and every PR of the level gets a numbered pin on each part of the map its changed files touch.
// The list stays under the canvas, so the keys, the side panel and the pins all point at the same rows. The maps live
// in their own database (MAP_DB), apart from the reviews and outside every repository.

// book is the maps, or nil when the Map is off or the database can't be read.
func (s *server) book() *archmap.Book {
	if !s.cfg().Map {
		return nil
	}
	b, err := archmap.Cached(s.cfg().MapDBPath())
	if err != nil {
		if s.d.Log != nil {
			s.d.Log("map: %v", err)
		}
		return nil
	}
	return b
}

// filesOf is the paths review r's PR changes, and whether they are known. Reviews from before they were recorded get
// them read from GitHub in the background, a few at a time; the page shows them on its next load.
func (s *server) filesOf(r store.Review) ([]string, bool) {
	fs, known, err := s.d.Store.Files(r.ID)
	if err == nil && known {
		return fs, true
	}
	s.fill.want(r)
	return nil, false
}

// fileFill reads the changed files of older reviews from GitHub, one at a time and spaced out: GitHub reads only, no
// Claude. A review whose read failed waits a while before it is tried again.
type fileFill struct {
	mu    sync.Mutex
	tried map[int64]time.Time
	jobs  chan store.Review
	read  func(repo string, number int) ([]gh.File, error)
	save  func(id int64, paths []string) error
	gap   time.Duration
	held  func() bool // GitHub's limit is below the reserve or paused: the backfill, new work, waits (nil: never)
}

const fillRetry = 10 * time.Minute

func newFileFill(read func(string, int) ([]gh.File, error), save func(int64, []string) error) *fileFill {
	return &fileFill{tried: map[int64]time.Time{}, jobs: make(chan store.Review, 200), read: read, save: save, gap: 1500 * time.Millisecond}
}

func (f *fileFill) want(r store.Review) {
	if f == nil || f.read == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tried[r.ID]; ok && time.Since(t) < fillRetry {
		return
	}
	select {
	case f.jobs <- r:
		f.tried[r.ID] = time.Now()
	default: // full: asked again on a later page load
	}
}

func (f *fileFill) run(ctx context.Context) {
	if f == nil || f.read == nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case r := <-f.jobs:
			if f.held != nil && f.held() {
				f.mu.Lock()
				delete(f.tried, r.ID) // asked again on a later page load, once the limit allows
				f.mu.Unlock()
				break
			}
			_ = panics.Do(fmt.Sprintf("changed files of %s#%d", r.Repo, r.Number), func() error {
				files, err := f.read(r.Repo, r.Number)
				if err != nil {
					return err
				}
				paths := make([]string, len(files))
				for i, x := range files {
					paths[i] = x.Path
				}
				return f.save(r.ID, paths)
			})
			select {
			case <-ctx.Done():
				return
			case <-time.After(f.gap):
			}
		}
	}
}

// mapView is one map, drawn.
type mapView struct {
	Repo, Title  string
	Zones        []zoneView
	Nodes        []nodeView
	Edges        []edgeView
	NodeW, NodeH int
	Box          string // the viewBox that fits it all, for a page without script
	Choices      []mapChoice
	Pinned       int // rows of this level with a pin on it
	Other        int // rows of this level in a repo without a map
}

type zoneView struct {
	archmap.Zone
	Depth int // how deep it sits: the outer frames stay faint
}

type nodeView struct {
	archmap.Node
	Left, Top    int  // the box
	LabelY, SubY int  // text baselines
	Down         bool // downstream of the PR the map is opened for (the overlay)
}

type edgeView struct{ From, To, D string }

// mapChoice is one map to switch to, when there are several.
type mapChoice struct {
	Repo, Title, Href string
	N                 int // rows of the level that land on it
	On                bool
}

// newMapView draws m.
func newMapView(m *archmap.Map) *mapView {
	v := &mapView{Repo: m.Repo, Title: m.Title(), NodeW: archmap.NodeW, NodeH: archmap.NodeH}
	depth := map[string]int{}
	parent := map[string]string{}
	for _, z := range m.Zones {
		parent[z.ID] = z.Parent
	}
	for _, z := range m.Zones {
		d := 0
		for p := parent[z.ID]; p != "" && d < 20; p = parent[p] {
			d++
		}
		depth[z.ID] = d
		v.Zones = append(v.Zones, zoneView{Zone: z, Depth: d})
	}
	minX, minY, maxX, maxY := 1<<30, 1<<30, -(1 << 30), -(1 << 30)
	grow := func(x0, y0, x1, y1 int) {
		minX, minY, maxX, maxY = min(minX, x0), min(minY, y0), max(maxX, x1), max(maxY, y1)
	}
	for _, z := range m.Zones {
		grow(z.X, z.Y, z.X+z.W, z.Y+z.H)
	}
	at := map[string]archmap.Node{}
	for _, n := range m.Nodes {
		at[n.ID] = n
		nv := nodeView{Node: n, Left: n.X - archmap.NodeW/2, Top: n.Y - archmap.NodeH/2, LabelY: n.Y + 4, SubY: n.Y + 13}
		if n.Sub != "" {
			nv.LabelY = n.Y - 2
		}
		v.Nodes = append(v.Nodes, nv)
		grow(nv.Left, nv.Top, nv.Left+archmap.NodeW, nv.Top+archmap.NodeH)
	}
	for _, e := range m.Edges {
		v.Edges = append(v.Edges, edgeView{From: e.From, To: e.To, D: edgePath(at[e.From], at[e.To])})
	}
	if minX > maxX {
		minX, minY, maxX, maxY = 0, 0, 400, 200
	}
	v.Box = fmt.Sprintf("%d %d %d %d", minX-20, minY-20, maxX-minX+40, maxY-minY+40)
	return v
}

// edgePath is the curve from a to b: side to side when b is mostly beside a, else top to bottom. It stops 3 units
// short of b, for the arrow head.
func edgePath(a, b archmap.Node) string {
	w, h := archmap.NodeW, archmap.NodeH
	dx, dy := b.X-a.X, b.Y-a.Y
	if 5*max(dx, -dx) >= 4*max(dy, -dy) {
		g := 1
		if dx < 0 {
			g = -1
		}
		x1, x2 := a.X+g*w/2, b.X-g*(w/2+3)
		mx := (x1 + x2) / 2
		return fmt.Sprintf("M%d %dC%d %d %d %d %d %d", x1, a.Y, mx, a.Y, mx, b.Y, x2, b.Y)
	}
	g := 1
	if dy < 0 {
		g = -1
	}
	y1, y2 := a.Y+g*h/2, b.Y-g*(h/2+3)
	my := (y1 + y2) / 2
	return fmt.Sprintf("M%d %dC%d %d %d %d %d %d", a.X, y1, a.X, my, b.X, my, b.X, y2)
}

// viewOf is the main page's view, list or map. The list is the default: the map shows only when the link asks for it
// (view=map), and the map view's own links keep asking, so the home page always opens on the list. Which map to show,
// when there are several, is remembered.
func viewOf(w http.ResponseWriter, r *http.Request) (v, repo string) {
	v, repo = r.URL.Query().Get("view"), r.URL.Query().Get("map")
	if v != "map" {
		v = "list"
	}
	if _, err := r.Cookie("prb_view"); err == nil { // an earlier build remembered the view for a year: forget it
		http.SetCookie(w, &http.Cookie{Name: "prb_view", Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
			SameSite: http.SameSiteStrictMode})
	}
	if repo != "" {
		http.SetCookie(w, &http.Cookie{Name: "prb_map", Value: repo, Path: "/", MaxAge: 365 * 24 * 3600, HttpOnly: true,
			SameSite: http.SameSiteStrictMode})
	} else if c, err := r.Cookie("prb_map"); err == nil {
		repo = c.Value
	}
	return v, repo
}

// pinRows gives each row of the level its areas on m and a pin number, in list order, and says what the rest are:
// on another map, off the map, no map, or not read yet.
func (s *server) pinRows(rows []levelRow, b *archmap.Book, m *archmap.Map) (pinned, unmapped int) {
	num := 0
	for i := range rows {
		r := &rows[i]
		own := b.For(r.Repo)
		switch {
		case own == nil:
			r.MapNote, unmapped = "no map", unmapped+1
			continue
		case own != m:
			r.MapNote = "on the " + own.Title() + " map"
			continue
		}
		files, known := s.filesOf(r.Review)
		if !known {
			r.MapNote = "reading its files…"
			continue
		}
		areas := m.Areas(files)
		if len(areas) == 0 {
			r.MapNote = "off the map"
			continue
		}
		ids := make([]string, len(areas))
		for j, a := range areas {
			ids[j] = a.ID
		}
		num++
		r.Pin, r.Areas = num, strings.Join(ids, ",")
	}
	return num, unmapped
}

// pickMap is the map the level shows: the one asked for, else the one most of the level's PRs land on, else the first.
func pickMap(b *archmap.Book, rows []levelRow, asked string) *archmap.Map {
	if m := b.For(asked); m != nil {
		return m
	}
	best, bestN := b.Maps[0], -1
	for _, m := range b.Maps {
		n := 0
		for _, r := range rows {
			if strings.EqualFold(r.Repo, m.Repo) {
				n++
			}
		}
		if n > bestN {
			best, bestN = m, n
		}
	}
	return best
}

// mapChoices are the maps to switch between, with how many of the level's PRs each holds.
func mapChoices(b *archmap.Book, rows []levelRow, on *archmap.Map, base string) []mapChoice {
	if len(b.Maps) < 2 {
		return nil
	}
	out := make([]mapChoice, 0, len(b.Maps))
	for _, m := range b.Maps {
		n := 0
		for _, r := range rows {
			if strings.EqualFold(r.Repo, m.Repo) {
				n++
			}
		}
		out = append(out, mapChoice{Repo: m.Repo, Title: m.Title(), N: n, On: m == on, Href: withParam(base, "map", m.Repo)})
	}
	return out
}

// landView is the side panel's "Where it lands".
type landView struct {
	Map     string // the map's title
	MapURL  string // the repo's map with this PR's pins, over the page
	Summary string
	Areas   []landArea
	Down    []string // components downstream along the map's arrows
	Off     []string // changed files no rule covers
	Total   int
	Reading bool // the changed files aren't known yet
}

type landArea struct {
	Label, Path, Crit, Owner, Notes string
	Links                           []archmap.Link
	Files                           []string
}

// landing is where review r lands, for the side panel: nil when the Map is off or r's repo has no map.
func (s *server) landing(r store.Review) *landView {
	m := s.book().For(r.Repo)
	if m == nil {
		return nil
	}
	v := &landView{Map: m.Title(), MapURL: fmt.Sprintf("/r/%d/map", r.ID)}
	files, known := s.filesOf(r)
	if !known {
		v.Reading, v.Summary = true, "reading the changed files…"
		return v
	}
	v.Total = len(files)
	areas := m.Areas(files)
	for _, a := range areas {
		la := landArea{Label: a.Label, Path: m.Path(a.ID), Crit: a.Criticality, Files: a.Files}
		if a.Kind == "node" {
			for _, n := range m.Nodes {
				if n.ID == a.ID {
					la.Owner, la.Notes, la.Links = n.Owner, n.Notes, n.Links
				}
			}
		}
		v.Areas = append(v.Areas, la)
	}
	for _, n := range m.Downstream(areas) {
		v.Down = append(v.Down, n.Label)
	}
	_, v.Off = m.Coverage(files)
	switch {
	case len(areas) == 0:
		v.Summary = "not on the map"
	case len(areas) <= 2:
		v.Summary = strings.Join(labelsOf(areas), " · ")
	default:
		v.Summary = strings.Join(labelsOf(areas[:2]), " · ") + fmt.Sprintf(" +%d", len(areas)-2)
	}
	if slices.ContainsFunc(areas, func(a archmap.Area) bool { return a.Criticality == "critical" }) {
		v.Summary += " · critical"
	}
	return v
}

func labelsOf(areas []archmap.Area) []string {
	out := make([]string, len(areas))
	for i, a := range areas {
		out[i] = a.Label
	}
	return out
}

// mapIDs is the level's review ids that have a pin, for tests and the page.
func mapIDs(rows []levelRow) []string {
	var out []string
	for _, r := range rows {
		if r.Pin > 0 {
			out = append(out, strconv.FormatInt(r.ID, 10))
		}
	}
	return out
}

// maxBody caps every posted form, before its token is even read: a map file of archmap.MaxFile and the form around it.
const maxBody = 6 << 20

// mapOverlay is one PR on its repo's map: its pins, and what lies downstream of them.
type mapOverlay struct {
	ID         int64
	Ref, Title string
	Back       string // where Close goes without script: the review
	Level      string // the PR's level, for the pin's colour
	Pins       string // the areas it touches, comma-separated
	Reading    bool   // its changed files aren't known yet
	Map        *mapView
	Land       *landView
}

// reviewMap is /r/{id}/map: the repo's map with this PR's pins and the components downstream of them outlined. With
// ?frag=1 it is the overlay the review page and the side panel open over the page; without script it is a page.
func (s *server) reviewMap(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rev, err := s.d.Store.Get(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	m := s.book().For(rev.Repo)
	if m == nil {
		http.Error(w, "No map for this PR's repo, or the Map is off (Settings › Map).", http.StatusNotFound)
		return
	}
	files, known := s.filesOf(*rev)
	areas := m.Areas(files)
	ids := make([]string, len(areas))
	for i, a := range areas {
		ids[i] = a.ID
	}
	v := newMapView(m)
	down := map[string]bool{}
	for _, n := range m.Downstream(areas) {
		down[n.ID] = true
	}
	for i := range v.Nodes {
		v.Nodes[i].Down = down[v.Nodes[i].ID]
	}
	ov := mapOverlay{ID: rev.ID, Ref: fmt.Sprintf("%s#%d", repoName(rev.Repo), rev.Number), Title: rev.Title,
		Back: fmt.Sprintf("/r/%d", rev.ID), Level: levelKey(rev.Status), Pins: strings.Join(ids, ","), Reading: !known,
		Map: v, Land: s.landing(*rev)}
	if r.URL.Query().Get("frag") == "1" {
		s.render(w, "map-overlay", ov)
		return
	}
	s.render(w, "map-page", ov)
}

// levelKey is the level a review sits on, for the colour of its pin.
func levelKey(status string) string {
	switch status {
	case store.AwaitingYou:
		return levelNeeds
	case store.Held, store.Failed:
		return levelStuck
	case store.Queued, store.Running:
		return levelProgress
	}
	return levelHandled
}
