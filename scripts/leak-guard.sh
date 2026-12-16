#!/usr/bin/env bash
# leak-guard.sh keeps data out of this repository: it is a framework, so nothing personal or company-related belongs in
# it. It fails when a database or a map export is tracked or staged, and, when a private denylist exists, when a staged
# change, a commit range or a commit message holds a denylisted term. The denylist never enters the repo: it is
# $LEAK_DENYLIST, or ~/.config/personal-review-bot/leak-denylist.txt (one term per line, # for comments).
#
#   scripts/leak-guard.sh                    what is tracked and staged (the pre-commit hook)
#   scripts/leak-guard.sh --range A..B       also every line commits A..B add, and their messages (before a PR)
#   scripts/leak-guard.sh --message FILE     a commit message (the commit-msg hook)
set -euo pipefail

range="" message=""
while [ $# -gt 0 ]; do
  case "$1" in
    --range) range="${2:?--range needs A..B}"; shift 2 ;;
    --message) message="${2:?--message needs a file}"; shift 2 ;;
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

exit "$fail"
