-- 175_allergen_declaration.sql — ut-docs#8365 (ADR-0269 §9): what an item, a
-- variant or a modifier option contains, as a person declared it.
--
--   * NULL = NOT DECLARED: the default, for every row that exists today too.
--   * else one JSON object {"allergens":[..],"may_contain":[..],"dietary":[..]};
--     "allergens":[] = a person declared none of the list.
--
-- One column, not three, on purpose: it is food safety, and the generic row
-- copies (LAN sync, backup, re-import) then move the whole declaration or
-- none of it. Only internal/data's AllergenRepo reads and writes it; it reads
-- a damaged value as not declared. ADD COLUMN re-runs safely (ut-docs#1412).
-- (173 and 174 belong to another change.)
--
-- The three tables are in adminTables already (their sync_admin_version
-- triggers fire on any update). A replica that upgrades after its main till
-- has dropped the column so far and would skip the unchanged bundle, so it
-- forgets which bundle it holds and pulls once more.
ALTER TABLE items ADD COLUMN allergen_declaration TEXT;
ALTER TABLE item_variants ADD COLUMN allergen_declaration TEXT;
ALTER TABLE item_modifier_options ADD COLUMN allergen_declaration TEXT;
DELETE FROM settings WHERE key = 'sync.pull_version';
