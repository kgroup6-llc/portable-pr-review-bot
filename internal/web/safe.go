package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/update"
	"github.com/badam1/personal-review-bot/internal/version"
)

// Safe mode is the page the daemon serves instead of reviewing while its configuration has problems (see
// config.ValidateDir): only Settings, with every problem listed above it, so the configuration can be fixed where it is
// usually changed. Nothing else runs: no polling, no reviews, no updates, and GitHub isn't asked. Once a save (or an
// edit by hand) makes the configuration check out, the daemon starts again, normally.
type safeMode struct {
	recheck func() bool // checks the configuration again, and says whether it now checks out
}

// ServeSafe serves the page in safe mode on d.Cfg.WebAddr until ctx ends, with the same host, origin and token checks
// and headers as Serve. recheck is called after each save.
func ServeSafe(ctx context.Context, d pipeline.Deps, recheck func() bool) error {
	token, err := d.Store.CSRFToken()
	if err != nil {
		return err
	}
	about = newAbout(d.Cfg)
	if d.Live == nil {
		d.Live = config.NewLive(d.Cfg)
	}
	s := &server{safe: &safeMode{recheck: recheck}, service: true, d: d, token: token, hosts: d.Cfg.AllowedHosts(), listen: d.Cfg.WebAddr,
		version: version.String(),
		// GitHub isn't asked in safe mode: the account shows as not known.
		accounts: &accountCache{at: time.Now().Add(100 * 365 * 24 * time.Hour), err: errors.New("not asked in safe mode")}}
	for _, h := range s.hosts {
		s.origins = append(s.origins, "http://"+h)
	}
	header = s.headerView
	labelsColumn = func() string { return s.cfg().LabelsColumn() }
	return listen(ctx, d.Cfg.WebAddr, s.guard(s.routes()))
}

// safeAllowed reports whether safe mode serves r: Settings and its editors, and the page's own files, exactly.
func safeAllowed(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if name, ok := strings.CutPrefix(p, "/fonts/"); ok {
			return name == "Inter.woff2"
		}
		return p == "/settings" || slices.Contains(assets, strings.TrimPrefix(p, "/"))
	case http.MethodPost:
		return slices.Contains([]string{"/settings", "/settings/reviewer", "/settings/reviewer/remove", "/settings/prompt",
			"/settings/prompt/reset"}, p)
	}
	return false
}

// safeRefuse answers a request safe mode doesn't serve: a page sends you to Settings, anything else is refused.
func (s *server) safeRefuse(w http.ResponseWriter, r *http.Request) {
	w.Header().Set(update.SafeModeHeader, "1") // so `personal-review-bot update` tells safe mode from a refusal
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	http.Error(w, "safe mode: only Settings can be changed until the configuration's problems are fixed", http.StatusServiceUnavailable)
}

// scope is where this page checks the configuration: as the service when it is the daemon's, else as a shell.
func (s *server) scope() config.Scope {
	if s.service {
		return config.Service
	}
	return config.Shell
}

// configState is what the Settings page says about the configuration on disk: its problems and notes, one line each.
func configState(dir string, scope config.Scope) (problems, notes []string) {
	ns, err := config.ValidateDir(dir, scope)
	for _, n := range ns {
		notes = append(notes, n.String())
	}
	var ps config.Problems
	if errors.As(err, &ps) {
		for _, p := range ps {
			problems = append(problems, p.String())
		}
	} else if err != nil {
		problems = append(problems, err.Error())
	}
	return problems, notes
}
