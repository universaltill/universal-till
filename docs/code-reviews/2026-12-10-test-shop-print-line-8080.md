# Code review: TEST line on printed sale documents for test shops (ADR-0204, ut-docs#8080 slice 1)

- Date: 2026-12-10
- Card: ut-docs#8080, slice 1 only (the card stays open for the rest)
- Author: Sonnet 5.5 (Dev + review fixes)
- Reviewer: Opus 5.5, independent fresh context. Tester: Sonnet 5.5, a separate agent. UX: Sonnet 5.5, a separate agent.
- Branch: `feat/8080-test-shop-print-line`

## What shipped

- `internal/print`: `Doc.TestLine`. `Render` (ESC/POS) prints it bold and centred under the header and again after the footer. `RenderText` (system/paper printing) prints it top and bottom. It wraps at `Width` and is never clipped. `paperDoc` sanitises it. An empty field leaves the output byte-identical.
- `internal/pages/test_shop_print.go`: `testShopLine(ctx, d, locale)` and `isTestShop`. Both read the cached `entitlement.test_shop` flag once per print. A settings read error gives no line and never blocks printing. There is no network call on the sale path.
- Surfaces covered:
  - The customer receipt, including reprint and the customer-language copy, and the refund slip, through `buildReceiptDocIn` in the print locale.
  - The shift X report, the day X report (print and preview), the Z report (close and archived reprint) and the shift close slip. The handler stamps the line after the unchanged pure builders, so the goldens and about 60 builder calls are untouched.
  - The HTML receipt (`receipt.html` `receipt_body`, `withTestShop` opt, two `receipt-test-line` paragraphs, logical CSS).
  - `pos_api.go` doesn't import `entitlement`, because ADR-0060's sale-handler rule forbids it.
- Surfaces that never get the line: voucher slips, kitchen tickets, labels, the printer test page and the receipt-designer test print.
- `test_mode.receipt_line` = "TEST - not a real sale", the owner-accepted ADR-0204 wording, with its `en.meta.json` entry (standard, max_length 32). `web/help/en/test-shop.md` names the printed documents.
- `testdata/x_report_doc.golden`: only the `%#v` dump gained `TestLine:""`.

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| M1 | medium | The tender handler's `withTestShop` wiring was untested. | Fixed: `TestTender_ReceiptHTML_TestShopLine` posts a real tender. Mutation proof: removing the argument fails it (count 0, want 2). The orchestrator re-verified this personally. |
| M2 | medium | `reference/provider-sandboxes.md` says test documents must not carry a VAT breakdown, a real receipt number or a TSE block. Invoice print and the cloud `print_report` don't get the line. | Accepted as a follow-up on ut-docs#8080. This slice makes no compliance claim. |
| L1 | low | The fiscal-identity test could not fail. | Fixed: it now sets TSE/QR/meta/footer and checks `bytes.Equal` after stripping the TEST blocks. A mutation (skip the TSE block) fails it. |
| L2 | low | The customer-locale test resolved to English either way. | Fixed: it injects a tr overlay. A mutation (default locale instead of the print locale) fails it. |
| L3 | low | There was no test for a settings read error. | Fixed. |
| L4 | low | A 33–42 column translation breaks mid-word on 58mm paper. | Accepted: `max_length` 32 bounds it. |
| L5 | low | The help topic left out shift close slips. | Fixed. |
| L6 | low | Test housekeeping: a dead flag set and a missing real-shop EOD case. | Fixed. |
| UX | nit | CSS rule placement, and a redundant `margin-inline:0`. | Fixed. |

## Verification

- Tester mutation checks: each mutation turned its test red, and the tree was restored exactly (diff sha256 the same before and after).
  - Renderer: drop the rows, the bottom line, the sanitising or the bold.
  - `testShopLine`/`isTestShop` forced off or forced on.
  - Each `receipt.html` line removed.
- Orchestrator mutation checks: commenting out each of the six handler stamps (`shift_close_slip_print.go`, `eod_api.go` x2, `eod_day_x.go` x2, `shift_x_report_print.go`) fails its test.
- Visual attestation:
  - Text/ESC-POS: the line is centred above the order number and after the footer, a long translation wraps onto two rows, and a normal shop is byte-identical.
  - HTML receipt: Playwright screenshots in light, dark, RTL, at 240/360/1024px and emulated print. It reads as a notice, not an error, and nothing clips.
- Commands that passed: `gofmt -l`, `go build ./...`, `go vet` (pages, print), `golangci-lint` (0 issues), `go test ./internal/print/... ./internal/entitlement/...`, and the pages subsets covering every new and affected test.
  - The full `internal/pages` suite passed in Dev before the review fixes. CI runs it on the PR.
- Guards that passed: i18n, i18n-meta, compliance-claims, rtl-logical-css, help-topics, fixed-dates, data-access, competitor-naming.
- Not verified: a real 80mm/58mm thermal printer, and real touch hardware.

Pre-flight: help topic `web/help/en/test-shop.md` updated; `make docs-shots` n/a (the line renders only for test shops, so no normal-shop screenshot changes); `en.meta.json` updated; `reference/` n/a (ADR-0204 already describes the line); README n/a; follow-ups → ut-docs#8080 task lines.

## Verdict

Approve after fixes; all fixes are in.

## Deferred (on ut-docs#8080)

- The remaining provider-sandboxes conditions for test documents: no VAT breakdown, no real receipt or invoice number, no TSE block.
- The TEST line on invoice print and the cloud `print_report`.
- Whether a test shop's voucher slip should be marked.
- A reprint uses the shop's current flag until the `test_mode` stamp slice (migration) lands.
