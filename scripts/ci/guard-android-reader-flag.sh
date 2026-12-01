#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D10: the on-reader app (`reader` flavor) ships dark. Nothing builds, signs or publishes it
# except android-ci.yml's compile/test step, until a card the owner signs adds android/reader-release-approved.txt
# (the same marker pattern as the Tap to Pay flag). Scanned: every workflow and composite action and scripts/.
#   - release.yml never names a reader Gradle task, with or without the marker (Stripe deploys the app from their
#     Dashboard; a public GitHub release of it is never wanted);
#   - any other file naming a reader Gradle task (assemble/bundle/package/install/sign/publish...Reader...) fails,
#     except android-ci.yml, whose step naming it must be free of upload/publish/attach/signing words;
#   - with the marker, a non-release workflow may build it;
#   - no Gradle command line (anywhere, android-ci included) names a reader task together with any other task
#     (assembleArm64Release, assembleRelease, test...): review R5, app/build.gradle.kts refuses that mix too.
# A "reader Gradle task" is the flavor in a task name (assembleReaderRelease, testReaderDebugUnitTest, :app:bundleReader),
# or -PreaderApp=true (which creates the flavor), never the #6538 `reader/` package or `-PreaderMode` (different feature).
#
# Usage: guard-android-reader-flag.sh [repo-root] [approval-marker]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
MARKER="${2:-${ROOT}/android/reader-release-approved.txt}"
[ -d "${ROOT}" ] || { echo "guard-android-reader-flag: ${ROOT} missing" >&2; exit 1; }

ROOT="${ROOT}" MARKER="${MARKER}" python3 - <<'PY'
import os
import re
import sys

root = os.environ["ROOT"]
approved = os.path.isfile(os.environ["MARKER"])
SELF = re.compile(r"(guard-android-reader-flag|check-android-reader-manifest|check-android-apk-size|guard-android-reader-source|guard-reader-not-in-e2e)[^/]*$")
TASK = re.compile(r"\b(?:assemble|bundle|package|install|sign|publish|upload|test|lint|compile|merge|process|generate)Reader(?:Debug|Release)?[A-Za-z]*\b|readerApp[\"']?\s*[=:]\s*[\"']?true", re.IGNORECASE)
# Review R5: a Gradle task word on a gradle command line that is NOT a reader task (assembleArm64Release, bundlePlayRelease,
# an aggregate like assembleRelease/build/test...). A reader invocation runs Kotlin 2.3.21 for the whole build, so it must
# never also build or test a shipped flavor; app/build.gradle.kts refuses it at graph time, this keeps CI from asking.
GRADLE_LINE = re.compile(r"\bgradlew?\b")
GRADLE_TASK = re.compile(r"(?<![\w-])(?::app:)?((?:assemble|bundle|package|install|test|lint|compile|build|check)[A-Za-z0-9]*)(?![\w./-])")

def mixed(line):
    if not GRADLE_LINE.search(line) or not TASK.search(line):
        return None
    for m in GRADLE_TASK.finditer(line):
        if "reader" not in m.group(1).lower():
            return m.group(1)
    return None

FORBIDDEN_IN_CI_STEP = re.compile(r"upload|publish|attach|signing|keystore|gh release", re.IGNORECASE)

def steps(text):
    out, cur = [], []
    for line in text.splitlines():
        if re.match(r"^\s*-\s+(name|uses|run|id|env|if|with)\s*:", line) and cur:
            out.append("\n".join(cur))
            cur = []
        cur.append(line)
    if cur:
        out.append("\n".join(cur))
    return out

fail = []
for base, dirs, names in os.walk(root):
    dirs[:] = [d for d in dirs if d not in (".git", "node_modules", "build", ".gradle", "testdata")]
    for n in names:
        path = os.path.join(base, n)
        r = os.path.relpath(path, root)
        in_wf = r.startswith(os.path.join(".github", "workflows")) or r.startswith(os.path.join(".github", "actions"))
        in_scripts = r.split(os.sep)[0] == "scripts" and not SELF.search(r)
        if not (in_wf or in_scripts):
            continue
        try:
            text = open(path, encoding="utf-8", errors="replace").read()
        except OSError:
            continue
        live = "\n".join("" if l.lstrip().startswith("#") else l for l in text.splitlines())
        if not TASK.search(live):
            continue
        for line in live.splitlines():
            other = mixed(line)
            if other:
                fail.append(f"{r}: one Gradle invocation builds the reader flavor AND {other} (a shipped flavor would get Kotlin 2.3.21)")
        if n in ("release.yml", "release.yaml"):
            fail.append(f"{r}: release.yml must never build the reader flavor (Stripe deploys it)")
            continue
        if r == os.path.join(".github", "workflows", "android-ci.yml"):
            for s in steps(live):
                if TASK.search(s) and FORBIDDEN_IN_CI_STEP.search(s):
                    fail.append(f"{r}: the step building the reader flavor may only compile and test")
            continue
        if not approved:
            fail.append(f"{r}: builds the reader flavor without android/reader-release-approved.txt")

if fail:
    for f in fail:
        print(f"guard-android-reader-flag: {f}", file=sys.stderr)
    sys.exit(1)
print("guard-android-reader-flag: OK (the reader flavor is built only by android-ci's compile/test step)")
PY
