#!/usr/bin/env bash
# Test for silent-install-check.sh (ut-docs#6407 AC2). "Installers" are shell
# stubs: a good one, one that never exits (not silent), one that installs
# nothing, an uninstaller that leaves the registry key behind.
# Fixture and `A && ok || fail` assertion style used throughout this test.
# shellcheck disable=SC2015,SC2317
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
S="${ROOT_DIR}/scripts/ci/silent-install-check.sh"
W="$(mktemp -d)"
cleanup() { rm -rf -- "${W:?}"; }
trap cleanup EXIT
fails=0
ok() { echo "ok   - $1"; }
bad() { echo "FAIL - $1" >&2; fails=$((fails + 1)); }
INST="$W/inst"          # SILENT_INSTALL_DIR
REG="$W/reg"            # stand-in for the registry key: file holds the version
export SILENT_INSTALL_DIR="$INST" SILENT_TIMEOUT_SECONDS=20 SILENT_UNINSTALL_WAIT_SECONDS=2 UT_SILENT_TEST=1
cat >"$W/regq.sh" <<'Q'
#!/usr/bin/env bash
# reg query stand-in: prints the value line when the key file exists, else rc 1.
# The parent key (the control query) exists unless REG_BROKEN is there.
[ ! -e "$REG_FILE.broken" ] || exit 1
case "$1" in *UniversalTill) ;; *) exit 0 ;; esac
[ -f "$REG_FILE" ] || exit 1
echo "    DisplayVersion    REG_SZ    $(cat "$REG_FILE")"
Q
chmod +x "$W/regq.sh"
export SILENT_REG_QUERY_CMD="$W/regq.sh" REG_FILE="$REG"

mkstub() { # mkstub <path> <body...>
  local p="$1"; shift; printf '#!/usr/bin/env bash\n%s\n' "$*" >"$p"; chmod +x "$p"
}
reset() { rm -rf -- "${INST:?}" "${REG:?}" "${REG:?}.broken" "$W/marker" "$W/pid"; }
sha() { shasum -a 256 "$1" | awk '{print $1}'; }

# Good installer: creates the dir, an uninstaller that removes exe + key, the key.
good() {
  mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'; touch '$W/marker' '$INST/unitill-pos.exe'
printf '#!/usr/bin/env bash\nrm -f \"%s/unitill-pos.exe\" \"%s\" \"%s/uninstall.exe\"\n' '$INST' '$REG' '$INST' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
}
run() { local rc=0; bash "$S" "$W/setup.exe" "$1" "${2:-1.2.3}" >"$W/out" 2>&1 || rc=$?; echo "$rc"; }

reset; good
[ "$(run "$(sha "$W/setup.exe")")" = 0 ] && ok "good stub: exit 0" || { bad "good stub want exit 0"; cat "$W/out" >&2; }
[ ! -f "$REG" ] && [ ! -f "$INST/unitill-pos.exe" ] && ok "uninstall removed the key and the app" || bad "uninstall left files behind"

# Seeded non-silent fixture: waits forever; the watchdog must fail it and kill it.
reset
mkstub "$W/setup.exe" "echo \$\$ >'$W/pid'; exec sleep 1000"
SILENT_TIMEOUT_SECONDS=2 rc=$(SILENT_TIMEOUT_SECONDS=2 run "$(sha "$W/setup.exe")")
[ "$rc" = 1 ] && ok "non-silent stub: exit 1" || bad "non-silent stub want exit 1, got $rc"
grep -q 'not silent' "$W/out" && ok "message says not silent" || bad "missing 'not silent' text"
sleep 0.5
{ [ -s "$W/pid" ] && ! kill -0 "$(cat "$W/pid")" 2>/dev/null; } && ok "stub process is gone" || bad "stub process still running"

# Wrong sha256: refuse before the installer runs.
reset; good
rc=$(run "$(printf '0%.0s' $(seq 1 64))")
[ "$rc" = 1 ] && [ ! -f "$W/marker" ] && ok "wrong sha256: exit 1, installer never ran" || bad "wrong sha256 want exit 1 and no marker (rc $rc)"

