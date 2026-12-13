# UX: ut-docs#7047 refund screen banner (pre-Dev review)

Surfaces: kiosk/windowed till touchscreen (1024x600 floor, nav rail + status bar eat ~100px height), phone 390px (staff phone/tablet
browser). Not customer-facing. Cashier and manager.

## Decisions
1. **Wording: too long and jargon-led. Replace the architect's 2 keys** (one bold lead + one action sentence; no "return is not
   recorded", no "provider" in the cashier line). Cashier reads ~15 words and knows the action: stop.
   - `refund.notice.open_refund_sent` — lead (`<strong>`, own key `refund.notice.open_refund_sent_title`): "This sale was already refunded to the customer."
     body: "Do not refund it again. Ask a manager to check it: Settings → Payments → Payments needing attention."
   - `refund.notice.open_refund_unconfirmed` — lead (`..._unconfirmed_title`): "An earlier refund of this sale is not confirmed."
     body: "The customer may already have been paid back. Do not refund it again. Ask a manager to check it: Settings → Payments → Payments needing attention."
   - Two keys per variant (title + text) so the lead can be bold without HTML in a translation string. Meta: `review: standard`, `max_length` 60 / 200.
   - Drop "a new refund of this sale is refused" from the banner (cashier-actionable fact is "ask a manager"); the refusal is explained by the 409 text.
2. **Placement: keep directly under `.page-head`, above `.card`, before the 7692 notice slot** (only one of the two can show; both never
   render together because warned/captured give no OpenNotice). It is the first thing under the title: visible without scrolling at 1024x600
   and 390px (est. 2 lines at 1024, 5 lines at 390 with the shortened text; the table starts below the fold on 390 which is intended, the
   cashier must read it before the table). Do NOT make it sticky (would eat the 600px height).
3. **Severity/colour:** `pos-notice error` (danger tint) is right: money may have moved twice. Meaning carried by the ⚠ glyph + bold lead,
   not colour alone. Keep `aria-hidden` on the glyph. `role="status"` is right (static on load; `alert` would interrupt on every reload);
   keep `data-persist` (never auto-expires). Add `data-testid` as architect. No dismiss button (it is page state).
4. **Layout:** use `display:block` text in `.notice-text`; lead on its own line (`<strong class="notice-lead">` + `<br>`-free: make `.notice-lead{display:block}`
   in existing app.css, logical props only; or inline `style="display:block"` on the strong to avoid new CSS and the RTL guard). German is ~30% longer: must not clip (`overflow-wrap:anywhere` already on `.notice-text`).
5. **Refund button stays enabled** (agree with architect): disabling would hide the reason and make the same-key retry (the legitimate
   "ask the provider again" for asked/unknown) impossible, and the server is the authority. But see 6.
6. **PROBLEM: the 409 the cashier then sees contradicts the banner.** `refund.error.other_refund_open` says "Open the refund screen for this
   sale again and repeat the same refund to settle it" — for a warned/captured leg that is exactly what the banner says not to do, and that
   repeat is refused too (`already_sent` / `restart_unconfirmed`). Required change in this card (small, same keys area, English only):
   handler picks the message by the open leg state: warned/captured -> reuse `refund.error.already_sent` / `restart_unconfirmed`-style text
   ("Do not refund it again... ask a manager ...") and keep `other_refund_open` only when the open leg is asked/unknown (where repeating IS the fix).
   If the Architect/Dev judge that a server logic change, record it as a follow-up card instead and, minimum for this card, reword `other_refund_open`
   to: "Another refund of this sale is not settled yet, so the customer may already have been paid back. Nothing was refunded now. If this screen shows a warning, do not refund again: ask a manager to check Settings → Payments → Payments needing attention. Otherwise open the refund screen again and repeat the same refund." (placeholder change on existing key not needed: no placeholders; text edit of an existing key is allowed.)
   Also verify how the error is shown: it must appear as the form's own error (`data-own-error`), non-modal, long text readable at 390px.
7. **Role-specific pointer:** cashier sees "Ask a manager to check it", manager sees the same text; no link in this card (a link for managers = follow-up card; not widening).
8. **Help** (adopt architect text with the new wording): sell.md step 6 — say "the refund screen shows a red warning at the top: 'This sale was already refunded to the customer' or 'An earlier refund of this sale is not confirmed'. Do not refund again; ask a manager..." and mention the refusal message. The existing step-6 paragraph is one enormous wall of text: do not add more to it; add the banner sentence as a new short step 6a/sub-bullet (guard-help-topics only checks routes/ids). payments.md item 6: as architect, plus the same banner title in quotes so staff can match what they see.
9. **Empty/error states:** read error -> no banner (acceptable; POST still refuses with the 409 text from 6). No keyboard/focus change: banner is non-interactive, does not take focus, no input, so no OSK issue.

## §7 gate checklist for the Tester (real driven run, screenshots LOOKED AT)
Seed: card sale with a card refund leg in each of: warned/refund_no_return, captured, warned/till_restarted, asked, unknown, settled; one other sale S1 vs S10.
- [ ] Surfaces named in handoff: till touchscreen, phone; windowed mode AND `UT_KIOSK` body.kiosk both checked.
- [ ] Screenshot of the refund page at 1024x600 for "sent" and "unconfirmed": banner fully visible with title bar and nav rail, no scrolling needed to read it, no clipping/overlap with page-head or the Back button.
- [ ] Screenshot at 390px (and 360px): banner wraps cleanly, no horizontal scroll, ⚠ glyph aligned, lead on its own line.
- [ ] German pack (de) rendering (or a 40% longer pseudo string): no clip at 390px; Persian (RTL): banner mirrors, ⚠ on the start side, no left/right CSS added.
- [ ] No banner for asked/unknown (prefill notice only), settled, no leg, other sale S10 vs S1.
- [ ] Tap Refund with the banner showing (as manager and as cashier with PIN flow): 409 message appears inline, non-modal, readable at 390px, text does NOT tell the cashier to repeat the refund for warned/captured (item 6); provider stub not called; no new refund row.
- [ ] Refund button not disabled; status bar, lock and exit stay reachable (no showModal, no `<dialog`, no `confirm(`).
- [ ] Touch: page still scrolls by finger drag over the banner and the table (emulated is OK but SAY "emulated, no real touch hardware" unless run on the Pi).
- [ ] No input gets focus on load, no OSK/OS keyboard opens; existing qty fields unchanged.
- [ ] Focus ring/touch targets unchanged (no new interactive element); screen reader: banner announced as status text, glyph hidden.
- [ ] Banner survives reload and does not auto-dismiss (data-persist); `.hide` fade does not apply.
- [ ] Help topic renders: sell step wording matches the banner text exactly.
- [ ] Not verifiable here (state in handoff): real Pi touch hardware, screen reader run.
