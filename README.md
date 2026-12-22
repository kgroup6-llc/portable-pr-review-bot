# <img src="internal/web/icon.svg" alt="" width="40" align="top"> DIFFCON

*Threat levels for your pull requests.* DIFFCON is the new name of personal-review-bot: the command, the
background service and the config and data paths keep the old name, so nothing about an install changes.

[![CI](https://github.com/badam1/personal-review-bot/actions/workflows/ci.yml/badge.svg)](https://github.com/badam1/personal-review-bot/actions/workflows/ci.yml)

A PR review bot that works for **you**, from your laptop. When someone asks for your review on GitHub, it reviews the
PR with [Claude Code](https://claude.com/claude-code) agents, has a second agent check every finding, posts only what
holds up, and leaves the rest to you on a local page. **It approves on its own only when a clean review scores 80/100
or more with nothing to post** (Auto-approve, on by default and one switch away); everything else waits for you.

No server, webhook or org-admin rights: it polls GitHub with your `gh` login and runs `claude -p` with your Claude
login.

![The Reviews page: two PRs waiting for you, one being reviewed, and the latest reviews](docs/screenshots/reviews.png)

## How it works

1. **It watches** for review requests addressed to you directly, not to a team you're in, every 2 minutes.
2. **It sizes the PR.** Lines changed and risky paths (Terraform, IAM and auth, prod, migrations…) make it small,
   medium or large, and pick the models: Haiku, Sonnet or Opus reviewers, and a verifier never weaker than Sonnet. As
   your Claude plan fills up, it moves to cheaper models from 75% of the 5-hour or weekly limit, and to the cheapest,
   without the design review, from 90%.
3. **It reviews.** Reviewers for logic, security, performance, integration with other services, comments that add
   nothing and, when infra files change, infra and rollout run in parallel, read-only, in a checkout of the PR; they can read the org's other repos but post
   nothing. You can change them or add your own. A **design reviewer** judges the approach on the first review of a
   medium or large PR, on PRs that touch an ADR and on reviews you start; on a re-review, a **follow-up check** says
   what became of each earlier finding.
4. **It verifies.** A separate verifier checks every finding against the code and rates how certain it is that the
   problem is real and how severe it would be. It also says how confident it is that nothing else stands in the way of
   approving, and a short summary of what the PR does goes at the top.
5. **It posts only what is confirmed, at least 80% certain, and of low or medium severity**, as one comment review.
   Each comment is signed, e.g. `🤖 personal-review-bot · 92%`. High-severity findings, design concerns, anything less
   certain and every approval wait for you, with a desktop notification.

## Install

You need macOS or Linux with:

- [`gh`](https://cli.github.com/), logged in (`gh auth login`). Repos are cloned with its credentials.
- [Claude Code](https://claude.com/claude-code), logged in with a Claude plan or an API key. Reviews count towards
  its limits or bill.
- `git`, and [Go](https://go.dev/dl/) (the version in `go.mod`) to build it.
- Optional: [`terminal-notifier`](https://github.com/julienXX/terminal-notifier) on macOS (clicking a notification
  opens the review) or `notify-send` on Linux.

```sh
git clone https://github.com/badam1/personal-review-bot.git
cd personal-review-bot
git checkout "$(git describe --tags --abbrev=0)"  # the latest release
./install.sh                                       # builds it and starts the background service
```

The service is a launchd agent on macOS (log: `~/Library/Logs/personal-review-bot.log`) and a systemd user service on
Linux (log: `journalctl --user -u personal-review-bot`; `loginctl enable-linger` keeps it running while you're logged
out). It uses the `PATH` you ran `./install.sh` from, so re-run it after moving `gh`, `git` or `claude`.

On its first start it skips the review requests that are already open rather than reviewing them all at once; press
`r` on one in the terminal UI to review it.

[Releases](https://github.com/badam1/personal-review-bot/releases) also have prebuilt binaries for macOS and Linux
(arm64 and amd64), with checksums and build attestations (`gh attestation verify <file> -R badam1/personal-review-bot`).
They aren't notarized: on macOS, run `xattr -d com.apple.quarantine personal-review-bot` once.

## Use

Open <http://localhost:12346>. The bar on every page shows what is running, whether the bot is watching GitHub, how
full your Claude plan is, the Auto-review and Auto-approve switches, and the version menu.

![A review: what the PR does, a design concern, a finding with its code, and your decision](docs/screenshots/review.png)

- **Reviews**: every PR on one of four levels, a pyramid with the most urgent at its top: **Needs you**, **Stuck**
  (held back or failed, to start or retry), **In progress** (running, with the step it's on, or queued) and **Handled
  today**. The page lists one level and opens a PR in a side panel: your move first (tick the findings to post, then
  send), then the PR's timeline, the rest folded away. A decision opens the next PR; ↑ ↓ move, 1–4 switch level, Esc
  closes the panel. A PR that is merged or closed on GitHub before you decide leaves "Needs you" on its own, and the
  page says so.
- **A review**: each finding with the code around it and the verifier's certainty. Tick what to post (and edit it),
  then post, approve, or both. A posted finding that turned out wrong can be marked wrong; later reviews are told.
- **Re-reviews** count the earlier findings ("3 fixed, 1 still open") and let you remind the author of the open ones,
  in their threads.
- **Deep review** reviews the PR again as if it were large (Opus, the design review, no savings), for a small PR that
  deserves more.
- **History** has every review, with each PR's state on GitHub (open, draft, merged or closed, with GitHub's icons),
  filtered by repo, author, status or that state, and opens one in the same side panel; **Stats** shows where the
  week's reviews ended up, then spend and what became of findings, by reviewer, model, PR size and repo.
- **Settings**: see [below](#settings).

From a terminal:

```sh
personal-review-bot                       # what's running and the last 10 reviews
personal-review-bot review --dry-run URL  # try it on any PR: posts nothing
personal-review-bot queue [--deep] URL    # hand a PR to the running bot
personal-review-bot agents                # the reviewers and prompts reviews run with
personal-review-bot update [--check]      # install the newest release
```

## Settings

**Settings** in the bar changes everything below, the reviewers and the prompts, and shows the GitHub account it all
goes out as. A change applies from the next review, without a restart (only `ADDR` needs one). Turning on posting
high-severity findings without asking takes a confirmation, and a reviewer or prompt is checked before it's saved.

![Settings: the account the bot acts as, and what it reviews](docs/screenshots/settings.png)

The settings live in `~/.config/personal-review-bot/config.env` (`$XDG_CONFIG_HOME` is respected), as `NAME=value`
lines. The page rewrites only the lines you change and keeps your comments. A `PERSONAL_REVIEW_BOT_<NAME>` environment
variable wins over the file, and the page shows that setting locked. After editing the file by hand, run
`personal-review-bot config check`, then `./install.sh` to restart.

The bot checks the whole configuration when it starts, and the page checks it before it saves. Each finding names
the file, the line, the setting and what to write instead:

- **Problems** are what the bot can't read, or would quietly take to mean something else: a setting it doesn't know
  (with the closest one it does), a line that isn't `NAME=value`, a comment after a value (`THRESHOLD=80 # strict` is
  read whole; put the comment on its own line), a number that isn't one, `PARALLEL` or `AGENT_TIMEOUT_MINUTES` below 1,
  a switch that isn't `1` or `0`, an org or a pattern it can't use, a relative path (`~` isn't expanded), a page
  address off this computer, two channels that clash, a channel's missing login or App.
  The daemon then starts in **safe mode**: it serves only Settings, with the problems listed at the top, and polls,
  reviews and updates nothing until they're fixed there or by hand; then it starts as usual on its own. The other
  commands refuse to run and list them.
- **Notes** are values it reads and uses but the page wouldn't offer (a number out of the page's range, an address
  on this computer other than `127.0.0.1`), a setting given twice, or one no longer used. The bot runs; the log and
  Settings show them. Run from a shell, `config check` only notes a variable a channel names that the shell doesn't
  have, since the service may set it; the daemon itself counts it as a problem.

In safe mode, `personal-review-bot update` installs the new version itself, and the daemon starts it within seconds;
so does a binary replaced by hand. A token pasted where a variable's name belongs is named as a problem but never
repeated, in the log, the page or `config check`.

An update checks your configuration with the new version before it installs it, and keeps the running one if the new
version wouldn't accept it.

| Name | Default and meaning |
|---|---|
| `ORG` | empty: any org. Only review PRs in these GitHub orgs — one, or several as `acme,umbrella`; a value that isn't an organisation name is refused rather than searched for. Reviewers search one for related repos: the PR's own when you set it, otherwise the repo's owner |
| `THRESHOLD` | `80`: how certain (%) a confirmed finding must be to post on its own |
| `AUTO_POST` | `low,medium`: the severities that post on their own; `low,medium,high` for all, empty for none |
| `APPROVE_TEXT` | `LGTM :+1:`: said with your first approval of a PR; empty approves without a comment |
| `WATERMARK` | `🤖 personal-review-bot`: ends every comment the bot posts, followed by its certainty |
| `SHOW_LABELS` | `risk/,auto-risk/`: PR labels to show, by prefix, in a column of the lists and on a review, coloured by the level they end in (`/high`, `/medium`, `/low`) |
| `LABELS_TITLE` | empty: that column's heading, named after the labels (`risk/` and `auto-risk/` make it Risk) |
| `USE_CREDITS` | `0`: off by default in this fork. `1`: while usage credits (extra usage) are on and have room, reviews keep the usual models however full the plan is (spending credits) |
| `SAVE_AT` | `50`: % of the plan's 5-hour or weekly limit from which reviews use cheaper models |
| `MIN_AT` | `70`: % from which they use the cheapest, without the design review |
| `POLL_SECONDS` | `120`: how often to look for review requests |
| `PARALLEL` | `2`: reviews at a time |
| `AGENT_TIMEOUT_MINUTES` | `20`: how long one reviewer may run |
| `AUTO_REVIEW` | `1`: review new requests on its own; `0` lists them on the page, with size and labels, until you start them |
| `AUTO_APPROVE` | `1`: approve a PR on its own, strictly when its review scores at least 80/100 (both risks rated), nothing was posted or is left for you, and every reviewer and check ran; re-checked open and unchanged right before approving. `0`: approvals always wait for you |
| `SKIP_DRAFTS` | `1`: leave draft PRs until they're ready |
| `MAX_AGE_DAYS` | `14`: skip PRs with no activity for this long, until there is some; `0` never skips |
| `ADDR` | `127.0.0.1:12346`: where the page is served. It must be on this computer (127.0.0.0/8, `localhost` or `[::1]`): the page has no login, so another address is a problem, and the daemon runs safe mode on the default address until it's fixed |
| `UPDATE_CHECK` | `1`: look for new releases every hour; `0` only when you ask |
| `UPDATE_REPO` | `badam1/personal-review-bot`: where releases come from, for a fork that publishes its own |
| `MAP` | `0`: the Map is off; `1` adds the List \| Map switch and "Where it lands" (see [The Map](#the-map)) |
| `MAP_CONTEXT` | `0`; `1` tells the reviewers where a PR lands on its repo's map (sends the map's names to Claude with the review) |
| `MAP_DB` | empty: `map.db` in the state folder; a full path elsewhere, never inside a git repository |
| `STATE_DIR` | `~/.local/state/personal-review-bot`: the database |
| `CACHE_DIR` | `~/.cache/personal-review-bot`: repo clones |

`ORG` and `AUTO_POST` take their items separated by commas, spaces or both, in `config.env` and in a channel file
alike. `STATE_DIR` and `CACHE_DIR` must be absolute paths: `~` isn't expanded there.

### Channels

To split the work (other orgs, another Claude or GitHub identity), add one file per channel under `channels/` beside
`config.env`: `channels/<name>.env`, named with letters, digits, dots, dashes and underscores. A bare `.env` there is
taken for some other tool's file and skipped. A channel file sets only these, and takes the rest from `config.env`:

| Name | Meaning |
|---|---|
| `ORG` | the orgs this channel owns; two channels can't own the same org unless one narrows itself with `REPOS_ALLOW` |
| `REPOS_ALLOW`, `REPOS_DENY` | regular expressions matched against `owner/name`, separated by commas, so a pattern can't hold a comma: write `x{1,3}` as `(x\|xx\|xxx)` |
| `THRESHOLD`, `AUTO_POST` | as in `config.env`, for this channel's reviews |
| `CLAUDE_CONFIG_DIR`, `CLAUDE_OAUTH_TOKEN_ENV`, `ANTHROPIC_API_KEY_ENV` | at most one: the Claude login's directory (absolute, existing), or the name of the environment variable that holds its token or key |
| `GITHUB_TOKEN_ENV`, `GITHUB_APP` | at most one: the name of the environment variable that holds a GitHub token, or a GitHub App installation id (the App itself is `GITHUB_APP_ID` and `GITHUB_APP_KEY_FILE` in `config.env`) |
| `NOTIFY` | where its reviews are announced |

`CHANNELS` in `config.env` (or the `PERSONAL_REVIEW_BOT_CHANNELS` environment variable) picks which of them this
instance runs, by name patterns, `!` to leave one out; a pattern that matches no channel stops the start rather than
run the wrong set. A channel this instance doesn't run is checked only for what its file says, not for its login's
directory, token variables or App, which are on the computer that runs it. Hidden files there (`.env`, `._x.env`,
`.#x.env`) are skipped.

## The Map

Where each PR lands in your infrastructure. A map describes one repository: its **zones** (an account, a region, a
network, a cluster), the **components** in them, the **arrows** between components, and **path rules** that send each
file a PR changes to the zone or component it touches. With `MAP=1` and a map loaded, the main page gets a
**List | Map** switch: the map is drawn above the level's list, and every PR of the level gets a numbered pin on each
part it touches, coloured like its level. Pan, zoom and click a pin to open the PR. Each PR of a mapped repo also gets
**Where it lands** in its side panel: the areas with their files, what lies downstream along the arrows, the owner and
links you gave a component, and the changed files no rule covers yet.

Load a map from a JSON file, in Settings › Map or with the CLI:

```bash
personal-review-bot map example > example.json   # a made-up map, to see the format
personal-review-bot map import my-map.json       # --replace swaps a repo's map for the file's
personal-review-bot map stats                    # what is loaded
personal-review-bot map export -o backup.diffcon-map.json
personal-review-bot map clear [owner/repo]
```

A map file is one map (`{"repo": "owner/name", "zones": [...], "nodes": [...], "edges": [...], "rules": [...]}`), a
list of them, or `{"maps": [...]}`. Positions are optional: without them the zones are laid out in rows. Edges can be
`{"from": "a", "to": "b"}` or `["a", "b"]`, rule paths are regular expressions (RE2), and a component can carry
`criticality` (low to critical), `owner`, `notes` and http(s) `links`.

**The map is your data, so it stays yours.** It lives in its own SQLite file (`MAP_DB`), readable by you only, apart
from the reviews; the bot refuses to put it inside a git repository, and `*.db` and `*.diffcon-map.json` are in
`.gitignore`. To guard your commits too, turn on the hooks once per clone:

```bash
git config core.hooksPath .githooks
```

`scripts/leak-guard.sh` then refuses a commit that adds a database or a map export, and, if you keep a private
denylist outside the repo (`~/.config/personal-review-bot/leak-denylist.txt`, one term per line: your company's name,
account ids, cluster names), any change or commit message with one of those terms. It also refuses to commit with an
email that is not a GitHub noreply address (`<id>+<login>@users.noreply.github.com`; set it per clone with
`git config user.email`), so no personal or work address reaches the history. CI checks the files and the emails of
every commit a pull request or push brings in; an address you allow on purpose goes in the `LEAK_ALLOWED_EMAILS`
repository variable. Anything shaped like a private key or a well-known token (GitHub, AWS, Anthropic, Slack) is refused too, even as
test data: build such a value at runtime (`"-----BEGIN " + "RSA PRIVATE KEY-----"`), so no literal ever reaches a
secret scanner.

## Customize the reviewers and prompts

What the agents are told lives in Markdown files in the config directory. The Settings page edits them, or you can by
hand:

```text
~/.config/personal-review-bot/
├── config.env
├── context.md          notes every prompt gets: where your ADRs live, how tasks are tracked, house rules
├── agents/
│   ├── security.md     changes the built-in security reviewer
│   ├── integration.md  "enabled: false" switches it off
│   └── cost.md         a reviewer of your own
└── prompts/
    └── design.md       replaces the built-in design prompt
```

`personal-review-bot agents export /tmp/prb` writes out the built-in files to start from, and
`personal-review-bot agents` shows what reviews will run with and checks your files. Changes apply from the next
review. A prompt you replace no longer gets the improvements new versions bring, so copy only what you change.

**A reviewer** is `agents/<name>.md` (lowercase letters, digits and dashes): front matter, then what to look for.

```markdown
---
area: cloud cost         # what it reviews, in a few words
paths: \.(tf|tfvars)$    # runs only when a changed file matches (a Go regexp); leave it out for every PR
docs: false              # true: also runs on PRs that only change docs
model: opus              # pins a model; leave it out to follow the PR's size
enabled: true            # false switches it off
---
Resources sized or priced above what the change needs: instance types, replicas, storage classes, missing
lifecycle rules. Report only what costs real money, with the cheaper setting.
```

A file named after a built-in reviewer (`logic`, `security`, `performance`, `integration`, `infra`, `comments`) changes only what it sets:
`model: opus` alone pins the security reviewer to Opus.

**Prompts** (`review`, `verify`, `design`, `followup`, `summary`) are Go
[templates](https://pkg.go.dev/text/template) with fields such as `.Repo`, `.Title`, `.Diff`, `.Conversation`,
`.Prior` (earlier findings) and `.Context`. Keep each asking for the same answer as the built-in one: the JSON it
returns is checked.

**`context.md`** goes into every prompt, marked as written by you, so the agents can rely on it, unlike the PR's
description. Use it for what they can't find in the repo: where org-wide ADRs live, how to find the task behind a PR,
which shared modules everything should use.

## Updating

The version menu in the bar says when a new release is out. **Update and restart** there (or `u` in the terminal UI,
or `personal-review-bot update`) downloads it, installs it only if it matches the release's checksum and GitHub
attests it was built by this repo's release workflow, lets the running reviews finish, and restarts. Until 1.0, a
minor release (0.x.0) may change settings, and its notes say what to do.

## Safety

- **Reviewers can't write to GitHub.** They have read-only tools; reading the GitHub API goes through a GET-only
  `gh-read`, and `gh api` is denied. Only the bot's own code posts: comment reviews, and the approvals you click.
- **Unverified findings never post on their own.** If the verifier fails, everything waits for you.
- **Nothing outside your computer can drive the page.** It listens on 127.0.0.1, checks the Host header, refuses
  cross-site requests, needs a secret token for every action, and runs only its own scripts.
- **Updates are verified** against the checksum and the build attestation, and only start when you ask.
- **Your infrastructure map stays on your computer**, in its own database outside every repository; the reviewers see
  it only if you turn on `MAP_CONTEXT`.
- **No transcripts are kept** (`--no-session-persistence`). Each Claude run has `PERSONAL_REVIEW_BOT_AGENT=1` set,
  so your own Claude Code hooks can recognise them.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Acknowledgements

The `performance` reviewer and the expanded `security` and `logic` focus areas are adapted from
Anthropic's `code-review` skill in
[anthropics/knowledge-work-plugins](https://github.com/anthropics/knowledge-work-plugins/blob/main/engineering/skills/code-review/SKILL.md)
(Apache-2.0): its security / performance / correctness / maintainability review lenses, rewritten to fit
this bot's per-reviewer focus format. The `security` reviewer now builds on the upstream rewrite (which draws on
Anthropic's claude-code-security-review among others), with those additions — access control, unescaped output,
CSRF, encryption in transit and at rest — folded in.

## License

[MIT](LICENSE)
