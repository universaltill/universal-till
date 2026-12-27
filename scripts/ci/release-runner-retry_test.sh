#!/usr/bin/env bash
#
# Behaviour test for release-runner-retry.sh (ut-docs#5175): proves a macOS
# release job that GitHub never gave a runner (run 40889814547, v0.35.3) is
# re-run, and that nothing else is — a real failure, an unpublished release,
# an exhausted attempt budget and an all-green run never trigger a re-run.
# Network functions are redefined with fixtures; nothing touches the tree.
set -uo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="${ROOT_DIR}/scripts/ci/release-runner-retry.sh"

FAIL_COUNT=0
PASS_COUNT=0
fail() { echo "FAIL: $1" >&2; FAIL_COUNT=$((FAIL_COUNT + 1)); }
pass() { echo "ok   - $1"; PASS_COUNT=$((PASS_COUNT + 1)); }

if [ ! -f "${SCRIPT}" ]; then
  echo "FAIL: ${SCRIPT} does not exist" >&2
  exit 1
fi

# shellcheck disable=SC1090
source "${SCRIPT}"

STARVED_MSG="The job was not acquired by Runner of type hosted even after multiple attempts"

JOBS_JSON=""
STARVED_IDS=" "
LIST_FAILS=0

list_jobs() {
  if [ "${LIST_FAILS}" = 1 ]; then
    return 1
  fi
  # main() runs in a subshell, so "asked before" is kept in a file.
  if [ -n "${AFTER_JOBS_FILE}" ] && [ -s "${LISTED_FILE}" ]; then
    cat "${AFTER_JOBS_FILE}"
    return 0
  fi
  if [ -n "${AFTER_JOBS_FILE}" ]; then echo listed >"${LISTED_FILE}"; fi
  printf '%s\n' "${JOBS_JSON}"
}
AFTER_JOBS_FILE="" # when set: the jobs listing from the second look on
LISTED_FILE=""
ANN_FAILS=0
KEEP_IDS=" "   # cleanup job ids whose annotations are the keep warning
DELETE_IDS=" " # ... the delete warning
PARTIAL_IDS=" " # ... the keep warning's start without its keep clause
KEEP_TAG_NAME="v1.2.3"
annotations_for() {
  if [ "${ANN_FAILS}" = 1 ]; then
    return 1
  fi
  if [[ "${KEEP_IDS}" == *" $1 "* ]]; then
    printf '%s\n' "Release ${KEEP_TAG_NAME} did not publish because a job was never given a runner; keeping the tag and draft release because release-runner-retry.yml will re-run it. If it does not, use \"Re-run failed jobs\" by hand or delete the tag."
    return 0
  fi
  if [[ "${PARTIAL_IDS}" == *" $1 "* ]]; then
    printf '%s\n' "Release ${KEEP_TAG_NAME} did not publish because a job was never given a runner; deleting the tag."
    return 0
  fi
  if [[ "${DELETE_IDS}" == *" $1 "* ]]; then
    printf '%s\n' "Release ${KEEP_TAG_NAME} did not complete (publish-release: skipped) — deleting the tag so it doesn't burn this version number for the next attempt."
    return 0
  fi
  if [[ "${STARVED_IDS}" == *" $1 "* ]]; then
    printf '%s\n%s\n' "Due to capacity constraints, jobs targeting macOS arm64 runners may experience longer queue times." "${STARVED_MSG}"
  else
    printf '%s\n' "Process completed with exit code 1."
  fi
}
# jobs "name:id:conclusion" ...
mkjobs() {
  local first=1 spec n i c
  JOBS_JSON='{"total_count":0,"jobs":['
  for spec in "$@"; do
    IFS=: read -r n i c <<<"${spec}"
    [ "${first}" = 1 ] || JOBS_JSON+=","
    first=0
    JOBS_JSON+="{\"name\":\"${n}\",\"id\":${i},\"conclusion\":\"${c}\"}"
  done
  JOBS_JSON+=']}'
}

