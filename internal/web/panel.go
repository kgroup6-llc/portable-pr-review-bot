package web

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
)

// The side panel shows one PR beside a list: what you can do now first ("Your move", in numbered steps when there are
// findings to pick), then the PR's timeline, and the rest folded away with a one-line summary each. Every form in it
// comes back to the list it sits beside: to the same PR when GitHub or the page refused, to the next PR when done.

// panelCtx is the list the panel sits beside.
type panelCtx struct {
	Level   string  // the main page's level, "" beside History
	Base    string  // the list's address with no PR open
	IDs     []int64 // the list's PRs in order, for up and down
	Then    string  // where a decision goes on to
	Confirm bool    // approving was asked once with high findings still open: the next click approves anyway
}

// panelView is what the panel shows.
type panelView struct {
	R           store.Review
	C           store.Clearance
	Scored      bool   // the verifier rated it: the score means something
	State       string // decide | held | failed | running | queued | done
	Pos, Total  int
	Prev, Next  string // the PRs above and below in the list ("" at an end)
	Close, Full string
	Back, Then  string
	Token       string
	Move        moveView
	Pending     []store.Finding // findings waiting for your decision, ticked to start with
	Design      []store.Finding // design concerns, never posted unless you tick them
	Auto        int             // findings the bot posted on its own
	Earlier     string          // what became of findings posted on earlier reviews, e.g. "2 fixed · 1 still open"
	Remind      int             // of those, still open: you can remind the author on the full review
	Incomplete  bool            // a reviewer failed, so it can't be approved
	Confirm     bool
	ApproveText string
	Events      []tlEvent
	Runs        []store.Run
	RunCost     float64
	Facts       []fact
	Land        *landView // where it lands on the repo's map (nil: no map, or the Map is off)
}

// moveView is the panel's first card: what you can do now.
type moveView struct {
	Title, Text string
	Edge        string // the card's accent: need | fail | run | done
}

type fact struct{ Label, Value string }

// tlEvent is one step of a PR's story: who did what, and when.
type tlEvent struct {
	At, Text string
	Kind     string // author | bot | you | ok | fail | now | live | next
}

// panel builds the side panel for review id beside the list in ctx, or nil if there is no such review.
func (s *server) panel(id int64, ctx panelCtx) *panelView {
	rev, err := s.d.Store.Get(id)
	if err != nil {
		return nil
	}
	fs, _ := s.d.Store.Findings(id)
	self := withParam(ctx.Base, "open", strconv.FormatInt(id, 10))
	p := &panelView{R: *rev, C: rev.Clearance(), Scored: rev.Approval > 0, Token: s.token, Back: self, Then: ctx.Then,
		Close: withParam(ctx.Base, "open", "none"), Full: fmt.Sprintf("/r/%d", id), Total: len(ctx.IDs),
		ApproveText: s.cfg().ApproveText, Confirm: ctx.Confirm}
	if p.Then == "" {
		p.Then = self
	}
	if i := slices.Index(ctx.IDs, id); i >= 0 {
		p.Pos = i + 1
		if i > 0 {
			p.Prev = withParam(ctx.Base, "open", strconv.FormatInt(ctx.IDs[i-1], 10))
		}
		if i+1 < len(ctx.IDs) {
			p.Next = withParam(ctx.Base, "open", strconv.FormatInt(ctx.IDs[i+1], 10))
		}
	}
	for _, f := range fs {
		switch {
		case f.Status == store.Pending && f.Agent == "design":
			p.Design = append(p.Design, f)
		case f.Status == store.Pending:
			p.Pending = append(p.Pending, f)
		case f.Status == store.AutoPosted:
			p.Auto++
		}
	}
	earlier, _ := s.d.Store.EarlierPosted(rev.Repo, rev.Number, rev.ID)
	p.Earlier, _ = summarize(earlier)
	for _, f := range earlier {
		if pipeline.Remindable(f) {
			p.Remind++
		}
	}
	p.Runs, _ = s.d.Store.Runs(id)
	for _, run := range p.Runs {
		p.RunCost += run.CostUSD
	}
	slices.SortStableFunc(p.Runs, func(a, b store.Run) int { return runOrder(a.Agent) - runOrder(b.Agent) })
	p.Facts = facts(*rev)
	p.Land = s.landing(*rev)
	p.Events = s.prTimeline(*rev)

	switch rev.Status {
	case store.AwaitingYou:
		p.State, p.Incomplete = "decide", rev.Error != ""
		p.Move = moveView{Title: "Your move", Edge: "need"}
		switch {
		case p.Incomplete:
			p.Move.Text = "Some reviewers failed, so it can't be approved until a re-review completes: " + rev.Error
		case len(p.Pending)+len(p.Design) == 0:
			p.Move.Text = cleanText(*rev, s.cfg().AutoApprove)
		}
	case store.Held:
		p.State, p.Move = "held", moveView{Title: "Your move", Edge: "fail",
			Text: "Not reviewed yet: it came in while automatic reviews were off. Start it if it is worth your plan."}
	case store.Failed:
		p.State, p.Move = "failed", moveView{Title: "Your move", Edge: "fail", Text: "It failed: " + rev.Error}
	case store.Running, store.Queued:
		p.State = strings.ToLower(rev.Status)
		p.Move = moveView{Title: "Nothing for you yet", Edge: "run",
			Text: "The bot is on it. It lands in Needs you, or is approved on its own if it scores 80 or more with nothing to post."}
		if rev.Status == store.Queued {
			p.Move.Text = "Waiting in line: smaller PRs go first. " + p.Move.Text
		}
	default:
		p.State, p.Move = "done", moveView{Title: "Done", Edge: "done", Text: capitalize(rev.Decision) + "."}
		if rev.Decision == "" {
			p.Move.Text = (outcome(*rev)).Text + "."
		}
	}
	return p
}

