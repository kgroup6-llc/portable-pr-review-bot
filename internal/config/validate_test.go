package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// configDir writes config.env and channel files ("channels/<name>.env" → content) into a new directory.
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

func problems(t *testing.T, dir string) Problems {
	t.Helper()
	_, err := ValidateDir(dir)
	if err == nil {
		return nil
	}
	var ps Problems
	if !errors.As(err, &ps) {
		t.Fatalf("ValidateDir = %v, want Problems", err)
	}
	return ps
}

// wantProblem fails unless a problem is at file, line and key and says all of says.
func wantProblem(t *testing.T, ps Problems, file string, line int, key string, says ...string) {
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
	t.Errorf("no problem at %s line %d %s saying %q; got:\n%v", file, line, key, says, ps)
}

// A configuration that is right passes: none at all, every setting at a good value, the older names a config.env may
// still have, and channels that route cleanly.
func TestValidateGoodConfigs(t *testing.T) {
	if ps := problems(t, t.TempDir()); ps != nil {
		t.Errorf("an empty config dir: %v", ps)
	}
	key := filepath.Join(t.TempDir(), "app.pem")
	_ = os.WriteFile(key, []byte("-"), 0o600)
	claude := t.TempDir()
	env := strings.Join([]string{
		"# a note",
		"ORG=acme, umbrella",
		"export PERSONAL_REVIEW_BOT_THRESHOLD=85",
		`AUTO_POST="low medium"`,
		"APPROVE_TEXT='LGTM'",
		"POLL_SECONDS=300", "PARALLEL=3", "AGENT_TIMEOUT_MINUTES=30", "SAVE_AT=40", "MIN_AT=80", "MAX_AGE_DAYS=0",
		"AUTO_REVIEW=1", "AUTO_APPROVE=0", "SKIP_DRAFTS=1", "UPDATE_CHECK=0", "USE_CREDITS=0", "MAP=1", "MAP_CONTEXT=0",
		"ADDR=127.0.0.1:12399", "WATERMARK=bot", "SHOW_LABELS=risk/,size/", "LABELS_TITLE=Risk",
		"UPDATE_REPO=acme/review-bot", "STATE_DIR=/var/lib/prb", "CACHE_DIR=/var/cache/prb",
		"CHANNELS=team-a,!ops", "GITHUB_APP_ID=12345", "GITHUB_APP_KEY_FILE=" + key, "WEBHOOK_ADDR=:8080",
		"AUTO_SEVERITY=medium", "HOLD_AT=90",
	}, "\n")
	dir := configDir(t, env, map[string]string{
		"team-a.env": "ORG=acme\nREPOS_DENY=acme/legacy-.*\nTHRESHOLD=90\nAUTO_POST=low, medium\nCLAUDE_CONFIG_DIR=" + claude,
		"ops.env":    "ORG=umbrella\nGITHUB_APP=987\nNOTIFY=ops-room",
		".env":       "NOT_A_CHANNEL=1", // some tool's dotenv: skipped
	})
	notes, err := ValidateDir(dir)
	if err != nil {
		t.Fatalf("a good configuration: %v", err)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "HOLD_AT is no longer used") {
		t.Errorf("notes %q, want one about HOLD_AT", notes)
	}
}

