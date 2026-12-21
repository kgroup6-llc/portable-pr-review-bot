package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/badam1/personal-review-bot/internal/store"
)

// The main page sorts every PR into four levels, a pyramid with the most urgent at its narrow top: Needs you, Stuck
// (held back or failed), In progress (running or queued) and Handled today. It lists the level you are on and opens
// one PR of it in a side panel. It works without JavaScript: the level and the PR are in the URL
// (/?level=needs&open=12), and every decision comes back to the next PR of the same level. hud.js swaps the panel in
// place and adds the keys.

const (
	levelNeeds    = "needs"
	levelStuck    = "stuck"
	levelProgress = "progress"
	levelHandled  = "handled"
)

var levelOrder = []string{levelNeeds, levelStuck, levelProgress, levelHandled}

// levels holds each level's reviews, in the order the page lists them.
type levels map[string][]levelRow

// first is the level to open with: the most urgent one with something on it, else Needs you (which says all clear).
func (l levels) first() string {
	for _, k := range levelOrder[:3] {
		if len(l[k]) > 0 {
			return k
		}
	}
	return levelNeeds
}

// levelRow is one PR in a level's list.
type levelRow struct {
	store.Review
	Group   string // the heading this row starts, if any: "Held back", "Failed · last 7 days", "Running", "Queued"
	GroupN  int    // the rows under that heading
	Score   int    // the clearance score, -1 when there is none to show
	Band    string // green | amber | red
	Need    string // what it needs, or how it ended
	Kind    string // the dot's colour: decide | design | approve | open | need | fail | run | ok | post | skip
	When    string // how long it has waited, or when it ended
	Href    string // this page with the PR open in the side panel
	On      bool   // it is the one open in the panel
	Pin     int    // its pin's number on the map shown (0: none)
	Areas   string // the map areas its files touch, comma separated, for the pins
	MapNote string // in the map view, why it has no pin: no map, off the map, another map's, not read yet
}

// tierView is one band of the pyramid.
type tierView struct {
	Key, Label, Sub string
	Count           int
	On, Hot         bool   // the level shown; a level that has something needing a person
	Href            string // the level, with its first PR open
}

