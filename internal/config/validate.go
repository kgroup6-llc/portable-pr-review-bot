package config

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/badam1/personal-review-bot/internal/gitpath"
)

// The whole configuration is checked before the bot runs on it: config.env, the PERSONAL_REVIEW_BOT_* environment that
// overrides it, and every channel file. Loading stays lenient (a value that can't be read is its default), so it is
// here that a mistake is caught. What is found is one of two kinds:
//
//   - A problem: the bot can't read the setting, or would quietly take it to mean something else. An unknown or
//     misspelt setting, a line that isn't one, a number that isn't a number, a switch that isn't 1 or 0, an org or a
//     repo pattern GitHub or the router can't use, a relative path, two channels that clash, a selected channel whose
//     login or App isn't there. The daemon doesn't run reviews on such a configuration: it serves the page in safe
//     mode, to fix it. The other commands refuse to start.
//   - A note: the setting is read and used, but it is outside what the Settings page offers (a number out of its range,
//     an address other than 127.0.0.1), or it is no longer used, or given twice. The bot runs; the log and the Settings
//     page say it.
//
// Each names the file, the line, the setting and what to write instead, never a secret's value.

// Problem is one thing found in the configuration: a problem, or a note.
type Problem struct {
	File string // "config.env", "channels/<name>.env", "channels" (the set of them), or "environment"
	Line int    // the line in File; 0 when it isn't one line's
	Key  string // the setting, as written (or the environment variable)
	Msg  string // what is wrong, and what to write instead
}

func (p Problem) String() string {
	where := p.File
	if p.Line > 0 {
		where += fmt.Sprintf(" line %d", p.Line)
	}
	if p.Key == "" {
		return where + ": " + p.Msg
	}
	return where + ": " + p.Key + ": " + p.Msg
}

// Problems is every problem found, in the order found: config.env, the environment, then the channel files.
type Problems []Problem

func (ps Problems) Error() string {
	lines := make([]string, len(ps))
	for i, p := range ps {
		lines[i] = p.String()
	}
	noun := "problems"
	if len(ps) == 1 {
		noun = "problem"
	}
	return fmt.Sprintf("the configuration has %d %s:\n  %s", len(ps), noun, strings.Join(lines, "\n  "))
}

// Scope is where the configuration is checked, which decides what the environment can be asked: the service (the
// daemon, its page and its update pre-flight) runs with the environment the bot will have; a shell (a command, a
// check run by hand) may not, since the service's manager can set variables a shell doesn't.
type Scope int

const (
	Shell Scope = iota
	Service
)

// ValidateDir checks the configuration in directory dir. err is nil when there is no problem, else Problems; notes are
// what runs as it is but is worth tidying.
func ValidateDir(dir string, scope Scope) (notes Problems, err error) {
	return ValidateWith(dir, scope, nil, nil)
}

// ValidateWith checks the configuration in dir as it would be once the Settings page has saved set and unset to
// config.env (see Save): what it is about to write is checked with everything it isn't.
func ValidateWith(dir string, scope Scope, set map[string]string, unset []string) (notes Problems, err error) {
	v := &validation{scope: scope}
	global := v.global(dir, set, unset)
	v.channels(dir, global)
	if len(v.problems) > 0 {
		return v.notes, v.problems
	}
	return v.notes, nil
}

// NewProblems are the problems in after that before didn't have (the same file, setting and message, wherever the
// line has moved to): what a save would add. A save into a configuration that already has problems (in safe mode)
// may fix some of them, so only what it adds refuses it.
func NewProblems(before, after error) Problems {
	var b, a Problems
	errors.As(before, &b)
	errors.As(after, &a)
	var out Problems
	for _, p := range a {
		if !slices.ContainsFunc(b, func(q Problem) bool { return q.File == p.File && q.Key == p.Key && q.Msg == p.Msg }) {
			out = append(out, p)
		}
	}
	return out
}

type validation struct {
	scope           Scope
	problems, notes Problems
}

func (v *validation) problem(file string, line int, key, format string, args ...any) {
	v.problems = append(v.problems, Problem{File: file, Line: line, Key: key, Msg: fmt.Sprintf(format, args...)})
}

func (v *validation) note(file string, line int, key, format string, args ...any) {
	v.notes = append(v.notes, Problem{File: file, Line: line, Key: key, Msg: fmt.Sprintf(format, args...)})
}

