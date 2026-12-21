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
)

// The whole configuration is checked before the bot runs on it: config.env, the PERSONAL_REVIEW_BOT_* environment that
// overrides it, and every channel file. Loading stays lenient (a value that can't be read is its default), so it is
// here that a mistake is caught: an unknown or misspelt setting, a line that isn't a setting, a setting given twice, a
// number out of range, a switch that isn't 1 or 0, an org or repo pattern GitHub or the router can't use, a list split
// on the wrong character, two channels that clash. Each problem names the file, the line, the setting and what to
// write instead. The bot refuses to start on a configuration with a problem, and the Settings page to save one.

// Problem is one thing wrong in the configuration.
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

// ValidateDir checks the configuration in directory dir: nil when there is nothing wrong, else Problems. Notes are
// what is fine to run with but worth tidying (a setting no longer used), for the log.
func ValidateDir(dir string) (notes []string, err error) {
	return ValidateWith(dir, nil, nil)
}

// ValidateWith checks the configuration in dir as it would be once the Settings page has saved set and unset to
// config.env (see Save): what it is about to write is checked with everything it isn't.
func ValidateWith(dir string, set map[string]string, unset []string) (notes []string, err error) {
	v := &validation{}
	global := v.global(dir, set, unset)
	v.channels(dir, global)
	if len(v.problems) > 0 {
		return v.notes, v.problems
	}
	return v.notes, nil
}

type validation struct {
	problems Problems
	notes    []string
}

func (v *validation) add(file string, line int, key, format string, args ...any) {
	v.problems = append(v.problems, Problem{File: file, Line: line, Key: key, Msg: fmt.Sprintf(format, args...)})
}

// setting is one KEY=value line of a file, as readEnvFile reads it.
type setting struct {
	line       int
	key, value string
}

// readSettings reads a KEY=value file as readEnvFile does, keeping each setting's line, and reports the lines that are
// neither a setting, a comment nor blank. A missing file has no settings.
func (v *validation) readSettings(path, file string) []setting {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		v.add(file, 0, "", "can't be read: %v", err)
		return nil
	}
	defer f.Close()
	var out []setting
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(key, "export ")), envPrefix)
		if !ok || !settingName.MatchString(key) {
			v.add(file, n, "", "is not a setting: write NAME=value, or start the line with # to keep it as a note")
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			value = value[1 : len(value)-1]
		}
		out = append(out, setting{n, key, value})
	}
	if err := sc.Err(); err != nil {
		v.add(file, 0, "", "can't be read: %v", err)
	}
	return out
}

// settingName is the shape of a setting's name.
var settingName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// once reports a setting given more than once in a file: the last one wins, which is rarely what was meant.
func (v *validation) once(file string, ss []setting) {
	first := map[string]int{}
	for _, s := range ss {
		if n, seen := first[s.key]; seen {
			v.add(file, s.line, s.key, "is set twice (also on line %d), and only this one counts: keep one", n)
			continue
		}
		first[s.key] = s.line
	}
}

// retired are settings an earlier version read. A config.env that still has one runs as before; the log says it can go.
var retired = []string{"HOLD_AT", "WORKSPACE_URL"}

// channelKeys are the settings a channel file may set: everything else is the whole bot's, in config.env.
var channelKeys = []string{"ORG", "REPOS_ALLOW", "REPOS_DENY", "THRESHOLD", "AUTO_POST", "CLAUDE_CONFIG_DIR",
	"CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV", "GITHUB_TOKEN_ENV", "GITHUB_APP", "NOTIFY"}

// globalChecks are config.env's settings, each with its check (nil: the error, or nothing wrong).
var globalChecks = func() map[string]func(string) error {
	m := map[string]func(string) error{}
	for name := range Defaults {
		if Check(name, Defaults[name]) == nil { // a setting the Settings page edits, with the page's own check
			m[name] = func(v string) error { return Check(name, v) }
		}
	}
	m["UPDATE_REPO"] = func(v string) error {
		if !repoName.MatchString(v) {
			return errors.New("must be a GitHub repository as owner/name, e.g. badam1/personal-review-bot")
		}
		return nil
	}
	m["AUTO_SEVERITY"] = func(v string) error {
		if !slices.Contains(severities, strings.ToLower(strings.TrimSpace(v))) {
			return errors.New("must be low, medium or high; AUTO_POST, which replaces it, lists the severities instead")
		}
		return nil
	}
	m["STATE_DIR"], m["CACHE_DIR"] = absoluteDir(false), absoluteDir(false)
	m["DATA_REPO"] = absoluteDir(true)
	m["CHANNELS"] = func(v string) error {
		_, _, err := channelPatterns(v)
		return err
	}
	m["GITHUB_APP_ID"] = func(v string) error {
		if v != "" && !appID.MatchString(v) {
			return errors.New("must be the App's numeric App ID, or its client ID (Iv…), from the App's settings page")
		}
		return nil
	}
	m["GITHUB_APP_KEY_FILE"] = func(v string) error {
		if v == "" {
			return nil
		}
		if !filepath.IsAbs(v) {
			return errors.New("must be the absolute path of the App's private-key .pem file")
		}
		if fi, err := os.Stat(v); err != nil || !fi.Mode().IsRegular() {
			return errors.New("must be an existing file: the App's private-key .pem, downloaded from its settings page")
		}
		return nil
	}
	m["WEBHOOK_ADDR"] = func(v string) error {
		if v == "" {
			return nil
		}
		_, port, err := net.SplitHostPort(v)
		if n, perr := strconv.Atoi(port); err != nil || perr != nil || n < 1 || n > 65535 {
			return errors.New("must be host:port or :port, e.g. :8080")
		}
		return nil
	}
	return m
}()

