-- 150_customers_hand_entry.sql -- add, edit and remove a customer by hand
-- (ut-docs#8120, slice 1; sync-ready per ADR-0255 for paid shops).
--
-- marketing_consent is stored UNTICKED always: never implied, never set by an
-- import or a default. updated_at is the edit-conflict token (set in Go, not by
-- trigger, so the phone_e164 trigger's UPDATE never loops); NULL on legacy rows.
-- source: 'manual' | 'sale_screen' | 'import' | NULL (legacy). rev and sync_state
-- make the row ready for a cloud copy on a paid plan (the id is already a UUID):
-- rev is bumped by the writer on every change, sync_state is 'local' until a
-- later class switch turns the upload on.
ALTER TABLE customers ADD COLUMN marketing_consent    INTEGER NOT NULL DEFAULT 0 CHECK (marketing_consent IN (0,1));
ALTER TABLE customers ADD COLUMN marketing_consent_at TEXT;
ALTER TABLE customers ADD COLUMN updated_at           TEXT;
ALTER TABLE customers ADD COLUMN source               TEXT;
ALTER TABLE customers ADD COLUMN rev                  INTEGER NOT NULL DEFAULT 1;
ALTER TABLE customers ADD COLUMN sync_state           TEXT NOT NULL DEFAULT 'local';