// setting is one KEY=value line of a file, as readEnvFile reads it.
type setting struct {
	line       int
	key, value string
	quoted     bool // the value was in quotes, so a # in it is part of it
}

// readSettings reads a KEY=value file as readEnvFile does, keeping each setting's line, and reports the lines that are
// neither a setting, a comment nor blank. A missing file has no settings.
func (v *validation) readSettings(path, file string) []setting {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		v.problem(file, 0, "", "can't be read: %v", err)
		return nil
	}
	defer f.Close()
	var out []setting
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		text := sc.Text()
		if n == 1 {
			text = strings.TrimPrefix(text, bom)
		}
		line := strings.TrimSpace(text)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(key, "export ")), envPrefix)
		if !ok || !settingName.MatchString(key) {
			v.problem(file, n, "", "is not a setting: write NAME=value, or start the line with # to keep it as a note")
			continue
		}
		value = strings.TrimSpace(value)
		quoted := len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0]
		if quoted {
			value = value[1 : len(value)-1]
		}
		out = append(out, setting{n, key, value, quoted})
	}
	if err := sc.Err(); err != nil {
		v.problem(file, 0, "", "can't be read: %v", err)
	}
	return out
}

// settingName is the shape of a setting's name.
var settingName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// inlineComment reports whether an unquoted value ends in a comment: "80 # strict" is read whole, as the value, so
// THRESHOLD falls back to its default and a text setting gets the comment in it.
func inlineComment(s setting) bool {
	return !s.quoted && (strings.Contains(s.value, " #") || strings.Contains(s.value, "\t#"))
}

const inlineCommentMsg = "has a comment after its value, which is read as part of it: move the comment to its own line"

// once notes a setting given more than once in a file: the last one counts, which is rarely what was meant.
func (v *validation) once(file string, ss []setting) {
	first := map[string]int{}
	for _, s := range ss {
		if n, seen := first[s.key]; seen {
			v.note(file, s.line, s.key, "is set twice (also on line %d), and only this one counts: keep one", n)
			continue
		}
		first[s.key] = s.line
	}
}

// retired are settings an earlier version read. A config.env that still has one runs as before; a note says it can go.
var retired = []string{"HOLD_AT", "WORKSPACE_URL"}

// channelKeys are the settings a channel file may set: everything else is the whole bot's, in config.env.
var channelKeys = []string{"ORG", "REPOS_ALLOW", "REPOS_DENY", "THRESHOLD", "AUTO_POST", "CLAUDE_CONFIG_DIR",
	"CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV", "GITHUB_TOKEN_ENV", "GITHUB_APP", "NOTIFY"}

// rule is how a setting is checked: hard says what keeps the bot from reading it as meant (a problem), soft what is
// read and used but outside the Settings page's range (a note). Either may be nil.
type rule struct{ hard, soft func(string) error }

// numbers are the settings that are a whole number. Left empty, one is read as its default.
var numbers = []string{"POLL_SECONDS", "THRESHOLD", "PARALLEL", "AGENT_TIMEOUT_MINUTES", "SAVE_AT", "MIN_AT", "MAX_AGE_DAYS"}

// switches are the settings that are 1 or 0: anything else reads as 0, so "true" turns it off.
var switches = []string{"AUTO_REVIEW", "AUTO_APPROVE", "SKIP_DRAFTS", "UPDATE_CHECK", "USE_CREDITS", "MAP", "MAP_CONTEXT"}