# run_case <label> <expected reruns> <attempt> -- (uses JOBS_JSON/STARVED_IDS)
run_case() {
  local label="$1" want="$2" attempt="$3" out rc
  rc=0
  out="$(RUN_ATTEMPT="${attempt}" main 2>&1)" || rc=$?
  # main runs in a subshell, so rerun_failed reports through a marker line.
  local got=0
  [[ "${out}" == *"RERUN-CALLED"* ]] && got=1
  if [ "${rc}" -ne 0 ]; then
    fail "${label}: exit ${rc}"
  elif [ "${got}" != "${want}" ]; then
    fail "${label}: reruns=${got}, want ${want} (output: ${out})"
  else
    pass "${label}"
  fi
}
RERUN_FAILS=0
rerun_failed() {
  echo "RERUN-CALLED"
  [ "${RERUN_FAILS}" = 0 ]
}
# ut-docs#5209: a PRERUN re-run first confirms the release tag still exists.
TAG_EXISTS=1
tag_exists() {
  echo "TAG-CHECKED $1"
  [ "${TAG_EXISTS}" = 1 ]
}
# Default: a tag push whose tag is present, so the older PRERUN cases re-run.
export EVENT=push HEAD_BRANCH=v1.2.3

# Read by the sourced script's network functions (redefined above, so unused).
export REPO=o/r RUN_ID=1

# ut-docs#8981: after a re-run of a published release the script waits for the
# new attempt and, starved again, pauses and re-runs. Each entry of ATTEMPTS is
# how attempt 2, 3, ... ended; the pauses are printed, never slept.
ATTEMPTS="success"
wait_for_attempt() { # <attempt>
  local -a ends
  read -r -a ends <<<"${ATTEMPTS}"
  printf '%s\n' "${ends[$(($1 - 2))]:-cancelled}"
}
pause() { echo "PAUSE $1"; }
NOW_ATTEMPT=""
current_attempt() { printf '%s\n' "${NOW_ATTEMPT:-$1}"; }

# (a) the real incident
mkjobs "prepare:1:success" "publish-release:2:success" "macos-app:3:cancelled" "macos-dmg-attach:4:skipped"
STARVED_IDS=" 3 "
run_case "(a) starved macos-app after published release is re-run" 1 1

# (b) cancelled but not starved (a human cancel)
STARVED_IDS=" "
run_case "(b) cancelled without starvation annotation is not re-run" 0 1

# (c) a real failure next to a starved job
mkjobs "publish-release:2:success" "macos-app:3:cancelled" "windows-installer:5:failure"
STARVED_IDS=" 3 "
run_case "(c) a real failure alongside a starved job is not re-run" 0 1

# (d) release never published
mkjobs "publish-release:2:failure" "macos-app:3:cancelled"
STARVED_IDS=" 3 "
run_case "(d) unpublished release is not re-run" 0 1

# (d2) a publish-gating job starved (ut-docs#5205: linux-shells on the hosted
# arm pool; verify-versions ran on macos-14 until #5200): publish-release is
# skipped. cleanup-orphaned-tag keeps the tag for exactly one automatic
# retry, so attempt 1 re-runs and attempt 2 does not (a re-run started with
# GITHUB_TOKEN may not fire another workflow_run).
mkjobs "verify-versions:6:cancelled" "macos-app:3:cancelled" "publish-release:2:skipped" "cleanup-orphaned-tag:7:success"
STARVED_IDS=" 3 6 "
run_case "(d2) starved publish-gating job, publish skipped, is re-run on attempt 1" 1 1
run_case "(d2b) ... but not on attempt 2 (PREPUBLISH_MAX_ATTEMPTS)" 0 2
PREPUBLISH_MAX_ATTEMPTS=3 run_case "(d2c) PREPUBLISH_MAX_ATTEMPTS is overridable" 1 2

# (d3) the ut-docs#5205 incident: the arm linux-shells job starved, so
# goreleaser and publish-release were skipped.
mkjobs "prepare:1:success" "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:success"
STARVED_IDS=" 8 "
run_case "(d3) starved arm linux-shells before publish is re-run on attempt 1" 1 1
run_case "(d3b) ... not on attempt 2" 0 2
verdict="$(printf 'a\tcancelled\t1\npublish-release\tskipped\t0\n' | decide)"
if [ "${verdict}" = "PRERUN a" ]; then pass "(d3c) decide prints PRERUN <names>"; else fail "(d3c) decide gave: ${verdict}"; fi

# (d4) a starved job plus a real failure before publish is never re-run
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "windows-installer:5:failure" "goreleaser:9:skipped" "publish-release:2:skipped"
STARVED_IDS=" 8 "
run_case "(d4) starved job plus a real failure pre-publish is not re-run" 0 1

