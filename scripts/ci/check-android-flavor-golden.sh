#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D10 (review R4): the on-reader app adds a `reader` flavor and shared, defaulted code in
# src/main. What CI proves about the four SHIPPED flavors is that their merged manifests did not move: the
# permission, feature and component lists of each CI variant equal a checked-in golden taken from origin/main
# before the change (android/app/golden/<variant>-manifest.txt). versionCode/versionName are not part of it.
#
# The golden is a sorted text list (one line per permission, feature, sdk value and component, with its
# exported/enabled/permission attributes and intent filters), so a diff reads as what changed.
#
# Usage: check-android-flavor-golden.sh check <merged AndroidManifest.xml> <golden.txt>
#        check-android-flavor-golden.sh print <merged AndroidManifest.xml>   (writes the list; used to refresh a golden
#        on purpose, in the same PR as the manifest change and with the reason in the review record)
set -euo pipefail

MODE="${1:-}"
case "${MODE}" in check | print) ;; *) echo "usage: $0 check <manifest> <golden> | print <manifest>" >&2; exit 2 ;; esac
MANIFEST="${2:-}"
[ -n "${MANIFEST}" ] && [ -f "${MANIFEST}" ] || { echo "check-android-flavor-golden: manifest ${MANIFEST:-<none>} missing" >&2; exit 1; }
GOLDEN="${3:-}"
if [ "${MODE}" = check ]; then
  [ -n "${GOLDEN}" ] && [ -s "${GOLDEN}" ] || { echo "check-android-flavor-golden: golden ${GOLDEN:-<none>} missing or empty" >&2; exit 1; }
fi

MODE="${MODE}" MANIFEST="${MANIFEST}" GOLDEN="${GOLDEN}" python3 -I - <<'PY'
import difflib
import os
import sys
import xml.etree.ElementTree as ET

A = "{http://schemas.android.com/apk/res/android}"
mode, manifest, golden = os.environ["MODE"], os.environ["MANIFEST"], os.environ["GOLDEN"]
try:
    root = ET.parse(manifest).getroot()  # comments are dropped by the parser
except ET.ParseError as e:
    print(f"check-android-flavor-golden: {manifest} is not XML: {e}", file=sys.stderr)
    sys.exit(1)

def attrs(e, names):
    return " ".join(f"{n}={e.get(A + n)}" for n in names if e.get(A + n) is not None)

lines = [f"package {root.get('package')}"]
sdk = root.find("uses-sdk")
if sdk is not None:
    lines.append(f"uses-sdk {attrs(sdk, ('minSdkVersion', 'targetSdkVersion'))}")
for tag in ("uses-permission", "uses-permission-sdk-23", "permission"):
    for e in root.iter(tag):
        lines.append(f"{tag} {e.get(A + 'name')} {attrs(e, ('maxSdkVersion', 'protectionLevel'))}".rstrip())
for e in root.iter("uses-feature"):
    lines.append(f"uses-feature {e.get(A + 'name') or e.get(A + 'glEsVersion')} {attrs(e, ('required',))}".rstrip())
app = root.find("application")
if app is not None:
    lines.append(f"application {attrs(app, ('name', 'usesCleartextTraffic', 'networkSecurityConfig'))}".rstrip())
    for comp in list(app):
        if comp.tag not in ("activity", "activity-alias", "service", "receiver", "provider"):
            continue
        filters = []
        for f in comp.iter("intent-filter"):
            parts = sorted(f"{c.tag}:{c.get(A + 'name') or attrs(c, ('scheme', 'host', 'mimeType'))}" for c in f
                           if c.tag in ("action", "category", "data"))
            filters.append("[" + ",".join(parts) + "]")
        a = attrs(comp, ("exported", "enabled", "permission", "authorities", "targetActivity"))
        lines.append(f"{comp.tag} {comp.get(A + 'name')} {a} {' '.join(sorted(filters))}".rstrip())
lines = sorted(set(lines))

if mode == "print":
    print("\n".join(lines))
    sys.exit(0)

want = [l for l in open(golden, encoding="utf-8").read().splitlines() if l.strip()]
if want == lines:
    print(f"check-android-flavor-golden: OK {manifest} matches {golden} ({len(lines)} lines)")
    sys.exit(0)
print(f"check-android-flavor-golden: {manifest} differs from {golden} (ADR-0235 D10: a shipped flavor's manifest moved)",
      file=sys.stderr)
for d in difflib.unified_diff(want, lines, "golden", "built", lineterm="", n=0):
    print(d, file=sys.stderr)
sys.exit(1)
PY
