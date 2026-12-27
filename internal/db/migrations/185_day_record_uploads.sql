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
