-- 175_directive_results_data.sql — ut-docs#7436 (shop-config-v1 4.5): the
-- result's data block (JSON, no values) of a plugin action, stored so a
-- re-delivery re-posts it. A row with status 'running' is the in-flight
-- marker: the plugin was asked and no result is known yet.
ALTER TABLE directive_results ADD COLUMN data TEXT NOT NULL DEFAULT '';

-- ut-docs#7436 review round 5: a random id per plugin install, made at install
-- (data.PluginRepo), kept by an update, gone with the row at uninstall. The
-- check-in's plugin_list carries it, so the cloud tells a reinstall from a
-- save. A plugin installed before this gets one now (first start after the
-- update); the cloud takes the first id it sees for a known till and plugin
-- as no reinstall.
ALTER TABLE plugins ADD COLUMN install_id TEXT NOT NULL DEFAULT '';
UPDATE plugins SET install_id = lower(hex(randomblob(16))) WHERE install_id = '';