// globalRules are config.env's settings: every key in Defaults (the page's, with the page's own Check as the soft
// rule) and the ones only config.env and the environment set.
var globalRules = func() map[string]rule {
	page := func(name string) func(string) error { return func(v string) error { return Check(name, v) } }
	m := map[string]rule{}
	for name := range Defaults {
		m[name] = rule{soft: page(name)}
	}
	for _, name := range numbers {
		m[name] = rule{hard: wholeNumber, soft: page(name)}
	}
	for _, name := range switches {
		m[name] = rule{hard: page(name)}
	}
	m["ORG"] = rule{hard: page("ORG")}
	m["ADDR"] = rule{hard: LoopbackAddr, soft: page("ADDR")}
	m["PARALLEL"] = rule{hard: atLeastOne, soft: page("PARALLEL")}
	m["AGENT_TIMEOUT_MINUTES"] = rule{hard: atLeastOne, soft: page("AGENT_TIMEOUT_MINUTES")}
	m["MAP_DB"] = rule{hard: mapDB, soft: page("MAP_DB")}
	m["UPDATE_REPO"] = rule{soft: func(v string) error { // not on the page: set in config.env for a fork's releases
		if !repoName.MatchString(v) {
			return errors.New("must be a GitHub repository as owner/name, e.g. badam1/personal-review-bot")
		}
		return nil
	}}
	m["AUTO_SEVERITY"] = rule{soft: func(v string) error {
		if !slices.Contains(severities, strings.ToLower(strings.TrimSpace(v))) {
			return errors.New("is not low, medium or high, so only high findings post on their own; AUTO_POST, which replaces it, lists the severities instead")
		}
		return nil
	}}
	m["STATE_DIR"], m["CACHE_DIR"] = rule{hard: absolute(false)}, rule{hard: absolute(false)}
	m["DATA_REPO"] = rule{hard: absolute(true)}
	m["CHANNELS"] = rule{hard: func(v string) error {
		_, _, err := channelPatterns(v)
		return err
	}}
	m["GITHUB_APP_ID"] = rule{hard: func(v string) error {
		if v != "" && !appID.MatchString(v) {
			return errors.New("must be the App's numeric App ID, or its client ID (Iv…), from the App's settings page")
		}
		return nil
	}}
	m["GITHUB_APP_KEY_FILE"] = rule{} // checked with GITHUB_APP_ID, which it is used with (see together)
	m["WEBHOOK_ADDR"] = rule{hard: func(v string) error {
		if v == "" {
			return nil
		}
		return hostPort(v)
	}}
	return m
}()

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9]){0,38}/[A-Za-z0-9._-]{1,100}$`)
	appID    = regexp.MustCompile(`^(?:[0-9]+|Iv[0-9A-Za-z.]+)$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// splitCount is a regular expression's repeat count with a comma in it, as {1,3} or {2,}.
	splitCount = regexp.MustCompile(`\{\d*,\d*\}`)
	// looksSecret is a token pasted where the name of the variable that holds it belongs: GitHub's tokens (and a classic
	// 40-hex one), Anthropic's and OpenAI's keys, a JWT, a Slack token, an AWS key id.
	looksSecret = regexp.MustCompile(`^(gh[pousr]_|github_pat_|sk-|eyJ|xox[abps]-|AKIA[0-9A-Z]{12,}|[0-9a-fA-F]{40}$)`)
)

// atLeastOne is a whole number of 1 or more: 0 reviews at a time stops every review, and 0 minutes fails each one.
func atLeastOne(v string) error {
	if n, err := strconv.Atoi(v); err != nil || n < 1 {
		return errors.New("must be a whole number of 1 or more")
	}
	return nil
}

func wholeNumber(v string) error {
	if _, err := strconv.Atoi(v); err != nil {
		return errors.New("must be a whole number")
	}
	return nil
}

// hostPort is an address the bot can listen on: host:port, or :port, with a port from 1 to 65535.
func hostPort(v string) error {
	_, port, err := net.SplitHostPort(v)
	if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
		return errors.New("must be host:port, e.g. 127.0.0.1:12346")
	}
	return nil
}

// mapDB is MAP_DB as the bot can use it: empty (the default), or a full path that isn't inside a git repository, so
// the map, which describes your infrastructure, never lands in a commit.
func mapDB(v string) error {
	if v == "" {
		return nil
	}
	path := v
	if rest, ok := strings.CutPrefix(v, "~/"); ok {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, rest)
	}
	switch {
	case !filepath.IsAbs(path):
		return errors.New("must be a full path (or ~/…): a relative one is read from wherever the bot was started")
	case gitpath.InsideWorkTree(path):
		return errors.New("must not be inside a git repository: the map describes your infrastructure, so it stays out of every repo")
	}
	return nil
}

func absolute(emptyOK bool) func(string) error {
	return func(v string) error {
		if v == "" && emptyOK {
			return nil
		}
		if !filepath.IsAbs(v) {
			return errors.New("must be an absolute path (~ isn't expanded here)")
		}
		return nil
	}
}

// bom is the byte-order mark some editors put at the start of a file.
const bom = "\uFEFF"

