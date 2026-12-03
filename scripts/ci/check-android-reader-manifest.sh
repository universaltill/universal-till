#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D6 + D10: the on-reader app (`reader` flavor, Stripe S710 Apps on Devices) installs only if
# every permission its merged manifest requests is on Stripe's allowlist. This checks the MERGED release manifest:
#   - every <uses-permission> is in android/app/reader-permission-allowlist.txt, except the one app-defined
#     `<package>.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION` (androidx.core; ADR D6 keeps it on purpose);
#   - none of the forbidden list (installer, battery-exemption prompt, and the seven removed for least privilege);
#   - no exported component without a permission except the MAIN/LAUNCHER activity;
#   - no intent filter other than MAIN/LAUNCHER on our own components; a library's filter only where no other app
#     can reach it (exported="false" or a permission) and never BROWSABLE;
#   - no phone-as-reader activity, Device Owner receiver or photo FileProvider; the reader Application class;
#   - MainActivity is portrait; minSdk is 29; no usesCleartextTraffic="true" (network_security_config stays loopback).
#
# Usage: check-android-reader-manifest.sh manifest <merged AndroidManifest.xml> [allowlist]
#        check-android-reader-manifest.sh buildconfig <dir holding generated BuildConfig.java files>
#   buildconfig: ON_READER_APP must be true in exactly the reader variants and false in every other one, and
#   INSTALL_CHANNEL must be "reader" in exactly the reader variants.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
MODE="${1:-}"
case "${MODE}" in manifest | buildconfig) ;; *) echo "usage: $0 manifest <xml> [allowlist] | buildconfig <dir>" >&2; exit 2 ;; esac
TARGET="${2:-}"
[ -n "${TARGET}" ] && [ -e "${TARGET}" ] || { echo "check-android-reader-manifest: ${TARGET:-<none>} missing" >&2; exit 1; }
ALLOW="${3:-${ROOT_DIR}/android/app/reader-permission-allowlist.txt}"

MODE="${MODE}" TARGET="${TARGET}" ALLOW="${ALLOW}" python3 - <<'PY'
import os
import re
import sys
import xml.etree.ElementTree as ET

mode, target, allow_path = os.environ["MODE"], os.environ["TARGET"], os.environ["ALLOW"]
fail = []

if mode == "buildconfig":
    seen = 0
    for base, _, names in os.walk(target):
        for n in names:
            if n != "BuildConfig.java":
                continue
            p = os.path.join(base, n)
            text = open(p, encoding="utf-8").read()
            m = re.search(r"boolean ON_READER_APP\s*=\s*(true|false)", text)
            if not m:
                continue
            seen += 1
            on = m.group(1) == "true"
            flavor = re.search(r'FLAVOR\s*=\s*"([^"]*)"', text)
            is_reader = flavor is not None and flavor.group(1) == "reader"
            if on != is_reader:
                fail.append(f"{p}: ON_READER_APP={m.group(1)} but FLAVOR={flavor.group(1) if flavor else '?'}")
            # ADR-0235 D3: the reader build's channel is "reader", and no other variant is stamped "reader".
            ch = re.search(r'INSTALL_CHANNEL\s*=\s*"([^"]*)"', text)
            channel = ch.group(1) if ch else None
            if is_reader and channel != "reader":
                fail.append(f"{p}: FLAVOR=reader but INSTALL_CHANNEL={channel!r}, want 'reader'")
            if not is_reader and channel == "reader":
                fail.append(f"{p}: FLAVOR={flavor.group(1) if flavor else '?'} is stamped INSTALL_CHANNEL='reader'")
    if seen == 0:
        fail.append(f"no BuildConfig.java with ON_READER_APP under {target}: nothing was checked")
