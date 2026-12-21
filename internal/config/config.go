// Package config holds personal-review-bot's settings. Each one is read from a PERSONAL_REVIEW_BOT_* environment
// variable, then from config.env in the config directory, then falls back to its default.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Config struct {
	Orgs          []string      // only review PRs in these GitHub orgs (empty = anywhere)
	PollInterval  time.Duration // how often to ask GitHub for new review requests
	Threshold     int           // verified certainty (0-100) at which a confirmed finding is posted without asking
	AutoPost      []string      // severities posted without asking, from low to high (empty = none)
	ApproveText   string        // said with your first approval of a PR ("" = approve without a comment)
	WebAddr       string        // confirmation page; 127.0.0.1 only
	MaxParallel   int           // reviews running at the same time
	AgentTimeout  time.Duration // per Claude run
	AutoReview    bool          // review new requests on its own; off: they wait on the page until you start them
	AutoApprove   bool          // approve on its own a review that scores at least 80/100 with nothing to post
	UseCredits    bool          // while usage credits have room, reviews keep the usual models however full the plan is
	SaveAt        int           // % of the Claude plan's 5-hour or weekly limit from which reviews use cheaper models
	MinAt         int           // % from which they use the cheapest, at low effort, without the design review
	SkipDrafts    bool
	MaxAge        time.Duration // don't review PRs automatically that have had no activity for this long (0 = no limit)
	Watermark     string        // footer on every comment the bot posts, followed by the finding's confidence
	UpdateCheck   bool          // look for new releases every hour, to offer them on the page and in the TUI
	UpdateRepo    string        // the GitHub repo releases come from
	ShowLabels    []string      // prefixes of the PR labels shown beside its size, e.g. risk/
	LabelsTitle   string        // the heading of the lists' column of those labels ("" = named after them)
	Map           bool          // show the Map: where each PR lands in your infrastructure
	MapDB         string        // the map database's path ("" = map.db in the state folder); never in a repo
	MapContext    bool          // tell the reviewers where a PR lands on the map
	ConfigDir     string        // config.env
	StateDir      string        // SQLite database
	CacheDir      string        // repo clones and per-review worktrees
	ChannelSelect string        // CHANNELS: which of the configured channels this instance runs (empty = all)
	DataRepoDir   string        // DATA_REPO: a git work tree where durable review records are committed (empty = none)
	// GitHub App: process-level credentials shared by channels that act as the App (each names its own installation).
	GitHubAppID      string // GITHUB_APP_ID: the App's id (App ID or client id); empty = no App configured
	GitHubAppKeyFile string // GITHUB_APP_KEY_FILE: path to the App's private-key PEM
	WebhookAddr      string // WEBHOOK_ADDR: the webhook server's listen address (empty = :8080)
}

// Load reads the settings. The environment wins over config.env, so a one-off run can override the file.
func Load() Config {
	home, _ := os.UserHomeDir()
	dir := os.Getenv("PERSONAL_REVIEW_BOT_CONFIG_DIR")
	if dir == "" {
		dir = filepath.Join(xdg("XDG_CONFIG_HOME", filepath.Join(home, ".config")), "personal-review-bot")
	}
	return LoadFrom(dir)
}