type indexPage struct {
	Title, Msg, Token  string
	Refresh            int // the page reloads itself only while no PR is open: a reload would lose what you ticked
	Level              string
	Tiers              []tierView
	Rows               []levelRow
	Heads              []string // the list's column headings
	ListTitle, ListSub string
	Empty              string
	Panel              *panelView
	SpentToday         float64
	SpentWeek          float64
	Threshold          int
	AutoPost, Held     string
	ClosedOut          []store.Review
	Failed             int // failed reviews listed, for Retry all
	AutoReview         bool
	Base               string   // this level's address, with no PR open
	View               string   // list | map
	MapOn              bool     // the Map is on and holds a map: the switch shows
	ListHref, MapHref  string   // the two views of this level
	Map                *mapView // the map shown, in the map view
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := time.Now()
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	waiting, err1 := s.d.Store.AwaitingYou()
	active, err2 := s.d.Store.Active()
	failed, err3 := s.d.Store.Failures(now.Add(-retryWindow))
	held, err4 := s.d.Store.HeldReviews()
	handled, err5 := s.d.Store.Handled(today)
	spentToday, err6 := s.d.Store.Totals(today)
	spentWeek, err7 := s.d.Store.Totals(now.AddDate(0, 0, -7))
	if err := errors.Join(err1, err2, err3, err4, err5, err6, err7); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	lv := s.sortLevels(waiting, held, failed, active, handled)

	level := q.Get("level")
	if !slices.Contains(levelOrder, level) {
		level = lv.first()
	}
	open := q.Get("open")
	if open == "next" && level == levelNeeds && len(lv[levelNeeds]) == 0 && len(lv[levelStuck]) > 0 {
		level = levelStuck // Needs you is clear: lead on to the only other level that needs a person
	}
	if open == "" || open == "next" { // lead with the first PR of the level
		open = ""
		if rows := lv[level]; len(rows) > 0 {
			open = strconv.FormatInt(rows[0].ID, 10)
		}
	}
	rows := lv[level]
	v, asked := viewOf(w, r)
	book := s.book()
	mapOn := book != nil && len(book.Maps) > 0
	if !mapOn {
		v = "list"
	}
	// The list is the default; the map view's own links (rows, levels, the side panel's) keep asking for the map, so it
	// stays while you work in it, and the home page opens on the list again.
	keep := ""
	if v == "map" {
		keep = "&view=map"
	}
	levelBase := "/?level=" + level
	base := levelBase + keep
	for i := range rows {
		rows[i].Href = base + "&open=" + strconv.FormatInt(rows[i].ID, 10)
		rows[i].On = strconv.FormatInt(rows[i].ID, 10) == open
	}

	var mv *mapView
	if v == "map" {
		m := pickMap(book, rows, asked)
		mv = newMapView(m)
		mv.Pinned, mv.Other = s.pinRows(rows, book, m)
		mv.Choices = mapChoices(book, rows, m, base)
	}
	p := indexPage{Title: "DIFFCON", Msg: q.Get("msg"), Token: s.token, Level: level, Rows: rows, Base: base,
		View: v, MapOn: mapOn, ListHref: levelBase, MapHref: levelBase + "&view=map", Map: mv,
		SpentToday: spentToday.CostUSD, SpentWeek: spentWeek.CostUSD, Threshold: s.cfg().Threshold,
		AutoPost: s.cfg().AutoPostSeverities(), Held: s.cfg().HeldSeverities(), Failed: len(failed),
		AutoReview: s.cfg().AutoReview}
	// The tab title carries the count, so a pinned tab shows what waits.
	if len(waiting) > 0 {
		p.Title = fmt.Sprintf("(%d) DIFFCON", len(waiting))
	}
	p.ClosedOut, _ = s.d.Store.ClosedOut(now.Add(-24 * time.Hour))
	p.Tiers = tiers(lv, level, len(held), len(failed), active, handled, keep)
	p.Heads, p.ListTitle, p.ListSub, p.Empty = levelText(level)

	if id, err := strconv.ParseInt(open, 10, 64); err == nil {
		ids := make([]int64, len(rows))
		for i, row := range rows {
			ids[i] = row.ID
		}
		p.Panel = s.panel(id, panelCtx{Level: level, Base: base, IDs: ids, Then: base + "&open=next",
			Confirm: q.Get("confirm") == "1"})
	}
	if q.Get("frag") == "panel" {
		s.renderPanel(w, p.Panel)
		return
	}
	if p.Panel == nil && v != "map" { // a reload would also lose where you panned the map to
		p.Refresh = 60
	}
	s.render(w, "index", p)
}

// sortLevels puts each review on its level, in the order the list shows it.
func (s *server) sortLevels(waiting, held, failed, active, handled []store.Review) levels {
	lv := levels{}
	for _, rev := range waiting {
		fs, _ := s.d.Store.Findings(rev.ID)
		earlier, _ := s.d.Store.EarlierPosted(rev.Repo, rev.Number, rev.ID)
		b := waitingBadges(rev, fs, earlier)[0]
		row := levelRow{Review: rev, Need: b.Text, Kind: b.Kind, When: waited(rev.FinishedAt), Score: -1}
		if rev.Approval > 0 {
			c := rev.Clearance()
			row.Score, row.Band = c.Score, c.Band
		}
		lv[levelNeeds] = append(lv[levelNeeds], row)
	}
	for i, rev := range held {
		row := levelRow{Review: rev, Need: "Not reviewed yet", Kind: "need", When: waited(rev.CreatedAt), Score: -1}
		if i == 0 {
			row.Group, row.GroupN = "Held back", len(held)
		}
		lv[levelStuck] = append(lv[levelStuck], row)
	}
	for i, rev := range failed {
		row := levelRow{Review: rev, Need: "Failed", Kind: "fail", When: waited(rev.FinishedAt), Score: -1}
		if i == 0 {
			row.Group, row.GroupN = "Failed · last 7 days", len(failed)
		}
		lv[levelStuck] = append(lv[levelStuck], row)
	}
	running := 0
	for _, rev := range active {
		if rev.Status == store.Running {
			running++
		}
	}
	for i, rev := range active {
		row := levelRow{Review: rev, Kind: "run", Score: -1}
		switch {
		case i == 0 && rev.Status == store.Running:
			row.Group, row.GroupN = "Running", running
		case i == running:
			row.Group, row.GroupN = "Queued", len(active)-running
		}
		if rev.Status == store.Queued {
			row.When = waited(rev.CreatedAt)
		}
		lv[levelProgress] = append(lv[levelProgress], row)
	}
	for _, rev := range handled {
		o := outcome(rev)
		row := levelRow{Review: rev, Need: o.Text, Kind: o.Kind, When: rev.FinishedAt.Local().Format("15:04"), Score: -1}
		if strings.HasPrefix(rev.Decision, "approved by the bot") {
			row.Need, row.Kind = "Approved on its own", "ok"
		}
		if rev.Approval > 0 {
			c := rev.Clearance()
			row.Score, row.Band = c.Score, c.Band
		}
		lv[levelHandled] = append(lv[levelHandled], row)
	}
	return lv
}

