-- ut-docs#8925 (ADR-0044 amendment of 2026-12-27, Proposed): what the signer was
-- asked to sign, so that a sale it signed and the till did not store can be
-- cancelled with the same content. Empty on older rows: nobody cancels those.
ALTER TABLE fiscal_sign_journal ADD COLUMN ask_json TEXT NOT NULL DEFAULT '';
