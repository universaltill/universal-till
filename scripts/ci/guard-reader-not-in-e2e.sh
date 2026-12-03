#!/usr/bin/env bash
#
# ut-docs#7093 / ADR-0235 D10 (review R4): the on-reader app is not an e2e or docs-shots target in v1. No till that
# e2e or the docs-shots harness starts may run on install channel `reader` (it would change the layout, bind and
# shell cookie of every page they drive and shoot), and neither may build the Android `reader` flavor.
# Scanned: e2e/** (specs, run-till*.sh, seeds, the docs-shots harness under e2e/scripts and e2e/tests-docs),
# the e2e and docs-shots workflows, the docs-shots scripts in scripts/ci and the Makefile.
# Refused: a linker stamp `buildinfo.Channel=reader`, `SetChannelOnce("reader")`, `ChannelReader`,
# `OverrideChannelForTest`, a reader Gradle task or `-PreaderApp`. Comment lines are skipped. A spec that drives
# reader.js against a stubbed server (no till on channel reader) is fine.
#
# Usage: guard-reader-not-in-e2e.sh [repo-root]
set -euo pipefail

ROOT="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)}"
[ -d "${ROOT}" ] || { echo "guard-reader-not-in-e2e: ${ROOT} missing" >&2; exit 1; }

ROOT="${ROOT}" python3 -I - <<'PY'
import os
import re
import sys

root = os.environ["ROOT"]
BAD = re.compile(
    r"buildinfo\.Channel\s*=\s*['\"]?reader\b"
    r"|SetChannelOnce\(\s*['\"]reader['\"]"
    r"|\bChannelReader\b"
    r"|\bOverrideChannelForTest\b"
    r"|\b\w*Reader(?:Debug|Release)\w*\b"
    r"|readerApp\s*=\s*['\"]?true"
)
COMMENT = re.compile(r"^\s*(#|//|\*|/\*)")

def candidates():
    e2e = os.path.join(root, "e2e")
    for base, dirs, names in os.walk(e2e):
        dirs[:] = [d for d in dirs if d not in ("node_modules", "test-results", "playwright-report", ".cache")]
        for n in names:
            yield os.path.join(base, n)
    wf = os.path.join(root, ".github", "workflows")
    if os.path.isdir(wf):
        for n in sorted(os.listdir(wf)):
            if n.startswith(("e2e", "docs-shots")):
                yield os.path.join(wf, n)
    ci = os.path.join(root, "scripts", "ci")
    if os.path.isdir(ci):
        for n in sorted(os.listdir(ci)):
            if "docs-shots" in n and not n.endswith("_test.sh"):
                yield os.path.join(ci, n)
    mk = os.path.join(root, "Makefile")
    if os.path.isfile(mk):
        yield mk

fail = []
for path in candidates():
    if path.endswith((".png", ".jpg", ".webp", ".ttf", ".woff2", ".zip", ".db")):
        continue
    try:
        lines = open(path, encoding="utf-8", errors="replace").read().splitlines()
    except OSError:
        continue
    for i, line in enumerate(lines, 1):
        if COMMENT.match(line):
            continue
        m = BAD.search(line)
        if m:
            fail.append(f"{os.path.relpath(path, root)}:{i}: {m.group(0)!r} (e2e/docs-shots never run the reader channel or flavor)")

if fail:
    for f in fail:
        print(f"guard-reader-not-in-e2e: {f}", file=sys.stderr)
    sys.exit(1)
print("guard-reader-not-in-e2e: OK (no e2e or docs-shots till runs on channel reader)")
PY
