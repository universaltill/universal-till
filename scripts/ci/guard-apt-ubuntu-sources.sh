#!/usr/bin/env bash
#
# Fails when a workflow job on a Linux runner runs `apt-get update|install` or
# `playwright install --with-deps` without running
# scripts/ci/ensure-ubuntu-apt-sources.sh earlier in the same job
# (ut-docs#8089: runner image ubuntu-26.04 20261207.23.1 shipped with only the
# Microsoft apt repo, so every package lookup failed).
#
# Jobs whose runs-on names macOS or Windows are skipped. Comment lines are
# ignored. Reviewed exception: same-line `apt-sources:allow <reason>`.
#
# Usage: guard-apt-ubuntu-sources.sh [WORKFLOW_DIR]   (default .github/workflows)
set -euo pipefail

DIR="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)/.github/workflows}"
exec python3 - "${DIR}" <<'PY'
import glob, os, re, sys
import yaml

APT = re.compile(r"\bapt(-get)?\b[^\n#]*\b(update|install)\b|playwright\s+install\b[^\n#]*--with-deps")
ENSURE = "ensure-ubuntu-apt-sources.sh"
files = sorted(glob.glob(os.path.join(sys.argv[1], "*.yml")) + glob.glob(os.path.join(sys.argv[1], "*.yaml")))
if not files:
    print("guard-apt-ubuntu-sources: no workflow files in " + sys.argv[1], file=sys.stderr)
    sys.exit(1)

bad = []
for f in files:
    with open(f) as fh:
        doc = yaml.safe_load(fh) or {}
    for job, spec in (doc.get("jobs") or {}).items():
        if not isinstance(spec, dict):
            continue
        ro = str(spec.get("runs-on", ""))
        if re.search(r"macos|windows", ro, re.I):
            continue
        ensured = False
        for i, step in enumerate(spec.get("steps") or []):
            run = step.get("run") if isinstance(step, dict) else None
            if not isinstance(run, str):
                continue
            for line in run.splitlines():
                code = line.strip()
                if code.startswith("#"):
                    continue
                if ENSURE in code:
                    ensured = True
                if APT.search(code) and not ensured and "apt-sources:allow" not in line:
                    bad.append("%s: job %s step %d: %s" % (os.path.basename(f), job, i + 1, code))
if bad:
    print("guard-apt-ubuntu-sources: apt used before `sudo bash scripts/ci/ensure-ubuntu-apt-sources.sh` (ut-docs#8089):", file=sys.stderr)
    for b in bad:
        print("  " + b, file=sys.stderr)
    sys.exit(1)
print("ok guard-apt-ubuntu-sources: every apt step in %d workflow file(s) follows ensure-ubuntu-apt-sources.sh" % len(files))
PY