# (d5) nothing failed and publish did not run (e.g. whole run cancelled by hand)
mkjobs "prepare:1:success" "publish-release:2:skipped"
STARVED_IDS=" "
run_case "(d5) unpublished run with no failures is not re-run" 0 1

# (e) attempts exhausted
mkjobs "publish-release:2:success" "macos-app:3:cancelled" "macos-dmg-attach:4:skipped"
STARVED_IDS=" 3 "
run_case "(e) attempt >= MAX_ATTEMPTS is not re-run" 0 8
MAX_ATTEMPTS=9 run_case "(e2) MAX_ATTEMPTS is overridable" 1 8

# (r) ut-docs#8981: v0.46.3's macos-app got no runner twice; the re-run by
# GITHUB_TOKEN fires no new workflow_run, so this run itself has to go on.
# loop_case <label> <want reruns> <want pauses> <attempts' ends> [text]
loop_case() {
  local label="$1" want="$2" pauses="$3" needle="${5:-}" out rc=0 got gotp
  out="$(ATTEMPTS="$4" RUN_ATTEMPT=1 main 2>&1)" || rc=$?
  got="$(grep -c RERUN-CALLED <<<"${out}" || true)"
  gotp="$(sed -n 's/^PAUSE //p' <<<"${out}" | tr '\n' ' ' | sed 's/ $//')"
  if [ "${rc}" -ne 0 ]; then fail "${label}: exit ${rc} (${out})"
  elif [ "${got}" != "${want}" ]; then fail "${label}: ${got} re-runs, want ${want} (${out})"
  elif [ "${gotp}" != "${pauses}" ]; then fail "${label}: pauses '${gotp}', want '${pauses}'"
  elif [ -n "${needle}" ] && [[ "${out}" != *"${needle}"* ]]; then fail "${label}: output lacks '${needle}' (${out})"
  else pass "${label}"; fi
}
loop_case "(r1) the re-run gets a runner: one re-run, no pause" 1 "" "success"
loop_case "(r2) starved twice more: re-runs with growing pauses" 3 "300 600" "cancelled cancelled success"
loop_case "(r3) always starved: stops at MAX_ATTEMPTS and says so" 7 "300 600 1200 1800 1800 1800" "" "used up"
# (r4) the second attempt fails for a real reason: never re-run.
AFTER_JOBS_FILE="$(mktemp)"
printf '%s\n' '{"jobs":[{"name":"publish-release","id":2,"conclusion":"success"},{"name":"macos-app","id":5,"conclusion":"failure"}]}' >"${AFTER_JOBS_FILE}"
LISTED_FILE="$(mktemp)"
loop_case "(r4) a real failure on the next attempt ends it" 1 "" "failure success" "other than runner starvation"
rm -f "${AFTER_JOBS_FILE}" "${LISTED_FILE}"
AFTER_JOBS_FILE=""
# (r5) somebody else re-ran it during the pause: no second re-run on top.
NOW_ATTEMPT=3 loop_case "(r5) an attempt started by someone else is waited for, not doubled" 0 "" "cancelled success"

# (f) all green
mkjobs "publish-release:2:success" "macos-app:3:success"
STARVED_IDS=" "
run_case "(f) all-success run is not re-run" 0 1

# (g) failing jobs listing fails the script
LIST_FAILS=1
rc=0
RUN_ATTEMPT=1 main >/dev/null 2>&1 || rc=$?
if [ "${rc}" -ne 0 ]; then pass "(g) failing jobs listing exits non-zero"; else fail "(g) failing jobs listing exited 0"; fi
LIST_FAILS=0

# expect_fail <label>: main must exit non-zero for the current fixtures.
expect_fail() {
  local rc=0
  RUN_ATTEMPT=1 main >/dev/null 2>&1 || rc=$?
  if [ "${rc}" -ne 0 ]; then pass "$1"; else fail "$1 (exited 0)"; fi
}
mkjobs "publish-release:2:success" "macos-app:3:cancelled" "macos-dmg-attach:4:skipped"
STARVED_IDS=" 3 "

# (h) a failing annotations call fails the script
ANN_FAILS=1
expect_fail "(h) failing annotations call exits non-zero"
ANN_FAILS=0

# (i) a failing rerun POST fails the script (no green job with no .dmg)
RERUN_FAILS=1
expect_fail "(i) failing rerun-failed-jobs call exits non-zero"
RERUN_FAILS=0