// Each kind of mistake in config.env is named with its line, its setting and what to write instead.
func TestValidateConfigEnv(t *testing.T) {
	env := strings.Join([]string{
		"THRESHHOLD=80",           // 1: misspelt
		"just some words",         // 2: not a setting
		"PARALLEL=0",              // 3: out of range
		"PARALLEL=2",              // 4: twice
		"AUTO_REVIEW=true",        // 5: not 1 or 0
		"ORG=acme;umbrella",       // 6: wrong separator
		"AUTO_POST=low|high",      // 7: wrong separator
		"POLL_SECONDS=",           // 8: empty number
		"STATE_DIR=~/prb",         // 9: not absolute
		"UPDATE_REPO=nope",        // 10: not owner/name
		"REPOS_ALLOW=acme/.*",     // 11: a channel's setting
		"GITHUB_APP_ID=12345",     // 12: without its key file
		"WEBHOOK_ADDR=everywhere", // 13
		"SAVE_AT=80", "MIN_AT=60", // 14, 15: cheapest before cheaper
		"FOO=bar", // 16: unknown, nothing close
	}, "\n")
	ps := problems(t, configDir(t, env, nil))
	wantProblem(t, ps, "config.env", 1, "THRESHHOLD", "is not a setting", "did you mean THRESHOLD?")
	wantProblem(t, ps, "config.env", 2, "", "is not a setting", "NAME=value")
	wantProblem(t, ps, "config.env", 3, "PARALLEL", "from 1 to 8")
	wantProblem(t, ps, "config.env", 4, "PARALLEL", "set twice (also on line 3)")
	wantProblem(t, ps, "config.env", 5, "AUTO_REVIEW", "1 or 0")
	wantProblem(t, ps, "config.env", 6, "ORG", "commas or spaces, not ; or |")
	wantProblem(t, ps, "config.env", 7, "AUTO_POST", "not a severity", "commas or spaces")
	wantProblem(t, ps, "config.env", 8, "POLL_SECONDS", "is empty", "default (120)")
	wantProblem(t, ps, "config.env", 9, "STATE_DIR", "absolute path")
	wantProblem(t, ps, "config.env", 10, "UPDATE_REPO", "owner/name")
	wantProblem(t, ps, "config.env", 11, "REPOS_ALLOW", "channel's setting", "channels/")
	wantProblem(t, ps, "config.env", 13, "WEBHOOK_ADDR", "host:port")
	wantProblem(t, ps, "config.env", 16, "FOO", "remove it, or fix its name")
	wantProblem(t, ps, "config.env", 0, "MIN_AT", "above SAVE_AT (80)")
	wantProblem(t, ps, "config.env", 0, "GITHUB_APP_ID", "GITHUB_APP_KEY_FILE go together")
	if !strings.HasPrefix(ps.Error(), "the configuration has ") || !strings.Contains(ps.Error(), "\n  config.env line 1: THRESHHOLD:") {
		t.Errorf("Error() = %q", ps.Error())
	}
}

// The environment overrides config.env, so a bad value there is named as the environment's.
func TestValidateEnvironment(t *testing.T) {
	t.Setenv(envPrefix+"THRESHOLD", "lots")
	ps := problems(t, configDir(t, "THRESHOLD=80", nil))
	wantProblem(t, ps, "environment", 0, envPrefix+"THRESHOLD", "from 1 to 100")
	if len(ps) != 1 {
		t.Errorf("%d problems, want only the environment's: %v", len(ps), ps)
	}
}

// Each kind of mistake in a channel file is named with its file, line and setting.
func TestValidateChannelFile(t *testing.T) {
	t.Setenv("PRB_TEST_SET", "1")
	token := "gh" + "p_" + strings.Repeat("x", 36) // put together at run time: no credential-shaped literal
	body := strings.Join([]string{
		"ORG=acme corp!",          // 1
		"THRESHOLD=150",           // 2
		"AUTO_POST=low,urgent",    // 3
		"REPOS_ALLOW=acme/a{1,3}", // 4: a comma inside a pattern
		"PARALLEL=4",              // 5: the whole bot's
		"REPO_ALLOW=x",            // 6: misspelt
		"CLAUDE_CONFIG_DIR=" + filepath.Join(t.TempDir(), "gone"), // 7
		"GITHUB_TOKEN_ENV=" + token,                               // 8: the secret itself
		"GITHUB_APP=my-app",                                       // 9
		"ANTHROPIC_API_KEY_ENV=PRB_TEST_SET",                      // 10: a second Claude login
	}, "\n")
	ps := problems(t, configDir(t, "", map[string]string{"team.env": body}))
	const f = "channels/team.env"
	wantProblem(t, ps, f, 1, "ORG", "organisation")
	wantProblem(t, ps, f, 2, "THRESHOLD", "from 1 to 100")
	wantProblem(t, ps, f, 3, "AUTO_POST", `"urgent" is not a severity`)
	wantProblem(t, ps, f, 4, "REPOS_ALLOW", "can't hold one", "{1,3}")
	wantProblem(t, ps, f, 5, "PARALLEL", "whole bot's setting", "config.env")
	wantProblem(t, ps, f, 6, "REPO_ALLOW", "did you mean REPOS_ALLOW?")
	wantProblem(t, ps, f, 7, "CLAUDE_CONFIG_DIR", "doesn't exist")
	wantProblem(t, ps, f, 8, "GITHUB_TOKEN_ENV", "the secret itself", "leaked")
	wantProblem(t, ps, f, 9, "GITHUB_APP", "installation id")
	wantProblem(t, ps, f, 0, "", "more than one Claude login")
	wantProblem(t, ps, f, 0, "", "both GITHUB_TOKEN_ENV and GITHUB_APP")
	wantProblem(t, ps, f, 0, "GITHUB_APP", "GITHUB_APP_ID")
	if strings.Contains(ps.Error(), token) {
		t.Error("the problem repeats the token it found")
	}
}

