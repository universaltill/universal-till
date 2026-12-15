#!/usr/bin/env bash
#
# Regression test for guard-cloud-mirror-link.sh (ut-docs#7869). Runs in a
# throwaway git copy (guard-test-sandbox.sh): the cases commit, rename and
# delete real tracked files, which must never touch the real tree.
set -euo pipefail

# shellcheck source=scripts/ci/guard-test-sandbox.sh
source "$(dirname "${BASH_SOURCE[0]}")/guard-test-sandbox.sh"
enter_guard_test_sandbox internal sdk docs README.md
trap remove_guard_test_sandbox EXIT
SANDBOX="$PWD"

GUARD=scripts/ci/guard-cloud-mirror-link.sh
LIST=scripts/ci/cloud-mirror-files.txt
fail=0
git() { command git -c user.name=t -c user.email=t@example.invalid "$@"; }

git commit -qm base
BASE="$(git rev-parse HEAD)"

# check <name> <want-exit> <output-fragment|-> <body> ; HEAD is the current commit.
check() {
  local name="$1" want="$2" frag="$3" body="$4" out rc=0
  out="$(PR_BODY="$body" bash "$GUARD" "$BASE" "$(git rev-parse HEAD)" 2>&1)" || rc=$?
  if [[ "$rc" != "$want" ]]; then
    echo "FAIL $name: exit $rc, want $want"
    echo "$out"
    fail=1
  elif [[ "$frag" != "-" && "$out" != *"$frag"* ]]; then
    echo "FAIL $name: output lacks '$frag'"
    echo "$out"
    fail=1
  else
    echo "ok   $name"
  fi
}

# branch <name> : fresh branch from BASE
branch() {
  git checkout -q -B "$1" "$BASE"
}

commit_all() {
  git add -A -f
  git commit -qm change
}

# 1. unlisted change only
branch readme
echo more >>README.md
commit_all
check "unlisted only" 0 "no mirrored file changed" ""

# 2. listed edit, various bodies
branch cloudsync
echo "// edit" >>internal/cloudsync/cloudsync.go
commit_all
check "empty body" 1 "stock-receipt" ""
check "empty body names file" 1 "internal/cloudsync/cloudsync.go" ""
check "short link" 0 "linked ut-cloud PR found" "See ut-cloud#1400"
check "org link" 0 "linked ut-cloud PR found" "universaltill/ut-cloud#1400"
check "url link" 0 "linked ut-cloud PR found" "https://github.com/universaltill/ut-cloud/pull/1400"
check "crlf link" 0 "linked ut-cloud PR found" $'intro\r\nSee ut-cloud#1400\r\nbye\r\n'
check "link in parens" 0 "linked ut-cloud PR found" "(ut-cloud#7)"
check "issues path" 1 - "ut-cloud/issues/1400"
check "issues url" 1 - "https://github.com/universaltill/ut-cloud/issues/1400"
check "no number" 1 - "ut-cloud#"
check "zero number" 1 - "ut-cloud#0"
check "bare number" 1 - "#1400"
check "other repo suffix" 1 - "ut-cloud-x#5"
check "other org" 1 - "other/ut-cloud#5"
check "wrong case" 1 - "Ut-Cloud#5"
check "escape" 0 "cloud-mirror:none — comment-only edit" "cloud-mirror:none comment-only edit"
check "escape indented" 0 "cloud-mirror:none" "   cloud-mirror:none comment-only edit"
check "escape amid lines" 0 "cloud-mirror:none" $'Summary\n\ncloud-mirror:none comment-only edit\nmore text'
check "bare escape" 1 - "cloud-mirror:none"
check "escape blank reason" 1 - "cloud-mirror:none   "
check "escape inline mid-line" 1 - "note cloud-mirror:none reason"

