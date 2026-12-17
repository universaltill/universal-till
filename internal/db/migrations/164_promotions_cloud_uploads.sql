-- 164_promotions_cloud_uploads.sql: ADR-0273 (builds ADR-0255 class 3b). The
-- till-side ledger of the promotions a paid shop keeps in the cloud
-- (POST /v1/stores/promotions). One row per promo code the cloud has
-- ACCEPTED: rev counts how often the promotion's content changed since the
-- first send, content_hash is the sha256 of the row sent. A promotion is
-- never hard-deleted on the till (it is deactivated), so no tombstones.
-- Written only after a 200: an offline till keeps the promotions pending and
-- the next tick sends what changed. Main-till bookkeeping, never synced to
-- other tills; no personal data. Frozen once merged (ADR-0100).
CREATE TABLE IF NOT EXISTS promotions_cloud_uploads (
    code         TEXT PRIMARY KEY,
    rev          INTEGER NOT NULL,
    content_hash TEXT NOT NULL,
    uploaded_at  TEXT NOT NULL
);
