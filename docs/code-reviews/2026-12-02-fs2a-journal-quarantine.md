# 2026-12-02 — FS-2a: widened LAN-sync journal quarantine and strike rule, shipped dark (ut-docs#7597)

Pre-flight: ADR-0065 amendment 2026-12-02 and contract row 1.14.1 (ut-docs, same card); migration 141; four `en.json` keys with `en.meta.json` metadata (English only, other languages via Weblate); no `web/help/` change while the switch is dark (revisit with FS-2b or when the owner enables it); README unchanged; no ut-cloud change (no mirrored struct touched, the switch is not a typed-registry key).

## Decision: ships dark, enabling is the owner's

The per-till setting `sync.journal_quarantine_widened.enabled` is OFF by default. OFF is today's behaviour: same 422s, no new table writes, no Problem. **Turning it on in any real shop is the shop owner's decision**; this card does not take it and no pipeline step flips it.

## Change

- `pos.ErrInvalidSaleInput`: every pure-input refusal in `CompleteSale` before its transaction opens is wrapped (message text unchanged, `errors.Is` works). Stock, receipt allocation and database errors are never wrapped; `ErrVoucherOvertender` and `ErrDuplicateVoucherPayment` keep their own classification.
- `applyJournal` (switch ON only): currency mismatch, unreadable `created_at` and `ErrInvalidSaleInput` quarantine that one entry and the batch continues. Any other non-transient error is counted per sale id in `sync_journal_failures` (written after `CompleteSale` has rolled back, never inside its transaction) and quarantined as `repeated failure on replay` once it has failed 10 times over at least an hour. Empty `id`/`receipt_no`/`sale_type` stays a whole-batch 422.
- A currency-mismatch sale is never converted; it is kept for a human.
- Keyed Problem `sync.journal_entry_failing` opens on the first counted failure and resolves when no failure row is left, or on the next request once the switch is off.
- `sync_journal_failures` rows go with their till (`TillsRepo.DeleteTill`) and are pruned 30 days after their last failure; housekeeping gets a retention row only (it never touches the database).

## Not in this card

FS-2b (manager "Try again" on a quarantined entry), currency conversion, replica changes, any settings UI for the switch.
