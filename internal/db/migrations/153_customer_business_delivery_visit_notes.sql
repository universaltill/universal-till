-- 151_customer_business_delivery_visit_notes.sql -- customer invoice/business
-- info, delivery info and a note per visit (ut-docs#8120, slice 3; sync-ready
-- per ADR-0255 for paid shops).
--
-- Business and delivery data are plain customer data (a VAT number is public
-- business information, not a secret). The new columns ride on the customers
-- row, which already has updated_at/rev/sync_state (migration 150).
-- customer_visit_notes: one free-text note a staff member wrote about a visit.
-- sale_id names the sale the note belongs to (no FK: the sale may have moved to
-- sales_archive); NULL is a note about a visit with no sale (a call, a
-- delivery). id is a UUID and rev/updated_at/sync_state make each row ready for
-- a cloud copy. Erasing the customer deletes its notes.
ALTER TABLE customers ADD COLUMN company_name          TEXT;
ALTER TABLE customers ADD COLUMN vat_number            TEXT;
ALTER TABLE customers ADD COLUMN billing_address       TEXT;
ALTER TABLE customers ADD COLUMN delivery_address      TEXT;
ALTER TABLE customers ADD COLUMN delivery_phone        TEXT;
ALTER TABLE customers ADD COLUMN delivery_instructions TEXT;

CREATE TABLE IF NOT EXISTS customer_visit_notes (
    id          TEXT PRIMARY KEY,
    customer_id TEXT NOT NULL REFERENCES customers (id) ON DELETE CASCADE,
    sale_id     TEXT,
    note        TEXT NOT NULL,
    author_name TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    rev         INTEGER NOT NULL DEFAULT 1,
    sync_state  TEXT NOT NULL DEFAULT 'local'
);
CREATE INDEX IF NOT EXISTS idx_customer_visit_notes_customer ON customer_visit_notes (customer_id, created_at);

-- Additional tills mirror the notes with their customer (read-only there).
CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_visit_notes_ins AFTER INSERT ON customer_visit_notes
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_visit_notes_upd AFTER UPDATE ON customer_visit_notes
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_visit_notes_del AFTER DELETE ON customer_visit_notes
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;
