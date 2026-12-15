#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D4 + D10: the on-reader app holds no Stripe key and talks to no Stripe or third-party host
# itself (the cloud broker creates every PaymentIntent; the SDK fetches its own connection token through our cloud).
# Scoped by SOURCE-SET DIRECTORY, never the #6538 `pos/reader/` package (which legitimately uses LAN HTTP):
#   android/app/src/readerReal, android/app/src/readerStub, android/app/src/reader,
#   android/app/src/main/java/com/universaltill/pos/onreader
# Fails on: a secret/restricted key literal (sk_/rk_ live|test), api.stripe.com, an https:// literal, OkHttp, or an
# HttpURLConnection outside OnReaderShell.kt (whose only use is the loopback open-settings check).
# Also: a `stripe://` literal anywhere in android/app/src outside onreader/ReaderSettingsTargets.kt (the four constants
# live there only; unit tests may name them); a `com.stripe` import outside readerReal/ttpReal; and the reader classpath in build.gradle.kts
# must not carry stripeterminal-taptopay or the top-level `stripeterminal` artifact.
#
# Usage: guard-android-reader-source.sh [repo-root]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
[ -d "${ROOT}/android/app" ] || { echo "guard-android-reader-source: ${ROOT}/android/app missing" >&2; exit 1; }

ROOT="${ROOT}" python3 - <<'PY'
import os
import re
import sys

root = os.environ["ROOT"]
src = os.path.join(root, "android", "app", "src")
scoped = [os.path.join(src, d) for d in ("readerReal", "readerStub", "reader")] + [
    os.path.join(src, "main", "java", "com", "universaltill", "pos", "onreader")
]
KEY = re.compile(r"\b[sr]k_(live|test)_[A-Za-z0-9]")
RULES = [
    (KEY, "a Stripe secret/restricted key literal"),
    (re.compile(r"api\.stripe\.com"), "a direct Stripe API host"),
    (re.compile(r"https://"), "an https:// literal (the reader talks to loopback only; the SDK owns its own hosts)"),
    (re.compile(r"\bokhttp3?\b|OkHttpClient", re.IGNORECASE), "an OkHttp client"),
]
fail = []

def code_lines(path):
    for i, line in enumerate(open(path, encoding="utf-8", errors="replace"), 1):
        s = line.strip()
        if s.startswith("//") or s.startswith("*") or s.startswith("/*") or s.startswith("<!--"):
            continue
        yield i, line

seen = 0
for d in scoped:
    for base, _, names in os.walk(d):
        for n in names:
            if not n.endswith((".kt", ".java", ".xml")):
                continue
            p = os.path.join(base, n)
            seen += 1
            rel = os.path.relpath(p, root)
            for i, line in code_lines(p):
                for rx, what in RULES:
                    if rx.search(line):
                        fail.append(f"{rel}:{i}: {what}")
                if "HttpURLConnection" in line and n != "OnReaderShell.kt":
                    fail.append(f"{rel}:{i}: HttpURLConnection outside OnReaderShell.kt")
if seen == 0:
    fail.append("no reader source found: nothing was checked")

for base, _, names in os.walk(src):
    for n in names:
        if not n.endswith((".kt", ".java")):
            continue
        p = os.path.join(base, n)
        rel = os.path.relpath(p, src)
        top = rel.split(os.sep)[0]
        for i, line in code_lines(p):
            # Unit tests pin the four constants, so test source sets may name them.
            if "stripe://" in line and top not in ("test", "testReader") and not rel.endswith(os.path.join("onreader", "ReaderSettingsTargets.kt")):
                fail.append(f"android/app/src/{rel}:{i}: stripe:// outside ReaderSettingsTargets.kt")
            if line.startswith("import com.stripe.") and top not in ("readerReal", "ttpReal", "testReader"):
                fail.append(f"android/app/src/{rel}:{i}: Stripe SDK import outside readerReal/ttpReal")

gradle = os.path.join(root, "android", "app", "build.gradle.kts")
for i, line in enumerate(open(gradle, encoding="utf-8"), 1):
    if "readerImplementation" in line:
        if "taptopay" in line:
            fail.append(f"build.gradle.kts:{i}: the reader must not carry stripeterminal-taptopay")
        if re.search(r"com\.stripe:stripeterminal:", line):
            fail.append(f"build.gradle.kts:{i}: the reader must use the per-feature artifacts, never the top-level one")

if fail:
    for f in fail:
        print(f"guard-android-reader-source: {f}", file=sys.stderr)
    sys.exit(1)
print(f"guard-android-reader-source: OK ({seen} reader source files)")
PY
