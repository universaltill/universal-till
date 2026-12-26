#!/usr/bin/env bash
# A plugin function that is new in this release must say so in
# internal/plugins/hostfunctions.json (ut-docs#8865). The marketplace and the
# plugins' CI trust that list: a wrong version there gives a plugin to a till
# that cannot start it.
#
# Usage: guard-host-functions.sh vX.Y.Z   (the release about to be made)
# Compares the list in the working tree with the release before it:
#   - new, or with a changed shape: "since" is exactly this release
#   - released before and unchanged: the entry is the same as it was
set -euo pipefail

LIST=internal/plugins/hostfunctions.json
TAG="${1:-}"
if ! [[ "${TAG}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "usage: $0 vX.Y.Z" >&2
  exit 2
fi
if [[ ! -f "${LIST}" ]]; then
  echo "host functions: ${LIST} is missing" >&2
  exit 1
fi

# The newest plain release below TAG.
tags="$(git tag --list 'v*' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' | grep -vxF "${TAG}" || true)"
prev="$(printf '%s\n%s\n' "${tags}" "${TAG}" | sort -V | grep -xF -B1 "${TAG}" | sed -n 1p)"
if [[ -z "${prev}" || "${prev}" == "${TAG}" ]]; then
  echo "host functions: no release before ${TAG} found (are the tags fetched?)" >&2
  exit 1
fi

now="$(jq -cS '.functions' "${LIST}")"
if before="$(git show "${prev}:${LIST}" 2>/dev/null)"; then
  before="$(jq -cS '.functions' <<<"${before}")"
else
  # A release from before the list: only the names are known.
  names="$(git show "${prev}:internal/plugins/wasm_hostfns.go" | grep -oE 'Export\("[a-z0-9_]+"\)' | cut -d'"' -f2)"
  before="$(jq -cRn '[inputs | {key: ., value: null}] | from_entries' <<<"${names}")"
fi

problems="$(jq -rn --argjson now "${now}" --argjson before "${before}" --arg rel "${TAG#v}" --arg prev "${prev#v}" '
  def ver: split(".") | map(tonumber);
  def shape: {params, results};
  ($now | to_entries[] | .key as $n | .value as $v
    | if ($before | has($n) | not) then
        select($v.since != $rel) | "\($n): new in \($rel), but the list says \($v.since)"
      elif $before[$n] == null then
        select(($v.since | ver) > ($prev | ver)) | "\($n): \($prev) has it already, but the list says \($v.since)"
      elif ($before[$n] | shape) != ($v | shape) then
        select($v.since != $rel) | "\($n): its shape changed in \($rel), but the list says \($v.since)"
      else
        select($v.since != $before[$n].since) | "\($n): released since \($before[$n].since), but the list says \($v.since)"
      end),
  ($before | keys[] | select(. as $n | $now | has($n) | not)
    | "\(.): in \($prev), but no longer in the list. A plugin that uses it would stop starting")
')"
if [[ -n "${problems}" ]]; then
  echo "host functions: ${LIST} does not fit release ${TAG} (compared with ${prev}):" >&2
  echo "${problems}" >&2
  exit 1
fi
echo "host functions: ${LIST} fits ${TAG} (compared with ${prev})"