# Installer exits 0 but installs no uninstall.exe.
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'"
[ "$(run "$(sha "$W/setup.exe")")" = 1 ] && ok "no uninstall.exe: exit 1" || bad "no uninstall.exe want exit 1"

# The real uninstall.exe copies itself to the temp folder, starts the copy and
# ends at once: the check must wait for the work, not for the first process.
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'; touch '$INST/unitill-pos.exe'
printf '#!/usr/bin/env bash\n(sleep 3; rm -f \"%s/unitill-pos.exe\" \"%s\" \"%s/uninstall.exe\") >/dev/null 2>&1 &\n' '$INST' '$REG' '$INST' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
[ "$(SILENT_UNINSTALL_WAIT_SECONDS=15 run "$(sha "$W/setup.exe")")" = 0 ] && ok "uninstaller that ends before its work is done: exit 0" || { bad "early-ending uninstaller want exit 0"; cat "$W/out" >&2; }

# An uninstall that never removes uninstall.exe is a real fault, named.
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'
printf '#!/usr/bin/env bash\nrm -f \"%s\"\n' '$REG' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
[ "$(run "$(sha "$W/setup.exe")")" = 1 ] && grep -q 'uninstall.exe still present' "$W/out" && ok "uninstall.exe left behind: exit 1, named" || bad "leftover uninstall.exe want exit 1 and its name"

# The desktop program the shortcuts start is left behind (a locked file: NSIS
# says nothing).
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'; touch '$INST/unitill-desktop.exe'
printf '#!/usr/bin/env bash\nrm -f \"%s\" \"%s/uninstall.exe\"\n' '$REG' '$INST' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
[ "$(run "$(sha "$W/setup.exe")")" = 1 ] && grep -q 'unitill-desktop.exe still present' "$W/out" && ok "unitill-desktop.exe left behind: exit 1, named" || bad "leftover unitill-desktop.exe want exit 1 and its name"

# A registry that cannot be read is not an uninstalled till.
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'
printf '#!/usr/bin/env bash\ntouch \"%s.broken\"; rm -f \"%s/uninstall.exe\"\n' '$REG' '$INST' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
[ "$(run "$(sha "$W/setup.exe")")" = 1 ] && grep -q 'registry cannot be read' "$W/out" && ok "unreadable registry: exit 1, named" || bad "unreadable registry want exit 1 and its reason"

# Uninstaller leaves the registry key.
reset
mkstub "$W/setup.exe" "mkdir -p '$INST'; echo 1.2.3 >'$REG'; touch '$INST/unitill-pos.exe'
printf '#!/usr/bin/env bash\nrm -f \"%s/unitill-pos.exe\"\n' '$INST' >'$INST/uninstall.exe'; chmod +x '$INST/uninstall.exe'"
[ "$(run "$(sha "$W/setup.exe")")" = 1 ] && ok "key left after uninstall: exit 1" || bad "leftover key want exit 1"

# Wrong DisplayVersion.
reset; good
[ "$(run "$(sha "$W/setup.exe")" 9.9.9)" = 1 ] && ok "wrong DisplayVersion: exit 1" || bad "wrong DisplayVersion want exit 1"

# Test overrides are refused unless UT_SILENT_TEST=1 (same stance as ut-docs#6636).
reset; good
rc=0; env -u UT_SILENT_TEST bash "$S" "$W/setup.exe" "$(sha "$W/setup.exe")" 1.2.3 >"$W/out" 2>&1 || rc=$?
[ "$rc" = 2 ] && ok "overrides without UT_SILENT_TEST=1: exit 2" || bad "overrides without UT_SILENT_TEST want exit 2, got $rc"

[ "$fails" = 0 ] || { echo "silent-install-check_test: $fails failure(s)" >&2; exit 1; }
echo "✓ silent-install-check_test: all cases passed"
