#!/bin/bash
# Project privacy scan: looks for personal and device-unique data that a
# generic secret scanner does not know about.
#
#   scripts/security/privacy-scan.sh            scan every tracked and new file
#   scripts/security/privacy-scan.sh --staged   scan what is staged for commit
#   scripts/security/privacy-scan.sh --history  scan every version in git history
#
# Exit code 0: nothing found. 1: findings. The output shows file, line and
# the rule that matched, not the matched value of local-identity rules.
#
# A test file that holds synthetic samples on purpose can opt out with the
# marker "privacy-scan:allow-file" in its first 20 lines. Use it sparingly;
# the marker itself is reported in the summary.
set -u
cd "$(git rev-parse --show-toplevel)" || exit 2

mode="${1:-all}"
findings=0
allowed=()

# name|extended regex. Kept generic: nothing here identifies a person.
rules=(
  'home directory path|/(Users|home)/[A-Za-z0-9._-]+'
  'email address|[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}'
  'UUID|[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}'
  'MAC address|([0-9a-fA-F]{2}:){5}[0-9a-fA-F]{2}'
  'private IP address|(^|[^0-9.])(10\.[0-9]{1,3}|192\.168|172\.(1[6-9]|2[0-9]|3[01]))\.[0-9]{1,3}\.[0-9]{1,3}'
  'serial number value|[Ss]erial( ?[Nn]umber)?["'"'"']? *[:=] *["'"'"']?[A-Za-z0-9]{6,}'
  'USB location or registry ID|(@|[Ll]ocation ?(ID)?["'"'"']? *[:=]? *)(0x)?[0-9a-fA-F]{8}([^0-9a-zA-Z]|$)'
  'private key|-----BEGIN [A-Z ]*PRIVATE KEY-----'
)

# Matches that are known to be harmless.
safe='noreply@anthropic\.com|@users\.noreply\.github\.com|@example\.(com|org)|/Users/(example|you|<[a-z]+>)|git@github\.com'

# Names of this machine and user, read at run time and never stored.
local_names=()
for n in "$(id -un 2>/dev/null)" "$(scutil --get LocalHostName 2>/dev/null)" "$(scutil --get ComputerName 2>/dev/null)" "$(git config --global user.email 2>/dev/null)"; do
  [ "${#n}" -ge 4 ] && local_names+=("$n")
done

scan_text() { # $1 label, text on stdin
  local label="$1" text
  text="$(cat)"
  [ -z "$text" ] && return
  if printf '%s\n' "$text" | head -20 | grep -q 'privacy-scan:allow-file'; then
    allowed+=("$label")
    return
  fi
  local r name re hits
  for r in "${rules[@]}"; do
    name="${r%%|*}"; re="${r#*|}"
    hits="$(printf '%s\n' "$text" | grep -nE -- "$re" | grep -vE -- "$safe" | head -5)"
    if [ -n "$hits" ]; then
      findings=$((findings + 1))
      printf 'FOUND  %s  [%s]\n' "$label" "$name"
      printf '%s\n' "$hits" | cut -c1-160 | sed 's/^/         /'
    fi
  done
  for name in "${local_names[@]:-}"; do
    [ -z "$name" ] && continue
    hits="$(printf '%s\n' "$text" | grep -niF -- "$name" | cut -d: -f1 | head -5 | tr '\n' ' ')"
    if [ -n "$hits" ]; then
      findings=$((findings + 1))
      printf 'FOUND  %s  [this computer'"'"'s user, host or email]  line(s) %s\n' "$label" "$hits"
    fi
  done
}

is_text() { # skip binaries
  ! git diff --no-index --numstat /dev/null "$1" 2>/dev/null | grep -q '^-'
}

case "$mode" in
  --staged)
    while IFS= read -r -d '' f; do
      scan_text "$f" < <(git show ":$f" 2>/dev/null)  # not a pipe: a pipe would lose the findings count
    done < <(git diff --cached --name-only --diff-filter=ACMR -z)
    ;;
  --history)
    for commit in $(git rev-list --all); do
      while IFS= read -r -d '' f; do
        scan_text "$(git rev-parse --short "$commit"):$f" < <(git show "$commit:$f" 2>/dev/null)
      done < <(git diff-tree --no-commit-id --name-only --diff-filter=ACMR -r --root -z "$commit")
      scan_text "$(git rev-parse --short "$commit"):commit-message-and-author" < <(git log -1 --format='%an <%ae>%n%cn <%ce>%n%B' "$commit")
    done
    ;;
  all|--all)
    while IFS= read -r -d '' f; do
      [ -f "$f" ] && is_text "$f" && scan_text "$f" < "$f"
    done < <(git ls-files --cached --others --exclude-standard -z)
    ;;
  *)
    echo "usage: $0 [--staged|--history]" >&2
    exit 2
    ;;
esac

# The commit author must not be a personal address.
email="$(git config user.email 2>/dev/null)"
case "$email" in
  *@users.noreply.github.com) ;;
  *) findings=$((findings + 1)); echo "FOUND  git config user.email is not a GitHub no-reply address" ;;
esac

if [ "${#allowed[@]}" -gt 0 ]; then
  printf 'note   skipped by marker (synthetic samples): %s\n' "${allowed[*]}"
fi
if [ "$findings" -gt 0 ]; then
  echo "privacy scan: $findings finding(s). Do not commit until they are resolved."
  exit 1
fi
echo "privacy scan: clean"
