-- 141_gallery_file_state.sql — ut-docs#7101, ADR-0218 (image gallery on the till).
-- Which gallery picture files of THIS till are on disk. item_images (119) says
-- what a gallery IS (order, alt, path); this table says whether each extra
-- picture's file is downloaded yet, so the background fetcher can fill it in,
-- a disk budget can evict the least recently used one, and the viewer can show
-- "Downloading..." / "Not on this till yet" instead of a broken image.
-- Deliberately its own table with NO trigger: the item_images triggers
-- (042/047) bump sell_screen_version on ANY write, so a view's last_used_at
-- touch or a state flip kept there would refresh every open sell screen.
-- path is the picture's public path (item_images.path); the primary
-- (items/<id>/thumb.png) is never listed here, so it is never evicted.
-- Till-local download bookkeeping, never synced (nonAdminTables).
CREATE TABLE IF NOT EXISTS gallery_file_state (
    path         TEXT PRIMARY KEY,
    sha256       TEXT NOT NULL,
    bytes        INTEGER NOT NULL DEFAULT 0,
    state        TEXT NOT NULL CHECK (state IN ('pending','ready','evicted','failed')),
    attempts     INTEGER NOT NULL DEFAULT 0,
    last_used_at INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_gallery_file_state_state ON gallery_file_state (state, last_used_at);