// LoadFrom reads the settings with dir as the config directory: what the Settings page reads back after it saves.
func LoadFrom(dir string) Config {
	home, _ := os.UserHomeDir()
	s := settings(readEnvFile(filepath.Join(dir, "config.env")))
	return Config{
		Orgs:             orgs(s),
		PollInterval:     time.Duration(s.int("POLL_SECONDS")) * time.Second,
		Threshold:        s.int("THRESHOLD"),
		AutoPost:         autoPost(s),
		ApproveText:      s.str("APPROVE_TEXT", Defaults["APPROVE_TEXT"]),
		WebAddr:          s.str("ADDR", Defaults["ADDR"]),
		MaxParallel:      s.int("PARALLEL"),
		AgentTimeout:     time.Duration(s.int("AGENT_TIMEOUT_MINUTES")) * time.Minute,
		AutoReview:       s.str("AUTO_REVIEW", Defaults["AUTO_REVIEW"]) == "1",
		AutoApprove:      s.str("AUTO_APPROVE", Defaults["AUTO_APPROVE"]) == "1",
		UseCredits:       s.str("USE_CREDITS", Defaults["USE_CREDITS"]) == "1",
		SaveAt:           s.int("SAVE_AT"),
		MinAt:            s.int("MIN_AT"),
		SkipDrafts:       s.str("SKIP_DRAFTS", Defaults["SKIP_DRAFTS"]) == "1",
		MaxAge:           time.Duration(s.int("MAX_AGE_DAYS")) * 24 * time.Hour,
		Watermark:        s.str("WATERMARK", Defaults["WATERMARK"]),
		UpdateCheck:      s.str("UPDATE_CHECK", Defaults["UPDATE_CHECK"]) == "1",
		UpdateRepo:       s.str("UPDATE_REPO", Defaults["UPDATE_REPO"]),
		ShowLabels:       list(s.str("SHOW_LABELS", Defaults["SHOW_LABELS"])),
		LabelsTitle:      strings.TrimSpace(s.str("LABELS_TITLE", Defaults["LABELS_TITLE"])),
		Map:              s.str("MAP", Defaults["MAP"]) == "1",
		MapDB:            strings.TrimSpace(s.str("MAP_DB", Defaults["MAP_DB"])),
		MapContext:       s.str("MAP_CONTEXT", Defaults["MAP_CONTEXT"]) == "1",
		ConfigDir:        dir,
		StateDir:         s.str("STATE_DIR", filepath.Join(xdg("XDG_STATE_HOME", filepath.Join(home, ".local", "state")), "personal-review-bot")),
		CacheDir:         s.str("CACHE_DIR", filepath.Join(xdg("XDG_CACHE_HOME", filepath.Join(home, ".cache")), "personal-review-bot")),
		ChannelSelect:    s.str("CHANNELS", ""),
		DataRepoDir:      s.str("DATA_REPO", ""),
		GitHubAppID:      s.str("GITHUB_APP_ID", ""),
		GitHubAppKeyFile: s.str("GITHUB_APP_KEY_FILE", ""),
		WebhookAddr:      s.str("WEBHOOK_ADDR", ""),
	}
}

func (c Config) DBPath() string { return filepath.Join(c.StateDir, "reviews.db") }

