-- 159_item_photo_outbox.sql — owner 2026-12-13.
-- A photo taken on an additional till is sent to the main till (POST
-- /api/sync/item-photo) so the main stores it and every till gets it back
-- through the item_images row (admin bundle) and the asset ledger. Until the
-- main has it (offline, or not yet pushed) the photo waits here. Till-local
-- bookkeeping: never synced, travels in a full backup only.
-- png is the already-prepared thumbnail (imaging.PrepareThumb), a few hundred
-- KiB at most; created_at is the version token a delivered row is deleted by,
-- so a newer photo queued meanwhile is never dropped.
CREATE TABLE IF NOT EXISTS item_photo_outbox (
    item_id    TEXT PRIMARY KEY,
    png        BLOB NOT NULL,
    created_at TEXT NOT NULL,
    attempts   INTEGER NOT NULL DEFAULT 0,
    FOREIGN KEY (item_id) REFERENCES items (id) ON DELETE CASCADE
);
