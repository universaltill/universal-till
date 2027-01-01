#!/usr/bin/env bash
#
# "Take a Photo" opened the gallery on every Android till from 0.36.0 to
# 0.50.2: a FileProvider without its FILE_PROVIDER_PATHS meta-data builds and
# installs, and throws only when the photo address is made. This looks at the
# MERGED manifest a build ships: the camera provider is there, and every
# provider that hands out addresses names its paths file. Needs no download.
#
# Usage: check-android-camera-provider.sh <merged AndroidManifest.xml>...
# Exit 1 if a manifest fails, 2 on no arguments or an unreadable file.
set -euo pipefail

[ "$#" -gt 0 ] || { echo "usage: $0 <AndroidManifest.xml>..." >&2; exit 2; }
for m in "$@"; do
  [ -f "${m}" ] || { echo "check-android-camera-provider: ${m} missing" >&2; exit 2; }
done

python3 -I - "$@" <<'PY'
import sys
import xml.etree.ElementTree as ET

A = "{http://schemas.android.com/apk/res/android}"
PATHS = "android.support.FILE_PROVIDER_PATHS"
bad = 0
for path in sys.argv[1:]:
    errors, camera = [], False
    try:
        root = ET.parse(path).getroot()
    except ET.ParseError as e:
        print(f"check-android-camera-provider: {path}: {e}", file=sys.stderr)
        sys.exit(2)
    for p in root.iter("provider"):
        if p.get(A + "grantUriPermissions") != "true":
            continue
        who = p.get(A + "authorities", "?")
        camera = camera or who.endswith(".captures")
        if not any(m.get(A + "name") == PATHS and m.get(A + "resource") for m in p.iter("meta-data")):
            errors.append(f"provider {who} has no {PATHS} meta-data: every address it makes throws")
    if not camera:
        errors.append("the camera provider (*.captures) is missing: Take a Photo cannot open the camera")
    for e in errors:
        print(f"FAIL: {path}: {e}", file=sys.stderr)
    if errors:
        bad = 1
    else:
        print(f"ok: {path}: the camera gets an address for the photo")
sys.exit(bad)
PY