# (i2) an error or an unknown answer while judging is never "nothing to do":
# bash ignores set -e inside a function called with "|| return".
eval "$(declare -f decide | sed '1s/^decide/real_decide/')"
# shellcheck disable=SC2329 # main() calls it
decide() { return 1; }
expect_fail "(i2) a failing decision exits non-zero"
decide() { echo "SOMETHING new"; }
expect_fail "(i3) an unknown decision exits non-zero"
eval "$(declare -f real_decide | sed '1s/^real_decide/decide/')"

# (i4) a job list that cannot be read is an error, not "never published"
SAVED_JOBS="${JOBS_JSON}"
JOBS_JSON="<html>no json</html>"
expect_fail "(i4) an unreadable jobs listing exits non-zero"
JOBS_JSON="${SAVED_JOBS}"

# (j) executed directly (as the workflow does) with a stub `gh` on PATH: the
# main guard runs main and the real network functions issue the POST.
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
printf '%s\n' "${JOBS_JSON}" >"${TMP}/jobs.json"
cat >"${TMP}/gh" <<'GH'
#!/usr/bin/env bash
echo "$*" >>"${GH_LOG}"
case "$*" in
  *"-X POST"*rerun-failed-jobs*) exit 0 ;;
  *"/jobs?"*) cat "${GH_FIXTURES}/jobs.json" ;;
  *"actions/runs/42 --jq"*) if grep -q "X POST" "${GH_LOG}"; then printf '2\tcompleted\tsuccess\n'; else printf '1\tcompleted\tcancelled\n'; fi ;;
  *check-runs/3/annotations*) echo "The job was not acquired by Runner of type hosted even after multiple attempts" ;;
  *annotations*) echo "Process completed with exit code 1." ;;
  *) echo "unexpected gh call: $*" >&2; exit 2 ;;
esac
GH
chmod +x "${TMP}/gh"
rc=0
PATH="${TMP}:${PATH}" GH_LOG="${TMP}/gh.log" GH_FIXTURES="${TMP}" \
  REPO=o/r RUN_ID=42 RUN_ATTEMPT=1 bash "${SCRIPT}" >/dev/null 2>&1 || rc=$?
if [ "${rc}" -eq 0 ] && grep -q -- "-X POST repos/o/r/actions/runs/42/rerun-failed-jobs" "${TMP}/gh.log" 2>/dev/null; then
  pass "(j) direct execution re-runs through gh"
else
  fail "(j) direct execution: exit ${rc}, gh calls: $(cat "${TMP}/gh.log" 2>/dev/null)"
fi

# (d6) a failing pre-publish re-run names the kept tag that needs deleting
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "publish-release:2:skipped"
STARVED_IDS=" 8 "
RERUN_FAILS=1
rc=0
out="$(RUN_ATTEMPT=1 main 2>&1)" || rc=$?
if [ "${rc}" -ne 0 ] && [[ "${out}" == *"::error::"*"Delete them by hand"* ]]; then
  pass "(d6) failing pre-publish rerun errors and names the kept tag"
else
  fail "(d6) rc=${rc}, output: ${out}"
fi
RERUN_FAILS=0

# keep-tag mode (ut-docs#5205): cleanup-orphaned-tag keeps the tag only when
# the same rule would re-run the run. Its own job is in the listing with an
# empty conclusion (it is still running); that must not matter.
keep_case() { # keep_case <label> <want keep|delete> <attempt>
  local label="$1" want="$2" attempt="$3" out rc=0
  out="$(RUN_ATTEMPT="${attempt}" keep_tag 2>/dev/null)" || rc=$?
  if [ "${rc}" -ne 0 ]; then fail "${label}: exit ${rc}"
  elif [ "${out}" != "${want}" ]; then fail "${label}: got '${out}', want '${want}'"
  else pass "${label}"; fi
}
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
STARVED_IDS=" 8 "
keep_case "(k1) keep-tag: starved-only on attempt 1 keeps the tag" keep 1
keep_case "(k2) keep-tag: attempt 2 deletes" delete 2
MAX_ATTEMPTS=1 keep_case "(k2b) keep-tag: MAX_ATTEMPTS reached deletes" delete 1
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "windows-installer:5:failure" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
keep_case "(k3) keep-tag: a real failure deletes" delete 1
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
STARVED_IDS=" "
keep_case "(k4) keep-tag: cancelled but not starved deletes" delete 1
mkjobs "prepare:1:success" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
keep_case "(k4b) keep-tag: nothing failed deletes" delete 1
mkjobs "macos-app:3:cancelled" "publish-release:2:success" "cleanup-orphaned-tag:7:"
STARVED_IDS=" 3 "
keep_case "(k4c) keep-tag: published release with a starved job deletes" delete 1
rc=0
RUN_ID=42 RUN_ATTEMPT=1 bash "${SCRIPT}" bogus >/dev/null 2>&1 || rc=$?
if [ "${rc}" -eq 2 ]; then pass "(k4d) unknown CLI arg exits 2"; else fail "(k4d) unknown CLI arg exited ${rc}, want 2"; fi
LIST_FAILS=1
keep_case "(k5) keep-tag: failing jobs listing deletes (exit 0)" delete 1
LIST_FAILS=0
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
STARVED_IDS=" 8 "
ANN_FAILS=1
keep_case "(k6) keep-tag: failing annotations call deletes (exit 0)" delete 1
ANN_FAILS=0