// tiers lays the four levels out as the pyramid's bands.
func tiers(lv levels, on string, held, failed int, active, handled []store.Review, keep string) []tierView {
	running, auto := 0, 0
	for _, r := range active {
		if r.Status == store.Running {
			running++
		}
	}
	for _, r := range handled {
		if strings.HasPrefix(r.Decision, "approved by the bot") {
			auto++
		}
	}
	needs := "all clear"
	if rows := lv[levelNeeds]; len(rows) > 0 {
		oldest := rows[0].FinishedAt
		for _, r := range rows {
			if r.FinishedAt.Before(oldest) {
				oldest = r.FinishedAt
			}
		}
		needs = "oldest waits " + waited(oldest)
	}
	base := fmt.Sprintf("%d approved on its own", auto)
	if len(handled) > 0 {
		base += " · last " + handled[0].FinishedAt.Local().Format("15:04")
	}
	subs := map[string]string{levelNeeds: needs, levelStuck: fmt.Sprintf("%d held · %d failed", held, failed),
		levelProgress: fmt.Sprintf("%d running · %d queued", running, len(active)-running), levelHandled: base}
	labels := map[string]string{levelNeeds: "Needs you", levelStuck: "Stuck", levelProgress: "In progress", levelHandled: "Handled today"}
	out := make([]tierView, len(levelOrder))
	for i, k := range levelOrder {
		n := len(lv[k])
		out[i] = tierView{Key: k, Label: labels[k], Sub: subs[k], Count: n, On: k == on,
			Hot: n > 0 && (k == levelNeeds || k == levelStuck), Href: "/?level=" + k + keep}
	}
	return out
}

// levelText is what the list says on each level: its column headings, title, a line under it, and when empty.
func levelText(level string) (heads []string, title, sub, empty string) {
	switch level {
	case levelStuck:
		return []string{"Score", "Pull request", "Author", "Size", "Problem", "Since"}, "Stuck",
			"Start, retry, or leave them.", "Nothing is stuck."
	case levelProgress:
		return []string{"", "Pull request", "Author", "Size", "Stage", "Waiting"}, "In progress",
			"The bot is on these. Nothing to do.", "Nothing is running or queued."
	case levelHandled:
		return []string{"Score", "Pull request", "Author", "Size", "Outcome", "At"}, "Handled today",
			"What ended today, newest first.", "Nothing handled yet today."
	}
	return []string{"Score", "Pull request", "Author", "Size", "Needs", "Waiting"}, "Needs you",
		"Decide one, and the next one opens.", "Nothing waiting for you. The bot has it."
}

