#!/usr/bin/env bash
#
# Cuts the reportspec/vX.Y.Z tag from reportspec/VERSION (ut-docs#7947,
# ADR-0280; a copy of catimport-tag.sh, ADR-0164 §1, plus the first tag).
# Run by .github/workflows/reportspec-tag.yml on a push to main touching
# reportspec/**, and on workflow_dispatch, in a full-history checkout; tags
# HEAD and pushes to origin. Idempotent: a re-run never errors on its own
# earlier success, and an existing tag is never moved or deleted.
#
# L = highest reportspec/vX.Y.Z tag, V = reportspec/VERSION at HEAD:
#   VERSION missing/malformed ........................ red
#   V < L ............................................ red
#   V == L, tag already on HEAD ...................... no-op
#   V == L, no reportspec source change since the tag . no-op (README-only
#                                                       push, hand-cut tag)
#   V == L, source changed since the tag ............. red (VERSION not bumped)
#   V > L ............................................ annotated tag on HEAD,
#                                                       pushed without force
# Usage: reportspec-tag.sh [repo, default .]
set -euo pipefail

# shellcheck source=scripts/ci/reportspec-version-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/reportspec-version-lib.sh"

REPO="${1:-.}"
ACTOR_NAME="github-actions[bot]"
ACTOR_EMAIL="github-actions[bot]@users.noreply.github.com"

summary() {
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then printf '%s\n' "$*" >>"${GITHUB_STEP_SUMMARY}"; fi
}
die() {
  echo "::error::reportspec tag: $*"
  summary "reportspec tag failed: $*"
  exit 1
}
ok() {
  echo "reportspec tag: $*"
  summary "reportspec tag: $*"
  exit 0
}

# Same fail-closed ancestry check as release.yml's require_ancestor.
if [[ "$(git -C "${REPO}" rev-parse --is-shallow-repository)" != "false" ]]; then
  die "checkout is shallow — cannot trust an ancestry check against it (the workflow checkout must be fetch-depth: 0)"
fi
git -C "${REPO}" rev-parse -q --verify origin/main >/dev/null ||
  die "origin/main not found in this checkout — cannot verify HEAD is on main"
rc=0
git -C "${REPO}" merge-base --is-ancestor HEAD origin/main || rc=$?
case "${rc}" in
  0) ;;
  1) die "HEAD is not an ancestor of origin/main — reportspec tags are cut from main only" ;;
  *) die "git merge-base could not compare HEAD against origin/main (exit ${rc}) — failing closed" ;;
esac

head_sha="$(git -C "${REPO}" rev-parse HEAD)"

rc=0
V="$(reportspec_read_version "${REPO}" HEAD 2>&1)" || rc=$?
if [[ "${rc}" -eq 3 ]]; then
  die "reportspec/VERSION is missing at ${head_sha:0:12} — add it (bare X.Y.Z)"
elif [[ "${rc}" -ne 0 ]]; then
  die "${V}"
fi
# No tag yet: the first one is cut from VERSION (reportspec/v0.2.0).
L="$(reportspec_latest_tag "${REPO}" 2>/dev/null)" || L="0.0.0"

cmp="$(semver_cmp "${V}" "${L}")"
if [[ "${cmp}" == -1 ]]; then
  die "reportspec/VERSION ${V} is below the latest tag reportspec/v${L}"
fi

if [[ "${cmp}" == 0 ]]; then
  tag_sha="$(git -C "${REPO}" rev-parse "refs/tags/reportspec/v${L}^{commit}")"
  if [[ "${tag_sha}" == "${head_sha}" ]]; then
    ok "reportspec/v${L} is already on ${head_sha:0:12} — nothing to do"
  fi
  changed="$(reportspec_changed "${REPO}" "reportspec/v${L}" HEAD)" ||
    die "could not diff reportspec/v${L}..HEAD"
  if [[ -z "${changed}" ]]; then
    ok "no reportspec source change since reportspec/v${L} — nothing to tag"
  fi
  printf '  %s\n' "${changed//$'\n'/$'\n  '}"
  die "reportspec/ changed since reportspec/v${L} but reportspec/VERSION was not bumped — open a PR setting reportspec/VERSION above ${L}; the next merge tags it"
fi

TAG="reportspec/v${V}"
subject="$(git -C "${REPO}" log -1 --format=%s HEAD)"
# Env, not -c: GIT_COMMITTER_* in the caller's environment would beat -c.
GIT_COMMITTER_NAME="${ACTOR_NAME}" GIT_COMMITTER_EMAIL="${ACTOR_EMAIL}" \
  git -C "${REPO}" tag -a "${TAG}" -m "reportspec v${V}" -m "${subject} (${head_sha:0:12})" HEAD

push_err=""
if ! push_err="$(git -C "${REPO}" push origin "refs/tags/${TAG}" 2>&1)"; then
  # A concurrent run (or an earlier attempt) may have tagged this very commit.
  remote_sha="$(git -C "${REPO}" ls-remote origin "refs/tags/${TAG}^{}" | cut -f1)" || remote_sha=""
  if [[ "${remote_sha}" == "${head_sha}" ]]; then
    ok "${TAG} is already on origin at ${head_sha:0:12} — nothing to do"
  fi
  die "could not push ${TAG} (origin has it at '${remote_sha:-nothing}', HEAD is ${head_sha:0:12}): ${push_err}"
fi
ok "created ${TAG} on ${head_sha:0:12} (${subject})"
