-- 175_payments_archive_receipt_text.sql — ut-docs#8596. Migration 162 added
-- payments.receipt_text (a payment plugin's plain-text slip, printed under the
-- tender lines) but not its twin on payments_archive, so "reset transactions"
-- (ADR-0042: archive, not delete) dropped the slip and a restored card sale
-- reprinted without it. Same fix shape as every earlier payments ALTER
-- (masked_pan, tip_recipient, voucher_id, local_date). NULL = no slip.
-- Numbered 175: 173 and 174 are taken by a change merging beside this one.
ALTER TABLE payments_archive ADD COLUMN receipt_text TEXT;
