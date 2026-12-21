# Review: the CashBox id field says where to find the id (ut-docs#7925)

- **Date:** 2026-12-11
- **Card:** universaltill/ut-docs#7925 (epic #7812)
- **Branch:** `fix/7925-cashbox-id-help`
- **Roles:** BA, Architect and Dev were done by the orchestrator (Opus), because the change is small: one template line and one key. The Reviewer was a separate agent on a different model (Sonnet). It also re-checked the red/green result.
- **Pre-flight:** The `web/help` topic `cloud-signing-connect` already says where the CashBox id is, so it is unchanged. The docs-shots surface record was refreshed with no pixel change: the topic's captured shot is a "Not found" page, because the page is gated by a flag and the DE market. `en.json` gains one key, which has `en.meta.json` metadata; other languages come from Weblate. `reference/` n/a. ADR n/a. README n/a. Cloud mirror n/a. No vendor name and no compliance wording on the page.

## What shipped
- The page now shows the hint `settings.fiscal_connect.account_id.help` under the CashBox id input: "The id is 36 characters long. You find it in the signing service portal under Configuration > CashBoxes."
- The input always points at the hint with `aria-describedby`. When the id is refused, it points at the hint and at `connect-error`, and carries `aria-invalid`.
- The label half of the card ("Account id" → "CashBox id") had already shipped in b6fde0bf.

## Findings
| # | Sev | Finding | Outcome |
|---|---|---|---|
| 1 | nit | "36 characters." read as a fragment | Fixed: now a full sentence |
| 2 | nit | Could use a small-text class instead of `muted` | Kept: matches the token hint on the same page |
| 3 | nit | The test does not assert the `>` escape explicitly | Kept: it compares against `HTMLEscapeString(en(key))`, which is exact |

## Follow-up found
- The manual screenshot `web/help/img/en/cloud-signing-connect.png` shows "Not found": the docs-shots recipe does not turn on the flag or the DE market. This is noted on epic #7812.

## Verification
- `TestConnect_AccountIDFieldSaysWhereToFindIt` fails with the template reverted ("page lacks the account id hint") and fails without the key. It passes with the fix. The reviewer re-ran both.
- `go test ./internal/pages -run TestConnect_` passes.
- gofmt is clean.
- These guards pass: i18n, i18n-meta, rtl-logical-css, compliance-claims, competitor-naming, help-topics, no-native-confirm, no-showmodal, fixed-dates, core-neutral, private-repo-links, docs-shots.

## Verdict
Ship.
