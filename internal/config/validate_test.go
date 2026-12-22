package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// configDir writes config.env and channel files ("<name>.env" → content, under channels/) into a new directory.
func configDir(t *testing.T, env string, channels map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if env != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.env"), []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if len(channels) > 0 {
		_ = os.MkdirAll(filepath.Join(dir, channelsSubdir), 0o700)
		for name, body := range channels {
			if err := os.WriteFile(filepath.Join(dir, channelsSubdir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// check is what ValidateDir finds in dir: its problems (nil: none) and notes.
func check(t *testing.T, dir string) (problems, notes Problems) {
	t.Helper()
	notes, err := ValidateDir(dir, Shell)
	if err != nil && !errors.As(err, &problems) {
		t.Fatalf("ValidateDir = %v, want Problems", err)
	}
	return problems, notes
}

// want fails unless one of ps is at file, line and key and says all of says.
func want(t *testing.T, ps Problems, file string, line int, key string, says ...string) {
	t.Helper()
	for _, p := range ps {
		if p.File != file || p.Line != line || p.Key != key {
			continue
		}
		all := true
		for _, s := range says {
			all = all && strings.Contains(p.Msg, s)
		}
		if all {
			return
		}
	}
	t.Errorf("nothing at %s line %d %s saying %q; got:\n%v", file, line, key, says, ps)
}

// A configuration that is right has no problem and no note: no files at all, every setting the loader reads at a
// good value, and channels that route cleanly. A file's hidden neighbours (a bare .env, ._x.env, .#x.env) aren't
// channels.
func TestValidateGoodConfigs(t *testing.T) {
	if ps, ns := check(t, t.TempDir()); ps != nil || ns != nil {
		t.Errorf("an empty config dir: %v %v", ps, ns)
	}
	key := filepath.Join(t.TempDir(), "app.pem")
	_ = os.WriteFile(key, []byte("-"), 0o600)
	claude := t.TempDir()
	t.Setenv("PRB_TEST_OPS_TOKEN", "x")
	env := strings.Join([]string{
		"# a note",
		"ORG=acme, umbrella",
		"export PERSONAL_REVIEW_BOT_THRESHOLD=85",
		`AUTO_POST="Low Medium"`,
		"APPROVE_TEXT='LGTM'",
		"POLL_SECONDS=300", "PARALLEL=3", "AGENT_TIMEOUT_MINUTES=30", "SAVE_AT=40", "MIN_AT=80", "MAX_AGE_DAYS=0",
		"AUTO_REVIEW=1", "AUTO_APPROVE=0", "SKIP_DRAFTS=1", "UPDATE_CHECK=0", "USE_CREDITS=0", "MAP=1", "MAP_CONTEXT=0",
		"MAP_DB=" + filepath.Join(t.TempDir(), "map.db"), "ADDR=127.0.0.1:12399", "WATERMARK=bot",
		"SHOW_LABELS=risk/,size/", "LABELS_TITLE=Risk", "UPDATE_REPO=acme/review-bot",
		"STATE_DIR=/var/lib/prb", "CACHE_DIR=/var/cache/prb", "DATA_REPO=" + t.TempDir(),
		"CHANNELS=team-a,!ops", "GITHUB_APP_ID=12345", "GITHUB_APP_KEY_FILE=" + key, "WEBHOOK_ADDR=:8080",
		"AUTO_SEVERITY=medium",
	}, "\n")
	dir := configDir(t, env, map[string]string{
		"team-a.env":   "ORG=acme\nREPOS_DENY=acme/legacy-.*\nTHRESHOLD=90\nAUTO_POST=low, medium\nCLAUDE_CONFIG_DIR=" + claude,
		"ops.env":      "ORG=umbrella\nGITHUB_TOKEN_ENV=PRB_TEST_OPS_TOKEN\nNOTIFY=ops-room",
		".env":         "NOT_A_CHANNEL=1",
		"._team-a.env": "\x00\x05binary",
		".#ops.env":    "lock",
	})
	ps, ns := check(t, dir)
	if ps != nil || ns != nil {
		t.Fatalf("a good configuration: problems %v, notes %v", ps, ns)
	}
	// A setting an older version read runs as before, with a note.
	ps, ns = check(t, configDir(t, "HOLD_AT=90\n", nil))
	if ps != nil || len(ns) != 1 {
		t.Fatalf("an older setting: problems %v, notes %v", ps, ns)
	}
	want(t, ns, "config.env", 1, "HOLD_AT", "no longer used")
}

// Every key in Defaults has a rule that takes its own default without a problem or a note: one added there without a
// case in Check (whose "can't be changed here" would note every value) fails here. And every setting the loader reads
// has a rule, so none of them reads as unknown.
func TestEverySettingHasARule(t *testing.T) {
	for name, def := range Defaults {
		r := globalRules[name]
		if r.hard == nil && r.soft == nil {
			t.Errorf("%s has no rule", name)
			continue
		}
		for _, f := range []func(string) error{r.hard, r.soft} {
			if f == nil {
				continue
			}
			if err := f(def); err != nil {
				t.Errorf("%s's rule refuses its default %q: %v", name, def, err)
			}
		}
	}
	for _, name := range []string{"STATE_DIR", "CACHE_DIR", "CHANNELS", "DATA_REPO", "GITHUB_APP_ID", "GITHUB_APP_KEY_FILE",
		"WEBHOOK_ADDR", "AUTO_SEVERITY"} {
		if _, known := globalRules[name]; !known {
			t.Errorf("%s, which the loader reads, isn't known", name)
		}
	}
}

// What the previous release read and used keeps working: a value outside the Settings page's range is a note, never a
// problem, in config.env and in a channel file. WATERMARK and APPROVE_TEXT are counted in characters, not bytes.
func TestValuesThePreviousReleaseHonoured(t *testing.T) {
	watermark := strings.Repeat("Ж", 27) + "🤖" + strings.Repeat("a", 23) // 51 characters, 81 bytes
	if len([]rune(watermark)) != 51 || len(watermark) != 81 {
		t.Fatalf("the watermark is %d characters, %d bytes", len([]rune(watermark)), len(watermark))
	}
	for _, c := range []struct {
		env, channel string
		note         bool // read as it is, with a note
	}{
		{env: "PARALLEL=10", note: true},
		{env: "POLL_SECONDS=15", note: true},
		{env: "POLL_SECONDS=7200", note: true},
		{env: "THRESHOLD=0", note: true},
		{env: "ORG=acme", channel: "THRESHOLD=0", note: true},
		{env: "AGENT_TIMEOUT_MINUTES=180", note: true},
		{env: "ADDR=localhost:12346", note: true},
		{env: "ADDR=127.0.0.1:80", note: true},
		{env: "SAVE_AT=80", note: true},
		{env: "SAVE_AT=100\nMIN_AT=100", note: true},
		{env: "WATERMARK=", note: true},
		{env: "WATERMARK=" + watermark},
		{env: "APPROVE_TEXT=" + strings.Repeat("ü", 200)},
		{env: "AUTO_POST=Low,Medium"},
		{env: "ORG=acme", channel: "AUTO_POST=Low medium"},
	} {
		channels := map[string]string{}
		if c.channel != "" {
			channels["team.env"] = c.channel
		}
		ps, ns := check(t, configDir(t, c.env, channels))
		if ps != nil {
			t.Errorf("%q / %q: problems %v; the previous release ran with it", c.env, c.channel, ps)
		}
		if (ns != nil) != c.note {
			t.Errorf("%q / %q: notes %v, want a note: %v", c.env, c.channel, ns, c.note)
		}
	}
	for _, v := range []string{watermark, "x"} {
		if err := Check("WATERMARK", v); err != nil {
			t.Errorf("the page refuses WATERMARK %q: %v", v, err)
		}
	}
	if err := Check("AUTO_POST", "Low,Medium"); err != nil {
		t.Errorf("the page refuses AUTO_POST in capitals: %v", err)
	}
}

// What the bot can't read, or would quietly take to mean something else, is a problem; what it reads and uses but
// the page wouldn't offer, a note. Each names its line, its setting and what to write instead.
func TestValidateConfigEnv(t *testing.T) {
	env := strings.Join([]string{
		"THRESHHOLD=80",           // 1: misspelt
		"just some words",         // 2: not a setting
		"PARALLEL=lots",           // 3: not a number
		"PARALLEL=2",              // 4: twice (a note)
		"AUTO_REVIEW=true",        // 5: not 1 or 0
		"ORG=acme;umbrella",       // 6: not an org
		"AUTO_POST=low|high",      // 7: no severity known (a note: it only tightens)
		"POLL_SECONDS=",           // 8: empty (a note: the default applies)
		"STATE_DIR=~/prb",         // 9: not absolute
		"UPDATE_REPO=nope",        // 10: not owner/name (a note)
		"REPOS_ALLOW=acme/.*",     // 11: a channel's setting
		"GITHUB_APP_ID=12345",     // 12: without its key file
		"WEBHOOK_ADDR=everywhere", // 13
		"SAVE_AT=80", "MIN_AT=60", // 14, 15: cheapest before cheaper (a note)
		"FOO=bar",         // 16: unknown, nothing close
		"ADDR=nowhere",    // 17: no port
		"MAX_AGE_DAYS=-1", // 18: out of range (a note)
	}, "\n")
	ps, ns := check(t, configDir(t, env, nil))
	want(t, ps, "config.env", 1, "THRESHHOLD", "is not a setting", "did you mean THRESHOLD?")
	want(t, ps, "config.env", 2, "", "is not a setting", "NAME=value")
	want(t, ps, "config.env", 3, "PARALLEL", "whole number")
	want(t, ps, "config.env", 5, "AUTO_REVIEW", "1 or 0")
	want(t, ps, "config.env", 6, "ORG", "organisation", "commas or spaces, not ; or |")
	want(t, ps, "config.env", 9, "STATE_DIR", "absolute path")
	want(t, ps, "config.env", 11, "REPOS_ALLOW", "channel's setting", "channels/")
	want(t, ps, "config.env", 13, "WEBHOOK_ADDR", "host:port")
	want(t, ps, "config.env", 16, "FOO", "remove it, or fix its name")
	want(t, ps, "config.env", 17, "ADDR", "host:port")
	want(t, ps, "config.env", 0, "GITHUB_APP_ID", "GITHUB_APP_KEY_FILE")
	want(t, ns, "config.env", 4, "PARALLEL", "set twice (also on line 3)")
	want(t, ns, "config.env", 7, "AUTO_POST", "not a severity", "commas or spaces")
	want(t, ns, "config.env", 8, "POLL_SECONDS", "is empty", "default (120)")
	want(t, ns, "config.env", 10, "UPDATE_REPO", "owner/name")
	want(t, ns, "config.env", 18, "MAX_AGE_DAYS", "from 0 to 365")
	want(t, ns, "config.env", 0, "MIN_AT", "not above SAVE_AT (80)")
	if len(ps) != 11 {
		t.Errorf("%d problems, want 11:\n%v", len(ps), ps)
	}
	if !strings.HasPrefix(ps.Error(), "the configuration has 11 problems:") || !strings.Contains(ps.Error(), "\n  config.env line 1: THRESHHOLD:") {
		t.Errorf("Error() = %q", ps.Error())
	}
}

// The environment overrides config.env, so what is wrong there is named as the environment's.
func TestValidateEnvironment(t *testing.T) {
	t.Setenv(envPrefix+"THRESHOLD", "lots")
	ps, _ := check(t, configDir(t, "THRESHOLD=80", nil))
	want(t, ps, "environment", 0, envPrefix+"THRESHOLD", "whole number")
	if len(ps) != 1 {
		t.Errorf("%d problems, want only the environment's: %v", len(ps), ps)
	}
}

// A channel file's settings are checked as written: problems for what can't be used as meant, notes for what is used
// but out of the page's range.
func TestValidateChannelFile(t *testing.T) {
	token := "gh" + "p_" + strings.Repeat("x", 36) // put together at run time: no credential-shaped literal
	body := strings.Join([]string{
		"ORG=acme corp!",                 // 1
		"THRESHOLD=high",                 // 2
		"AUTO_POST=low,urgent",           // 3: a note
		"REPOS_ALLOW=acme/a{1,3}",        // 4: a comma inside a pattern
		"PARALLEL=4",                     // 5: the whole bot's
		"REPO_ALLOW=x",                   // 6: misspelt
		"CLAUDE_CONFIG_DIR=relative/dir", // 7
		"GITHUB_TOKEN_ENV=" + token,      // 8: the secret itself
		"GITHUB_APP=my-app",              // 9
		"ANTHROPIC_API_KEY_ENV=PRB_X",    // 10: a second Claude login
	}, "\n")
	ps, ns := check(t, configDir(t, "", map[string]string{"team.env": body}))
	const f = "channels/team.env"
	want(t, ps, f, 1, "ORG", "organisation")
	want(t, ps, f, 2, "THRESHOLD", "whole number")
	want(t, ns, f, 3, "AUTO_POST", `"urgent" is not a severity`)
	want(t, ps, f, 4, "REPOS_ALLOW", "can't hold one", "{1,3}")
	want(t, ps, f, 5, "PARALLEL", "whole bot's setting", "config.env")
	want(t, ps, f, 6, "REPO_ALLOW", "did you mean REPOS_ALLOW?")
	want(t, ps, f, 7, "CLAUDE_CONFIG_DIR", "absolute path")
	want(t, ps, f, 8, "GITHUB_TOKEN_ENV", "the secret itself", "leaked")
	want(t, ps, f, 9, "GITHUB_APP", "installation id")
	want(t, ps, f, 0, "", "more than one Claude login")
	want(t, ps, f, 0, "", "both GITHUB_TOKEN_ENV and GITHUB_APP")
	if strings.Contains(ps.Error(), token) {
		t.Error("the problem repeats the token it found")
	}
}

// What a channel needs on this computer (its Claude login's directory, the variables holding its tokens, the App) is
// checked only for the channels this instance runs: the others run elsewhere.
func TestValidateSelectedChannelsOnly(t *testing.T) {
	company := "ORG=acme\nCLAUDE_CONFIG_DIR=" + filepath.Join(t.TempDir(), "gone") + "\nGITHUB_APP=987\n"
	files := map[string]string{"personal.env": "ORG=me-org", "company.env": company}
	if ps, _ := check(t, configDir(t, "CHANNELS=personal", files)); ps != nil {
		t.Errorf("an unselected channel's login and App were looked for here: %v", ps)
	}
	ps, _ := check(t, configDir(t, "", files)) // every channel runs here
	want(t, ps, "channels/company.env", 0, "CLAUDE_CONFIG_DIR", "doesn't exist")
	want(t, ps, "channels/company.env", 0, "GITHUB_APP", "GITHUB_APP_ID")

	// A variable a selected channel names that isn't set: the service's own environment says it is missing; a shell's
	// may simply not have it, so there it is a note. The name is never repeated: it may be a secret pasted in its place.
	ops := configDir(t, "", map[string]string{"ops.env": "ORG=acme\nGITHUB_TOKEN_ENV=PRB_SURELY_UNSET_XYZ"})
	ps, ns := check(t, ops)
	if ps != nil {
		t.Errorf("from a shell, an unset variable is a problem: %v", ps)
	}
	want(t, ns, "channels/ops.env", 0, "GITHUB_TOKEN_ENV", "not set in this shell's environment; the service may set it")
	_, err := ValidateDir(ops, Service)
	var sps Problems
	if !errors.As(err, &sps) {
		t.Fatalf("as the service, an unset variable = %v, want a problem", err)
	}
	want(t, sps, "channels/ops.env", 0, "GITHUB_TOKEN_ENV", "isn't set in the environment the bot runs with")
	if strings.Contains(sps.Error()+fmtNotes(ns), "PRB_SURELY_UNSET_XYZ") {
		t.Error("the variable's name was repeated")
	}
}

func fmtNotes(ns Problems) string {
	var out []string
	for _, n := range ns {
		out = append(out, n.String())
	}
	return strings.Join(out, "\n")
}

// The page's address must be on this computer: it has no login. Any other address is a problem (the daemon then runs
// safe mode on the default address); 127.0.0.0/8, localhost and [::1] are fine. WEBHOOK_ADDR is meant to be reached
// from outside and keeps its own rule.
func TestADDRMustBeLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:12346", "192.168.1.20:12346", "[::]:12346", "bot.example.com:12346", ":12346"} {
		ps, _ := check(t, configDir(t, "ADDR="+addr, nil))
		want(t, ps, "config.env", 1, "ADDR", "on this computer only")
		if LoopbackAddr(addr) == nil {
			t.Errorf("LoopbackAddr(%q) passed", addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:12346", "127.0.0.2:12346", "localhost:12346", "[::1]:9000"} {
		if ps, _ := check(t, configDir(t, "ADDR="+addr, nil)); ps != nil {
			t.Errorf("ADDR=%s: %v", addr, ps)
		}
	}
	if ps, _ := check(t, configDir(t, "WEBHOOK_ADDR=0.0.0.0:8080", nil)); ps != nil {
		t.Errorf("a webhook address reachable from outside: %v", ps)
	}
}

// The browser's Host header for each loopback form of the page's address is accepted: IPv6 in brackets, any
// 127.0.0.0/8 address, and the usual names of this computer.
func TestAllowedHosts(t *testing.T) {
	for addr, wants := range map[string][]string{
		"127.0.0.1:12346": {"127.0.0.1:12346", "localhost:12346", "[::1]:12346"},
		"127.0.0.2:12346": {"127.0.0.2:12346", "localhost:12346"},
		"[::1]:9000":      {"[::1]:9000", "localhost:9000", "127.0.0.1:9000"},
		"localhost:8080":  {"localhost:8080", "127.0.0.1:8080"},
	} {
		got := Config{WebAddr: addr}.AllowedHosts()
		for _, w := range wants {
			if !slices.Contains(got, w) {
				t.Errorf("AllowedHosts(%s) = %v, missing %s", addr, got, w)
			}
		}
	}
	if got := (Config{WebAddr: "[::1]:9000"}).WebURL(); got != "http://[::1]:9000" {
		t.Errorf("WebURL = %q", got)
	}
}

// A token pasted where a variable's name belongs (a classic 40-hex one, or any token shape) is a problem, and its value
// is never repeated in a problem or a note.
func TestPastedSecretNeverRepeated(t *testing.T) {
	for _, secret := range []string{
		strings.Repeat("ab", 20),               // a classic 40-hex token that starts with a letter
		strings.Repeat("1f", 20),               // and one that starts with a digit
		"xo" + "xb-" + strings.Repeat("7", 24), // a Slack token
		"AK" + "IA" + strings.Repeat("Q", 16),  // an AWS key id
	} {
		dir := configDir(t, "", map[string]string{"ops.env": "ORG=acme\nGITHUB_TOKEN_ENV=" + secret})
		for _, scope := range []Scope{Shell, Service} {
			notes, err := ValidateDir(dir, scope)
			var ps Problems
			if !errors.As(err, &ps) {
				t.Fatalf("a pasted secret: %v", err)
			}
			want(t, ps, "channels/ops.env", 2, "GITHUB_TOKEN_ENV", "the secret itself")
			if strings.Contains(ps.Error()+fmtNotes(notes), secret) {
				t.Errorf("the secret was repeated: %v", ps)
			}
		}
	}
}

// 0 reviews at a time would stop every review, and 0 minutes would fail each one: both must be 1 or more. A poll every
// 0 seconds is read as it is, with a note.
func TestAtLeastOne(t *testing.T) {
	for _, env := range []string{"PARALLEL=0", "PARALLEL=-2", "AGENT_TIMEOUT_MINUTES=0"} {
		ps, _ := check(t, configDir(t, env, nil))
		key, _, _ := strings.Cut(env, "=")
		want(t, ps, "config.env", 1, key, "1 or more")
	}
	ps, ns := check(t, configDir(t, "POLL_SECONDS=0", nil))
	if ps != nil || ns == nil {
		t.Errorf("POLL_SECONDS=0: problems %v, notes %v; want a note", ps, ns)
	}
}

// The App's key file is looked for only when the App is set up; without GITHUB_APP_ID it is unused, a note.
func TestAppKeyFileOnlyWithTheApp(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "gone.pem")
	ps, ns := check(t, configDir(t, "GITHUB_APP_KEY_FILE="+gone, nil))
	if ps != nil {
		t.Errorf("a missing key file with no App: %v", ps)
	}
	want(t, ns, "config.env", 0, "GITHUB_APP_KEY_FILE", "unused without GITHUB_APP_ID")
	ps, _ = check(t, configDir(t, "GITHUB_APP_ID=123\nGITHUB_APP_KEY_FILE="+gone, nil))
	want(t, ps, "config.env", 0, "GITHUB_APP_KEY_FILE", "existing file")
}

// A comment after a value is read as part of it, so it is a problem that says to move it; in quotes, a # is the
// value's own.
func TestInlineComment(t *testing.T) {
	ps, _ := check(t, configDir(t, "THRESHOLD=80 # strict\nWATERMARK=bot\t# signed\nAPPROVE_TEXT=\"LGTM #1\"\n",
		map[string]string{"team.env": "ORG=acme # ours"}))
	want(t, ps, "config.env", 1, "THRESHOLD", "move the comment to its own line")
	want(t, ps, "config.env", 2, "WATERMARK", "move the comment to its own line")
	want(t, ps, "channels/team.env", 1, "ORG", "move the comment to its own line")
	if len(ps) != 3 {
		t.Errorf("%d problems, want 3 (the quoted # is the value's): %v", len(ps), ps)
	}
}

// The channels must go together: no two clash over an org, no two are catch-alls, names differ in more than case,
// and CHANNELS selects some of them with every pattern matching one; with no channel files, CHANNELS is checked
// against the default channel, as the daemon will. A name CHANNELS can't select matters only when CHANNELS is set.
func TestValidateChannelsTogether(t *testing.T) {
	ps, _ := check(t, configDir(t, "", map[string]string{"a.env": "ORG=acme", "b.env": "ORG=acme"}))
	want(t, ps, "channels", 0, "", `both own org "acme"`)

	ps, _ = check(t, configDir(t, "", map[string]string{"a.env": "", "b.env": ""}))
	want(t, ps, "channels", 0, "", "both catch-alls")

	if ps, _ := check(t, configDir(t, "", map[string]string{"team a.env": "ORG=acme"})); ps != nil {
		t.Errorf("a name with a space, with no CHANNELS to select by: %v", ps)
	}
	ps, _ = check(t, configDir(t, "CHANNELS=.*", map[string]string{"team a.env": "ORG=acme"}))
	want(t, ps, "channels/team a.env", 0, "", "not a channel name CHANNELS can select")

	dir := configDir(t, "", map[string]string{"Team.env": "ORG=acme", "team.env": "ORG=umbrella"})
	if entries, _ := os.ReadDir(filepath.Join(dir, channelsSubdir)); len(entries) == 2 { // a case-sensitive file system
		ps, _ = check(t, dir)
		want(t, ps, "channels/team.env", 0, "", "same channel as Team.env")
	}

	ps, _ = check(t, configDir(t, "CHANNELS=!prodd", map[string]string{"prod.env": "ORG=acme"}))
	want(t, ps, "config.env", 0, "CHANNELS", "excludes no channel")
	ps, _ = check(t, configDir(t, "CHANNELS=staging", map[string]string{"prod.env": "ORG=acme"}))
	want(t, ps, "config.env", 0, "CHANNELS", "matches no channel")

	ps, _ = check(t, configDir(t, "CHANNELS=team-a", nil))
	_, selErr := SelectChannels([]Channel{DefaultChannel(Config{})}, "team-a")
	want(t, ps, "config.env", 0, "CHANNELS", strings.TrimPrefix(selErr.Error(), "CHANNELS: "))
}

// The Settings page checks what it is about to save with everything it doesn't change, against the ORG it will save.
func TestValidateWith(t *testing.T) {
	dir := configDir(t, "THRESHOLD=80\nPARALLEL=2\n", nil)
	if _, err := ValidateWith(dir, Shell, map[string]string{"PARALLEL": "4", "MAX_AGE_DAYS": "7"}, []string{"THRESHOLD"}); err != nil {
		t.Errorf("a good save: %v", err)
	}
	bad := configDir(t, "THRESHOLD=80\nWHATEVER=1\n", nil)
	if _, err := ValidateWith(bad, Shell, map[string]string{"PARALLEL": "4"}, nil); err == nil ||
		!strings.Contains(err.Error(), "config.env line 2: WHATEVER") {
		t.Errorf("a save into a file with an unknown setting: %v", err)
	}
	if _, err := ValidateWith(bad, Shell, nil, []string{"WHATEVER"}); err != nil {
		t.Errorf("unsetting the bad line leaves nothing wrong: %v", err)
	}

	// Clearing ORG: the channel without an ORG of its own takes the cleared one, and the clash goes.
	clash := configDir(t, "ORG=acme\n", map[string]string{"team.env": "ORG=acme", "other.env": "NOTIFY=x"})
	if ps, _ := check(t, clash); ps == nil {
		t.Fatal("two channels owning acme didn't clash")
	}
	if _, err := ValidateWith(clash, Shell, nil, []string{"ORG"}); err != nil {
		t.Errorf("clearing ORG is checked against the old one: %v", err)
	}
	if _, err := ValidateWith(clash, Shell, map[string]string{"ORG": ""}, nil); err != nil {
		t.Errorf("ORG saved empty is checked against the old one: %v", err)
	}
}

// What a save would add is told apart from what was wrong before: in safe mode, a save that fixes one problem and
// leaves another isn't refused.
func TestNewProblems(t *testing.T) {
	before := Problems{{File: "config.env", Line: 3, Key: "FOO", Msg: "is not a setting"}}
	after := Problems{{File: "config.env", Line: 4, Key: "FOO", Msg: "is not a setting"},
		{File: "config.env", Line: 0, Key: "MIN_AT", Msg: "new"}}
	got := NewProblems(before, after)
	if len(got) != 1 || got[0].Key != "MIN_AT" {
		t.Errorf("NewProblems = %v, want only MIN_AT's", got)
	}
	if got := NewProblems(nil, nil); got != nil {
		t.Errorf("nothing before or after: %v", got)
	}
}

// ValidateWith sees config.env as Save writes it: for a setting given twice, the first line takes the new value and
// the later ones go; an unset setting goes from every line; a new one goes at the end.
func TestValidateWithMatchesSave(t *testing.T) {
	text := "# keep\nPARALLEL=2\nTHRESHOLD=70\nPARALLEL=3\nTHRESHOLD=75\nMAX_AGE_DAYS=9\nMAX_AGE_DAYS=10\n"
	set := map[string]string{"PARALLEL": "4", "POLL_SECONDS": "300"}
	unset := []string{"THRESHOLD"}
	dir := configDir(t, text, nil)
	v := &validation{}
	predicted := afterSave(v.readSettings(filepath.Join(dir, "config.env"), "config.env"), set, unset)

	saved := configDir(t, text, nil)
	if err := Save(saved, set, unset); err != nil {
		t.Fatal(err)
	}
	written := v.readSettings(filepath.Join(saved, "config.env"), "config.env")
	pairs := func(ss []setting) string {
		var out []string
		for _, s := range ss {
			out = append(out, s.key+"="+s.value)
		}
		return strings.Join(out, " ")
	}
	if pairs(predicted) != pairs(written) {
		t.Errorf("ValidateWith sees %q, Save writes %q", pairs(predicted), pairs(written))
	}
}

// Windows line ends, a last line without its newline and a byte-order mark read the same as a plain file, for the
// loader and the checks alike.
func TestFileShapes(t *testing.T) {
	for name, text := range map[string]string{
		"CRLF":            "ORG=acme\r\nPARALLEL=3\r\n",
		"no last newline": "ORG=acme\nPARALLEL=3",
		"BOM":             "\uFEFFORG=acme\nPARALLEL=3\n",
	} {
		dir := configDir(t, text, map[string]string{"team.env": strings.ReplaceAll(text, "PARALLEL=3", "THRESHOLD=90")})
		if ps, ns := check(t, dir); ps != nil || ns != nil {
			t.Errorf("%s: problems %v, notes %v", name, ps, ns)
		}
		c := LoadFrom(dir)
		if strings.Join(c.Orgs, ",") != "acme" || c.MaxParallel != 3 {
			t.Errorf("%s: loaded ORG %v, PARALLEL %d", name, c.Orgs, c.MaxParallel)
		}
	}
}

// A channel file and config.env split a list of words the same way: commas, spaces, or both, in any case.
func TestChannelListsSplitLikeConfigEnv(t *testing.T) {
	c := Config{Threshold: 80}
	for _, v := range []string{"low medium", "low,medium", "low, medium", " low ,\tmedium ", "Low,MEDIUM"} {
		ch := channelFrom("x", settings{"AUTO_POST": v}, c)
		if strings.Join(ch.Review.AutoPost, ",") != "low,medium" {
			t.Errorf("channel AUTO_POST=%q read as %v", v, ch.Review.AutoPost)
		}
		if got := autoPost(settings{"AUTO_POST": v}); strings.Join(got, ",") != "low,medium" {
			t.Errorf("config.env AUTO_POST=%q read as %v", v, got)
		}
		if err := Check("AUTO_POST", v); err != nil {
			t.Errorf("the page refuses AUTO_POST=%q: %v", v, err)
		}
	}
}

// Hidden files under channels/ are not channels: a bare .env, the Mac's ._x.env, an editor's .#x.env.
func TestLoadChannelsSkipsHiddenFiles(t *testing.T) {
	dir := configDir(t, "", map[string]string{".env": "ORG=acme", "._team.env": "x", ".#team.env": "x",
		"team.env": "ORG=umbrella"})
	chs, err := LoadChannels(dir, Config{})
	var names []string
	for _, ch := range chs {
		names = append(names, ch.Name)
	}
	if err != nil || !slices.Equal(names, []string{"team"}) {
		t.Errorf("channels %v, %v; want only team", names, err)
	}
}
