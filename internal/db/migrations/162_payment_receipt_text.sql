-- 162_payment_receipt_text.sql — a payment plugin's approve answer may carry a
-- plain-text slip (`receipt_text`, at most 4096 characters, control characters
-- already stripped by core). It is stored with the payment and printed as a
-- block under the tender lines of the till receipt. NULL = the plugin sent
-- none; nothing prints. Provider-neutral: core knows the field, not who wrote it.
ALTER TABLE payments ADD COLUMN receipt_text TEXT;