// MapDBPath is where the map database lives: MAP_DB, with ~ for the home directory, or map.db beside the reviews.
func (c Config) MapDBPath() string {
	if c.MapDB == "" {
		return filepath.Join(c.StateDir, "map.db")
	}
	if rest, ok := strings.CutPrefix(c.MapDB, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return c.MapDB
}

// orgName matches the shape of a GitHub organisation login: letters and digits with single hyphens between them.
// Anything else would become a second qualifier in the search (a space starts one), so Validate refuses it.
// The length is checked separately: each repetition here can take two characters, so a count on it would bound
// the hyphens, not the name.
var orgName = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9])*$`)

// orgMax is the longest a GitHub organisation login can be.
const orgMax = 39

// ValidOrg reports whether s is usable as an org in the search ORG drives.
func ValidOrg(s string) bool { return len(s) <= orgMax && orgName.MatchString(s) }

// orgs reads ORG: one org or several, separated by commas or spaces. A space is as likely as a comma to be typed
// between two names, and taking it would otherwise leave "acme umbrella" as one value, which reads as the org acme
// plus a free-text search for "umbrella". Duplicates, in any case, collapse.
func orgs(s settings) []string { return SplitOrgs(s.str("ORG", Defaults["ORG"])) }

// SplitOrgs reads an ORG value as the list it is. The Settings page checks what someone typed with it, so that
// what it accepts and what the bot then searches cannot drift apart.
func SplitOrgs(v string) []string {
	var out []string
	for _, o := range words(v) {
		if !slices.ContainsFunc(out, func(h string) bool { return strings.EqualFold(h, o) }) {
			out = append(out, o)
		}
	}
	return out
}

// Validate reports a setting that would make the bot review the wrong PRs rather than simply not work, so the
// command can stop instead of carrying on with it. ORG is the one that matters: it decides whose PRs are reviewed,
// and a value that is not an organisation name ends up as another qualifier in the GitHub search, which can widen
// what the bot picks up (a "repo:" of its own) or narrow it to nothing, neither of them visibly.
func (c Config) Validate() error {
	var bad []string
	for _, o := range c.Orgs {
		if !ValidOrg(o) {
			bad = append(bad, strconv.Quote(o))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("ORG: %s is not a GitHub organisation name; separate several with commas, e.g. ORG=acme,umbrella",
			strings.Join(bad, ", "))
	}
	return nil
}

// OrgsLabel names the orgs being reviewed, for the log line: "acme", "acme, umbrella", or "any" when ORG is unset.
func (c Config) OrgsLabel() string {
	if len(c.Orgs) == 0 {
		return "any"
	}
	return strings.Join(c.Orgs, ", ")
}

var severities = []string{"low", "medium", "high"}

// autoPost reads AUTO_POST, the severities posted without asking (default low and medium: a high one is the costly
// kind to get wrong, so it waits for you). A misspelt word is left out, so it can only tighten the rule. Without
// AUTO_POST, the older AUTO_SEVERITY still means that severity or higher (anything unknown: high).
func autoPost(s settings) []string {
	list, ok := s.lookup("AUTO_POST")
	if !ok {
		old, ok := s.lookup("AUTO_SEVERITY")
		if !ok {
			return []string{"low", "medium"}
		}
		from := slices.Index(severities, strings.ToLower(strings.TrimSpace(old)))
		if from < 0 {
			from = len(severities) - 1
		}
		return slices.Clone(severities[from:])
	}
	given := words(strings.ToLower(list))
	var out []string
	for _, sev := range severities {
		if slices.Contains(given, sev) {
			out = append(out, sev)
		}
	}
	return out
}

// AutoPosts reports whether a finding is posted without asking: confirmed by the verifier, at or above the
// certainty threshold, and of a severity in AutoPost.
func (c Config) AutoPosts(verdict string, certainty int, severity string) bool {
	return verdict == "confirmed" && certainty >= c.Threshold && slices.Contains(c.AutoPost, severity)
}

// AutoPostSeverities names the severities posted without asking, e.g. "low or medium" ("" = none).
func (c Config) AutoPostSeverities() string { return orList(c.AutoPost) }

// HeldSeverities names the severities that always wait for you, e.g. "high" ("" = none).
func (c Config) HeldSeverities() string {
	var held []string
	for _, sev := range severities {
		if !slices.Contains(c.AutoPost, sev) {
			held = append(held, sev)
		}
	}
	return orList(held)
}

// orList joins words as a sentence does: "high", "low or medium", "low, medium or high".
func orList(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " or " + words[len(words)-1]
}

// Shown picks the labels the page shows beside a PR's size: those starting with one of ShowLabels, sorted.
func (c Config) Shown(labels []string) []string {
	var out []string
	for _, l := range labels {
		if slices.ContainsFunc(c.ShowLabels, func(p string) bool { return strings.HasPrefix(l, p) }) {
			out = append(out, l)
		}
	}
	slices.Sort(out)
	return out
}

// LabelsColumn is the heading of the lists' column of ShowLabels: LabelsTitle when it is set, else the word the
// prefixes end in when they share it ("risk/" and "auto-risk/" give "Risk", "size/" gives "Size"), else "Labels".
func (c Config) LabelsColumn() string {
	if c.LabelsTitle != "" {
		return c.LabelsTitle
	}
	word := ""
	for _, p := range c.ShowLabels {
		words := strings.FieldsFunc(strings.ToLower(p), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if len(words) == 0 || word != "" && words[len(words)-1] != word {
			return "Labels"
		}
		word = words[len(words)-1]
	}
	if word == "" {
		return "Labels"
	}
	first, size := utf8.DecodeRuneInString(word)
	return string(unicode.ToUpper(first)) + word[size:]
}

// words splits a setting that lists words (ORG, AUTO_POST) at commas or spaces, either or both: "low,medium",
// "low medium" and "low, medium" are the same list, in config.env and in a channel file alike.
func words(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// list splits a comma-separated setting, leaving out empty parts. It is for values that may hold spaces (label
// prefixes, repo patterns), so a comma is the only separator, and such a value can't hold one.
func list(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// Footer is appended to every comment the bot posts, e.g. "🤖 personal-review-bot · 92%".
func (c Config) Footer(confidence int) string {
	return fmt.Sprintf("<sub>%s · %d%%</sub>", c.Watermark, confidence)
}

// DesignFooter ends a posted design concern, e.g. "🤖 personal-review-bot · design · 85%". The confidence is the design
// reviewer's own (no verifier checks a judgement); concerns from before it was rated (0) go without it.
func (c Config) DesignFooter(confidence int) string {
	if confidence <= 0 {
		return fmt.Sprintf("<sub>%s · design</sub>", c.Watermark)
	}
	return fmt.Sprintf("<sub>%s · design · %d%%</sub>", c.Watermark, confidence)
}

// ReminderFooter ends a reminder that an earlier finding is still open, e.g. "🤖 personal-review-bot · reminder".
func (c Config) ReminderFooter() string {
	return fmt.Sprintf("<sub>%s · reminder</sub>", c.Watermark)
}

// WebURL is the address to open in the browser (localhost rather than 127.0.0.1, same server).
func (c Config) WebURL() string {
	if host, port, err := net.SplitHostPort(c.WebAddr); err == nil && host == "127.0.0.1" {
		return "http://localhost:" + port
	}
	return "http://" + c.WebAddr
}

// AllowedHosts are the Host headers the web server accepts (guards against DNS rebinding): the address it listens on,
// as a browser writes it ([::1]:9000 for IPv6), and the usual names of this computer with its port.
func (c Config) AllowedHosts() []string {
	host, port, err := net.SplitHostPort(c.WebAddr)
	if err != nil {
		return nil
	}
	hosts := []string{net.JoinHostPort(host, port)}
	for _, h := range []string{"127.0.0.1", "localhost", "::1"} {
		if hp := net.JoinHostPort(h, port); !slices.Contains(hosts, hp) {
			hosts = append(hosts, hp)
		}
	}
	return hosts
}

// LoopbackAddr says what is wrong with addr as the page's address (nil: nothing): it must be host:port on this
// computer only, 127.0.0.0/8, ::1 or localhost. The page has no login, so any other address (0.0.0.0, a LAN address, a
// name) would serve it to the network.
func LoopbackAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
		return errors.New("must be host:port on this computer, e.g. 127.0.0.1:12346")
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return errors.New("must be on this computer only (127.0.0.1, localhost or [::1]): the page has no login, " +
			"so another address would serve it to the network")
	}
	return nil
}

// settings are the values read from config.env, by name without the PERSONAL_REVIEW_BOT_ prefix.
type settings map[string]string

const envPrefix = "PERSONAL_REVIEW_BOT_"

func (s settings) str(name, def string) string {
	if v, ok := s.lookup(name); ok {
		return v
	}
	return def
}

// lookup reads a setting and says whether it is set at all (an empty value is set).
func (s settings) lookup(name string) (string, bool) {
	if v, ok := os.LookupEnv(envPrefix + name); ok {
		return v, true
	}
	v, ok := s[name]
	return v, ok
}

// int reads a whole-number setting; one that isn't a number is its default.
func (s settings) int(name string) int {
	if n, err := strconv.Atoi(s.str(name, "")); err == nil {
		return n
	}
	n, _ := strconv.Atoi(Defaults[name])
	return n
}

// readEnvFile reads KEY=value lines (blank lines and # comments skipped, the PERSONAL_REVIEW_BOT_ prefix optional,
// surrounding quotes dropped). A missing file is no settings.
func readEnvFile(path string) settings {
	s := settings{}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if n == 1 {
			text = strings.TrimPrefix(text, bom) // some editors start a file with a byte-order mark
		}
		line := strings.TrimSpace(text)
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		key = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(key, "export ")), envPrefix)
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		s[key] = value
	}
	return s
}

// xdg returns an XDG base directory variable, or def when it is unset or not absolute (as the spec says to ignore).
func xdg(name, def string) string {
	if v := os.Getenv(name); filepath.IsAbs(v) {
		return v
	}
	return def
}
