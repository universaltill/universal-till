#!/usr/bin/env bash
#
# A PR that changes a till file ut-cloud mirrors must link its ut-cloud PR in
# the description (or carry a reasoned `cloud-mirror:none` line), so a till-only
# change of a mirrored contract is not first noticed as a red ut-cloud main
# (ut-docs#7869). The list is scripts/ci/cloud-mirror-files.txt, pinned to
# ut-cloud internal/mirrorhint by TestTillMirrorListMatchesCatalogue.
#
# Usage:
#   guard-cloud-mirror-link.sh --check-list       validate the list file
#   guard-cloud-mirror-link.sh <BASE_SHA> <HEAD_SHA>
#       PR description from the environment variable PR_BODY (unset = empty).
#       It is only ever matched with grep, never evaluated.
# Exit: 0 ok, 1 violation, 2 usage or git error.
# The link is not verified against GitHub (no token); see the ut-docs page
# reference/till-cloud-mirrors.md for mirrors and merge order.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
LIST="$ROOT/scripts/ci/cloud-mirror-files.txt"
NAME="guard-cloud-mirror-link"

if [[ ! -f "$LIST" ]]; then
  echo "$NAME: list not found: $LIST" >&2
  exit 2
fi

line_re='^[A-Za-z0-9_./-]+ [a-z0-9-]+(,[a-z0-9-]+)*$'

check_list() {
  local LC_ALL=C n=0 bad=0 line lineno=0 path ids prev=""
  while IFS= read -r line || [[ -n "$line" ]]; do
    lineno=$((lineno + 1))
    [[ -z "$line" || "$line" == "#"* ]] && continue
    if ! [[ "$line" =~ $line_re ]]; then
      echo "$NAME: list line $lineno is not '<path> <id>[,<id>...]': $line" >&2
      bad=1
      continue
    fi
    path="${line%% *}"
    ids="${line#* }"
    if [[ -n "$prev" && "$path" == "$prev" ]]; then
      echo "$NAME: list line $lineno repeats path $path (give one line several ids)" >&2
      bad=1
    elif [[ -n "$prev" && "$path" < "$prev" ]]; then
      echo "$NAME: list line $lineno is out of order: $path sorts before $prev" >&2
      bad=1
    fi
    if [[ "$(printf '%s' "$ids" | tr ',' '\n' | LC_ALL=C sort)" != "$(printf '%s' "$ids" | tr ',' '\n')" ]]; then
      echo "$NAME: list line $lineno has unsorted ids: $ids" >&2
      bad=1
    fi
    if [[ ! -f "$ROOT/$path" ]]; then
      echo "$NAME: list line $lineno names a file that does not exist: $path" >&2
      bad=1
    fi
    prev="$path"
    n=$((n + 1))
  done <"$LIST"
  if [[ "$bad" != 0 ]]; then
    exit 1
  fi
  echo "$NAME: list ok ($n files)"
}

if [[ "${1:-}" == "--check-list" && $# -eq 1 ]]; then
  check_list
  exit 0
fi

if [[ $# -ne 2 || "$1" == -* ]]; then
  echo "usage: $0 --check-list | <BASE_SHA> <HEAD_SHA>  (PR description in env PR_BODY)" >&2
  exit 2
fi
BASE="$1"
HEAD="$2"

if ! changed="$(git -C "$ROOT" diff --name-only --no-renames "$BASE...$HEAD" 2>&1)"; then
  echo "$NAME: git diff $BASE...$HEAD failed: $changed" >&2
  exit 2
fi

# Changed files that are on the list, with their mirror ids.
matched=()
while IFS= read -r path || [[ -n "$path" ]]; do
  [[ -z "$path" ]] && continue
  while read -r lpath ids; do
    [[ -z "$lpath" || "$lpath" == "#"* ]] && continue
    if [[ "$lpath" == "$path" ]]; then
      matched+=("  $path  ($ids)")
      break
    fi
  done <"$LIST"
done <<<"$changed"

if [[ ${#matched[@]} -eq 0 ]]; then
  echo "$NAME: no mirrored file changed"
  exit 0
fi

body="${PR_BODY:-}"
body="${body//$'\r'/}"

link_short='(^|[^A-Za-z0-9_./-])(universaltill/)?ut-cloud#[1-9][0-9]*'
link_url='https://github\.com/universaltill/ut-cloud/pull/[1-9][0-9]*'
escape_re='^[[:space:]]*cloud-mirror:none[[:space:]]+[^[:space:]].*$'

if grep -Eq "$link_short" <<<"$body" || grep -Eq "$link_url" <<<"$body"; then
  echo "$NAME: mirrored file(s) changed; linked ut-cloud PR found"
  exit 0
fi

if grep -Eq "$escape_re" <<<"$body"; then
  reason="$(grep -E "$escape_re" <<<"$body" | sed -n 1p)"
  reason="${reason#"${reason%%[![:space:]]*}"}"
  reason="${reason#cloud-mirror:none}"
  reason="${reason#"${reason%%[![:space:]]*}"}"
  echo "$NAME: cloud-mirror:none — $reason"
  exit 0
fi

{
  echo "$NAME: this PR changes till files that ut-cloud mirrors:"
  printf '%s\n' "${matched[@]}"
  echo "Open the matching ut-cloud PR and link it in this PR's description, in one of these forms:"
  echo "  ut-cloud#123"
  echo "  universaltill/ut-cloud#123"
  echo "  https://github.com/universaltill/ut-cloud/pull/123"
  echo "If the change cannot affect the mirrored part, add this line to the description instead (reason required):"
  echo "  cloud-mirror:none <reason>"
  echo "Editing the description re-runs this check. Mirrors and merge order: ut-docs reference/till-cloud-mirrors.md"
} >&2
exit 1