// waited is how long ago t was, short: "40s", "18m", "2h", "3d".
func waited(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	switch d := time.Since(t); {
	case d < time.Minute:
		return fmt.Sprintf("%ds", max(0, int(d.Seconds())))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// withParam adds a query parameter to a local address, whether or not it has a query already.
func withParam(path, key, value string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + key + "=" + url.QueryEscape(value)
}

// weekMix sorts the week's reviews into the pyramid's four levels by where each ended up: still needing you (or
// decided by you), stuck, closed or skipped, and approved on its own. A review a re-review replaced counts once, as the
// re-review.
func weekMix(rs []store.Review) ([]mixTier, int) {
	var you, waiting, stuck, other, bot int
	for _, r := range rs {
		d := r.Decision
		switch {
		case strings.HasPrefix(d, "superseded"):
			continue
		case r.Status == store.AwaitingYou:
			waiting++
		case r.Status == store.Failed || r.Status == store.Held:
			stuck++
		case strings.HasPrefix(d, "approved by the bot"):
			bot++
		case r.Status == store.Done && decidedByYou(d):
			you++
		case r.Status == store.Queued || r.Status == store.Running:
			continue
		default:
			other++
		}
	}
	return []mixTier{
		{Label: "Needed you", Sub: fmt.Sprintf("%d decided · %d waiting", you, waiting), Kind: "need", Count: you + waiting},
		{Label: "Stuck", Sub: "failed or held back", Kind: "fail", Count: stuck},
		{Label: "Closed or skipped", Sub: "merged first, stopped, quiet", Kind: "skip", Count: other},
		{Label: "Approved on its own", Sub: "80+ with nothing to post", Kind: "ok", Count: bot},
	}, you + waiting + stuck + other + bot
}

// statRings are the stats page's readouts drawn as rings: the plan's two limits, how many posted findings held up, and
// how many approvals the bot gave on its own.
func statRings(p statsPage, week []store.Review) []ringView {
	var out []ringView
	if p.HasUsage {
		out = append(out, ringView{Label: "5-hour limit", Value: fmt.Sprintf("%.0f%%", p.FiveHour*100), Kind: usageKind(p.FiveHour),
			Sub: "resets " + p.FiveHourResets.Local().Format("15:04"), Dash: ringDash(p.FiveHour, 34)},
			ringView{Label: "Week limit", Value: fmt.Sprintf("%.0f%%", p.WeekUsage*100), Kind: usageKind(p.WeekUsage),
				Sub: "resets " + p.WeekResets.Local().Format("Mon 15:04"), Dash: ringDash(p.WeekUsage, 34)})
	}
	if posted := p.Week.Posted(); posted > 0 {
		right := 1 - float64(p.Week.Wrong)/float64(posted)
		out = append(out, ringView{Label: "Posted findings held up", Value: fmt.Sprintf("%.0f%%", right*100), Kind: "ok",
			Sub: fmt.Sprintf("%d posted · %d marked wrong", posted, p.Week.Wrong), Dash: ringDash(right, 34)})
	}
	bot, all := 0, 0
	for _, r := range week {
		switch {
		case strings.HasPrefix(r.Decision, "approved by the bot"):
			bot++
			all++
		case strings.Contains(r.Decision, "approved"):
			all++
		}
	}
	if all > 0 {
		share := float64(bot) / float64(all)
		out = append(out, ringView{Label: "Approved on its own", Value: fmt.Sprintf("%.0f%%", share*100), Kind: "ok",
			Sub: fmt.Sprintf("%d of %d approvals", bot, all), Dash: ringDash(share, 34)})
	}
	return out
}

func usageKind(v float64) string {
	if v >= 0.7 {
		return "need"
	}
	return "run"
}

// ringDash is the stroke-dasharray that draws share (0..1) of a circle of radius r.
func ringDash(share, r float64) string {
	c := 2 * math.Pi * r
	return fmt.Sprintf("%.1f %.1f", c*math.Max(0, math.Min(1, share)), c)
}

// decidedByYou says whether a review's decision was yours: posted, approved, skipped or ignored by you. A PR merged or
// closed "before you decided", or a review you stopped, ended without a decision.
func decidedByYou(decision string) bool {
	return strings.Contains(decision, "you") && !strings.Contains(decision, "before you decided") && decision != store.StoppedByYou
}
