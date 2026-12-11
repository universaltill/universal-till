# Review: held-order cancel PIN prompt shows the order's item count and total (ut-docs#7142, line 1)

Date: 2026-12-11. Lane `lane:cloud-41`. Dev: Sonnet 5.5. Independent review: an Opus 5.5 subagent, a different model from the author. Tester: a separate Opus 5.5 agent. To fit the card's remaining time budget, the BA, Architect and UX notes came from one Opus agent. That agent read only the BA skill's opening section.

Pre-flight: card #7142 was sliced to line 1 for budget. Lines 3 and 4 shipped earlier today in #2990. Line 2 (claim only if `updated_at` is unchanged) stays open on the card. Supersession check: no commit on `main` since the branch point (`ec56303c9`) touches any file in this diff. No file in `scripts/ci/cloud-mirror-files.txt` changes. No ADR and no migration.

## What shipped

- `POST /api/pos/held/cancel`, cashier path (`internal/pages/hold_api.go`): the PIN prompt summary now uses a new ICU key, `elevation.summary.cancel_order_detail_plural`: "Cancel order {label} ({count, plural, one {# item} other {# items}}, {total}). …".
  - All three values come from the same bound `held` row that `heldCancelApprovalExtras` binds the approval to, so the prompt shows exactly what is approved.
  - The total is formatted with `httpx.FormatMoneyDisplay`, the screen variant the sibling elevation summaries use. It applies the RTL isolate and digit shaping.
  - `label` is passed as `opaqueCode`, so an all-digit table or order number is shown as-is (see the medium finding below).
- The old key `elevation.summary.cancel_order` is removed from `en.json`, and its line is removed from the shrink-only `key-meta-baseline.txt`. The ar, fa and tr copies are owned by Weblate and left alone; the guard reports them as orphan warnings only.
- `web/i18n-meta/en.meta.json`: a new entry (`review: standard`, `plural: count`, named arguments described in the description), matching the other `_plural` keys.
- Help: step 5 of `web/help/en/open-orders.md` now says the PIN prompt shows the order's name, how many items it has and its total. The `en/open-orders` topic hash is refreshed in `web/help/img/manifest.json`. No screenshot depends on this text.
- Out of scope, as the design notes decided: refreshing the open-orders list when the prompt asks again. A repeated prompt re-reads the order on the server, so its count and total are current.

## Tests (red before green)

`TestHeldCancel7142_PromptShowsCountAndTotal` in `internal/pages/held_cancel_7142_test.go` has three cases, each posting through the real mux as a cashier without `void_comp_waste`:

| Case | Red | Green |
|---|---|---|
| plural: 3 lines, 1250 | `prompt lacks "3 items"` and `"£12.50"` | passes |
| singular: 1 line, 480 | `prompt lacks "1 item"` and `"£4.80"` | passes |
| digits label `1234`: 2 lines, 990 | before the `opaqueCode` fix: `prompt lacks "1234"` (it rendered "1,234") | passes |

Each case also asserts that the raw minor-unit total is absent. The orchestrator re-ran the red check for the digits case by reverting only the fix line, then restored it.

## Review findings (Opus 5.5): approve after fixes

1. **MEDIUM, fixed.** msgfmt reads a plain-decimal string argument as a number. A label of "1234" rendered as "1,234" in en and "1.234" in de, and its digits were reshaped in ar and fa. So the prompt named the order differently from the open-orders list. Fix: `opaqueCode(label)`, the package's existing verbatim type (`reports_page.go`), plus the digits test case.
2. **LOW (process), noted.** A revert-and-run TDD re-check happened in the shared checkout while the review was running, so the tree was briefly reverted. The final tree matched the reviewed diff. Later re-checks should run in a worktree.
3. **LOW, accepted.** "items" counts basket lines (`LineCount`), not total quantity. This matches the existing "Items" column (`open_orders.col.lines`) and the audit wording.
4. **NIT, accepted.** The raw-minor check searches the whole body, which includes a random approval token. The chance of a false failure is about 1e-4.
5. **NIT, accepted.** A shop override of the old key in the translation editor is orphaned. Locales without the new key fall back to English, which ADR-0160 expects until Weblate catches up.

Passed with no finding: same bound row, escaping (`.Summary` goes through html/template; a label is never re-parsed as ICU, and a probe of `{count} #` rendered verbatim), i18n meta format, money and RTL, the docs-shots hash, and that nothing else references the old key.

## Gates

`gofmt` is clean and `go build ./...` passes. The `internal/pages` held, elevation, hold and cancel tests pass, as do `internal/msgfmt`, `internal/httpx` and `internal/config`. Guards pass: `guard-i18n.sh` (orphan warnings only), `guard-i18n-meta.sh`, `guard-help-topics.sh`, `run-docs-shots-guard.sh`, help drift, breadcrumbs and terms. Dev's full `go test ./internal/pages/` hit Go's default 10-minute timeout (CI runs with a longer timeout). The Tester's results are summarised on the card. CI is the full gate.
