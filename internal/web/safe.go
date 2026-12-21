package web

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/pipeline"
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
	s := &server{safe: &safeMode{recheck: recheck}, d: d, token: token, hosts: d.Cfg.AllowedHosts(), listen: d.Cfg.WebAddr,
		version: version.String(),
		// GitHub isn't asked in safe mode: the account shows as not known.
		accounts: &accountCache{at: time.Now().Add(100 * 365 * 24 * time.Hour), err: errors.New("not asked in safe mode")}}
	for _, h := range s.hosts {
		s.origins = append(s.origins, "http://"+h)
	}
	header = s.headerView
	labelsColumn = func() string { return s.cfg().LabelsColumn() }
	return listen(ctx, d.Cfg.WebAddr, s.guard(s.safeOnly(s.routes())))
}

// safeOnly lets through what safe mode serves: Settings and its editors, and the page's own files. A page that isn't
// served sends you to Settings; a post that isn't is refused.
func (s *server) safeOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		allowed := p == "/settings" || strings.HasPrefix(p, "/fonts/") ||
			slices.Contains([]string{".js", ".css", ".svg", ".png", ".ico", ".woff2"}, path.Ext(p)) ||
			r.Method == http.MethodPost && slices.Contains([]string{"/settings/reviewer", "/settings/reviewer/remove",
				"/settings/prompt", "/settings/prompt/reset"}, p)
		switch {
		case allowed:
			next.ServeHTTP(w, r)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			http.Redirect(w, r, "/settings", http.StatusSeeOther)
		default:
			http.Error(w, "safe mode: only Settings can be changed until the configuration's problems are fixed", http.StatusServiceUnavailable)
		}
	})
}

// configState is what the Settings page says about the configuration on disk: its problems and notes, one line each.
func configState(dir string) (problems, notes []string) {
	ns, err := config.ValidateDir(dir)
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
