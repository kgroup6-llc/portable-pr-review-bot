#!/usr/bin/env bash
# leak-guard.sh keeps data out of this repository: it is a framework, so nothing personal or company-related belongs in
# it. It fails when a database or a map export is tracked or staged, and, when a private denylist exists, when a staged
# change, a commit range or a commit message holds a denylisted term. The denylist never enters the repo: it is
# $LEAK_DENYLIST, or ~/.config/personal-review-bot/leak-denylist.txt (one term per line, # for comments).
#
#   scripts/leak-guard.sh                    what is tracked and staged (the pre-commit hook)
#   scripts/leak-guard.sh --range A..B       also every line commits A..B add, and their messages (before a PR)
#   scripts/leak-guard.sh --message FILE     a commit message (the commit-msg hook)
#   scripts/leak-guard.sh --identity         also the name and email about to commit (the pre-commit hook)
#
# Commit emails: with --range, every commit's author and committer email must be a GitHub noreply address
# (<id>+<login>@users.noreply.github.com, or noreply@github.com for GitHub's own merges), so no personal or work address
# reaches the public history; --identity checks the same before a commit is made. Exceptions on purpose, such as an
# upstream author's address on a ported commit, go in $LEAK_ALLOWED_EMAILS (comma- or space-separated). A failure names
# the commit, never the address: CI logs of a public repo are public too.
#
# Secrets: any added line shaped like a private key or a well-known token (GitHub, AWS, Anthropic, Slack) fails, staged
# or in the range, with or without a denylist. The failure names the file and the kind, never the value. Test data
# that needs such a shape is built at runtime ("-----BEGIN " + "RSA PRIVATE KEY-----"), so no literal ever matches.
set -euo pipefail

range="" message="" identity=""
while [ $# -gt 0 ]; do
  case "$1" in
    --range) range="${2:?--range needs A..B}"; shift 2 ;;
    --message) message="${2:?--message needs a file}"; shift 2 ;;
    --identity) identity=1; shift ;;
    *) echo "leak-guard: unknown argument $1" >&2; exit 2 ;;
  esac
done

fail=0
data='\.(db|sqlite|sqlite3)$|\.(db|sqlite|sqlite3)-(wal|shm|journal)$|\.diffcon-map\.json$'

# 1. Data files: a database or a map export is never part of the repository, tracked or about to be.
if [ -z "$message" ]; then
  files="$( { git ls-files; git diff --cached --name-only --diff-filter=ACR; } | sort -u)"
  if [ -n "$range" ]; then
    files="$files"$'\n'"$(git diff --name-only --diff-filter=ACR "$range")"
  fi
  bad="$(grep -E "$data" <<<"$files" | sort -u || true)"
  if [ -n "$bad" ]; then
    echo "leak-guard: data files must not be in the repository:"
    while IFS= read -r f; do echo "  $f"; done <<<"$bad"
    fail=1
  fi
fi

# 2. The private denylist, where there is one (never in CI).
list="${LEAK_DENYLIST:-$HOME/.config/personal-review-bot/leak-denylist.txt}"
if [ -f "$list" ]; then
  if [ -n "$message" ]; then
    text="$(cat "$message")"
  else
    text="$(git diff --cached -U0 --no-color | grep -E '^\+' | grep -vE '^\+\+\+ ' || true)"
    text="$text"$'\n'"$(git diff --cached --name-only)"
    if [ -n "$range" ]; then
      text="$text"$'\n'"$(git diff -U0 --no-color "$range" | grep -E '^\+' | grep -vE '^\+\+\+ ' || true)"
      text="$text"$'\n'"$(git diff --name-only "$range")"$'\n'"$(git log --format=%B "$range")"
    fi
  fi
  hits=0
  while IFS= read -r term || [ -n "$term" ]; do
    term="${term%$'\r'}"
    case "$term" in '' | '#'*) continue ;; esac
    if grep -qiF -- "$term" <<<"$text"; then
      echo "leak-guard: denylisted term found: $term"
      hits=$((hits + 1))
    fi
  done <"$list"
  if [ "$hits" -gt 0 ]; then
    echo "leak-guard: $hits denylisted term(s) (from $list): take them out before committing"
    fail=1
  fi
fi

# 3. Commit emails: only GitHub noreply addresses, or ones allowed on purpose.
noreply() {
  case "$1" in
    *@users.noreply.github.com | noreply@github.com) return 0 ;;
  esac
  local a
  # shellcheck disable=SC2086 # split the list on commas and spaces
  for a in ${LEAK_ALLOWED_EMAILS//,/ }; do
    [ "$1" = "$a" ] && return 0
  done
  return 1
}
LEAK_ALLOWED_EMAILS="${LEAK_ALLOWED_EMAILS:-}"
if [ -n "$range" ]; then
  while read -r sha author committer; do
    noreply "$author" || { echo "leak-guard: commit ${sha:0:7}: the author email is not a GitHub noreply address"; fail=1; }
    noreply "$committer" || { echo "leak-guard: commit ${sha:0:7}: the committer email is not a GitHub noreply address"; fail=1; }
  done < <(git log --format='%H %ae %ce' "$range")
fi
if [ -n "$identity" ]; then
  for who in AUTHOR COMMITTER; do
    email="$(git var "GIT_${who}_IDENT" 2>/dev/null | sed -E 's/.*<([^>]*)>.*/\1/' || true)"
    if [ -n "$email" ] && ! noreply "$email"; then
      echo "leak-guard: this commit's $(tr '[:upper:]' '[:lower:]' <<<"$who") email is not a GitHub noreply address;" \
        "set one for this clone: git config user.email <id>+<login>@users.noreply.github.com"
      fail=1
    fi
  done
fi

# 4. Secret-shaped strings in what is added: a private key or a well-known token never enters the repository, not even
#    as test data (build that at runtime). Only the file and the kind are printed.
secrets() { # reads a unified diff, prints "file: kind" for each added line that looks like a secret
  awk '
    /^\+\+\+ / { file = substr($0, 7); next }
    /^\+/ {
      line = substr($0, 2); kind = ""
      if (line ~ /-----BEGIN ([A-Z0-9]+ )*PRIVATE KEY( BLOCK)?-----/) kind = "a private key"
      else if (line ~ /(^|[^A-Za-z0-9_])(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36}/) kind = "a GitHub token"
      else if (line ~ /github_pat_[A-Za-z0-9_]{60,}/) kind = "a GitHub token"
      else if (line ~ /(^|[^A-Za-z0-9])AKIA[0-9A-Z]{16}([^A-Za-z0-9]|$)/) kind = "an AWS access key"
      else if (line ~ /sk-ant-[A-Za-z0-9_-]{20,}/) kind = "an Anthropic key"
      else if (line ~ /xox[abprs]-[A-Za-z0-9-]{10,}/) kind = "a Slack token"
      if (kind != "") print file ": " kind
    }' | sort -u
}
if [ -z "$message" ]; then
  found="$(git diff --cached -U0 --no-color | secrets)"
  if [ -n "$range" ]; then
    found="$found"$'\n'"$(git diff -U0 --no-color "$range" | secrets)"
  fi
  found="$(grep -v '^$' <<<"$found" | sort -u || true)"
  if [ -n "$found" ]; then
    echo "leak-guard: secret-shaped text must not be committed (build test values at runtime):"
    while IFS= read -r f; do echo "  $f"; done <<<"$found"
    fail=1
  fi
fi

exit "$fail"
