#!/usr/bin/env bash
# Runs a Gradle command and repeats it ONLY when it failed because a
# repository did not answer (HTTP 429 or 5xx, timeout, broken connection,
# DNS). Any other failure ends at once with Gradle's own exit code: a compile
# error, a failed test, a bad signature or a missing library (404) never gets
# a second try. scripts/ci/retry-with-backoff.sh repeats every failure, so it
# is not used here.
#
# Why: release v0.46.0 (run 51870514947) lost an hour because Maven Central
# answered 429 for one file while Gradle built the APKs.
#
# Usage: gradle-net-retry.sh <max_attempts> <initial_delay_seconds> -- <gradle command...>
# The pause doubles after each failed attempt.
set -euo pipefail

usage() {
  echo "usage: gradle-net-retry.sh <max_attempts> <initial_delay_seconds> -- <gradle command...>" >&2
  exit 2
}

[ "$#" -ge 4 ] || usage
max_attempts="$1"
delay="$2"
[ "$3" = "--" ] || usage
shift 3
[[ "${max_attempts}" =~ ^[1-9][0-9]*$ && "${delay}" =~ ^[0-9]+$ ]] || usage

log="$(mktemp)"
trap 'rm -f "${log}"' EXIT

# is_network_failure <log>: true when the output shows an unanswered download
# and no sign of a real build failure.
is_network_failure() {
  # Kotlin ("e: file:///…"), javac, unit tests: the code is at fault.
  if grep -qE '^e: |Compilation error|Compilation failed|There were failing tests|\.java:[0-9]+: error:' "$1"; then
    return 1
  fi
  # Gradle's own answer, and the wrapper's when it downloads Gradle itself.
  if grep -qE 'Received status code (429|5[0-9][0-9]) from server|Server returned HTTP response code: (429|5[0-9][0-9]) ' "$1"; then
    return 0
  fi
  # Gradle hides the cause when a plugin lookup fails: an unanswered request
  # and a version that does not exist read the same. The versions are fixed in
  # the build files, so this is asked again; a wrong one only fails later.
  if grep -q 'could not resolve plugin artifact' "$1"; then
    return 0
  fi
  # A broken connection counts only under a failed download, never on its own
  # (a test may print the same words).
  if grep -qE "Could not (GET|HEAD|get resource|download) |Downloading from https?://[^ ]+ failed" "$1" &&
    grep -qiE 'timed out|Connection (reset|refused)|UnknownHostException|Temporary failure in name resolution|No such host is known|nodename nor servname|terminated the handshake|Premature end of|Unexpected end of file' "$1"; then
    return 0
  fi
  return 1
}

attempt=1
while true; do
  rc=0
  "$@" 2>&1 | tee "${log}" || rc=$?
  [ "${rc}" -ne 0 ] || exit 0
  if ! is_network_failure "${log}"; then
    echo "gradle-net-retry: not a network failure, no retry (exit ${rc})" >&2
    exit "${rc}"
  fi
  if [ "${attempt}" -ge "${max_attempts}" ]; then
    echo "gradle-net-retry: the repositories still do not answer after ${attempt} attempt(s), giving up" >&2
    exit "${rc}"
  fi
  echo "gradle-net-retry: a repository did not answer (attempt ${attempt}/${max_attempts}), next try in ${delay}s" >&2
  sleep "${delay}"
  delay=$((delay * 2))
  attempt=$((attempt + 1))
done