// global checks config.env (as it will be after set and unset), and the environment's overrides of it, and returns
// the settings in effect: the environment's where it sets one, else the file's.
func (v *validation) global(dir string, set map[string]string, unset []string) map[string]string {
	const file = "config.env"
	ss := v.readSettings(filepath.Join(dir, file), file)
	if set != nil || unset != nil {
		ss = afterSave(ss, set, unset)
	}
	v.once(file, ss)
	effective := map[string]string{}
	for _, s := range ss {
		effective[s.key] = s.value
		if inlineComment(s) {
			v.problem(file, s.line, s.key, inlineCommentMsg)
			continue
		}
		v.globalSetting(file, s.line, s.key, s.key, s.value)
	}
	for _, name := range slices.Sorted(maps.Keys(globalRules)) {
		if val, ok := os.LookupEnv(envPrefix + name); ok {
			effective[name] = val
			v.globalSetting("environment", 0, envPrefix+name, name, val)
		}
	}
	v.together("config.env", effective)
	return effective
}

// afterSave is a file's settings as Save leaves them: a setting in set takes its value on its first line, its later
// lines go, and one not in the file goes at the end (line 0: not yet on a line); one in unset goes from every line.
func afterSave(ss []setting, set map[string]string, unset []string) []setting {
	var out []setting
	done := map[string]bool{}
	for _, s := range ss {
		val, setting := set[s.key]
		switch {
		case slices.Contains(unset, s.key):
		case setting && done[s.key]:
		case setting:
			s.value, done[s.key] = val, true
			out = append(out, s)
		default:
			out = append(out, s)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		if !done[k] {
			out = append(out, setting{0, k, set[k], false})
		}
	}
	return out
}

// globalSetting checks one of config.env's settings (or the environment's), written as key, read as name.
func (v *validation) globalSetting(file string, line int, key, name, value string) {
	r, known := globalRules[name]
	switch {
	case known && value == "" && slices.Contains(numbers, name):
		v.note(file, line, key, "is empty, so the default (%s) applies: give a number, or remove the line", Defaults[name])
	case known:
		if r.hard != nil {
			if err := r.hard(value); err != nil {
				v.problem(file, line, key, "%s", listHint(name, value, err))
				return
			}
		}
		if r.soft != nil {
			if err := r.soft(value); err != nil {
				v.note(file, line, key, "is used as it is, but the Settings page offers only this: %s", listHint(name, value, err))
			}
		}
	case slices.Contains(retired, name):
		v.note(file, line, key, "is no longer used; the line can go")
	case slices.Contains(channelKeys, name):
		v.problem(file, line, key, "is a channel's setting, not the whole bot's: put it in a file under channels/")
	default:
		v.problem(file, line, key, "is not a setting%s", suggest(name, slices.Collect(maps.Keys(globalRules))))
	}
}

// listHint adds to a list setting's error what separates its items, when the value looks split on something else.
func listHint(name, value string, err error) string {
	msg := err.Error()
	if strings.ContainsAny(value, ";|") {
		switch name {
		case "ORG", "AUTO_POST":
			msg += "; separate several with commas or spaces, not ; or |"
		case "SHOW_LABELS", "REPOS_ALLOW", "REPOS_DENY":
			msg += "; separate several with commas"
		}
	}
	return msg
}

// together checks settings that only make sense as a pair.
func (v *validation) together(file string, s map[string]string) {
	save, err1 := strconv.Atoi(cmp.Or(s["SAVE_AT"], Defaults["SAVE_AT"]))
	least, err2 := strconv.Atoi(cmp.Or(s["MIN_AT"], Defaults["MIN_AT"]))
	if err1 == nil && err2 == nil && least <= save {
		v.note(file, 0, "MIN_AT", "is not above SAVE_AT (%d), so the cheapest models start together with the cheaper ones", save)
	}
	switch id, key := s["GITHUB_APP_ID"] != "", s["GITHUB_APP_KEY_FILE"]; {
	case id && key == "":
		v.problem(file, 0, "GITHUB_APP_ID", "needs GITHUB_APP_KEY_FILE, the App's private key: set both, or neither")
	case id && !filepath.IsAbs(key):
		v.problem(file, 0, "GITHUB_APP_KEY_FILE", "must be the absolute path of the App's private-key .pem file")
	case id:
		if fi, err := os.Stat(key); err != nil || !fi.Mode().IsRegular() {
			v.problem(file, 0, "GITHUB_APP_KEY_FILE", "must be an existing file: the App's private-key .pem, downloaded from its settings page")
		}
	case key != "":
		v.note(file, 0, "GITHUB_APP_KEY_FILE", "is unused without GITHUB_APP_ID: set both to act as a GitHub App, or neither")
	}
}

// channelName is what a channel file may be called when CHANNELS selects by name: it splits at commas and spaces and
// reads a leading ! as "not".
var channelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// channels checks each channel file's settings, then the channels together: they must route cleanly, CHANNELS must
// select some of them, as the daemon will require when it starts, and the channels selected must have the logins and
// the App they name. A channel this instance doesn't run is checked only for what can be read anywhere (its file's
// settings), not for what is in this computer's environment and files: another computer runs it.
func (v *validation) channels(dir string, global map[string]string) {
	entries, err := os.ReadDir(filepath.Join(dir, channelsSubdir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		v.problem(channelsSubdir, 0, "", "can't be read: %v", err)
		return
	}
	before := len(v.problems)
	names := map[string]string{} // lower-cased → as named
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".env")
		if e.IsDir() || !ok || channelFileSkipped(e.Name()) {
			continue
		}
		file := channelsSubdir + "/" + e.Name()
		if global["CHANNELS"] != "" && !channelName.MatchString(name) {
			v.problem(file, 0, "", "is not a channel name CHANNELS can select: name the file with letters, digits, dots, dashes and underscores only, e.g. team-a.env")
		}
		if other, dup := names[strings.ToLower(name)]; dup {
			v.problem(file, 0, "", "names the same channel as %s.env, apart from case: rename or merge one", other)
		}
		names[strings.ToLower(name)] = name
		v.channel(filepath.Join(dir, channelsSubdir, e.Name()), file)
	}
	if len(v.problems) > before {
		return // the channels can't be put together until each is right
	}
	c := LoadFrom(dir)
	c.Orgs = SplitOrgs(global["ORG"]) // as it will be once saved: a channel without an ORG of its own takes this one
	chs, err := LoadChannels(dir, c)
	if err != nil {
		v.problem(channelsSubdir, 0, "", "%v", err)
		return
	}
	if chs, err = SelectChannels(chs, global["CHANNELS"]); err != nil {
		v.problem("config.env", 0, "CHANNELS", "%v", strings.TrimPrefix(err.Error(), "CHANNELS: "))
		return
	}
	if _, err := NewRouter(chs); err != nil {
		v.problem(channelsSubdir, 0, "", "%v", err)
		return
	}
	for _, ch := range chs {
		v.selected(ch, global)
	}
}

