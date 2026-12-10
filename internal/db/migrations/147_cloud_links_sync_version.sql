-- 147_cloud_links_sync_version.sql — ut-docs#7183 (ADR-0162 §4 amendment
-- 2026-12-10): replicas mirror the main till's cloud_links read-only over
-- GET /api/sync/cloud-links. This one-row counter is that bundle's cheap
-- change marker (the pattern of sync_admin_version, migration 022): the
-- triggers bump it when a link is added, removed, or changes a column
-- that travels (local_id, version, base). gen and echo_version are per-till
-- and never bump it, so a resync touch or an upload echo moves nothing.
-- 082's header ("never LAN-synced") is superseded by this file.
CREATE TABLE IF NOT EXISTS cloud_links_sync_version (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    generation INTEGER NOT NULL
);
INSERT OR IGNORE INTO cloud_links_sync_version (id, generation) VALUES (1, 0);

CREATE TRIGGER IF NOT EXISTS trg_cloud_links_sync_version_ins AFTER INSERT ON cloud_links
BEGIN
  UPDATE cloud_links_sync_version SET generation = generation + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_cloud_links_sync_version_upd
AFTER UPDATE OF local_id, version, base ON cloud_links
WHEN OLD.local_id IS NOT NEW.local_id OR OLD.version IS NOT NEW.version OR OLD.base IS NOT NEW.base
BEGIN
  UPDATE cloud_links_sync_version SET generation = generation + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_cloud_links_sync_version_del AFTER DELETE ON cloud_links
BEGIN
  UPDATE cloud_links_sync_version SET generation = generation + 1 WHERE id = 1;
END;