// cleanText says why a review with nothing to post still waits for you.
func cleanText(r store.Review, autoApprove bool) string {
	c := r.Clearance()
	switch {
	case r.Approval == 0:
		return "Nothing to post. The verifier gave no confidence to approve on, so it waits for you."
	case !c.Scored:
		return fmt.Sprintf("Nothing to post. It waits only because the risks aren't rated yet (confidence %d%%).", r.Approval)
	case c.Score >= pipeline.AutoApproveAt && !autoApprove:
		return fmt.Sprintf("Nothing to post, and it scores %d: it waits for you because Approve on its own is off.", c.Score)
	case c.Score >= pipeline.AutoApproveAt:
		return fmt.Sprintf("Nothing to post, and it scores %d, but a last check kept it from approving on its own (an earlier finding still open, a check that didn't run, or a PR that changed), so it waits for you.", c.Score)
	}
	held := ""
	if r.ProdRisk >= 5 {
		held = fmt.Sprintf(", held down by production risk %d/10", r.ProdRisk)
	}
	return fmt.Sprintf("Nothing to post: every reviewer and the verifier came back clean. It waits only because %d is under the auto-approve bar of %d%s.",
		c.Score, pipeline.AutoApproveAt, held)
}

// facts are the panel's details, each a label and a value.
func facts(r store.Review) []fact {
	size := fmt.Sprintf("+%d −%d · %d files", r.Additions, r.Deletions, r.Files)
	tier := r.Tier
	if tier == "" {
		tier = "not planned yet"
	} else if r.Models != "" {
		tier += " · " + r.Models
	}
	out := []fact{{"Author", "@" + r.Author}, {"Repo", r.Repo}, {"Size", size}, {"Tier", tier}}
	if len(r.Labels) > 0 {
		out = append(out, fact{"Labels", strings.Join(r.Labels, ", ")})
	}
	if r.Reasons != "" {
		out = append(out, fact{"Why", r.Reasons})
	}
	out = append(out, fact{"Cost", fmt.Sprintf("$%.2f", r.CostUSD)})
	if r.HeadSHA != "" {
		out = append(out, fact{"Commit", r.HeadSHA[:min(7, len(r.HeadSHA))]})
	}
	return out
}

