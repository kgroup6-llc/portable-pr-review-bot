// Package daemon is the long-running bot: it polls GitHub for review requests addressed to the user directly,
// runs reviews on a small worker pool, and serves the confirmation page.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/badam1/personal-review-bot/internal/config"
	"github.com/badam1/personal-review-bot/internal/datarepo"
	"github.com/badam1/personal-review-bot/internal/downstream"
	"github.com/badam1/personal-review-bot/internal/gh"
	"github.com/badam1/personal-review-bot/internal/ghapp"
	"github.com/badam1/personal-review-bot/internal/panics"
	"github.com/badam1/personal-review-bot/internal/pipeline"
	"github.com/badam1/personal-review-bot/internal/store"
	"github.com/badam1/personal-review-bot/internal/update"
	"github.com/badam1/personal-review-bot/internal/version"
	"github.com/badam1/personal-review-bot/internal/web"
)

// channelClients builds the GitHub client each channel acts under: a GitHub App installation, its own token, or — the
// common case — the ambient client (left out of the map). It fails fast on a misconfigured channel so a bad token or
// App surfaces at startup, not mid-review. Returns nil when every channel uses the ambient login.
func channelClients(ctx context.Context, channels []config.Channel, ambient *gh.Client, app *ghapp.App) (map[string]*gh.Client, error) {
	clients := map[string]*gh.Client{}
	for _, ch := range channels {
		switch {
		case ch.GitHub.App != "":
			if app == nil {
				return nil, fmt.Errorf("channel %q names a GitHub App installation but GITHUB_APP_ID is not set", ch.Name)
			}
			installID, err := strconv.ParseInt(ch.GitHub.App, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("channel %q: GitHub App installation id %q: %w", ch.Name, ch.GitHub.App, err)
			}
			login, err := app.Login(ctx)
			if err != nil {
				return nil, fmt.Errorf("channel %q github app: %w", ch.Name, err)
			}
			c, err := gh.NewWithAuth(app.Transport(installID), login, fmt.Sprintf("app %s installation %d", app.ID(), installID))
			if err != nil {
				return nil, fmt.Errorf("channel %q github app client: %w", ch.Name, err)
			}
			clients[ch.Name] = c
			log.Printf("channel %q acts as the GitHub App @%s (installation %d)", ch.Name, login, installID)
		default:
			tok, err := ch.GitHub.Token()
			if err != nil {
				return nil, fmt.Errorf("channel %q: %w", ch.Name, err)
			}
			if tok == "" {
				continue // ambient login
			}
			c, err := gh.NewWithToken(tok)
			if err != nil {
				return nil, fmt.Errorf("channel %q github client: %w", ch.Name, err)
			}
			clients[ch.Name] = c
			log.Printf("channel %q acts on GitHub as @%s", ch.Name, c.Login)
		}
	}
	if len(clients) == 0 {
		return nil, nil
	}
	return clients, nil
}

// reviewDeps builds the parts of pipeline.Deps that the poller and the webhook server share: the configured channels,
// their routing, each channel's GitHub identity, and the optional git data store. The caller sets Live and Store (the
// poller's persistent one; a webhook's per-review ephemeral one).
func reviewDeps(ctx context.Context, cfg config.Config, client *gh.Client) (pipeline.Deps, error) {
	channels, err := config.LoadChannels(cfg.ConfigDir, cfg)
	if err != nil {
		return pipeline.Deps{}, fmt.Errorf("channels: %w", err)
	}
	if channels, err = config.SelectChannels(channels, cfg.ChannelSelect); err != nil {
		return pipeline.Deps{}, err
	}
	router, err := config.NewRouter(channels)
	if err != nil {
		return pipeline.Deps{}, err
	}
	var dataRepo *datarepo.Store
	if cfg.DataRepoDir != "" {
		if dataRepo, err = datarepo.Open(cfg.DataRepoDir); err != nil {
			return pipeline.Deps{}, fmt.Errorf("data repo: %w", err)
		}
		log.Printf("recording review outcomes to %s", cfg.DataRepoDir)
	}
	var app *ghapp.App
	if cfg.GitHubAppID != "" {
		key, err := os.ReadFile(cfg.GitHubAppKeyFile)
		if err != nil {
			return pipeline.Deps{}, fmt.Errorf("github app key (GITHUB_APP_KEY_FILE): %w", err)
		}
		if app, err = ghapp.New(cfg.GitHubAppID, key); err != nil {
			return pipeline.Deps{}, fmt.Errorf("github app: %w", err)
		}
	}
	clients, err := channelClients(ctx, channels, client, app)
	if err != nil {
		return pipeline.Deps{}, err
	}
	return pipeline.Deps{Cfg: cfg, GH: client, Log: log.Printf,
		Channels: channels, Router: router, DataRepo: dataRepo, Clients: clients}, nil
}