var (
	repoName = regexp.MustCompile(`^[A-Za-z0-9](?:-?[A-Za-z0-9]){0,38}/[A-Za-z0-9._-]{1,100}$`)
	appID    = regexp.MustCompile(`^(?:[0-9]+|Iv[0-9A-Za-z.]+)$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// splitCount is a regular expression's repeat count with a comma in it, as {1,3} or {2,}.
	splitCount = regexp.MustCompile(`\{\d*,\d*\}`)
	// looksSecret is a token pasted where the name of the variable that holds it belongs.
	looksSecret = regexp.MustCompile(`^(gh[pousr]_|github_pat_|sk-|eyJ)`)
)

func absoluteDir(emptyOK bool) func(string) error {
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
		v.globalSetting(file, s.line, s.key, s.key, s.value)
	}
	for _, name := range slices.Sorted(maps.Keys(globalChecks)) {
		if val, ok := os.LookupEnv(envPrefix + name); ok {
			effective[name] = val
			v.globalSetting("environment", 0, envPrefix+name, name, val)
		}
	}
	v.together("config.env", effective)
	return effective
}

// afterSave is a file's settings as Save would leave them: a setting in set takes its value where it is, or goes at
// the end (line 0: not yet on a line); one in unset goes.
func afterSave(ss []setting, set map[string]string, unset []string) []setting {
	var out []setting
	done := map[string]bool{}
	for _, s := range ss {
		if slices.Contains(unset, s.key) {
			continue
		}
		if val, ok := set[s.key]; ok {
			s.value, done[s.key] = val, true
		}
		out = append(out, s)
	}
	for _, k := range slices.Sorted(maps.Keys(set)) {
		if !done[k] {
			out = append(out, setting{0, k, set[k]})
		}
	}
	return out
}

// globalSetting checks one of config.env's settings (or the environment's), written as key, read as name.
func (v *validation) globalSetting(file string, line int, key, name, value string) {
	check, known := globalChecks[name]
	switch {
	case known:
		if value == "" && slices.Contains(numbers, name) {
			v.add(file, line, key, "is empty: give a number, or remove the line to use the default (%s)", Defaults[name])
		} else if err := check(value); err != nil {
			v.add(file, line, key, "%s", listHint(name, value, err))
		}
	case slices.Contains(retired, name):
		v.notes = append(v.notes, fmt.Sprintf("%s line %d: %s is no longer used; the line can go", file, line, key))
	case slices.Contains(channelKeys, name):
		v.add(file, line, key, "is a channel's setting, not the whole bot's: put it in a file under channels/")
	default:
		v.add(file, line, key, "is not a setting%s", suggest(name, slices.Collect(maps.Keys(globalChecks))))
	}
}

// numbers are the settings that are a whole number. Left empty, one is read as its default, which is rarely what was
// meant by writing it.
var numbers = []string{"POLL_SECONDS", "THRESHOLD", "PARALLEL", "AGENT_TIMEOUT_MINUTES", "SAVE_AT", "MIN_AT", "MAX_AGE_DAYS"}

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
		v.add(file, 0, "MIN_AT", "must be above SAVE_AT (%d): the cheapest models start after the cheaper ones", save)
	}
	id, key := s["GITHUB_APP_ID"] != "", s["GITHUB_APP_KEY_FILE"] != ""
	if id != key {
		v.add(file, 0, "GITHUB_APP_ID", "and GITHUB_APP_KEY_FILE go together: set both to act as a GitHub App, or neither")
	}
}

// channelName is what a channel file may be called: it is selected by name in CHANNELS, which splits at commas and
// spaces and reads a leading ! as "not".
var channelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// channels checks each channel file and then the channels together: they must route cleanly and CHANNELS must select
// some of them, as the daemon will require when it starts.
func (v *validation) channels(dir string, global map[string]string) {
	entries, err := os.ReadDir(filepath.Join(dir, channelsSubdir))
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		v.add(channelsSubdir, 0, "", "can't be read: %v", err)
		return
	}
	before := len(v.problems)
	names := map[string]string{} // lower-cased → as named
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".env")
		if e.IsDir() || !ok || name == "" {
			continue
		}
		file := channelsSubdir + "/" + e.Name()
		if !channelName.MatchString(name) {
			v.add(file, 0, "", "is not a usable channel name: name the file with letters, digits, dots, dashes and underscores only, e.g. team-a.env")
		}
		if other, dup := names[strings.ToLower(name)]; dup {
			v.add(file, 0, "", "names the same channel as %s.env, apart from case: rename or merge one", other)
		}
		names[strings.ToLower(name)] = name
		v.channel(filepath.Join(dir, channelsSubdir, e.Name()), file, global)
	}
	if len(v.problems) > before {
		return // the channels can't be put together until each is right
	}
	c := LoadFrom(dir)
	if org, ok := global["ORG"]; ok {
		c.Orgs = SplitOrgs(org) // as it will be once saved: a channel without an ORG of its own takes this one
	}
	chs, err := LoadChannels(dir, c)
	if err == nil {
		if chs, err = SelectChannels(chs, global["CHANNELS"]); err != nil {
			v.add("config.env", 0, "CHANNELS", "%v", err)
			return
		}
		_, err = NewRouter(chs)
	}
	if err != nil {
		v.add(channelsSubdir, 0, "", "%v", err)
	}
}

// channel checks one channel file.
func (v *validation) channel(path, file string, global map[string]string) {
	ss := v.readSettings(path, file)
	v.once(file, ss)
	got := map[string]string{}
	for _, s := range ss {
		got[s.key] = s.value
		switch {
		case slices.Contains(channelKeys, s.key):
			if err := channelCheck(s.key, s.value); err != nil {
				v.add(file, s.line, s.key, "%s", listHint(s.key, s.value, err))
			}
		case globalChecks[s.key] != nil:
			v.add(file, s.line, s.key, "is the whole bot's setting: set it in config.env; a channel file sets only %s",
				strings.Join(channelKeys, ", "))
		default:
			v.add(file, s.line, s.key, "is not a channel setting%s", suggest(s.key, channelKeys))
		}
	}
	claude := 0
	for _, k := range []string{"CLAUDE_CONFIG_DIR", "CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV"} {
		if got[k] != "" {
			claude++
		}
	}
	if claude > 1 {
		v.add(file, 0, "", "sets more than one Claude login: keep one of CLAUDE_CONFIG_DIR, CLAUDE_OAUTH_TOKEN_ENV and ANTHROPIC_API_KEY_ENV")
	}
	if got["GITHUB_TOKEN_ENV"] != "" && got["GITHUB_APP"] != "" {
		v.add(file, 0, "", "sets both GITHUB_TOKEN_ENV and GITHUB_APP: a channel acts as one GitHub identity, keep one")
	}
	if got["GITHUB_APP"] != "" && global["GITHUB_APP_ID"] == "" {
		v.add(file, 0, "GITHUB_APP", "needs the App itself in config.env: set GITHUB_APP_ID and GITHUB_APP_KEY_FILE there")
	}
}

// channelCheck says what is wrong with a channel setting's value (nil: nothing).
func channelCheck(key, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return errors.New("must be on one line")
	}
	switch key {
	case "ORG", "THRESHOLD", "AUTO_POST":
		if key == "THRESHOLD" && value == "" {
			return errors.New("is empty: give a number from 1 to 100, or remove the line to use config.env's")
		}
		return Check(key, value)
	case "REPOS_ALLOW", "REPOS_DENY":
		// The patterns are split at commas, so a repeat count like {1,3} is cut in two, and each half still reads as a
		// pattern (RE2 takes a lone "{" literally): it would quietly match something else.
		if splitCount.MatchString(value) {
			return errors.New("the patterns are split at commas, so a pattern can't hold one: write x{1,3} as (x|xx|xxx), or list the patterns separately")
		}
		for _, p := range list(value) {
			if _, err := regexp.Compile("(?i)^(?:" + p + ")"); err != nil {
				return fmt.Errorf("pattern %q is not a regular expression: %v", p, err)
			}
		}
	case "CLAUDE_CONFIG_DIR":
		if value != "" {
			return claudeDir(value)
		}
	case "CLAUDE_OAUTH_TOKEN_ENV", "ANTHROPIC_API_KEY_ENV", "GITHUB_TOKEN_ENV":
		switch {
		case value == "":
		case looksSecret.MatchString(value):
			return errors.New("holds what looks like the secret itself: name the environment variable that holds it instead, and treat the secret as leaked")
		case !envName.MatchString(value):
			return errors.New("must be the name of an environment variable: letters, digits and underscores")
		}
	case "GITHUB_APP":
		if value != "" {
			if n, err := strconv.ParseInt(value, 10, 64); err != nil || n <= 0 {
				return errors.New("must be the App's installation id, a number: the last part of the installation's settings URL")
			}
		}
	case "NOTIFY":
		if len(value) > 200 {
			return errors.New("must be at most 200 characters")
		}
	}
	return nil
}

// suggest offers the known name closest to a misspelt one, when one is close.
func suggest(name string, known []string) string {
	best, bestD := "", 3
	for _, k := range known {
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
