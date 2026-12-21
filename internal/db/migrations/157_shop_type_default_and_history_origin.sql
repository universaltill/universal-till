-- 155_shop_type_default_and_history_origin.sql -- the till's cache of the
-- shop-type defaults, and where each history row's value came from
-- (ADR-0254 decisions 1, 12 and 17, ut-docs#8122; owner order 2026-12-12).
--
-- shop_type_default is a cache, never a source of truth: the code-embedded
-- templates are the offline fallback (seeded at boot with version 0, never over
-- a row that is already there), the cloud's version overwrites a row when a
-- newer one is fetched (version > 0). Resolution: the shop's own override, else
-- this cache, else the code seed. Per till (each till fetches its own copy), so
-- it is not part of the LAN admin bundle.
CREATE TABLE IF NOT EXISTS shop_type_default (
    shop_type   TEXT    NOT NULL,
    setting_key TEXT    NOT NULL,
    value       TEXT    NOT NULL,
    version     INTEGER NOT NULL DEFAULT 0,
    updated_at  TEXT    NOT NULL,
    PRIMARY KEY (shop_type, setting_key)
);

-- origin: where the new value came from: default (a shop type default or a
-- reset to it), shop (the shop's own edit or an undo of one), cloud (a
-- remote change), admin (changed by Universal Till staff in the admin).
ALTER TABLE setting_change_log ADD COLUMN origin TEXT NOT NULL DEFAULT 'shop';
UPDATE setting_change_log SET origin = 'default' WHERE source IN ('shop_type_apply', 'reset', 'template_version', 'migration');
UPDATE setting_change_log SET origin = 'cloud' WHERE source = 'remote';
