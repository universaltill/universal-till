#!/usr/bin/env bash
#
# The App Store app's own privacy manifest (ios/UniversalTill/PrivacyInfo.xcprivacy).
# App Store Connect refuses an app whose own code uses a "required reason" API
# that the manifest does not name (Apple: "Describing use of required reason
# API"). Our executable holds the Swift shell AND the statically linked Go till
# server, so this checks both halves:
#   - UserDefaults in the Swift sources        -> CA92.1
#   - stat/fstat/lstat/fstatat (Go os, SQLite) -> C617.1
#   - mach_absolute_time (Go runtime clock)    -> 35F9.1
#   - statfs (internal/diskspace)              -> E174.1
#   - nothing is tracked, and no audio is collected (voice notes are gone).
# Given a built app binary as $1 it also reads the binary's undefined symbols and
# fails on a required-reason API whose category the manifest does not name.
# Self-tested against broken fixtures.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
BIN="${1:-}"

check() { # <manifest> [binary]
  MANIFEST="$1" BINARY="${2:-}" python3 -I - <<'PY'
import os, plistlib, subprocess, sys
path, binary = os.environ["MANIFEST"], os.environ["BINARY"]
bad = []
try:
    with open(path, "rb") as f:
        m = plistlib.load(f)
except Exception as e:
    print(f"{path}: {e}")
    sys.exit(1)
C = "NSPrivacyAccessedAPICategory"
want = {C + "UserDefaults": ["CA92.1"], C + "FileTimestamp": ["C617.1"],
        C + "SystemBootTime": ["35F9.1"], C + "DiskSpace": ["E174.1"]}
have = {d.get("NSPrivacyAccessedAPIType"): d.get("NSPrivacyAccessedAPITypeReasons") for d in m.get("NSPrivacyAccessedAPITypes", [])}
if have != want:
    bad.append(f"required-reason APIs are {have}, want {want}")
if m.get("NSPrivacyTracking") is not False or m.get("NSPrivacyTrackingDomains") != []:
    bad.append("the till tracks nobody: NSPrivacyTracking must be false with no domains")
data = m.get("NSPrivacyCollectedDataTypes", [])
if not data:
    bad.append("no collected data types: the till's check-in and reports do collect data")
names = [d.get("NSPrivacyCollectedDataType") for d in data]
if len(names) != len(set(names)):
    bad.append("a data type is listed twice")
if "NSPrivacyCollectedDataTypeAudioData" in names:
    bad.append("audio is listed, but voice notes are gone (ut-docs#7817)")
for d in data:
    if set(d) != {"NSPrivacyCollectedDataType", "NSPrivacyCollectedDataTypeLinked",
                  "NSPrivacyCollectedDataTypeTracking", "NSPrivacyCollectedDataTypePurposes"} \
       or d["NSPrivacyCollectedDataTypeTracking"] is not False or not d["NSPrivacyCollectedDataTypePurposes"]:
        bad.append(f"incomplete or tracking entry: {d}")
if binary:
    # Apple's lists, the C functions only (the rest are Objective-C names).
    api = {"stat": "FileTimestamp", "fstat": "FileTimestamp", "lstat": "FileTimestamp", "fstatat": "FileTimestamp",
           "getattrlistbulk": "FileTimestamp", "mach_absolute_time": "SystemBootTime",
           "statfs": "DiskSpace", "statvfs": "DiskSpace", "fstatfs": "DiskSpace", "fstatvfs": "DiskSpace"}
    syms = {s.split()[-1].lstrip("_").split("$")[0] for s in
            subprocess.run(["nm", "-u", binary], check=True, capture_output=True, text=True).stdout.splitlines() if s.split()}
    used = sorted(s for s in api if s in syms)
    if not used:
        bad.append(f"{binary}: no known API found, so nothing was checked")
    for s in used:
        if C + api[s] not in have:
            bad.append(f"{binary} uses {s} but the manifest does not name {api[s]}")
    print(f"binary uses: {', '.join(used)}")
print("\n".join(bad), end="\n" if bad else "")
sys.exit(1 if bad else 0)
PY
}

real="$ROOT/ios/UniversalTill/PrivacyInfo.xcprivacy"
check "$real" "$BIN" || { echo "FAIL: $real"; exit 1; }

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
broken() { # <label> <python expression on m>
  M="$real" OUT="$tmp/x" EDIT="$2" python3 -I -c 'import os,plistlib
m=plistlib.load(open(os.environ["M"],"rb")); exec(os.environ["EDIT"]); plistlib.dump(m,open(os.environ["OUT"],"wb"))'
  if check "$tmp/x" >/dev/null; then echo "FAIL: accepted: $1"; exit 1; fi
  echo "ok   - refused: $1"
}
broken "no disk space reason" 'm["NSPrivacyAccessedAPITypes"]=[d for d in m["NSPrivacyAccessedAPITypes"] if "DiskSpace" not in d["NSPrivacyAccessedAPIType"]]'
broken "tracking switched on" 'm["NSPrivacyTracking"]=True'
broken "audio collected" 'm["NSPrivacyCollectedDataTypes"].append(dict(m["NSPrivacyCollectedDataTypes"][0],NSPrivacyCollectedDataType="NSPrivacyCollectedDataTypeAudioData"))'
broken "nothing collected" 'm["NSPrivacyCollectedDataTypes"]=[]'
echo "ios-privacy-manifest_test: OK"
