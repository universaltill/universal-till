#!/usr/bin/env bash
# ut-docs#6404: the -UTStartPath launch argument (store-screenshot capture)
# must exist only inside `#if DEBUG && targetEnvironment(simulator)`, so no
# Release, TestFlight or device build can open an arbitrary start path.
set -euo pipefail
f="$(cd "$(dirname "$0")/../.." && pwd)/ios/UniversalTill/TillWebView.swift"
fail=0
n="$(grep -c 'UTStartPath' "$f" || true)"
[ "$n" -gt 0 ] || { echo "FAIL: no UTStartPath hook"; fail=1; }
# Every UTStartPath use lies between the guard's #if and the next #endif.
awk '/#if DEBUG && targetEnvironment\(simulator\)/{g=1} /#endif/{g=0}
     /UserDefaults.*UTStartPath/ && !g {print "FAIL: unguarded read at line " NR; bad=1}
     END{exit bad}' "$f" || fail=1
grep -q 'hasPrefix("/"), !path.hasPrefix("//")' "$f" || { echo "FAIL: start path must be same-origin relative"; fail=1; }
grep -q 'url.host == base.host' "$f" || { echo "FAIL: resolved start URL must be origin-checked"; fail=1; }

# ut-docs#7448: the smoke probe (-UTSmokeProbe / -UTProbeClick) is the same
# kind of simulator-only hook. Every use lies inside the guard's #if, the
# whole of SmokeProbe.swift is one such block, and the click selector reaches
# the page as an argument, never concatenated into script.
probe="$(cd "$(dirname "$f")" && pwd)/SmokeProbe.swift"
[ -f "$probe" ] || { echo "FAIL: SmokeProbe.swift missing"; fail=1; }
if [ -f "$probe" ]; then
  first="$(grep -v '^[[:space:]]*\(//\|$\)' "$probe" | sed -n 1p)"
  last="$(grep -v '^[[:space:]]*$' "$probe" | tail -n 1)"
  [ "$first" = '#if DEBUG && targetEnvironment(simulator)' ] || { echo "FAIL: SmokeProbe.swift must open with the simulator-only #if"; fail=1; }
  [ "$last" = '#endif' ] || { echo "FAIL: SmokeProbe.swift must end with the #endif"; fail=1; }
  grep -q 'callAsyncJavaScript' "$probe" || { echo "FAIL: probe must run its script via callAsyncJavaScript(arguments:)"; fail=1; }
  grep -q 'arguments:' "$probe" || { echo "FAIL: click selector must be passed through arguments:"; fail=1; }
  probe_code="$(grep -v '^[[:space:]]*//' "$probe" || true)"
  if grep -q 'evaluateJavaScript' <<<"$probe_code"; then
    echo "FAIL: probe must not use evaluateJavaScript (string-built script)"; fail=1
  fi
fi
awk '/#if DEBUG && targetEnvironment\(simulator\)/{g=1} /#endif/{g=0}
     /SmokeProbe\./ && !/^[[:space:]]*\/\// && !g {print "FAIL: unguarded SmokeProbe use at line " NR; bad=1}
     END{exit bad}' "$f" || fail=1
grep -q 'SmokeProbe\.' "$f" || { echo "FAIL: TillWebView never calls SmokeProbe"; fail=1; }
for src in "$f" "$(dirname "$f")"/*.swift; do
  case "$src" in */SmokeProbe.swift) continue ;; esac
  src_code="$(grep -v '^[[:space:]]*//' "$src" || true)"
  if grep -q 'UTSmokeProbe\|UTProbeClick' <<<"$src_code"; then
    echo "FAIL: $src reads a probe argument outside SmokeProbe.swift"; fail=1
  fi
done
[ "$fail" = 0 ] && echo "ios-start-path-guard: ok"
exit "$fail"
