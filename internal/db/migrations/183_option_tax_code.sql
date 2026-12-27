-- 183_option_tax_code.sql — an optional tax code on a modifier option: a
-- drink made with another milk can be taxed at another rate.
--
--   * NULL = the option has no say: the line keeps the item's own tax code.
--     The default, and every row that exists today.
--   * else a tax_codes row. The reference blocks deleting a code that an
--     option still names (LAN sync then retires it in place, as for
--     items.tax_code_id), so a line never falls back to another rate unseen.
--
-- item_modifier_options is in adminTables already (its sync_admin_version
-- triggers fire on any update). A replica that upgrades after its main till
-- has dropped the column so far and would skip the unchanged bundle, so it
-- forgets which bundle it holds and pulls once more (as in 177).
ALTER TABLE item_modifier_options ADD COLUMN tax_code_id TEXT REFERENCES tax_codes (id);
DELETE FROM settings WHERE key = 'sync.pull_version';

-- When a person confirmed that a till which has been silent for long is no
-- longer used ('' = never): it then does not stand in the way of a tax code on
-- an option. Main till's own bookkeeping, like the rest of the table.
ALTER TABLE till_capabilities ADD COLUMN unused_at TEXT NOT NULL DEFAULT '';
