package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/badam1/personal-review-bot/internal/archmap"
	"github.com/badam1/personal-review-bot/internal/gitpath"
)

// Settings › Map: load a map file into the map database, take one out as a file, remove one, or try the example.
// Every one of these answers by going back to the Map section with a message.

// mapSettings is what the Map section shows besides its three settings.
type mapSettings struct {
	Path   string         // the map database, with ~ for the home directory
	Maps   []archmap.Stat // what it holds
	Err    string         // it couldn't be read
	InRepo bool           // MAP_DB points into a git repository: refused
}

func (s *server) mapSettings() mapSettings {
	path := s.cfg().MapDBPath()
	v := mapSettings{Path: tilde(path), InRepo: gitpath.InsideWorkTree(path)}
	if v.InRepo {
		return v
	}
	if _, err := os.Stat(path); err != nil { // nothing loaded yet: reading must not create the file
		return v
	}
	db, err := archmap.Open(path)
	if err != nil {
		v.Err = err.Error()
		return v
	}
	defer db.Close()
	if v.Maps, err = db.Stats(); err != nil {
		v.Err = err.Error()
	}
	return v
}

// backToMap goes back to Settings › Map with msg.
func backToMap(w http.ResponseWriter, r *http.Request, msg string) {
	http.Redirect(w, r, "/settings?at=map&msg="+url.QueryEscape(clipText(msg, 400))+"#map", http.StatusSeeOther)
}

func (s *server) importMap(w http.ResponseWriter, r *http.Request) {
	f, hdr, err := r.FormFile("file")
	if err != nil {
		backToMap(w, r, "Not imported: choose a map file first.")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, archmap.MaxFile+1))
	if err != nil {
		backToMap(w, r, "Not imported: the file couldn't be read.")
		return
	}
	maps, err := archmap.Parse(data)
	if err != nil {
		backToMap(w, r, "Not imported: "+err.Error())
		return
	}
	db, err := archmap.Open(s.cfg().MapDBPath())
	if err != nil {
		backToMap(w, r, "Not imported: "+err.Error())
		return
	}
	defer db.Close()
	replace := r.FormValue("replace") == "1"
	if !replace { // all or nothing: a file of several maps doesn't land half
		have, err := db.Stats()
		if err != nil {
			backToMap(w, r, "Not imported: "+err.Error())
			return
		}
		for _, m := range maps {
			for _, h := range have {
				if strings.EqualFold(h.Repo, m.Repo) {
					backToMap(w, r, fmt.Sprintf("Not imported: %s has a map already. Tick “Replace” to swap it for this file’s.", m.Repo))
					return
				}
			}
		}
	}
	var done []string
	for _, m := range maps {
		if err := db.Import(m, sourceName(hdr.Filename), replace); err != nil {
			backToMap(w, r, "Not imported: "+err.Error())
			return
		}
		done = append(done, fmt.Sprintf("%s (%d zones, %d nodes, %d edges, %d rules)", m.Repo, len(m.Zones), len(m.Nodes), len(m.Edges), len(m.Rules)))
	}
	s.d.Log("map: imported %s", strings.Join(done, ", "))
	msg := "Imported " + strings.Join(done, ", ") + "."
	if !s.cfg().Map {
		msg += " Turn on “Show the map” to see it on the main page."
	}
	backToMap(w, r, msg)
}

func (s *server) exportMap(w http.ResponseWriter, r *http.Request) {
	book, err := archmap.Cached(s.cfg().MapDBPath())
	if err != nil {
		backToMap(w, r, "Not exported: "+err.Error())
		return
	}
	maps, name := book.Maps, "maps"
	if repo := r.FormValue("repo"); repo != "" {
		m := book.For(repo)
		if m == nil {
			backToMap(w, r, "Not exported: no map of "+repo+".")
			return
		}
		maps, name = []*archmap.Map{m}, repo
	}
	if len(maps) == 0 {
		backToMap(w, r, "Nothing to export: no map is loaded.")
		return
	}
	data, err := archmap.Export(maps)
	if err != nil {
		backToMap(w, r, "Not exported: "+err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	// .diffcon-map.json is in .gitignore, so a copy saved into a work tree by mistake still isn't committed.
	h.Set("Content-Disposition", `attachment; filename="`+slug(name)+`.diffcon-map.json"`)
	_, _ = w.Write(append(data, '\n'))
}

func (s *server) clearMap(w http.ResponseWriter, r *http.Request) {
	db, err := archmap.Open(s.cfg().MapDBPath())
	if err != nil {
		backToMap(w, r, "Not removed: "+err.Error())
		return
	}
	defer db.Close()
	repo := r.FormValue("repo")
	n, err := db.Clear(repo)
	switch {
	case err != nil:
		backToMap(w, r, "Not removed: "+err.Error())
	case repo != "" && n == 0:
		backToMap(w, r, "No map of "+repo+" to remove.")
	case repo != "":
		s.d.Log("map: removed the map of %s", repo)
		backToMap(w, r, "Removed the map of "+repo+".")
	default:
		s.d.Log("map: removed every map")
		backToMap(w, r, fmt.Sprintf("Removed every map (%d).", n))
	}
}

// exampleMap loads the made-up example, to try the Map with. A repo that has a map keeps it.
func (s *server) exampleMap(w http.ResponseWriter, r *http.Request) {
	db, err := archmap.Open(s.cfg().MapDBPath())
	if err != nil {
		backToMap(w, r, "Not loaded: "+err.Error())
		return
	}
	defer db.Close()
	var done []string
	for _, m := range archmap.Example() {
		err := db.Import(m, "example", false)
		switch {
		case errors.Is(err, archmap.ErrExists):
		case err != nil:
			backToMap(w, r, "Not loaded: "+err.Error())
			return
		default:
			done = append(done, m.Repo)
		}
	}
	if len(done) == 0 {
		backToMap(w, r, "The example is loaded already.")
		return
	}
	backToMap(w, r, "Loaded the example maps of "+strings.Join(done, " and ")+": a made-up org, to see how the Map works. Remove them when you load your own.")
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// slug makes a repo name safe as a file name: acme/payments becomes acme-payments.
func slug(s string) string {
	s = strings.Trim(unsafeName.ReplaceAllString(s, "-"), "-.")
	if s == "" {
		return "map"
	}
	return clipText(s, 80)
}

// sourceName is where an imported map came from, as the Map section lists it: the uploaded file's name only.
func sourceName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	if name == "." || name == "/" {
		return "upload"
	}
	return clipText(name, 80)
}
