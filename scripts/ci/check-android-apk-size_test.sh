#!/usr/bin/env bash
# Regression test for check-android-apk-size.sh (ut-docs#7093). Sparse temp files only.
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "${ROOT_DIR}"
CHECK="scripts/ci/check-android-apk-size.sh"
TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT
FAIL=0
expect() { # label want(0|1) args...
  local label="$1" want="$2" rc=0
  shift 2
  bash "${CHECK}" "$@" >/dev/null 2>&1 || rc=$?
  if { [ "${want}" = 0 ] && [ "${rc}" = 0 ]; } || { [ "${want}" = 1 ] && [ "${rc}" != 0 ]; }; then
    echo "PASS: ${label}"
  else
    echo "FAIL: ${label} (exit ${rc})"; FAIL=$((FAIL + 1))
  fi
}
printf 'x' > "${TMP}/small.apk"
expect "a small apk passes" 0 "${TMP}/small.apk"
dd if=/dev/zero of="${TMP}/two.apk" bs=1 count=0 seek=2000000 2>/dev/null
expect "2 MB fails a 2 MB cap (at the limit)" 1 "${TMP}/two.apk" 2
expect "2 MB passes a 3 MB cap" 0 "${TMP}/two.apk" 3
expect "missing apk fails" 1 "${TMP}/nope.apk"
expect "a non-numeric cap is refused" 1 "${TMP}/small.apk" 1e3
# GNU coreutils semantics on any host (D4): GNU `stat -f` means file-system status, prints a block of text and exits
# non-zero. A shim on PATH reproduces that so the over-cap case must still fail (the size gate must not fail open).
mkdir -p "${TMP}/gnubin"
cat > "${TMP}/gnubin/stat" <<'SHIM'
#!/usr/bin/env bash
if [ "${1:-}" = "-f" ]; then printf '  File: "%s"\n    ID: 0 Namelen: 255 Type: ext2/ext3\n' "${3:-}"; exit 1; fi
if [ "${1:-}" = "-c" ]; then wc -c < "${3:-}" | tr -d '[:space:]'; echo; exit 0; fi
exit 1
SHIM
chmod +x "${TMP}/gnubin/stat"
PATH="${TMP}/gnubin:${PATH}" expect "GNU stat: 2 MB fails a 2 MB cap" 1 "${TMP}/two.apk" 2
PATH="${TMP}/gnubin:${PATH}" expect "GNU stat: 2 MB passes a 3 MB cap" 0 "${TMP}/two.apk" 3
[ "${FAIL}" -eq 0 ] || { echo "${FAIL} case(s) failed" >&2; exit 1; }
echo "check-android-apk-size_test: all cases passed"
