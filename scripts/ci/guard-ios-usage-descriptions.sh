#!/usr/bin/env bash
#
# ut-docs#3354: the bug-report panel's voice recorder calls
# getUserMedia({ audio: true }), but the iOS shell's Info.plist
# (ios/project.yml) declared only NSCameraUsageDescription. iOS kills an
# app that touches a privacy-protected resource without the matching
# usage-description string, so pressing Record crashed the iPhone app.
# Nothing on Linux CI or the simulator build notices: the plist is valid
# either way and the crash only happens on a device, on the first tap.
#
# This guard ties the web UI's capture calls to the iOS plist:
#   1. every getUserMedia(...) call under web/ (vendor/ excluded) that asks
#      for audio needs NSMicrophoneUsageDescription, and one that asks for
#      video needs NSCameraUsageDescription. A call whose constraints aren't
#      an inline object literal needs both — the guard can't tell.
#   2. every NS*UsageDescription declared in ios/project.yml has a
#      translation in every ios/UniversalTill/<lang>.lproj/InfoPlist.strings,
#      so the permission prompt never falls back to English silently.
#   3. if ios/project.yml lists the StripeTerminal package (Tap to Pay on
#      iPhone, ut-docs#3049), NSLocationWhenInUseUsageDescription and
#      NSBluetoothAlwaysUsageDescription are declared: Stripe disables
#      payments without location, and its discovery asserts without the
#      Bluetooth key even for Tap to Pay. Apple's upload check also reads which
#      frameworks the app links, not whether the feature is switched on.
#   4. NSMicrophoneUsageDescription is declared only while some web call can
#      ask for audio. Voice notes went (ut-docs#7817) and their text stayed.
#
#   5. without NSMicrophoneUsageDescription, no file input under web/ or in a
#      Go string of internal/ may admit video (no accept, */*, video, audio or
#      a video extension): WebKit then offers the video camera and iOS ends the
#      app when it records. {{ with anyfileaccept ... }} is the way to take any
#      file. The shell must also install StillCamera, which covers inputs this
#      guard cannot see (a plugin's page), and script may not make a file input.
#
# Usage: guard-ios-usage-descriptions.sh [root]   (root defaults to the repo;
# the regression test points it at throwaway fixtures).
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TARGET="${1:-${ROOT_DIR}}"
[ -f "${TARGET}/ios/project.yml" ] || { echo "guard-ios-usage-descriptions: ${TARGET}/ios/project.yml missing" >&2; exit 1; }

TARGET="${TARGET}" python3 - <<'PY'
import glob
import os
import re
import sys

root = os.environ["TARGET"]
project = os.path.join(root, "ios", "project.yml")

with open(project, encoding="utf-8") as f:
    project_text = f.read()
declared = set(re.findall(r"^\s+(NS\w+UsageDescription)\s*:\s*\S", project_text, re.M))

fail = False

def err(msg):
    global fail
    fail = True
    print(f"guard-ios-usage-descriptions: {msg}", file=sys.stderr)

# 1. Web capture calls -> required plist keys.
wants_mic = False
call = re.compile(r"getUserMedia\s*\(\s*([^)]*)")
for path in sorted(glob.glob(os.path.join(root, "web", "**", "*"), recursive=True)):
    rel = os.path.relpath(path, root)
    if not path.endswith((".html", ".js")) or "/vendor/" in path or not os.path.isfile(path):
        continue
    with open(path, encoding="utf-8") as f:
        text = f.read()
    for m in call.finditer(text):
        args = m.group(1).strip()
        line = text.count("\n", 0, m.start()) + 1
        if args.startswith("{"):
            needs = set()
            if re.search(r"\baudio\s*:", args):
                needs.add("NSMicrophoneUsageDescription")
            if re.search(r"\bvideo\s*:", args):
                needs.add("NSCameraUsageDescription")
        else:
            needs = {"NSMicrophoneUsageDescription", "NSCameraUsageDescription"}
        wants_mic = wants_mic or "NSMicrophoneUsageDescription" in needs
        for key in sorted(needs - declared):
            err(f"{rel}:{line} calls getUserMedia but ios/project.yml declares no {key} "
                f"-- iOS terminates the app on that call (ut-docs#3354).")

