# Review: manifest `test_only` field (ut-docs#6988 slice T0)

- **Branch:** `feat/6988-t0-manifest-test-only`, one commit `ab5f75d6b` on `main` `474e10709`. PR universal-till#2829 (state at review: open, `MERGEABLE`, `CLEAN`).
- **Author:** Sonnet build (Dev agent). **Reviewer:** claude-opus-5-5, fresh context, independent of the Dev and Tester agents (Fable unavailable until 2 Dec). **Tester:** combined batch Tester (`temp/delivery-fake/tester-batch.md`, mutation T-1).
- **Card:** epic ut-docs#6988, ADR-0215 amendment 2026-11-30 item 10.

## What shipped

- `plugins.Manifest.TestOnly bool \`json:"test_only,omitempty"\``, the last field of the struct. It is a signed field: `omitempty` keeps a manifest without it byte-identical to before, so every existing signature still verifies. It can only restrict, never grant.
- Tests: the field parses and round-trips byte-stable; absent and `false` marshal the same; a delivery channel manifest with `test_only: true` and the new capabilities `order_reject` / `aggregator_auto_accept` parses.
- Nothing enforces the field in this PR. The install refusal and the listing filter are T1 (#2831, stacked on this one), so T0 merged alone changes no behaviour.

## Verification

- `go test ./internal/plugins -run 'TestOnly|TestManifest'`: ok. `go vet ./internal/plugins`: clean.
- TDD: without the field the new tests do not compile (they read `Manifest.TestOnly`), which is the red state. The enforcing behaviour is mutation-tested in T1 (Tester T-1).
- Mirror: ut-cloud `internal/signing.CanonicalManifest` carries the same field, same tag, last position (C0, ut-cloud#1220, record `2026-11-30-manifest-test-only-mirror-6988.md`). `reference/plugin-manifest.md` documents it (D1 branch, ut-docs).

## Findings

None of blocker or important severity.

| # | Sev | Where | Finding | Outcome |
|---|---|---|---|---|
| 1 | Nit | `internal/plugins/manifest.go:120` | The comment says the field is enforced "in the install path, not here": correct only once T1 merges. | Accepted: T1 is the next PR in the stack. |

Pre-flight: manifest field → both mirrors updated (till here, ut-cloud C0); `reference/plugin-manifest.md` → updated (D1, ut-docs); help topic → n/a (no visible behaviour); `en.json` → n/a; review record → this file.

Not verified: no full repo gate (orchestrator's step); the full `./internal/plugins` package was not run (over 20 minutes on this Mac), only the named tests.

**Verdict: APPROVED.**
