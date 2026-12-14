# 2026-12-14 deadcode baseline: Credential redaction methods (ADR-0260)

Scope: `scripts/ci/deadcode-baseline.txt` only, +3 entries, in its own PR as
`guard-deadcode-baseline-growth.sh` requires (ut-docs#3406).

What: `paybroker.Credential` (Stripe App host credential, universal-till#3047)
has `String`, `GoString` and `MarshalJSON` that print a redacted value so the
token never reaches a log or JSON body. Go calls them through the
`fmt.Stringer`/`fmt.GoStringer`/`json.Marshaler` interfaces, which the
whole-program `deadcode` pass does not follow, so it lists them as unreachable.

Finding: false positive, not dead code; removing them would let a formatted
Credential print the token. Severity: security (must keep). Accepted as
baseline entries.

Verdict: approve. No behaviour change; the entries are inert until the
feature PR lands.

Pre-flight: baseline-only change, no secrets, no UI.
