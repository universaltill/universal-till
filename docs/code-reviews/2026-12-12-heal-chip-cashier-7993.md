# Review: heal chip for cashiers, phones and RTL (ut-docs#7993 F1–F5)

- Date: 2026-12-12
- Branch: `fix/7993-heal-chip-cashier`
- Card: universaltill/ut-docs#7993 (part of epic #7097). F1–F5 ship here; F6–F10 and the removed-till check stay on the card.
- Author: Sonnet (Dev subagent). Independent reviewer: Opus 5.5 (different model). Tester: separate subagent.

## What shipped

- **F1:** a cashier (cannot open Settings) on a heal state that needs a person now sees "· Ask a manager" in the chip
  (`status.cloud_heal.ask_manager_short`). Before, the only hint was in the `title`, which a touch till never shows.
  A manager doesn't get it, and neither does a waiting or reconnecting chip.
- **F2:** the heal chip wraps as words, then the action. Under 600px the action (button or "Ask a manager") takes
  its own line and the pill corners soften. Under 480px on non-sale pages, the #7093 one-row status bar no longer
  pins the chip to its one-line width: the chip mount may shrink to the screen, with a minimum width so it is not
  squeezed.
- **F3:** `dir="auto"` on the chip text, the button, the ask span and the Settings heal notice `<p>`.
- **F4:** the till name (`replaced_*`) and the waiting date are wrapped in FSI/PDI (`isolate()` in
  `internal/pages/cloud_heal_chip.go`). "another shop" is our own translated words, so it is not isolated.
- **F5:** a wait ending later today reads "Reconnects at 14:30" (new keys `waiting_short_at`, `waiting_at`). Another
  day keeps the old keys ("on <date>"). The English of `waiting_short` became "Reconnects on %s". Its placeholder
  meaning is unchanged: today no longer reaches it, so it only ever gets a date and time. Its metadata says so.
- Help: `web/help/en/claim.md` covers "Reconnects at / on" and the visible "Ask a manager" (English only).
- e2e: `e2e/tests/cloud-heal-states-7097.spec.ts` expects the FSI/PDI marks around "Counter Mac".

## Findings

| # | Sev | Finding | Outcome |
|---|---|---|---|
| H1 | high | FSI/PDI broke exact text and regex matches in `cloud-heal-states-7097.spec.ts` (replaced and moved, at 1024 and 360) | Fixed: the spec expects the marks; "another shop" is no longer isolated |
| M1 / T2 | med | Under 600px every separator was hidden, but only the button moved to its own line, so "Ask a manager" ran into the words | Fixed: `:is(.sb-cloud-auth-btn, .sb-cloud-auth-ask) { flex-basis: 100% }`, and the ask span is `nowrap` |
| T1 | med | Non-sale pages at 480px or less: the #7093 rule `flex: 0 0 auto` kept the chip one line wide, so "Ask a manager" was off-screen | Fixed: the mount may shrink to `100vw - 2rem`, with a minimum of 17rem (needs a person) or 12rem (self-healing). Re-shot at 320, 360 and 540 |
| M2 | med | The help topic still said "Reconnects and a date", and that the cashier "is told" to ask | Fixed in `claim.md` |
| T3 | low | In the 320 drawer the icon sat alone on the first line | Fixed: the text is `flex: 1 1 0; min-inline-size: 0` |
| L1 | low | The metadata of `waiting` and `waiting_short` still said "a later time" | Fixed: the descriptions now say "another day" and point to the `_at` keys. Placeholders unchanged |
| L2 | low | The "is it today?" test repeats `httpx.FormatShortDateTime`'s | Accepted, with a comment tying the two together |
| L3 | low | No test covers the Settings notice `dir="auto"` or the CSS. The `shop_deleted_until` date is not isolated | Deferred to #7993 (still open) |
| T4 | low | RTL page with English fallback: the manager's button line aligns left | Accepted: only untranslated English on an RTL page |

## Verification

- TDD re-verified by the reviewer in a separate worktree. With the fix reverted, the new tests fail for the stated
  reasons (missing ask span, `dir`, FSI/PDI, "at"). Restored, they pass. The Tester's mutation runs (`isolate`
  unwrapped, "today" forced false) fail the tests too.
- `go build ./...` and `golangci-lint run ./internal/pages/...` (0 issues). `go vet ./internal/pages/` is clean.
  `go test ./internal/pages -run 'Heal|CloudAuth|Chip|TillsThis'` passes after the fixes.
- Guards: i18n, i18n-meta, rtl-logical-css, fixed-dates, help-topics, no-showmodal.
- Visual check: the real chip HTML rendered with the real `app.css` in Chromium. Cashier and manager, needs-person
  and waiting states. 1024x600, 540, 360 and 320; non-sale, sale and ☰ drawer contexts; LTR and RTL. I read the
  screenshots for plain 320 (LTR and RTL) and 540 after the fixes; the rest are measured (no overflow, no page
  scroll).
- Not checked: the real running app, real fa/ar/de strings, other themes, WebKit, kiosk surfaces. The full
  `internal/pages` package exceeds the sandbox's 10-minute `go test` limit, so CI runs it.

Pre-flight: help topic updated (`web/help/en/claim.md`); en.meta.json updated for 3 new and 2 changed keys;
docs-shots n/a (the chip is not in a help screenshot); `reference/` n/a (no contract change); README n/a.

Verdict: approve. The reviewer's "approve with fixes" is met after H1, M1, M2 and L1.