// The channels must go together: no two clash over an org, no two are catch-alls, names are usable and differ in
// more than case, and CHANNELS selects some of them, each pattern matching one.
func TestValidateChannelsTogether(t *testing.T) {
	ps := problems(t, configDir(t, "", map[string]string{"a.env": "ORG=acme", "b.env": "ORG=acme"}))
	wantProblem(t, ps, "channels", 0, "", `both own org "acme"`)

	ps = problems(t, configDir(t, "", map[string]string{"a.env": "", "b.env": ""}))
	wantProblem(t, ps, "channels", 0, "", "both catch-alls")

	ps = problems(t, configDir(t, "", map[string]string{"team a.env": "ORG=acme"}))
	wantProblem(t, ps, "channels/team a.env", 0, "", "not a usable channel name")

	dir := configDir(t, "", map[string]string{"Team.env": "ORG=acme", "team.env": "ORG=umbrella"})
	if entries, _ := os.ReadDir(filepath.Join(dir, channelsSubdir)); len(entries) == 2 { // a case-sensitive file system
		ps = problems(t, dir)
		wantProblem(t, ps, "channels/team.env", 0, "", "same channel as Team.env")
	}

	ps = problems(t, configDir(t, "CHANNELS=!prodd", map[string]string{"prod.env": "ORG=acme"}))
	wantProblem(t, ps, "config.env", 0, "CHANNELS", "excludes no channel")
	ps = problems(t, configDir(t, "CHANNELS=staging", map[string]string{"prod.env": "ORG=acme"}))
	wantProblem(t, ps, "config.env", 0, "CHANNELS", "matches no channel")
}

// The Settings page checks what it is about to save with everything it doesn't change.
func TestValidateWith(t *testing.T) {
	dir := configDir(t, "THRESHOLD=80\nPARALLEL=2\n", nil)
	if _, err := ValidateWith(dir, map[string]string{"PARALLEL": "4", "MAX_AGE_DAYS": "7"}, []string{"THRESHOLD"}); err != nil {
		t.Errorf("a good save: %v", err)
	}
	_, err := ValidateWith(dir, map[string]string{"SAVE_AT": "90"}, nil)
	var ps Problems
	if !errors.As(err, &ps) {
		t.Fatalf("a save that puts SAVE_AT above MIN_AT: %v", err)
	}
	wantProblem(t, ps, "config.env", 0, "MIN_AT", "above SAVE_AT (90)")

	bad := configDir(t, "THRESHOLD=80\nWHATEVER=1\n", nil)
	if _, err := ValidateWith(bad, map[string]string{"PARALLEL": "4"}, nil); err == nil ||
		!strings.Contains(err.Error(), "config.env line 2: WHATEVER") {
		t.Errorf("a save into a file with an unknown setting: %v", err)
	}
	if _, err := ValidateWith(bad, nil, []string{"WHATEVER"}); err != nil {
		t.Errorf("unsetting the bad line leaves nothing wrong: %v", err)
	}
}

// A channel file and config.env split a list of words the same way: commas, spaces, or both.
func TestChannelListsSplitLikeConfigEnv(t *testing.T) {
	c := Config{Threshold: 80}
	for _, v := range []string{"low medium", "low,medium", "low, medium", " low ,\tmedium "} {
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

// A bare .env under channels/ is not a channel with no name: it is skipped.
func TestLoadChannelsSkipsBareDotEnv(t *testing.T) {
	dir := configDir(t, "", map[string]string{".env": "ORG=acme", "team.env": "ORG=umbrella"})
	chs, err := LoadChannels(dir, Config{})
	if err != nil || len(chs) != 1 || chs[0].Name != "team" {
		t.Errorf("channels %+v, %v; want only team", chs, err)
	}
}
