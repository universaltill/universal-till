-- 164_sales_journal_uploads.sql: ADR-0276 (builds ADR-0255 class 6). The
-- till-side ledger of the sales journal a paid Shop-and-up shop keeps in the
-- cloud (POST /v1/stores/sales-journal). One row per sale id the cloud has
-- ACCEPTED (200): rev counts how often the sale's content changed since the
-- first send (a void, a re-attributed customer), content_hash is the sha256
-- of the exact row sent, source_fp is a cheap fingerprint of the sale's
-- mutable columns so the uploader finds changed sales in one query.
-- A row is written only after a 200, or with refused_at set when the cloud
-- refused that one row (it is not held then: it is sent again after a back-off
-- or when it changes); a 402/404/5xx or a dead network leaves it alone, so the
-- sales rows stay the queue and a till offline for a month back-fills in
-- chunks on reconnect. Only the main till uploads. Nothing here is money or
-- personal data. Frozen once merged (ADR-0100).
CREATE TABLE IF NOT EXISTS sales_journal_uploads (
    sale_id      TEXT PRIMARY KEY,
    rev          INTEGER NOT NULL,
    content_hash TEXT NOT NULL,
    source_fp    TEXT NOT NULL DEFAULT '',
    uploaded_at  TEXT NOT NULL,
    refused_at   TEXT
);
