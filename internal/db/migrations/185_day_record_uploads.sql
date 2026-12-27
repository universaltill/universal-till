-- 185_day_record_uploads.sql: ut-docs#8977 (ADR-0296). Which package of till
-- and signature records (one per sales day) the cloud archive has accepted
-- from THIS till, so an unchanged day is never sent twice.
--
-- sales_count is how many sales the accepted package held: after a data
-- reset the same day would build smaller, and a smaller package is never
-- sent. A row is written only after the cloud answered 200. Nothing here is
-- money or personal data. Never synced to another till.
CREATE TABLE IF NOT EXISTS day_record_uploads (
    day            TEXT PRIMARY KEY,
    content_sha256 TEXT NOT NULL,
    sales_count    INTEGER NOT NULL,
    uploaded_at    TEXT NOT NULL
);

-- Which export files of the signing service the archive has accepted from THIS
-- till: one row per kind and signed day closing (fiscal_other_receipts).
-- newest_entry is the Unix time of the newest log entry stored so far,
-- whole_log says that the complete log of the device was stored. A row is
-- written only after every part was answered 200. Never synced.
CREATE TABLE IF NOT EXISTS fiscal_export_uploads (
    kind         TEXT NOT NULL CHECK (kind IN ('closing_export','device_export')),
    provider     TEXT NOT NULL,
    environment  TEXT NOT NULL,
    receipt_ref  TEXT NOT NULL,
    queue_id     TEXT NOT NULL DEFAULT '',
    whole_log    INTEGER NOT NULL DEFAULT 0,
    newest_entry INTEGER NOT NULL DEFAULT 0,
    uploaded_at  TEXT NOT NULL,
    PRIMARY KEY (kind, provider, environment, receipt_ref)
);
