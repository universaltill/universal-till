#!/usr/bin/env bash
# Real silent-install check on a Windows runner (ut-docs#6407 AC2).
#
#   silent-install-check.sh <installer.exe> <sha256> <version>
#
# 1. the file's sha256 equals the verified digest, else exit 1 (before running it);
# 2. run `<exe> /S` under a watchdog: an installer that does not exit within
#    SILENT_TIMEOUT_SECONDS (default 300) is "not silent": killed, exit 1;
# 3. uninstall.exe exists in the install dir and HKCU ...\Uninstall\UniversalTill
#    DisplayVersion equals <version> (packaging/windows/installer.nsi);
# 4. `uninstall.exe /S`, as Windows runs it, removes the app, the registry key
#    and itself. It copies itself to the temp folder, starts the copy and ends
#    at once, so its end proves nothing: wait up to SILENT_UNINSTALL_WAIT_SECONDS
#    (default 60) for the result (ut-docs#8869). NSIS's waiting form ` _?=<dir>`
#    is no way out: it must be unquoted, and our folder name holds a space.
#
# Exit codes: 0 ok, 1 check failed, 2 usage / config error.
# Test overrides (SILENT_INSTALL_DIR, SILENT_REG_QUERY_CMD) are refused unless
# UT_SILENT_TEST=1, so the workflow cannot be pointed away from the real thing.
set -euo pipefail
export MSYS2_ARG_CONV_EXCL='*' # git bash must not rewrite /S as a path

exe="${1:-}"; want_sha="${2:-}"; ver="${3:-}"
[ -n "$exe" ] && [ -n "$want_sha" ] && [ -n "$ver" ] || { echo "usage: $0 <installer.exe> <sha256> <version>" >&2; exit 2; }
[ -f "$exe" ] || { echo "silent-install-check: no such file: $exe" >&2; exit 1; }
if [ -n "${SILENT_INSTALL_DIR:-}${SILENT_REG_QUERY_CMD:-}" ] && [ "${UT_SILENT_TEST:-}" != 1 ]; then
  echo "silent-install-check: test overrides need UT_SILENT_TEST=1" >&2; exit 2
fi
timeout_s="${SILENT_TIMEOUT_SECONDS:-300}"
[[ "$timeout_s" =~ ^[0-9]+$ ]] || { echo "silent-install-check: bad SILENT_TIMEOUT_SECONDS" >&2; exit 2; }
uninstall_wait_s="${SILENT_UNINSTALL_WAIT_SECONDS:-60}"
[[ "$uninstall_wait_s" =~ ^[0-9]+$ ]] || { echo "silent-install-check: bad SILENT_UNINSTALL_WAIT_SECONDS" >&2; exit 2; }

fail() { echo "silent-install-check: FAIL: $*" >&2; exit 1; }

# 1. digest
# Hash via stdin: with a path argument GNU sha256sum prefixes the digest with a
# backslash when the name contains one (Windows RUNNER_TEMP = D:\a\_temp), which failed
# every msstore-submit silent-install run since 2026-12-11. tr strips any stray \ or CR.
if command -v sha256sum >/dev/null 2>&1; then got="$(sha256sum < "$exe" | awk '{print $1}')"; else got="$(shasum -a 256 < "$exe" | awk '{print $1}')"; fi
got="$(printf '%s' "$got" | tr -d '\\\r')"
[ "$got" = "$want_sha" ] || fail "sha256 of $exe is $got, want $want_sha"

dir="${SILENT_INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  [ -n "${LOCALAPPDATA:-}" ] || { echo "silent-install-check: LOCALAPPDATA is not set" >&2; exit 2; }
  base="$LOCALAPPDATA"; command -v cygpath >/dev/null 2>&1 && base="$(cygpath -u "$LOCALAPPDATA")"
  dir="$base/Programs/Universal Till"
fi
regq="${SILENT_REG_QUERY_CMD:-reg query}"
key='HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\UniversalTill'
reg_version() { # prints DisplayVersion; non-zero when the key is absent
  # shellcheck disable=SC2086 # regq is a command plus its fixed args
  $regq "$key" /v DisplayVersion 2>/dev/null | tr -d '\r' | awk '$1=="DisplayVersion"{print $NF; f=1} END{exit !f}'
}

killtree() { # killtree <pid>: children first, by parent pid (no name matching)
  local p="$1" c
  # Git bash: $! is an MSYS pid; taskkill needs the Windows pid (/proc/<pid>/winpid).
  # MSYS2_ARG_CONV_EXCL='*' above keeps /PID /T /F literal (no // escaping).
  if [ -r "/proc/$p/winpid" ] && command -v taskkill >/dev/null 2>&1; then
    taskkill /PID "$(cat "/proc/$p/winpid")" /T /F >/dev/null 2>&1 || true
  fi
  if command -v pgrep >/dev/null 2>&1; then for c in $(pgrep -P "$p" 2>/dev/null || true); do killtree "$c"; done; fi
  kill -9 "$p" 2>/dev/null || true
}

# run_watched <what> <cmd...>: exit 1 "not silent" when it outlives the watchdog.
run_watched() {
  local what="$1"; shift
  "$@" >/dev/null 2>&1 &
  local pid=$! waited=0
  while kill -0 "$pid" 2>/dev/null; do
    if [ "$waited" -ge "$timeout_s" ]; then
      killtree "$pid"; wait "$pid" 2>/dev/null || true
      fail "$what did not exit within ${timeout_s}s: not silent"
    fi
    sleep 1; waited=$((waited + 1))
  done
  wait "$pid" || fail "$what exited non-zero"
}

# 2. silent install
run_watched "installer" "$exe" /S

# 3. installed?
[ -f "$dir/uninstall.exe" ] || fail "no uninstall.exe in $dir after /S"
v="$(reg_version)" || fail "registry key $key missing after /S"
[ "$v" = "$ver" ] || fail "DisplayVersion is '$v', want '$ver'"
echo "installed: $dir, DisplayVersion $v"

# 4. silent uninstall
leftover() { # prints why the uninstall is not done yet; empty when it is
  local f
  if reg_version >/dev/null; then echo "registry key $key still present"; return; fi
  # A failed query means "removed" only while the registry can be read at all.
  # shellcheck disable=SC2086 # regq is a command plus its fixed args
  if ! $regq 'HKCU\Software\Microsoft\Windows\CurrentVersion' >/dev/null 2>&1; then echo "registry cannot be read"; return; fi
  for f in unitill-pos.exe unitill-desktop.exe uninstall.exe; do
    if [ -e "$dir/$f" ]; then echo "$f still present"; return; fi
  done
}
run_watched "uninstaller" "$dir/uninstall.exe" /S
waited=0
while left="$(leftover)"; [ -n "$left" ]; do
  [ "$waited" -lt "$uninstall_wait_s" ] || fail "$left after uninstall (waited ${uninstall_wait_s}s)"
  sleep 1; waited=$((waited + 1))
done
echo "ok: silent install and uninstall of $ver (uninstall finished after ${waited}s)"