// prTimeline tells the PR's story up to review rev, oldest first: who asked, each review and what it found, what you
// or the bot decided, and where it stands now.
func (s *server) prTimeline(rev store.Review) []tlEvent {
	all, err := s.d.Store.PRReviews(rev.Repo, rev.Number)
	if err != nil {
		return nil
	}
	var rs []store.Review
	for i := len(all) - 1; i >= 0; i-- { // oldest first, up to this review
		if all[i].ID <= rev.ID {
			rs = append(rs, all[i])
		}
	}
	var out []tlEvent
	add := func(t time.Time, kind, text string) { out = append(out, tlEvent{At: when(t), Text: text, Kind: kind}) }
	for i, r := range rs {
		last := i == len(rs)-1
		kind, text := startEvent(r, i == 0)
		add(r.CreatedAt, kind, text)
		switch r.Status {
		case store.Held:
			add(r.CreatedAt, "bot", "Held: automatic reviews were off")
		case store.Failed:
			add(r.FinishedAt, "fail", "Failed: "+clipText(r.Error, 120))
		}
		if !r.FinishedAt.IsZero() && r.Tier != "" && r.Status != store.Failed {
			line := "Reviewed"
			if d := took(r); d != "" {
				line += " in " + d
			}
			line += " · " + r.Tier
			if r.CostUSD > 0 {
				line += fmt.Sprintf(" · $%.2f", r.CostUSD)
			}
			add(r.FinishedAt, "bot", line)
			if fs, err := s.d.Store.Findings(r.ID); err == nil && len(fs) > 0 {
				add(r.FinishedAt, "bot", tallyFindings(fs).Line)
				if n := countStatus(fs, store.AutoPosted); n > 0 {
					add(r.FinishedAt, "bot", "Posted "+plural(n, "finding", "findings")+" on its own")
				}
			}
		}
		if r.Status == store.Done || r.Status == store.Ignored {
			if k, t := decisionEvent(r); t != "" && (!strings.HasPrefix(r.Decision, "superseded") || !last) {
				add(r.FinishedAt, k, t)
			}
		}
		if !last {
			continue
		}
		switch r.Status {
		case store.AwaitingYou:
			if earlier, _ := s.d.Store.EarlierPosted(r.Repo, r.Number, r.ID); len(earlier) > 0 {
				if line, _ := summarize(earlier); line != "" {
					add(r.FinishedAt, "bot", "Earlier findings: "+line)
				}
			}
			if r.Approval > 0 {
				add(r.FinishedAt, "bot", fmt.Sprintf("Score %d: %s", r.Clearance().Score, bandWords(r.Clearance().Band)))
			}
			out = append(out, tlEvent{Text: "Waiting for you · " + waited(r.FinishedAt), Kind: "now"},
				tlEvent{Text: "Next: what you tick goes out under your name; new commits are reviewed again", Kind: "next"})
		case store.Queued:
			out = append(out, tlEvent{Text: "Waiting in line", Kind: "live"}, tlEvent{Text: "Next: the review starts when a slot frees up", Kind: "next"})
		case store.Running:
			for _, st := range reviewSteps(r) {
				switch st.State {
				case "done":
					out = append(out, tlEvent{Text: st.Label, Kind: "bot"})
				case "now":
					out = append(out, tlEvent{At: since(r.StartedAt), Text: st.Label + nonEmpty(" · ", r.Stage), Kind: "live"})
				default:
					out = append(out, tlEvent{Text: st.Label, Kind: "next"})
				}
			}
		case store.Held:
			out = append(out, tlEvent{Text: "Waiting for you to start it", Kind: "now"})
		case store.Failed:
			out = append(out, tlEvent{Text: "Next: a retry reviews its latest commit", Kind: "next"})
		}
	}
	if pr := rev.PR; pr.Over() && !pr.ChangedAt.IsZero() {
		add(pr.ChangedAt, "ok", prTitle(pr))
	}
	return out
}

// startEvent says what started a review.
func startEvent(r store.Review, first bool) (kind, text string) {
	switch r.Source {
	case "manual":
		if r.Deep {
			return "you", "You asked for a deep review"
		}
		if first {
			return "you", "You asked for a review"
		}
		return "you", "You asked for a re-review"
	case "new commits":
		return "author", "New commits at " + r.HeadSHA[:min(7, len(r.HeadSHA))] + ": reviewed again on its own"
	case "activity":
		return "author", "New activity: reviewed again"
	case "re-request":
		return "author", "@" + r.Author + " asked again"
	case "idle":
		return "bot", "Skipped while the PR was quiet"
	}
	if first {
		return "author", "@" + r.Author + " asked you to review"
	}
	return "author", "Review requested again"
}

// decisionEvent is how a review ended, as a step of the PR's story.
func decisionEvent(r store.Review) (kind, text string) {
	d := r.Decision
	switch {
	case d == "":
		return "", ""
	case strings.HasPrefix(d, "superseded"):
		return "bot", "Replaced by the next review"
	case strings.HasPrefix(d, "approved by the bot"):
		return "ok", capitalize(d)
	case strings.Contains(d, "you"):
		return "you", capitalize(d)
	}
	return "bot", capitalize(d)
}

// when is a step's time as the timeline says it: 15:04 today, Mon 15:04 this week, else Jan 2.
func when(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	t = t.Local()
	now := time.Now()
	switch {
	case t.Year() == now.Year() && t.YearDay() == now.YearDay():
		return t.Format("15:04")
	case now.Sub(t) < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("Jan 2")
}

func bandWords(band string) string {
	switch band {
	case "green":
		return "clears on sight"
	case "amber":
		return "glance first"
	}
	return "needs your eyes"
}

func countStatus(fs []store.Finding, status string) int {
	n := 0
	for _, f := range fs {
		if f.Status == status {
			n++
		}
	}
	return n
}

func nonEmpty(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}

// renderPanel writes the panel alone, for hud.js to swap in beside the list.
func (s *server) renderPanel(w http.ResponseWriter, p *panelView) {
	w.Header().Set("Cache-Control", "no-store")
	if p == nil {
		http.NotFound(w, nil)
		return
	}
	s.render(w, "panel", p)
}
