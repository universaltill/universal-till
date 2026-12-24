-- 177_directive_results_data.sql — ut-docs#7436 (shop-config-v1 4.5): the
-- result's data block (JSON, no values) of a plugin action, stored so a
-- re-delivery re-posts it. A row with status 'running' is the in-flight
-- marker: the plugin was asked and no result is known yet.
ALTER TABLE directive_results ADD COLUMN data TEXT NOT NULL DEFAULT '';