# (k7) executed directly with `keep-tag` through the stub gh.
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):3:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:"
printf '%s\n' "${JOBS_JSON}" >"${TMP}/jobs.json"
rc=0
out="$(PATH="${TMP}:${PATH}" GH_LOG="${TMP}/gh.log" GH_FIXTURES="${TMP}" \
  REPO=o/r RUN_ID=42 RUN_ATTEMPT=1 bash "${SCRIPT}" keep-tag 2>/dev/null)" || rc=$?
if [ "${rc}" -eq 0 ] && [ "${out}" = "keep" ]; then
  pass "(k7) direct execution of keep-tag prints keep"
else
  fail "(k7) direct keep-tag: exit ${rc}, stdout '${out}'"
fi
rc=0
out="$(PATH="${TMP}:${PATH}" GH_LOG="${TMP}/gh.log" GH_FIXTURES="${TMP}" \
  REPO=o/r RUN_ID=42 RUN_ATTEMPT=2 bash "${SCRIPT}" keep-tag 2>/dev/null)" || rc=$?
if [ "${rc}" -eq 0 ] && [ "${out}" = "delete" ]; then
  pass "(k8) direct keep-tag on attempt 2 prints delete"
else
  fail "(k8) direct keep-tag attempt 2: exit ${rc}, stdout '${out}'"
fi

