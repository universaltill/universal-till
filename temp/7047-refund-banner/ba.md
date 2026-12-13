# BA: ut-docs#7047 refund screen banner for an open refund leg

## 1. Current state (verified in code, HEAD 91c6b35)
- Server half is DONE (universal-till#2768, ADR-0136 D9.8): `POST /api/refund` (`internal/pages/refund_page.go` ~L1193)
  calls `PaymentLegJournalRepo.OpenRefundLegs(sale)` (newest row per `refund:<sale>:` key in asked/captured/unknown/warned)
  and answers 409 `refund.error.other_refund_open` for a different key. Same key: captured -> `refund.error.already_sent`,
  warned/till_restarted -> `refund.error.restart_unconfirmed`, warned/refund_no_return -> refused before the provider
  (`TestRefund_RetryAfterWarned_RefusedBeforeProvider`, `TestRefund_RetryWhileCaptured_RefusedBeforeProvider`). Cash too.
- So the card's "ask a manager first / UT.confirm, or refuse" is already answered: it is REFUSED, no override.
  Decision: no confirm, no manager override (a UT.confirm would let a cashier double-pay; ADR-0136 D9.8 says refuse).
- GET refund screen (`refund_page.go` ~L716-740) already reads the open leg (keeps its attempt id). For asked/unknown it pre-fills and
  shows `refund.notice.open_refund_prefilled|unmatched` (`web/ui/pages/refund.html` L25-32, `pos-notice info`, `data-persist`).
  For warned/captured it deliberately shows NO notice (`TestRefundPage_WarnedOrCapturedLegGetsNoPrefillNoNotice_7692`).
  THAT is the remaining gap: the form looks normal, the cashier only learns on submit.
- Journal list already has a "pending" chip (`journal.refund_status.pending`, `PendingRefundSales`: unknown|warned).
  Existing keys to reuse/align wording: `refund.error.refunded_not_recorded`, `refund.error.already_sent`, `pay.attention.title`.
- Payments needing attention (Settings -> Payments, manager only) lists warned legs; "Refunded, no return recorded" = warned + reason `refund_no_return`.

## 2. Requirements
R1. On `GET /refund/{receipt}`, when `OpenRefundLegs` returns a leg in state **warned** or **captured**, render a static
    status banner (`pos-notice`, `role="status"`, `data-persist`, never `showModal`/`confirm`) above the form.
    - warned + `refund_no_return`, or captured (provider has sent the money; return not recorded): text says the money was
      already sent back to the customer, do not refund again, a manager checks Settings -> Payments -> Payments needing attention.
    - warned + any other reason (e.g. `till_restarted`): text says the earlier refund is unconfirmed, do not refund again, same pointer.
    - resolved/settled legs: no banner. asked/unknown: unchanged (prefill notice).
R2. Banner keys are new English keys in `web/locales/en.json` + `web/i18n-meta/en.meta.json` (description, review: standard,
    placeholders); `{{ T }}` only; Settings path wording as in existing `refund.error.*` keys. No other locale edits (Weblate).
    No compliance claims, no competitor naming.
R3. Cashier vs manager: the banner shows to every role able to open the screen; the pointer text names the page without a link
    for cashiers (the page is manager-only); managers get the same text (a link is optional, Architect/UX decide).
R4. Submit is NOT disabled by the banner (server refusal stays the single authority; offline-first, no network call, local DB read only).
    Fail soft: an `OpenRefundLegs` error renders no banner (POST still fails closed).
R5. Multiple open legs: one banner, driven by the oldest leg with a banner-worthy state (same pick as the attempt id).
R6. Help: update `web/help/en/sell.md` (topic `sell`, claims `/refund/{receipt}`, step 6 refund paragraph) to describe the banner and say
    the screen refuses a new refund until a manager settles the leg under Payments needing attention; `web/help/en/payments.md`
    "Payments needing attention" row for "Refunded, no return recorded" cross-refers to the banner. Screenshot via `make docs-shots`
    only if the refund screen shot set shows this state (otherwise none). Translated help (de/fa/tr) not required in the code PR.
R7. Review record in `docs/code-reviews/<date>-7047-refund-open-leg-banner.md`; README unchanged unless stale.

## 3. Acceptance criteria (testable, in `internal/pages`, extend `refund_prefill_test.go` / `refund_leg_journal_test.go` rigs)
AC1. Sale with a warned/refund_no_return refund leg: GET refund page contains the banner test id (e.g. `refund-open-sent`) and the
     already-sent text; it contains no `<dialog`/`showModal`/`confirm(` addition.
AC2. Captured leg: same banner. Warned/till_restarted: the "unconfirmed" variant, not the "sent back" one.
AC3. Settled, resolved, asked and unknown legs: no new banner (asked/unknown still show only the 7692 prefill notice).
AC4. Sale with no refund leg, and a different sale with an open leg (`refund:S1:` vs `refund:S10:`): no banner.
AC5. With the banner shown, POST of a new electronic refund and of a repeat of the same key are both refused 409 before the provider
     is called (provider stub call count 0) and no refund row is written (regression pin of shipped behaviour; reuse existing tests).
AC6. Banner as cashier (no refund permission) and as manager both render; forms still carry the stable `refund_attempt_id` (att-A kept).
AC7. i18n/meta guards pass (`scripts/ci/guard-i18n.sh`, `guard-i18n-meta.sh`); help guards pass (`guard-help-topics.sh`);
     `TestUTConfirm_*`/no-showmodal guards unaffected.
AC8. Existing test `TestRefundPage_WarnedOrCapturedLegGetsNoPrefillNoNotice_7692` is updated: still no prefill and no *prefill* notice,
     but the new banner is expected.

## 4. Non-goals
- Any confirm/manager override of a second refund (refused by D9.8; changing needs a superseding ADR).
- Resolving the leg from the refund screen (stays in Payments needing attention). Journal chip changes. New server refusal logic.

## 5. Notes
- No ADR needed (UI over shipped D9.8). UX phase picks icon/wording/link. No dependencies open (#7104 Done).
