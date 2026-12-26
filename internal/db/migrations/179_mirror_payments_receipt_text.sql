-- 179_mirror_payments_receipt_text.sql — ut-docs#8722, ADR-0276 Amendment
-- 2026-12-24, pos-lan-sales-mirror 1.3.0. The sales copy's twin of
-- payments.receipt_text (162): the card slip text the main till serves with a
-- copied payment, after its card-number guard. A promote copies it into
-- payments, so a reprint on the promoted till shows the slip. NULL = no slip
-- (none printed, withheld by the guard, or sent by a main till older than
-- 1.3.0). 178 is payments_archive.receipt_text.
ALTER TABLE mirror_payments ADD COLUMN receipt_text TEXT;