# (t) ut-docs#5209: a PRERUN re-run never re-runs a run whose tag is gone.
# tag_case <label> <want rerun 0|1> <want tag check 0|1> [warning text]
tag_case() {
  local label="$1" want="$2" wantchk="$3" needle="${4:-}" out rc=0 got=0 chk=0
  out="$(RUN_ATTEMPT=1 main 2>&1)" || rc=$?
  [[ "${out}" == *"RERUN-CALLED"* ]] && got=1
  [[ "${out}" == *"TAG-CHECKED"* ]] && chk=1
  if [ "${rc}" -ne 0 ]; then fail "${label}: exit ${rc} (${out})"
  elif [ "${got}" != "${want}" ]; then fail "${label}: reruns=${got}, want ${want} (${out})"
  elif [ "${chk}" != "${wantchk}" ]; then fail "${label}: tag checked=${chk}, want ${wantchk} (${out})"
  elif [ -n "${needle}" ] && [[ "${out}" != *"${needle}"* ]]; then fail "${label}: output lacks '${needle}' (${out})"
  else pass "${label}"; fi
}
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:success"
STARVED_IDS=" 8 "
unset EVENT HEAD_BRANCH
export EVENT=workflow_dispatch HEAD_BRANCH=main
KEEP_IDS=" 7 "
TAG_EXISTS=1
tag_case "(t1) dispatch + keep annotation + tag exists re-runs" 1 1
TAG_EXISTS=0
tag_case "(t2) dispatch + keep annotation + tag gone does not re-run" 0 1 "::warning::"
KEEP_IDS=" "
DELETE_IDS=" 7 "
TAG_EXISTS=1
tag_case "(t3) dispatch + delete annotation does not re-run" 0 0 "::warning::"
DELETE_IDS=" "
tag_case "(t3b) dispatch + cleanup job without a message does not re-run" 0 0 "::warning::"
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped"
KEEP_IDS=" 7 "
tag_case "(t4) dispatch + no cleanup job does not re-run" 0 0 "::warning::"
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:success"
KEEP_TAG_NAME='v1;rm'
tag_case "(t5) malformed tag from the annotation never reaches tag_exists" 0 0 "::warning::"
KEEP_TAG_NAME="v1.2.3"
export EVENT=push HEAD_BRANCH=v2.0.0
TAG_EXISTS=1
tag_case "(t6) push + HEAD_BRANCH tag exists re-runs" 1 1
TAG_EXISTS=0
tag_case "(t7) push + tag gone does not re-run" 0 1 "::warning::"
export HEAD_BRANCH='v1;rm'
TAG_EXISTS=1
tag_case "(t8) push + malformed HEAD_BRANCH never reaches tag_exists" 0 0 "::warning::"
export HEAD_BRANCH=main
tag_case "(t8b) push + non-tag HEAD_BRANCH does not re-run" 0 0 "::warning::"
export HEAD_BRANCH=v2.0.0
TAG_EXISTS=0
tag_case "(t8c) push + tag gone points at Re-run failed jobs, not a fresh dispatch" 0 1 "Re-run failed jobs"
TAG_EXISTS=1
# (t9) dispatch with a starved prepare: no tag was ever made and cleanup never
# ran, so the re-run goes ahead with no tag check.
export EVENT=workflow_dispatch HEAD_BRANCH=main
mkjobs "prepare:10:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:skipped"
STARVED_IDS=" 10 "
KEEP_IDS=" "
tag_case "(t9) dispatch + starved prepare re-runs without a tag check" 1 0
# (t10) the parse needs the keep clause, not just the "did not publish" start.
mkjobs "linux-shells (ubuntu-22.04-arm, arm64):8:cancelled" "goreleaser:9:skipped" "publish-release:2:skipped" "cleanup-orphaned-tag:7:success"
STARVED_IDS=" 8 "
PARTIAL_IDS=" 7 "
tag_case "(t10) a 'did not publish' line without the keep clause yields no tag" 0 0 "::warning::"
PARTIAL_IDS=" "
export EVENT=push HEAD_BRANCH=v1.2.3
KEEP_IDS=" "

# (c1) a cancelled (starved) goreleaser / android-app: dependents are skipped
# by release.yml (ut-docs#5209), so the starved job alone is the PRERUN.
verdict="$(printf 'goreleaser\tcancelled\t1\nwindows-installer\tskipped\t0\nmacos-app\tskipped\t0\nandroid-app\tskipped\t0\nverify-versions\tskipped\t0\npublish-release\tskipped\t0\n' | decide)"
if [ "${verdict}" = "PRERUN goreleaser" ]; then pass "(c1) starved goreleaser with skipped dependents is PRERUN goreleaser"; else fail "(c1) decide gave: ${verdict}"; fi
verdict="$(printf 'goreleaser\tsuccess\t0\nandroid-app\tcancelled\t1\nverify-versions\tskipped\t0\nchecksums\tskipped\t0\npublish-release\tskipped\t0\n' | decide)"
if [ "${verdict}" = "PRERUN android-app" ]; then pass "(c2) starved android-app with skipped verify/checksums/publish is PRERUN android-app"; else fail "(c2) decide gave: ${verdict}"; fi

# WIRING (ut-docs#5205): release.yml must use the same rule, and the
# downstream jobs must not run against a release that was never created.
WF="${ROOT_DIR}/.github/workflows/release.yml"
# job_block <job>: the text of one top-level job in release.yml.
job_block() {
  awk -v j="  $1:" '$0 == j {on=1; print; next} on && /^  [a-zA-Z0-9_-]+:$/ {exit} on {print}' "${WF}"
}
cleanup="$(job_block cleanup-orphaned-tag | grep -vE '^[[:space:]]*#' || true)"
if [ -z "${cleanup}" ]; then
  fail "wiring: could not extract cleanup-orphaned-tag from release.yml"