// channelFileSkipped reports whether a file under channels/ isn't a channel: a hidden one (a bare .env, an editor's
// or the Mac's ._ or .# file beside a channel).
func channelFileSkipped(name string) bool { return strings.HasPrefix(name, ".") }

// selected checks a channel this instance runs for what it needs here: its Claude login's directory, the environment
// variables holding its tokens, and the App it acts as.
func (v *validation) selected(ch Channel, global map[string]string) {
	if ch.Name == "default" && len(ch.Repos.Whitelist) == 0 && ch.Claude == (ClaudeAuth{}) && ch.GitHub == (GitHubAuth{}) {
		return // the default channel, from config.env: nothing of its own to look for
	}
	file := channelsSubdir + "/" + ch.Name + ".env"
	if dir := ch.Claude.ConfigDir; dir != "" {
		if err := claudeDir(dir); err != nil {
			v.problem(file, 0, "CLAUDE_CONFIG_DIR", "%v", err)
		}
	}
	for key, name := range map[string]string{"CLAUDE_OAUTH_TOKEN_ENV": ch.Claude.OAuthTokenEnv,
		"ANTHROPIC_API_KEY_ENV": ch.Claude.APIKeyEnv, "GITHUB_TOKEN_ENV": ch.GitHub.TokenEnv} {
		if name == "" {
			continue
		}
		if _, ok := os.LookupEnv(name); ok {
			continue
		}
		// The variable's name is never repeated: it may be a secret pasted in its place that the checks didn't know.
		if v.scope == Service {
			v.problem(file, 0, key, "the variable this names isn't set in the environment the bot runs with")
		} else {
			v.note(file, 0, key, "the variable this names is not set in this shell's environment; the service may set it")
		}
	}
	if ch.GitHub.App != "" && global["GITHUB_APP_ID"] == "" {
		v.problem(file, 0, "GITHUB_APP", "needs the App itself in config.env: set GITHUB_APP_ID and GITHUB_APP_KEY_FILE there")
	}
}

