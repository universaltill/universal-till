# Review: order-number help and settings text after ADR-0259 (ut-docs#8192)

Date: 2026-12-14. Lane `lane:cloud-41`. Author: Sonnet 5.5 (Dev subagent).
Reviewer: Opus 5.5 (independent subagent). Tester: Sonnet 5.5 (independent subagent).

## What shipped

Copy only; no Go change. ADR-0259 (one order-number sequence per location
from the main till, offline letter form such as `B12`) shipped in
ut-docs#8188–#8194, and the English text still described the old per-till
blocks.

- `web/help/en/order-status.md`: the order number is "usually just digits",
  with a letter for sales a till made while it could not reach the main till.
  The letter list is now "till 2 is B, till 3 is C" (the main till never uses
  a letter). Both counts start again at close, or only go round at the top
  with "keep counting". The shared numbers start at the first till close
  after every till is updated. A shop with one till keeps 1 to 99.
- `web/locales/en.json`: new English values for `settings.order_no.help` and
  `settings.order_no.scheme_lifetime_no_reset` ("Keep counting, no reset
  after close"). The keys are unchanged and have no placeholders.
- `web/i18n-meta/en.meta.json`: metadata for both keys. Their lines are
  removed from the shrink-only `key-meta-baseline.txt`.
- `docs/till-settings-registry.json`: regenerated (`make gen-settings-registry`).
  ut-cloud's `internal/claims/tillsettingsregistry.json` is re-pinned
  byte-identical in the paired ut-cloud PR.
- `web/help/img/manifest.json`: only the `en/order-status` topic hash
  changed. It equals the sha256 of the new file, which is what
  `write-manifest.js` writes. The screenshot shows `/orders`, not the text,
  so no PNG changes.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| R1 | medium | "1 to 999" was wrong for a shop with one till. `orderNoLocationEligible` needs at least one additional till, so a lone till keeps its 1..99 block. | Fixed: the help line and the topic now say a single till numbers 1 to 99. The ADR-0259-vs-code gap is on epic #8186. |
| R2 | low | The shared sequence starts at the first close after every till is updated (latched per close, ADR-0259 D7), not at the moment of the update. | Fixed in the help topic. The Settings line stays short. |
| R3 | low | Code comments still say the order number is "digits only, no prefix" (`receipt.html`, `display_no_repo.go`). | Deferred: checklist line on epic #8186. |
| R4 | info | `elevation.summary.order_no_scheme` puts the option label mid-sentence with a capital letter. This predates the change. | Accepted. |
| R5 | info | de/ar/fa/tr help and the ar/fa/tr locale values now lag English. | Expected: Weblate, ADR-0160. |
| T1 | nit | "skipping any an open order holds" | Fixed: "skipping any number an open order holds". |
| T2 | nit | The Settings line leaves out the plain-number fallback for a till with no till number yet. | Accepted: the help topic covers it. |
| T4 | nit | Turning on the shared sequence at a close restarts it at 1 even under "keep counting". | Accepted: an edge case the help need not carry. |
| BA-N1 | — | Kiosk `C-` counter orders still use per-till blocks of 100, while ADR-0259 D2 says they follow the shared rule. | Deferred: checklist line on epic #8186. `open-orders.md` matches the code. |

## Verification

- Tester checked every sentence against `internal/data/order_no_location_repo.go`
  and `internal/pages/sync_order_no.go` (ranges, wrap, letter derivation,
  reset under both schemes).
- Tester drove the built till at 1024x600 (Playwright/Chromium) with these
  results:
  - `/settings#settings-order-no` shows the new help line (wraps to 5 lines,
    nothing clipped) and the new option label.
  - `/help/order-status` renders the new sentences.
  - Neither page shows raw keys.
- Gate:
  - `gofmt -l .` clean and `go build ./...` passes.
  - `go test ./cmd/gen-settings-registry/ ./internal/data/...` passes.
  - `go test ./internal/pages/ -timeout 900s` passes in 616 s. It exceeds
    the default 600 s timeout locally. That is the package's own runtime,
    and this change touches no Go.
  - These guards pass: guard-i18n, guard-i18n-meta, guard-help-topics,
    run-docs-shots-guard, guard-compliance-claims, guard-competitor-naming,
    guard-help-drift (warn), guard-help-breadcrumbs, guard-help-terms,
    guard-mail-addresses, guard-fixed-dates, guard-private-repo-links.
- After the R1/T1 fixes, guard-i18n, guard-i18n-meta, guard-help-topics,
  run-docs-shots-guard, guard-compliance-claims, guard-competitor-naming and
  the registry generator test were re-run and pass.
- ut-cloud: `cmp` of the two registry files is identical, and
  `POS_DIR=../universal-till go test ./internal/tillsettingscontract/` passes.

Pre-flight: help topic updated (`order-status`; docs-shots manifest hash
updated, no PNG change); `reference/` n/a (no reference page describes order
blocks, checked); README n/a (no order-number text); en.json changed values →
`en.meta.json` updated; cloud mirror updated (paired ut-cloud PR); follow-ups →
epic #8186 checklist.

## Verdict

Approve. The fixes are applied, and nothing blocks merge.