else
  keep_line="$(grep -n 'release-runner-retry.sh keep-tag' <<<"${cleanup}" | sed -n 1p | cut -d: -f1 || true)"
  del_line="$(grep -n 'gh release delete' <<<"${cleanup}" | sed -n 1p | cut -d: -f1 || true)"
  if ! grep -qF '= keep ]' <<<"${cleanup}"; then
    fail "wiring: cleanup-orphaned-tag must compare keep-tag's output with = keep ]"
  elif [ -n "${keep_line}" ] && [ -n "${del_line}" ] && [ "${keep_line}" -lt "${del_line}" ]; then
    pass "wiring: cleanup-orphaned-tag calls keep-tag before it deletes"
  else
    fail "wiring: cleanup-orphaned-tag must call release-runner-retry.sh keep-tag before gh release delete"
  fi
  for perm in "actions: read" "checks: read" "contents: write"; do
    if grep -qE "^[[:space:]]+${perm}([[:space:]]|\$)" <<<"${cleanup}"; then
      pass "wiring: cleanup-orphaned-tag has ${perm}"
    else
      fail "wiring: cleanup-orphaned-tag lacks ${perm}"
    fi
  done
  for envv in REPO RUN_ID RUN_ATTEMPT GH_TOKEN; do
    if grep -qE "^[[:space:]]+${envv}:" <<<"${cleanup}"; then
      pass "wiring: cleanup-orphaned-tag passes ${envv}"
    else
      fail "wiring: cleanup-orphaned-tag lacks env ${envv}"
    fi
  done
fi
for job in windows-installer macos-app android-app verify-versions; do
  blk="$(job_block "${job}")"
  ifl="$(grep -E '^    if:' <<<"${blk}" | sed -n 1p || true)"
  if [ -z "${ifl}" ]; then
    fail "wiring: ${job} has no if: line (parser broke?)"
  elif [[ "${ifl}" == *"needs.goreleaser.result != 'skipped'"* ]]; then
    pass "wiring: ${job} skips when goreleaser was skipped"
  else
    fail "wiring: ${job}'s if: lacks needs.goreleaser.result != 'skipped'"
  fi
  if [[ "${ifl}" == *"needs.goreleaser.result != 'cancelled'"* ]]; then
    pass "wiring: ${job} skips when goreleaser was cancelled (ut-docs#5209)"
  else
    fail "wiring: ${job}'s if: lacks needs.goreleaser.result != 'cancelled'"
  fi
done
vv_if="$(job_block verify-versions | grep -E '^    if:' | sed -n 1p || true)"
if [[ "${vv_if}" == *"needs.android-app.result != 'cancelled'"* ]]; then
  pass "wiring: verify-versions skips when android-app was cancelled (ut-docs#5209)"
else
  fail "wiring: verify-versions' if: lacks needs.android-app.result != 'cancelled'"
fi
# release_tag parses this exact phrase out of the keep warning's annotation.
if [[ "${cleanup}" == *"did not publish because a job was never given a runner; keeping the tag"* ]]; then
  pass "wiring: cleanup keep warning keeps the phrase release_tag parses"
else
  fail "wiring: cleanup-orphaned-tag's keep warning no longer says 'did not publish because a job was never given a runner; keeping the tag' (release_tag parses it, ut-docs#5209)"
fi
# The premise: linux-shells (hosted arm pool) still gates goreleaser.
gr_needs="$(job_block goreleaser | grep -E '^    needs:' | sed -n 1p || true)"
ls_block="$(job_block linux-shells)"
if [[ "${gr_needs}" == *linux-shells* ]] && grep -qF 'ubuntu-22.04-arm' <<<"${ls_block}"; then
  pass "wiring premise: goreleaser needs linux-shells, which runs on ubuntu-22.04-arm"
else
  fail "wiring premise changed: goreleaser no longer needs an arm linux-shells job; revisit ut-docs#5205"
fi

# ut-docs#8981: the retry job lives through all pauses, one per Release run.
RWF="$(grep -vE '^[[:space:]]*#' "${ROOT_DIR}/.github/workflows/release-runner-retry.yml")"
if [[ "${RWF}" == *"timeout-minutes: 350"* ]]; then pass "wiring: the retry job may run through all pauses"; else fail "wiring: release-runner-retry.yml needs timeout-minutes: 350"; fi
# The workflow's own expression, matched as text.
# shellcheck disable=SC2016
if [[ "${RWF}" == *'group: release-runner-retry-${{ github.event.workflow_run.id }}'* && "${RWF}" == *"cancel-in-progress: false"* ]]; then
  pass "wiring: one retry job per Release run"
else
  fail "wiring: release-runner-retry.yml needs a concurrency group per Release run"
fi

echo "${PASS_COUNT} passed, ${FAIL_COUNT} failed"
[ "${FAIL_COUNT}" -eq 0 ]
