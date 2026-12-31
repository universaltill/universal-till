#!/usr/bin/env bash
#
# The strips above and below the till page on iPhone and iPad (status bar, home
# indicator) are outside the web view. They showed the system background: white
# in Light Mode, black in Dark Mode, whatever the page looked like. The shell must
# paint them in the page's own background and follow it when the page changes.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
check() { # <TillWebView.swift> <ContentView.swift>
  local bad=0
  grep -q 'observe(\\.underPageBackgroundColor' "$1" || { echo "the page background is not observed"; bad=1; }
  grep -qE 'Color\(uiColor: *pageColor\)\.ignoresSafeArea\(\)' "$2" || { echo "the bands are not painted in the page colour"; bad=1; }
  grep -q 'preferredColorScheme(' "$2" || { echo "the status bar text does not follow the page colour"; bad=1; }
  return "$bad"
}
web="$ROOT/ios/UniversalTill/TillWebView.swift" view="$ROOT/ios/UniversalTill/ContentView.swift"
check "$web" "$view" || { echo "FAIL: ios page bands"; exit 1; }
tmp="$(mktemp -d)"; trap 'rm -rf "$tmp"' EXIT
grep -v underPageBackgroundColor "$web" >"$tmp/w"; grep -v ignoresSafeArea "$view" >"$tmp/v"
if check "$tmp/w" "$view" >/dev/null || check "$web" "$tmp/v" >/dev/null; then echo "FAIL: a broken shell was accepted"; exit 1; fi
echo "ios-page-bands_test: OK"