func Run(ctx context.Context, cfg config.Config) error {
	notes, problems := config.ValidateDir(cfg.ConfigDir, config.Service)
	for _, n := range notes {
		log.Printf("config: %s", n)
	}
	if problems != nil {
		return runSafe(ctx, cfg, problems)
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	client, err := gh.New()
	if err != nil {
		return err
	}
	d, err := reviewDeps(ctx, cfg, client)
	if err != nil {
		return err
	}
	d.Live = config.NewLive(cfg)
	d.Store = st
	channels := d.Channels
	auto := cfg.AutoPostSeverities()
	if auto == "" {
		auto = "no severity"
	}
	// The TUI runs without a GitHub client, so the login is left here for it to read.
	_ = st.SetMeta("login", client.Login)
	log.Printf("personal-review-bot %s started for @%s (orgs %s, every %s, auto-post ≥ %d%% for %s, page %s)",
		version.String(), client.Login, cfg.OrgsLabel(), cfg.PollInterval, cfg.Threshold, auto, cfg.WebURL())
	if len(channels) > 1 || (len(channels) == 1 && channels[0].Name != "default") {
		var names []string
		for _, ch := range channels {
			names = append(names, ch.Name)
		}
		log.Printf("channels: %s", strings.Join(names, ", "))
	}

	if err := st.ResetRunning(); err != nil {
		return err
	}
	// Heal any auto review left waiting or queued for a PR already known merged or closed: once a PR's state is
	// settled it is never asked about again, so one that slipped through before the close-out logic reached it would
	// otherwise sit in the list for good.
	if n, err := st.CloseOutKnownOver(); err != nil {
		log.Printf("closing out reviews of merged or closed PRs: %v", err)
	} else if n > 0 {
		log.Printf("closed out %d review(s) of PRs already merged or closed", n)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	upd := newUpdater(d, client, exe)
	if done, ok := update.Started(st, version.String()); ok { // a start ends whatever update was under way
		log.Printf("updated from %s to %s", done.From, done.To)
	}
	go upd.loop(ctx)
	if st.Meta("seeded") == "" {
		if err := seed(d); err != nil {
			return fmt.Errorf("first run: %w", err)
		}
	}

	go servePage(ctx, func(ctx context.Context) error { return web.Serve(ctx, d, upd) }, sleepCtx)
	queue := newFairQueue()
	for i := range max(cfg.MaxParallel, maxWorkers) {
		go worker(ctx, d, upd, queue, i)
	}
	go watchPRs(ctx, d)
	go watchDownstream(ctx, d)

	tick := time.NewTicker(pollCheckEvery)
	defer tick.Stop()
	var next time.Time
	for {
		cur := d.Current()
		// Round(0) drops the monotonic reading, so the times compare by the wall clock, which runs on while asleep.
		if now := time.Now().Round(0); pollDue(now, next, cur.Cfg.PollInterval) {
			next = now.Add(cur.Cfg.PollInterval)
			ok := false
			_ = panics.Do("poll", func() error { ok = poll(cur); return nil })
			if !ok {
				next = now.Add(min(pollRetry, cur.Cfg.PollInterval))
			}
		}
		select {
		case <-ctx.Done():
			log.Printf("personal-review-bot stopping")
			waitCleanups()
			return nil
		case <-upd.drain:
			if upd.waitIdle(ctx) != nil {
				log.Printf("personal-review-bot stopping")
				waitCleanups()
				return nil
			}
			waitCleanups()
			log.Printf("personal-review-bot restarting into %s", upd.version())
			update.SetState(st, "restarting into "+upd.version())
			update.Restarting(st, version.String())
			return ErrRestart
		case <-tick.C:
		}
	}
}

// waitCleanups gives the clean-ups of failed posts under way (see gh.WaitForCleanups) up to gh.CleanupBudget to finish
// before the daemon stops or restarts; one cut off is logged, to delete by hand.
func waitCleanups() {
	ctx, cancel := context.WithTimeout(context.Background(), gh.CleanupBudget)
	defer cancel()
	gh.WaitForCleanups(ctx, log.Printf)
}

// servePage runs the page until ctx ends. A panic in it is caught and the page started again, after a pause that
// doubles from pageRestartFirst up to pageRestartMax, so a page that keeps failing doesn't spin; one that ran a while
// before it failed starts from the shortest pause again. Each try gets a context of its own, ended with it, so what it
// started (its shutdown watch, the files backfill) ends too. An error (the address is taken) stops it, as before.
func servePage(ctx context.Context, serve func(context.Context) error, sleep func(context.Context, time.Duration) error) {
	wait := pageRestartFirst
	for {
		try, cancel := context.WithCancel(ctx)
		started := time.Now()
		err := panics.Do("confirmation page", func() error { return serve(try) })
		cancel()
		var pe *panics.Error
		if !errors.As(err, &pe) {
			if err != nil {
				log.Printf("confirmation page stopped: %v", err)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > pageHealthy {
			wait = pageRestartFirst
		}
		log.Printf("confirmation page: starting it again in %v, after a panic", wait)
		if sleep(ctx, wait) != nil {
			return
		}
		wait = min(2*wait, pageRestartMax)
	}
}

const (
	pageRestartFirst = time.Second
	pageRestartMax   = time.Minute
	pageHealthy      = 5 * time.Minute // a page up this long before a panic starts again from the shortest pause
)

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// When to poll for review requests. Go's timers on a Mac don't count the time it sleeps, so a ticker of the poll
// interval came up to an interval late after a wake, the bar saying "Not watching" meanwhile. Instead the loop looks
// often and polls once the wall clock says one is due. A poll that failed is tried again sooner.
const (
	pollCheckEvery = 10 * time.Second
	pollRetry      = 30 * time.Second
)

// pollDue says whether a poll planned for next is due at now: once its time has come, and at once when it is further
// off than a whole interval (the clock was set back, or the interval shortened on the Settings page).
func pollDue(now, next time.Time, interval time.Duration) bool {
	return !now.Before(next) || next.Sub(now) > interval
}

// How the state of the PRs on the page is kept current: often for those waiting for you, since one merged or closed
// meanwhile leaves "Needs you", and now and then for the rest of the last month's, for the lists' icons. A merged or
// closed PR isn't asked about again.
const (
	prCheckEvery   = time.Minute
	prWaitingEvery = 10 * time.Minute
	prOtherEvery   = time.Hour
	prRecent       = 30 * 24 * time.Hour
	prBatch        = 10 // GitHub calls per check, so a first run over a long history spreads over a few minutes
)

// watchPRs keeps the PRs' states current until ctx ends. It runs apart from the poll, so a slow GitHub can't hold
// up new review requests.
func watchPRs(ctx context.Context, d pipeline.Deps) {
	tick := time.NewTicker(prCheckEvery)
	defer tick.Stop()
	for {
		_ = panics.Do("PR states", func() error { checkPRs(d.Current(), d.GH.GetPR, time.Now()); return nil })
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// checkPRs asks GitHub for the state of the PRs due a check and records it. A PR merged or closed while a review of
// it waited for you leaves "Needs you".
func checkPRs(d pipeline.Deps, get func(repo string, number int) (gh.PR, error), now time.Time) {
	if _, paused := d.GH.Paused(); paused {
		return // a background check is new work: it waits while GitHub's limit is below the reserve or paused
	}
	due, err := d.Store.PRsToCheck(now.Add(-prWaitingEvery), now.Add(-prOtherEvery), now.Add(-prRecent), prBatch)
	if err != nil {
		log.Printf("PR states: %v", err)
		return
	}
	for _, k := range due {
		pr, err := get(k.Repo, k.Number)
		if rateLimited(err) {
			return // the rest wait for the reset, unmarked, so they are first in line after it
		}
		if err != nil {
			log.Printf("%s#%d: couldn't read the PR's state: %v", k.Repo, k.Number, err)
			_ = d.Store.TouchPR(k.Repo, k.Number)
			continue
		}
		st := pipeline.PRStatus(pr)
		if err := d.Store.SetPRStatus(k.Repo, k.Number, st); err != nil {
			log.Printf("%s#%d: %v", k.Repo, k.Number, err)
			continue
		}
		if n, err := pipeline.CloseOutIfOver(d.Store, k.Repo, k.Number, st); err != nil {
			log.Printf("%s#%d: %v", k.Repo, k.Number, err)
		} else if n > 0 {
			log.Printf("%s#%d: %s before you decided, so it no longer needs you", k.Repo, k.Number, st.State)
		}
	}
}

// How often what became of a posted finding is read: findings are checked off the poll loop, in small batches, and one
// read within downstreamFresh is left for later. A finding stops being checked once its PR is merged or closed, or once
// its review is older than downstreamWindow, so the work can't grow with every finding the bot ever posts.
const (
	downstreamCheckEvery = time.Minute
	downstreamFresh      = 6 * time.Hour
	downstreamWindow     = 90 * 24 * time.Hour
	downstreamBatch      = 10 // one GitHub call per PR in the batch, so a first run spreads over a few minutes
)

// watchDownstream reads what became of posted findings on GitHub until ctx ends. Like watchPRs it runs apart from the
// poll, so a slow GitHub can't hold up new review requests.
func watchDownstream(ctx context.Context, d pipeline.Deps) {
	tick := time.NewTicker(downstreamCheckEvery)
	defer tick.Stop()
	for {
		_ = panics.Do("downstream", func() error {
			checkDownstream(d.Current(), d.GH.ReviewThreads, time.Now())
			return nil
		})
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// checkDownstream reads the review threads of the PRs whose posted findings are due a check, matches each finding to
// the bot's own thread with pipeline.MatchThread (so a colleague's thread on the same line is never taken for it), and
// records what became of it. Findings are grouped by PR, one fetch each; a PR that can't be read is logged and its
// findings wait their turn with any signal already seen kept, rather than being erased to unknown.
func checkDownstream(d pipeline.Deps, threadsOf func(repo string, number int) ([]gh.Thread, error), now time.Time) {
	if _, paused := d.GH.Paused(); paused {
		return // as checkPRs
	}
	before := now.Add(-downstreamFresh).UTC().Format(time.RFC3339)
	since := now.Add(-downstreamWindow).UTC().Format(time.RFC3339)
	due, err := d.Store.PostedToCheck(before, since, downstreamBatch)
	if err != nil {
		log.Printf("downstream: %v", err)
		return
	}
	at := now.UTC().Format(time.RFC3339)
	type key struct {
		repo   string
		number int
	}
	groups := map[key][]store.PostedFinding{}
	var order []key
	for _, pf := range due {
		k := key{pf.Repo, pf.Number}
		if _, seen := groups[k]; !seen {
			order = append(order, k)
		}
		groups[k] = append(groups[k], pf)
	}
	for _, k := range order {
		threads, err := threadsOf(k.repo, k.number)
		if rateLimited(err) {
			return // the rest wait for the reset, unmarked: marking them would put them off for downstreamFresh
		}
		if err != nil {
			log.Printf("downstream %s#%d: %v", k.repo, k.number, err)
			for _, pf := range groups[k] {
				_ = d.Store.SetDownstream(pf.ID, string(downstream.Unknown), at) // defer; a known signal is kept
			}
			continue
		}
		for _, pf := range groups[k] {
			sig := downstream.Unknown
			if t, ok := pipeline.MatchThread(pf.Finding, threads, d.GH.Login, d.Cfg.Watermark); ok {
				sig = downstream.Interpret(downstreamState(t))
			}
			if err := d.Store.SetDownstream(pf.ID, string(sig), at); err != nil {
				log.Printf("downstream %s#%d: %v", k.repo, k.number, err)
			}
		}
	}
}

// downstreamState reads the observable state of the bot's matched thread: resolved, the 👍/👎 on its first (the bot's)
// comment, and how many replies followed. The thread was matched to the finding, so the comment exists.
func downstreamState(t gh.Thread) downstream.State {
	st := downstream.State{Exists: true, Resolved: t.Resolved}
	if len(t.Comments) > 0 {
		st.ThumbsUp = t.Comments[0].ThumbsUp
		st.ThumbsDown = t.Comments[0].ThumbsDown
		st.Replies = len(t.Comments) - 1
	}
	return st
}

// seed records the requests that were already open when the bot first started as skipped, so it doesn't fire off
// a burst of reviews; they can be queued from the TUI.
// requested lists the open review requests addressed to you, and says so when GitHub matched more than its search
// returns (gh.SearchMax): the ones left out are never reviewed.
func requested(d pipeline.Deps) ([]gh.PR, error) {
	prs, total, err := d.GH.RequestedFromMe(d.PollOrgs())
	if err != nil {
		return nil, err
	}
	if total > gh.SearchMax {
		log.Printf("GitHub matched %d open review requests for you but its search returns no more than %d: %d are not being looked at. Narrow ORG.",
			total, gh.SearchMax, total-gh.SearchMax)
	}
	return prs, nil
}

func seed(d pipeline.Deps) error {
	prs, err := requested(d)
	if err != nil {
		return err
	}
	for _, pr := range prs {
		channel, owned := d.RouteChannel(pr.Repo)
		if !owned {
			continue
		}
		if _, err := d.Store.Insert(&store.Review{Repo: pr.Repo, Number: pr.Number, URL: pr.URL, Title: pr.Title,
			Author: pr.Author, HeadSHA: pr.HeadSHA, Status: store.Ignored, Source: "auto", Channel: channel,
			Decision: "requested before personal-review-bot started (press r in the TUI to review)"}); err != nil {
			return err
		}
	}
	log.Printf("first run: %d already-open request(s) recorded as skipped", len(prs))
	return d.Store.SetMeta("seeded", time.Now().UTC().Format(time.RFC3339))
}

// maxQueuedPerPoll is how many reviews one poll queues on its own. Reading every page of the search, the first poll
// after an upgrade (or after a long pause) can find hundreds of requests never seen; the rest wait, unrecorded, for
// the next polls, newest first. What you queue by hand, and webhook reviews, aren't counted.
const maxQueuedPerPoll = 20

// poll queues the PRs that need a review, and says whether GitHub answered. While GitHub's limit for the account is
// below the reserve or paused, it doesn't ask (the limiter logged why, once).
func poll(d pipeline.Deps) bool {
	if _, paused := d.GH.Paused(); paused {
		return false
	}
	prs, err := requested(d)
	if err != nil {
		if !rateLimited(err) { // a pause is logged once, when it begins, not on every try
			log.Printf("poll: %v", err)
		}
		return false
	}
	_ = d.Store.SetMeta("last_poll", time.Now().UTC().Format(time.RFC3339))
	queueRequested(d, prs, time.Now())
	return true
}

// queueRequested records the state of each requested PR and queues those that need a review: at most
// maxQueuedPerPoll, the most recently updated first.
func queueRequested(d pipeline.Deps, prs []gh.PR, now time.Time) {
	type candidate struct {
		pr      gh.PR
		channel string
		source  string
	}
	var due []candidate
	for _, pr := range prs {
		_ = d.Store.SetPRStatus(pr.Repo, pr.Number, pipeline.PRStatus(pr)) // open or draft: the search finds only those
		if (pr.Draft && d.Cfg.SkipDrafts) || d.Store.IsIgnored(pr.Repo, pr.Number) {
			continue
		}
		channel, owned := d.RouteChannel(pr.Repo)
		if !owned {
			continue // no channel this instance runs owns this repo
		}
		last, err := d.Store.Latest(pr.Repo, pr.Number)
		if err != nil {
			log.Printf("%s#%d: %v", pr.Repo, pr.Number, err)
			continue
		}
		if idle(pr, d.Cfg.MaxAge, now) {
			if last == nil { // record it once, so it shows in the TUI and can be reviewed with r
				days := int(d.Cfg.MaxAge.Hours() / 24)
				_, _ = d.Store.Insert(&store.Review{Repo: pr.Repo, Number: pr.Number, URL: pr.URL, Title: pr.Title,
					Author: pr.Author, HeadSHA: pr.HeadSHA, Status: store.Ignored, Source: idleSkip, Channel: channel,
					Decision: fmt.Sprintf("no activity for %d days (press r in the TUI to review)", days)})
				log.Printf("%s#%d: skipped, no activity since %s", pr.Repo, pr.Number, lastActivity(pr).Format("2006-01-02"))
			}
			continue
		}
		if source := reviewReason(pr, last); source != "" {
			due = append(due, candidate{pr, channel, source})
		}
	}
	slices.SortStableFunc(due, func(a, b candidate) int { return b.pr.UpdatedAt.Compare(a.pr.UpdatedAt) })
	if len(due) > maxQueuedPerPoll {
		log.Printf("%d PRs need a review: queueing the %d most recently updated now, the other %d on the next polls",
			len(due), maxQueuedPerPoll, len(due)-maxQueuedPerPoll)
		due = due[:maxQueuedPerPoll]
	}
	for _, c := range due {
		pr := c.pr
		if _, err := d.Store.Insert(&store.Review{Repo: pr.Repo, Number: pr.Number, URL: pr.URL, Title: pr.Title,
			Author: pr.Author, HeadSHA: pr.HeadSHA, Status: store.Queued, Source: c.source, Channel: c.channel,
			Additions: pr.Additions, Deletions: pr.Deletions, Files: pr.Files}); err != nil {
			log.Printf("queue %s#%d: %v", pr.Repo, pr.Number, err)
			continue
		}
		log.Printf("%s#%d: queued (%s, by @%s)", pr.Repo, pr.Number, c.source, pr.Author)
	}
}

// idle reports whether a PR has had no activity (commits, comments, reviews, edits) for longer than maxAge (0 = no
// limit), however long ago it was opened. Only automatic reviews check it; a PR queued by hand is always reviewed.
func idle(pr gh.PR, maxAge time.Duration, now time.Time) bool {
	last := lastActivity(pr)
	return maxAge > 0 && !last.IsZero() && now.Sub(last) > maxAge
}

// idleSkip is the source of the record left for a PR skipped as idle, so that activity on it brings it back.
const idleSkip = "idle"

func lastActivity(pr gh.PR) time.Time {
	if pr.UpdatedAt.IsZero() {
		return pr.CreatedAt
	}
	return pr.UpdatedAt
}

// newCommitsCooldown keeps a burst of pushes from triggering a review per push.
const newCommitsCooldown = 15 * time.Minute

// reviewReason says why a requested PR should be (re)reviewed now, or "" if it shouldn't. It is only asked about PRs
// that aren't idle.
func reviewReason(pr gh.PR, last *store.Review) string {
	switch {
	case last == nil:
		return "auto"
	case last.Status == store.Queued || last.Status == store.Running || last.Status == store.Held:
		return ""
	case !pr.RequestedAt.IsZero() && pr.RequestedAt.After(last.CreatedAt):
		return "re-request" // the author asked again, typically after answering or pushing fixes
	case pr.HeadSHA != last.HeadSHA && time.Since(last.CreatedAt) > newCommitsCooldown:
		return "new commits"
	case last.Status == store.Ignored && last.Source == idleSkip:
		return "activity" // skipped while nobody touched it; it has had activity since
	}
	return ""
}

// maxWorkers is how many workers the daemon starts at least: as many reviews at a time as the Settings page offers,
// so changing that there needs no restart.
const maxWorkers = 4

// worker runs queued reviews until ctx ends or an update is installed. Worker n only takes reviews while PARALLEL is
// above n, so the number running follows the setting. It counts a review as running from before it claims one, so
// the restart after an update can't slip in between the claim and the review. A panic is caught per review (the review
// fails, see pipeline.Run) and per turn here, so one bad review or claim never stops the worker or the daemon.
func worker(ctx context.Context, d pipeline.Deps, upd *updater, queue *fairQueue, n int) {
	for ctx.Err() == nil && !upd.draining() {
		worked := false
		_ = panics.Do(fmt.Sprintf("worker %d", n), func() error {
			worked = work(ctx, d, upd, queue, n)
			return nil
		})
		if worked {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}

// work claims one queued review and runs it, and says whether there was one.
func work(ctx context.Context, d pipeline.Deps, upd *updater, queue *fairQueue, n int) bool {
	cur := d.Current()
	upd.running.Add(1)
	defer upd.running.Add(-1)
	if n >= cur.Cfg.MaxParallel {
		return false
	}
	r, err := queue.claim(cur)
	if err != nil {
		log.Printf("queue: %v", err)
	}
	if r == nil {
		return false
	}
	if err := pipeline.Run(ctx, cur, r.ID); err != nil {
		log.Printf("%s#%d: %v", r.Repo, r.Number, err)
	}
	return true
}

// rateLimited reports whether err is a call held back by GitHub's rate limit, which the client logged when it began.
func rateLimited(err error) bool {
	var rl *gh.RateLimitError
	return errors.As(err, &rl)
}
