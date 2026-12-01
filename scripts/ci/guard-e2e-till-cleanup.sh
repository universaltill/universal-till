#!/usr/bin/env bash
#
# ut-docs#7177: every e2e launcher makes a `mktemp -d` data dir holding a
# ~100 MB copy of the till binary and removes it from an EXIT trap. Two ways
# the trap used to be skipped, so each run left a dir behind:
#   (a) `exec "$BIN"` replaces the shell (the trap never fires) — launchers
#       serve through `ut_e2e_serve` (e2e/run-till-lib.sh) instead;
#   (b) Playwright stops a webServer with SIGKILL unless it has a
#       `gracefulShutdown` — every entry sets `gracefulShutdown: TILL_SHUTDOWN`
#       (e2e/till-webserver.ts: SIGTERM then SIGKILL after a timeout).
# (c) the till started in the background (`"$BIN" &` + `wait`) is not stopped
#     or waited for by the launcher's own cleanup, which can then remove the
#     data dir while the till is still writing (ut-docs#7498).
# Comment-only mentions don't count.
#
# Usage: guard-e2e-till-cleanup.sh [dir]   (default: e2e)
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
DIR="${1:-${ROOT_DIR}/e2e}"
[[ -d "${DIR}" ]] || { echo "::error::guard-e2e-till-cleanup: no such dir ${DIR}"; exit 2; }
# A launcher is any script that makes a throwaway data dir: named run-till*.sh,
# or with a non-comment `mktemp -d`. *_test.sh files are test scaffolding.
launchers=""
while IFS= read -r f; do
  [[ -n "${f}" ]] || continue
  if [[ "$(basename "${f}")" == run-till*.sh ]]; then launchers+="${f}"$'\n'; continue; fi
  code="$(grep -Ev '^[[:space:]]*#' "${f}" || true)"
  [[ "${code}" == *"mktemp -d"* ]] && launchers+="${f}"$'\n'
done < <(find "${DIR}" -path '*/node_modules' -prune -o -type f -name '*.sh' ! -name '*_test.sh' -print)
configs="$(find "${DIR}" -path '*/node_modules' -prune -o -type f -name 'playwright*.ts' -print)"
[[ -n "${launchers}${configs}" ]] || { echo "::error::guard-e2e-till-cleanup: found no launchers or configs under ${DIR}"; exit 2; }
# Reads a launcher on stdin, prints EXEC for an `exec` of a variable or relative
# binary and BG for a variable binary put in the background. Each line is split
# on && || ; so `cd x && exec "$BIN"` is seen; `exec` options, `env` and NAME=value
# words are skipped to reach the command. `exec bash x.sh` / `exec /usr/bin/x` pass.
scan_launcher() {
  awk '
    /^[[:space:]]*#/ { next }
    {
      n = split($0, segs, /&&|\|\||;/)
      for (k = 1; k <= n; k++) {
        seg = segs[k]
        gsub(/^[[:space:]]+|[[:space:]]+$/, "", seg)
        if (seg ~ /^"?\$\{?[A-Za-z_][A-Za-z0-9_]*\}?"?([[:space:]].*)?&$/) { print "BG" }
        nw = split(seg, w, /[[:space:]]+/)
        i = 1
        while (i <= nw && (w[i] == "then" || w[i] == "do" || w[i] == "else" || w[i] == "{")) i++
        if (w[i] != "exec") continue
        i++
        while (i <= nw) {
          x = w[i]
          if (x == "-a") i += 2
          else if (x == "env" || x ~ /^-/ || x ~ /^[A-Za-z_][A-Za-z0-9_]*=/) i++
          else break
        }
        x = w[i]
        gsub(/["\047]/, "", x)
        if (x ~ /^\$/ || x ~ /^\.\.?\//) print "EXEC"
      }
    }'
}
# Occurrences (not lines): two entries can share one line.
count_matches() { { grep -Eo "$1" <<<"$2" || true; } | wc -l | tr -d '[:space:]'; }
bad=0
while IFS= read -r f; do
  [[ -n "${f}" ]] || continue
  found="$(scan_launcher <"${f}")"
  if [[ "${found}" == *EXEC* ]]; then
    echo "::error file=${f}::execs a variable or relative binary — exec drops the EXIT trap, so the throwaway data dir (~100 MB) is never removed; use ut_e2e_serve from run-till-lib.sh (ut-docs#7177)"
    bad=1
  fi
  if [[ "${found}" == *BG* ]]; then
    echo "::error file=${f}::starts the till in the background without ut_e2e_serve; its cleanup can remove the data dir while the till still writes — use ut_e2e_serve from run-till-lib.sh (ut-docs#7498)"
    bad=1
  fi
done <<<"${launchers}"
while IFS= read -r f; do
  [[ -n "${f}" ]] || continue
  code="$(grep -Ev '^[[:space:]]*//' "${f}" || true)"
  cmds="$(count_matches "(^|[{,[:space:]])[\"']?command[\"']?[[:space:]]*:" "${code}")"
  shut="$(count_matches "(^|[{,[:space:]])[\"']?gracefulShutdown[\"']?[[:space:]]*:[[:space:]]*TILL_SHUTDOWN([^A-Za-z0-9_]|$)" "${code}")"
  if [[ "${cmds}" != "${shut}" ]]; then
    echo "::error file=${f}::${cmds} webServer command(s) but ${shut} 'gracefulShutdown: TILL_SHUTDOWN' — Playwright's default SIGKILL skips the launcher's EXIT trap and leaks the data dir (ut-docs#7177)"
    bad=1
  fi
done <<<"${configs}"
exit "${bad}"
