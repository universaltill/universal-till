#!/usr/bin/env bash
# Decides whether ios-ci must run its macOS jobs: prints `true` or `false` on
# stdout (the list it looked at, or the reason it could not look, goes to
# stderr). The one gate for the Linux `changes` job and the in-job gate of
# .github/workflows/ios-ci.yml (ut-docs#8169); "touches iOS" itself stays
# scripts/ci/ios-changed-files.sh.
#
# Usage: ios-ci-gate.sh <event_name>      (env UT_BEFORE: push's event.before)
# Works on the git repo in the current directory. Exit 0 once it decided,
# 2 on a usage error. Every case it cannot prove unrelated decides `true`.
#
#   pull_request      the checkout is refs/pull/N/merge: first parent = main's
#                     tip, second = the PR head. `HEAD^1..HEAD` is what the PR
#                     changes in current main. Diffing pull_request.base.sha
#                     against the merge commit (the old gate) also counted
#                     everything main gained since the PR branched, so a PR
#                     without any iOS file still took the macOS runners.
#                     Needs checkout fetch-depth: 2.
#   push              UT_BEFORE..HEAD; empty, all-zero or unfetchable -> true.
#   workflow_dispatch always true.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
FILTER="$HERE/ios-changed-files.sh"

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
  echo "usage: ios-ci-gate.sh <event_name>   (env UT_BEFORE for push)" >&2
  exit 2
fi
EVENT="$1"

decide() { # <changed paths, newline separated>
  echo "$1" >&2
  if bash "$FILTER" <<<"$1"; then echo true; else echo false; fi
}
run() { # <reason>
  echo "ios-ci-gate: $1; running" >&2
  echo true
}

case "$EVENT" in
workflow_dispatch)
  run "workflow_dispatch"
  ;;
pull_request)
  if ! git rev-parse -q --verify 'HEAD^2^{commit}' >/dev/null 2>&1 \
    || ! git cat-file -e 'HEAD^1^{commit}' 2>/dev/null; then
    run "HEAD is not a merge commit with both parents present, cannot diff"
  else
    changed="$(git diff --name-only HEAD^1 HEAD)" || { run "git diff failed"; exit 0; }
    decide "$changed"
  fi
  ;;
push)
  BEFORE="${UT_BEFORE:-}"
  if [ -z "$BEFORE" ] || [[ "$BEFORE" =~ ^0+$ ]]; then
    run "no usable before SHA"
  else
    # `|| true`: a force-pushed `before` has nothing to fetch.
    git fetch --depth=1 origin "$BEFORE" >/dev/null 2>&1 || true
    if git cat-file -e "${BEFORE}^{commit}" 2>/dev/null; then
      changed="$(git diff --name-only "$BEFORE" HEAD)" || { run "git diff failed"; exit 0; }
      decide "$changed"
    else
      run "before SHA $BEFORE not available"
    fi
  fi
  ;;
*)
  run "unknown event $EVENT"
  ;;
esac