else:
    A = "{http://schemas.android.com/apk/res/android}"
    allow = {l.strip() for l in open(allow_path, encoding="utf-8") if l.strip() and not l.startswith("#")}
    if len(allow) < 10:
        fail.append(f"allowlist {allow_path} looks empty ({len(allow)} entries)")
    forbidden = {
        "android.permission.REQUEST_INSTALL_PACKAGES",
        "android.permission.REQUEST_IGNORE_BATTERY_OPTIMIZATIONS",
        "android.permission.CHANGE_WIFI_MULTICAST_STATE",
        "android.permission.WAKE_LOCK",
        "android.permission.ACCESS_WIFI_STATE",
        "android.permission.MODIFY_AUDIO_SETTINGS",
        "android.permission.CAMERA",
        "android.permission.RECORD_AUDIO",
        "android.permission.POST_NOTIFICATIONS",
    }
    try:
        root = ET.parse(target).getroot()
    except ET.ParseError as e:
        print(f"check-android-reader-manifest: {target} is not XML: {e}", file=sys.stderr)
        sys.exit(1)
    pkg = root.get("package") or ""
    perms = [e.get(A + "name") for tag in ("uses-permission", "uses-permission-sdk-23") for e in root.iter(tag)]
    if not perms:
        fail.append("no <uses-permission> at all: not a merged manifest?")
    for p in perms:
        if p in forbidden:
            fail.append(f"forbidden permission {p}")
        elif p not in allow:
            app_defined = p == f"{pkg}.DYNAMIC_RECEIVER_NOT_EXPORTED_PERMISSION"
            if not app_defined:
                fail.append(f"permission {p} is not on Stripe's allowlist")
    sdk = root.find("uses-sdk")
    if sdk is None or sdk.get(A + "minSdkVersion") != "29":
        fail.append(f"minSdkVersion must be 29, is {None if sdk is None else sdk.get(A + 'minSdkVersion')}")
    app = root.find("application")
    if app is None:
        fail.append("no <application>")
    else:
        if not (app.get(A + "name") or "").endswith(".onreader.ReaderApplication"):
            fail.append(f"application class must be onreader.ReaderApplication, is {app.get(A + 'name')}")
        if app.get(A + "usesCleartextTraffic") == "true":
            fail.append("usesCleartextTraffic=true widens cleartext beyond loopback")
        launcher = False
        for comp in list(app):
            tag, name = comp.tag, comp.get(A + "name") or ""
            if tag not in ("activity", "activity-alias", "service", "receiver", "provider"):
                continue
            for bad in (".reader.ReaderActivity", ".TillDeviceAdminReceiver", ".CaptureFileProvider"):
                if name.endswith(bad):
                    fail.append(f"{tag} {name} must not exist on the reader")
            if comp.get(A + "permission") == "android.permission.BIND_DEVICE_ADMIN":
                fail.append(f"{name}: device admin on the reader")
            is_launcher = any(
                any(c.get(A + "name") == "android.intent.action.MAIN" for c in f.iter("action"))
                and any(c.get(A + "name") == "android.intent.category.LAUNCHER" for c in f.iter("category"))
                for f in comp.iter("intent-filter")
            )
            # ADR-0235 D6: no intent filter other than MAIN/LAUNCHER. Our own components (and the launcher
            # activity) carry none; a library's filter is tolerated only where no other app can reach it
            # (exported="false", or guarded by a permission) and never as a deep link (BROWSABLE).
            for f in comp.iter("intent-filter"):
                actions = {c.get(A + "name") for c in f.iter("action")}
                cats = {c.get(A + "name") for c in f.iter("category")}
                if actions == {"android.intent.action.MAIN"} and cats == {"android.intent.category.LAUNCHER"} \
                        and f.find("data") is None:
                    continue
                what = ",".join(sorted(a for a in actions if a)) or "?"
                if name.startswith("com.universaltill.") or is_launcher:
                    fail.append(f"{tag} {name}: intent filter {what} (only MAIN/LAUNCHER is allowed)")
                elif "android.intent.category.BROWSABLE" in cats:
                    fail.append(f"{tag} {name}: BROWSABLE intent filter {what} (a deep link into the reader)")
                elif comp.get(A + "exported") != "false" and not comp.get(A + "permission"):
                    fail.append(f"{tag} {name}: intent filter {what} reachable by other apps (not exported=false, no permission)")
            if is_launcher:
                launcher = True
                if not name.endswith(".MainActivity"):
                    fail.append(f"launcher {name} is not MainActivity")
            exported = comp.get(A + "exported") == "true"
            if exported and not is_launcher and not comp.get(A + "permission"):
                fail.append(f"{tag} {name} is exported without a permission")
            if name.endswith(".MainActivity") and comp.get(A + "screenOrientation") != "portrait":
                fail.append("MainActivity must be portrait on the reader (ADR-0235 D7)")
        if not launcher:
            fail.append("no MAIN/LAUNCHER activity")

if fail:
    for f in fail:
        print(f"check-android-reader-manifest: {f}", file=sys.stderr)
    sys.exit(1)
print(f"check-android-reader-manifest: {mode} OK ({target})")
PY
