# Code review: core-neutral marks on five cryptovision lines (main CI red)

Date: 2026-12-09 · Branch: `fix/main-red-licenses-reader-meta` (PR #2963, stacked on its licences fix) · Lane: `lane:cloud-41`
Author: Opus (orchestrator, comment-only fix) · Reviewer: Sonnet (independent subagent)

## Context

After the licences fix in this PR, `build` was still red: `guard-core-neutral.sh`
flagged five cryptovision (TSE vendor driver) lines. The vendor list from #2869
(ut-docs#7466) caught them because the lines landed without a reviewed mark.
`main` was also stale on the docs-shots manifest: #2852 changed `web/help/en/claim.md`
without regenerating it.

The allow-list is shrink-only, so new lines can't be added to it. CLAUDE.md's
reviewed exception is a same-line `// core-neutral:allow <reason>`. The owner's
batch already marked the older cryptovision lines this way, with "driver moves to the fiscal module repo with
#7471" (`doc.go:20`, `release_guard.go:7`, `fileio_other.go:11`, `sim/card.go:16`)
or ADR-0229 (`register_cryptovision.go:12`). This PR follows that precedent.
The move itself is still ut-docs#7471.

## Change

Each line below only gains a trailing comment. No code changes.
- `internal/fiscal/signingdevice/drivers/register_cryptovision.go:23` (ADR-0229 + #7471)
- `internal/fiscal/tse/cryptovision/androidshared_linux.go:57` (#7471)
- `internal/fiscal/tse/cryptovision/cvtest/fakevolume.go:12` (#7471)
- `internal/fiscal/tse/cryptovision/volume.go:30` (#7471)
- `internal/pages/fiscal_signing_device_wire.go:151`: core's default-driver preference, which leaves core with #7471
- `web/help/img/manifest.json`: regenerated with `make docs-shots`. The PNGs were byte-identical apart from font anti-aliasing noise on the plugins pages, so those PNGs were left out.

## Review findings (Sonnet)

Verdict: approve. It found no blockers.
- Minor: `fiscal_signing_device_wire.go:151` still hard-codes the vendor name to pick the default driver. Accepted until #7471. A comment on #7471 asks that this line be removed or replaced by a registry preference when the driver moves.
- Minor: ADR-0229 is cited on line 23 but not on the others. Accepted: same file and same reason as the existing line-12 mark.
- Nit: the reason wording varies. Accepted.

## Verification

All of these pass:
- `guard-core-neutral.sh` and its `_test.sh`
- every `build`-job step from the core-neutral guard to `Build`, run locally (only the docs-shots steps failed, and pass after the regeneration)
- `go build ./...`, and the `release` and `devplugins` builds
- tagged TSE vet and tests, and the `release` tag type-check still fails as intended
- `go test -tags 'tsecryptovision tsesim' ./internal/pages -run 'FiscalDevice|FiscalProvider|SigningDevice'`
- `GOOS=windows go vet`
- `gofmt -l` is empty

Pre-flight: help topic → n/a (no behaviour change; manifest refreshed); `en.json` keys → n/a; reference/contract → n/a; README → n/a; mirrors → n/a; follow-ups → note on ut-docs#7471.
