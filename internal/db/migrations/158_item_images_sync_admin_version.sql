-- 158_item_images_sync_admin_version.sql — owner 2026-12-13.
-- Item THUMBNAIL rows now travel in the admin sync bundle (the photo files
-- follow over /api/sync/assets). DumpAdmin's cache is keyed on
-- sync_admin_version.generation, so a photo added on the main till must bump
-- it, exactly like every other adminTables entry (023). The sell-screen
-- triggers on item_images (042) already exist and stay as they are, so a pull
-- that writes the row also refreshes the tile cache and the open sale screen.
CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_images_ins AFTER INSERT ON item_images
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_images_upd AFTER UPDATE ON item_images
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_item_images_del AFTER DELETE ON item_images
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;