// channel checks one channel file's settings, as written: what can be read anywhere.
func (v *validation) channel(path, file string) {
	ss := v.readSettings(path, file)
	v.once(file, ss)
	got := map[string]string{}
	for _, s := range ss {
		got[s.key] = s.value
		switch {
		case inlineComment(s):
			v.problem(file, s.line, s.key, inlineCommentMsg)
		case slices.Contains(channelKeys, s.key):
			hard, soft := channelCheck(s.key, s.value)
			if hard != nil {
				v.problem(file, s.line, s.key, "%s", listHint(s.key, s.value, hard))
			} else if soft != nil {
				v.note(file, s.line, s.key, "is used as it is, but the Settings page offers only this: %s", listHint(s.key, s.value, soft))
			}
		case globalRules[s.key].hard != nil || globalRules[s.key].soft != nil:
			v.problem(file, s.line, s.key, "is the whole bot's setting: set it in config.env; a channel file sets only %s",
				strings.Join(channelKeys, ", "))
		default:
			v.problem(file, s.line, s.key, "is not a channel setting%s", suggest(s.key, channelKeys))
		}
	}
	claude := 0
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV"} {
		if got[k] != "" {
			claude++
		}
	}
	if claude > 1 {
		v.problem(file, 0, "", "sets more than one Claude login: keep one of CLAUDE_CONFIG_DIR, CLAUDE_OAUTH_TOKEN_ENV and ANTHROPIC_API_KEY_ENV")
	}
	if got["GITHUB_TOKEN_ENV"] != "" && got["GITHUB_APP"] != "" {
		v.problem(file, 0, "", "sets both GITHUB_TOKEN_ENV and GITHUB_APP: a channel acts as one GitHub identity, keep one")
	}
}

// channelCheck says what is wrong with a channel setting's value, as written: hard what the bot can't use as meant,
// soft what it uses but the Settings page wouldn't offer.
func channelCheck(key, value string) (hard, soft error) {
	switch key {
	case "ORG":
		return Check(key, value), nil
	case "THRESHOLD":
		if value == "" {
			return nil, errors.New("is empty, so config.env's applies: give a number from 1 to 100, or remove the line")
		}
		if err := wholeNumber(value); err != nil {
			return err, nil
		}
		return nil, Check(key, value)
	case "AUTO_POST":
		return nil, Check(key, value)
	case "REPOS_ALLOW", "REPOS_DENY":
		// The patterns are split at commas, so a repeat count like {1,3} is cut in two, and each half still reads as a
		// pattern (RE2 takes a lone "{" literally): it would quietly match something else.
		if splitCount.MatchString(value) {
			return errors.New("the patterns are split at commas, so a pattern can't hold one: write x{1,3} as (x|xx|xxx), or list the patterns separately"), nil
		}
		for _, p := range list(value) {
			if _, err := regexp.Compile("(?i)^(?:" + p + ")"); err != nil {
				return fmt.Errorf("pattern %q is not a regular expression: %v", p, err), nil
			}
		}
	case "CLAUDE_CONFIG_DIR":
		if value != "" && !filepath.IsAbs(value) {
			return fmt.Errorf("%q must be an absolute path", value), nil
		}
	case "CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV", "GITHUB_TOKEN_ENV":
		switch {
		case value == "":
		case looksSecret.MatchString(value):
			return errors.New("holds what looks like the secret itself: name the environment variable that holds it instead, and treat the secret as leaked"), nil
		case !envName.MatchString(value):
			return errors.New("must be the name of an environment variable: letters, digits and underscores"), nil
		}
	case "GITHUB_APP":
		if value != "" {
			if n, err := strconv.ParseInt(value, 10, 64); err != nil || n <= 0 {
				return errors.New("must be the App's installation id, a number: the last part of the installation's settings URL"), nil
			}
		}
	case "NOTIFY":
		if len([]rune(value)) > 200 {
			return nil, errors.New("is longer than 200 characters")
		}
	}
	return nil, nil
}

// suggest offers the known name closest to a misspelt one, when one is close.
func suggest(name string, known []string) string {
	best, bestD := "", 3
	for _, k := range slices.Sorted(slices.Values(known)) {
		if d := distance(name, k); d < bestD {
			best, bestD = k, d
		}
	}
	if best == "" {
		return ": remove it, or fix its name"
	}
	return fmt.Sprintf(": did you mean %s?", best)
}

// distance is the edit distance between two names.
func distance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}