# CRLF description: the echoed reason carries no trailing carriage return.
out="$(PR_BODY=$'Summary\r\ncloud-mirror:none comment-only edit\r\n' bash "$GUARD" "$BASE" "$(git rev-parse HEAD)" 2>&1)" && rc=0 || rc=$?
if [[ "$rc" != 0 || "$out" != "guard-cloud-mirror-link: cloud-mirror:none — comment-only edit" ]]; then
  echo "FAIL crlf escape: exit $rc, output $(printf '%q' "$out")"
  fail=1
else
  echo "ok   crlf escape"
fi

# 3. injection: body is data, never evaluated
# The body must stay literal: it is the injection attempt.
# shellcheck disable=SC2016
check "injection" 1 - '$(touch "'"$SANDBOX"'/pwned")'" "'`touch "'"$SANDBOX"'/pwned2"`'
if [[ -e "$SANDBOX/pwned" || -e "$SANDBOX/pwned2" ]]; then
  echo "FAIL injection: body was executed"
  fail=1
fi

# 4. delete and renames
branch delete
git rm -q internal/cloudsync/cloudsync.go
git commit -qm del
check "delete listed" 1 "stock-receipt" ""

branch rename-listed
git mv internal/cloudsync/cloudsync.go internal/cloudsync/cloudsync_renamed.go
git commit -qm mv
check "rename listed away" 1 "internal/cloudsync/cloudsync.go" ""

branch rename-unlisted
git mv README.md README2.md
git commit -qm mv
check "rename unlisted" 0 "no mirrored file changed" ""

# 5. several ids on one file
branch two-ids
echo "// edit" >>internal/plugins/manifest_abi3.go
commit_all
check "two ids" 1 "core-event-roots,records-forward-rule" ""

# 6. usage and list checks
branch usage
out="$(bash "$GUARD" "badsha" "badsha2" 2>&1)" && rc=0 || rc=$?
if [[ "$rc" != 2 ]]; then echo "FAIL bad sha: exit $rc, want 2"; echo "$out"; fail=1; else echo "ok   bad sha"; fi
bash "$GUARD" onlyone >/dev/null 2>&1 && rc=0 || rc=$?
if [[ "$rc" != 2 ]]; then echo "FAIL usage: exit $rc, want 2"; fail=1; else echo "ok   usage"; fi

out="$(bash "$GUARD" --check-list 2>&1)" && rc=0 || rc=$?
if [[ "$rc" != 0 || "$out" != *"list ok"* ]]; then echo "FAIL real list: $rc $out"; fail=1; else echo "ok   real list"; fi

# list_case <name> <mutation> <output-fragment>: apply the mutation to a copy
# of the list, expect exit 1 and the fragment (the branch that caught it).
list_case() {
  local name="$1" mutation="$2" frag="$3" out rc=0
  cp "$LIST" "$LIST.orig"
  case "$mutation" in
    unsorted) { echo "internal/taxrate/taxrate.go catalogue-write-rules"; cat "$LIST.orig"; } >"$LIST" ;;
    unsortedids) sed 's|^internal/taxrate/taxrate.go .*$|internal/taxrate/taxrate.go b-id,a-id|' "$LIST.orig" >"$LIST" ;;
    missing) echo "sdk/plugin/channel/zzz_missing.go some-id" >>"$LIST" ;;
    badid) echo "sdk/zzz.go Bad_ID" >>"$LIST" ;;
    dup) echo "sdk/plugin/channel/raw_wasip1.go channel-host-abi" >>"$LIST" ;;
  esac
  out="$(bash "$GUARD" --check-list 2>&1)" || rc=$?
  mv "$LIST.orig" "$LIST"
  if [[ "$rc" != 1 ]]; then
    echo "FAIL $name: exit $rc, want 1"; fail=1
  elif [[ "$out" != *"$frag"* ]]; then
    echo "FAIL $name: output lacks '$frag': $out"; fail=1
  else
    echo "ok   $name"
  fi
}
list_case "unsorted list" unsorted "out of order"
list_case "unsorted ids" unsortedids "unsorted ids: b-id,a-id"
list_case "missing path" missing "does not exist"
list_case "bad id" badid "is not '<path>"
list_case "duplicate path" dup "repeats path"

exit "$fail"
