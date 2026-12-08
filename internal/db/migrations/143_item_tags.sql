-- 143_item_tags.sql — ut-docs#7870 (ADR-0245): an item keeps its ONE
-- category and carries a set of free-text tags besides. The shop holds one
-- vocabulary (tags); item_tags records which item carries which tag.
--
-- New tables, not a column on items: migration 003's lesson (see
-- 025_modifier_group_links.sql's header) — PRAGMA foreign_keys is pinned ON
-- with no in-transaction toggle, so rebuilding a parent table like items
-- inside a migration transaction would cascade-delete its children. A link
-- table is additive and leaves items untouched.
--
--   * tags.tag_key is the tag's identity: catalogrules.TagKey(label), the
--     Unicode case fold of the normalised label, so "Summer" and "summer"
--     are one row and label keeps the first-written spelling. tags.id is
--     derived from tag_key (internal/data tagID), never random: a tag that
--     was dropped as unused and written again gets the same id on every
--     till, so a replica's upsert never meets a UNIQUE tag_key held by a
--     row with another id.
--   * item_tags.position is the attach order, which is the display order.
--   * The bounds (20 tags per item, 40 runes per tag, 500 tags per shop)
--     are enforced in internal/data, the only writer; they are not CHECK
--     constraints so a later decision can move them without a migration.
--
-- IF NOT EXISTS throughout, as 021/023/025: the fiscal signing-key tests
-- rewind the ledger and re-run every later migration against an
-- already-migrated file, so each statement must be re-appliable. Pinned by
-- internal/db's TestMigration143Idempotent.
CREATE TABLE IF NOT EXISTS tags (
    id         TEXT PRIMARY KEY,
    label      TEXT NOT NULL,
    tag_key    TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS item_tags (
    item_id  TEXT NOT NULL,
    tag_id   TEXT NOT NULL,
    position INTEGER NOT NULL,
    PRIMARY KEY (item_id, tag_id),
    FOREIGN KEY (item_id) REFERENCES items (id) ON DELETE CASCADE,
    FOREIGN KEY (tag_id)  REFERENCES tags (id)  ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_item_tags_tag ON item_tags (tag_id);

-- A tag lives only while an item carries it. internal/data sweeps after
-- its own tag writes, but an item is deleted in several places (item
-- delete, catalogue cleanup, demo removal: plain DELETE FROM items) and
-- each only cascades the item_tags rows away. Without this trigger the
-- tag row stayed: still offered by the type-ahead and still counted
-- against the shop's 500, until a shop that deletes tagged items hit
-- "vocabulary full" with almost no tag in use. A cascade delete fires it
-- too. Pinned by internal/data's TestItemTagsCascadeOnItemDelete.
CREATE TRIGGER IF NOT EXISTS trg_item_tags_drop_unused_tag AFTER DELETE ON item_tags
WHEN NOT EXISTS (SELECT 1 FROM item_tags WHERE tag_id = OLD.tag_id)
BEGIN
  DELETE FROM tags WHERE id = OLD.tag_id;
END;

-- Both tables join sync_admin_repo.go's adminTables (a replica mirrors the
-- main till's tags, ADR-0086), so each needs the three sync_admin_version
-- bump triggers every other entry got in 023 — that file's header: "a table
-- added to adminTables later needs its own three triggers in a NEW
-- migration". Pinned by TestSyncAdminVersion_EveryAdminTableHasTriggers.
CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_tags_ins AFTER INSERT ON tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_tags_upd AFTER UPDATE ON tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_tags_del AFTER DELETE ON tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_tags_ins AFTER INSERT ON item_tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_tags_upd AFTER UPDATE ON item_tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_tags_del AFTER DELETE ON item_tags
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

-- A tag added to or taken off an item is an edit of that ITEM for the
-- cloud-master upload (084_cloud_outbox.sql: same three gates, same one
-- open mark per row, as its item_barcodes triggers). A changed position
-- alone marks nothing: the order of an item's tags is not synced. Whether
-- the mark becomes an upload is internal/catalogpull's decision (it sends
-- tags only to a cloud that accepts the field).
CREATE TRIGGER IF NOT EXISTS trg_cloud_outbox_item_tags_ins AFTER INSERT ON item_tags
WHEN (SELECT value FROM settings WHERE key = 'entitlement.catalog_master') IN ('cloud', 'adopting')
 AND COALESCE((SELECT TRIM(value) FROM settings WHERE key = 'sync.primary_url'), '') = ''
 AND NOT EXISTS (SELECT 1 FROM cloud_outbox_suppress)
BEGIN
  INSERT INTO cloud_outbox (entity, local_id, created_at)
  SELECT 'item', NEW.item_id, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
  WHERE NOT EXISTS (SELECT 1 FROM cloud_outbox WHERE entity = 'item' AND local_id = NEW.item_id AND sealed_at IS NULL);
END;

CREATE TRIGGER IF NOT EXISTS trg_cloud_outbox_item_tags_del AFTER DELETE ON item_tags
WHEN (SELECT value FROM settings WHERE key = 'entitlement.catalog_master') IN ('cloud', 'adopting')
 AND COALESCE((SELECT TRIM(value) FROM settings WHERE key = 'sync.primary_url'), '') = ''
 AND NOT EXISTS (SELECT 1 FROM cloud_outbox_suppress)
BEGIN
  INSERT INTO cloud_outbox (entity, local_id, created_at)
  SELECT 'item', OLD.item_id, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
  WHERE NOT EXISTS (SELECT 1 FROM cloud_outbox WHERE entity = 'item' AND local_id = OLD.item_id AND sealed_at IS NULL);
END;