# 2. Every declared usage description is translated in every .lproj.
lprojs = sorted(glob.glob(os.path.join(root, "ios", "UniversalTill", "*.lproj")))
if not lprojs:
    err("no ios/UniversalTill/*.lproj directories found")
for d in lprojs:
    strings = os.path.join(d, "InfoPlist.strings")
    rel = os.path.relpath(strings, root)
    have = set()
    if os.path.isfile(strings):
        with open(strings, encoding="utf-8") as f:
            have = set(re.findall(r'^\s*"(\w+)"\s*=\s*"[^"]+"\s*;', f.read(), re.M))
    for key in sorted(declared - have):
        err(f"{rel} has no translation for {key} declared in ios/project.yml.")

# 3. Stripe Terminal needs location and Bluetooth usage descriptions.
if re.search(r"^\s+StripeTerminal\s*:", project_text, re.M):
    for key in sorted({"NSLocationWhenInUseUsageDescription", "NSBluetoothAlwaysUsageDescription"} - declared):
        err(f"ios/project.yml lists the StripeTerminal package but declares no {key} "
            f"-- Stripe Terminal needs it (ut-docs#3049).")

# 4. No microphone text without a call that can use it.
if "NSMicrophoneUsageDescription" in declared and not wants_mic:
    err("ios/project.yml declares NSMicrophoneUsageDescription but nothing in web/ records sound (ut-docs#7817).")

# 5. No way to the video camera without a microphone text.
if "NSMicrophoneUsageDescription" not in declared:
    tag = re.compile(r"<input\b(?:\{\{.*?\}\}|[^>])*>", re.S | re.I)
    is_file = re.compile(r"""\btype\s*=\s*\\?["']?file\b""", re.I)
    accept = re.compile(r"""\baccept\s*=\s*\\?["']([^"']*)""", re.I)
    video = re.compile(r"video|audio|\*/\*|\.(mov|mp4|m4v|qt|avi|3gp|3g2|mpe?g|webm|mkv|m4a|mp3|wav|aac)\b", re.I)
    scripted = re.compile(r"""\.type\s*=\s*["'`]file["'`]|setAttribute\(\s*["']type["']\s*,\s*["']file["']""")
    files = glob.glob(os.path.join(root, "web", "**", "*"), recursive=True)
    files += glob.glob(os.path.join(root, "internal", "**", "*.go"), recursive=True)
    found = False
    for path in sorted(files):
        if not path.endswith((".html", ".js", ".go")) or path.endswith("_test.go") or not os.path.isfile(path):
            continue
        if "/vendor/" in path or "/testdata/" in path:
            continue
        rel = os.path.relpath(path, root)
        with open(path, encoding="utf-8") as f:
            text = f.read()
        for m in tag.finditer(text):
            if not is_file.search(m.group(0)):
                continue
            found = True
            if "{{ with anyfileaccept " in m.group(0):
                continue
            a = accept.search(m.group(0))
            if not a or not a.group(1).strip() or video.search(a.group(1)):
                line = text.count("\n", 0, m.start()) + 1
                err(f"{rel}:{line} is a file input that admits video -- on an iPhone it opens the video camera, "
                    f"and the app has no microphone text. Name the types, or use anyfileaccept.")
        for m in scripted.finditer(text):
            line = text.count("\n", 0, m.start()) + 1
            err(f"{rel}:{line} makes a file input by script -- write it in the template, where this guard sees its accept.")
    installs = any("StillCamera.install()" in open(p, encoding="utf-8").read()
                   for p in glob.glob(os.path.join(root, "ios", "UniversalTill", "*App.swift")))
    if found and not installs:
        err("the iOS app does not install StillCamera -- a file input it cannot control may open the video camera.")

if fail:
    sys.exit(1)
print(f"guard-ios-usage-descriptions: OK ({len(declared)} usage descriptions, {len(lprojs)} locales)")
PY
