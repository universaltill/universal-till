-- 148_unsigned_sales_export.sql — owner decision 2026-12-11: an export of the
-- sales that completed UNSIGNED because the signer was unreachable or switched
-- off, and an optional, destination-agnostic send of the same list.
--
-- Nothing here signs a sale or changes a stored sale (ADR-0056): the sale's own
-- unsigned_fiscal_signing audit row stays its permanent record. These tables
-- only remember (a) when each signing outage started and ended, and (b) which
-- unsigned sales were exported or sent already. Till-local; never synced.
--
-- fiscal_signing_outages: one row per outage (the breaker opening, or the owner
-- switching signing off). ended_at is NULL while it lasts. unsigned_count is
-- written when the outage closes (the open one is counted live).
CREATE TABLE IF NOT EXISTS fiscal_signing_outages (
    id             TEXT PRIMARY KEY,
    started_at     TEXT NOT NULL,
    ended_at       TEXT,
    reason         TEXT NOT NULL,
    unsigned_count INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_fiscal_signing_outages_started ON fiscal_signing_outages (started_at);

-- unsigned_sales_dispatch: per-sale export/send bookkeeping, created lazily on
-- the first export or the first queueing. batch_id is the idempotency key of the
-- batch the sale travels in; sent_at is set only after a 2xx answer.
CREATE TABLE IF NOT EXISTS unsigned_sales_dispatch (
    sale_id          TEXT PRIMARY KEY,
    exported_at      TEXT,
    queued_at        TEXT,
    batch_id         TEXT,
    attempts         INTEGER NOT NULL DEFAULT 0,
    next_attempt_at  TEXT,
    last_error_code  TEXT,
    sent_at          TEXT
);
CREATE INDEX IF NOT EXISTS idx_unsigned_sales_dispatch_pending ON unsigned_sales_dispatch (sent_at, next_attempt_at);
