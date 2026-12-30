#!/usr/bin/env bash
# Owner rule 2026-12-29: long muted explanations on till pages belong behind
# the contextual hint control. The allowlist records intentionally visible
# copy (status, legal, customer-facing, etc.) one template/key per line.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ROOT="${1:-${ROOT_DIR}}"
python3 - "${ROOT}" <<'PY'
import json, pathlib, re, sys
root = pathlib.Path(sys.argv[1])
locale = json.loads((root / 'web/locales/en.json').read_text())
allow = root / 'scripts/ci/guard-short-pages.allowlist'
allowed = {}
if allow.exists():
    for n, line in enumerate(allow.read_text().splitlines(), 1):
        if not line.strip() or line.lstrip().startswith('#'): continue
        parts = line.split('|', 2)
        if len(parts) != 3 or not parts[2].strip():
            sys.exit(f'guard-short-pages: malformed allowlist line {n}; expected path|key|reason')
        allowed[(parts[0], parts[1])] = parts[2]
bad, seen = [], set()
for f in sorted((root / 'web/ui').rglob('*.html')):
    rel = f.relative_to(root).as_posix()
    if any(x in f.name for x in ('terms', 'notice', 'fiscal', 'refund', 'payment_attention')) or f.name.startswith('help_'):
        continue
    for n, line in enumerate(f.read_text().splitlines(), 1):
        if 'muted' not in line or '{{ hint ' in line: continue
        keys = re.findall(r'\{\{\s*T\s+"([^"]+)"\s*\}\}', line)
        for key in keys:
            value = locale.get(key, '')
            if isinstance(value, str) and len(value.split()) > 12:
                seen.add((rel, key))
                if (rel, key) not in allowed: bad.append(f'{rel}:{n}: {key} ({len(value.split())} words)')
stale = sorted(set(allowed) - seen)
if bad:
    print('guard-short-pages: long visible muted explanations need {{ hint }} or an allowlist reason:', file=sys.stderr)
    print('\n'.join(bad), file=sys.stderr)
if stale:
    print('guard-short-pages: stale allowlist entries:', file=sys.stderr)
    print('\n'.join(f'{p}: {k}' for p,k in stale), file=sys.stderr)
if bad or stale: sys.exit(1)
print(f'guard-short-pages: checked {len(seen)} long muted translations')
PY
