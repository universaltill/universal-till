-- 179_allergen_declaration.sql — ut-docs#8365 (ADR-0269 §9): what an item, a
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
-- (173 to 178 belong to other changes.)
--
-- The three tables are in adminTables already (their sync_admin_version
-- triggers fire on any update). A replica that upgrades after its main till
-- has dropped the column so far and would skip the unchanged bundle, so it
-- forgets which bundle it holds and pulls once more.
ALTER TABLE items ADD COLUMN allergen_declaration TEXT;
ALTER TABLE item_variants ADD COLUMN allergen_declaration TEXT;
ALTER TABLE item_modifier_options ADD COLUMN allergen_declaration TEXT;
DELETE FROM settings WHERE key = 'sync.pull_version';

-- Review H-A: a renamed record may be another product, so a rename clears
-- its declaration on every path (till form, my., import, sync, plugin), here
-- in one place. A row written with its new name and a new value together
-- (a person who saw both, a replica copying its main till) keeps the value.
-- A renamed modifier group clears its options. Every clear is audited.
CREATE TRIGGER trg_allergens_item_renamed AFTER UPDATE OF name ON items
WHEN NEW.name IS NOT OLD.name AND OLD.allergen_declaration IS NOT NULL
     AND NEW.allergen_declaration IS OLD.allergen_declaration
BEGIN
    UPDATE items SET allergen_declaration = NULL WHERE id = NEW.id;
    INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at)
    VALUES (lower(hex(randomblob(16))), 'item', NEW.id, 'allergens_cleared',
            json_object('reason', 'renamed', 'was', json(OLD.allergen_declaration)), strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;
CREATE TRIGGER trg_allergens_variant_renamed AFTER UPDATE OF name ON item_variants
WHEN NEW.name IS NOT OLD.name AND OLD.allergen_declaration IS NOT NULL
     AND NEW.allergen_declaration IS OLD.allergen_declaration
BEGIN
    UPDATE item_variants SET allergen_declaration = NULL WHERE id = NEW.id;
    INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at)
    VALUES (lower(hex(randomblob(16))), 'variant', NEW.id, 'allergens_cleared',
            json_object('reason', 'renamed', 'was', json(OLD.allergen_declaration)), strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;
CREATE TRIGGER trg_allergens_option_renamed AFTER UPDATE OF name ON item_modifier_options
WHEN NEW.name IS NOT OLD.name AND OLD.allergen_declaration IS NOT NULL
     AND NEW.allergen_declaration IS OLD.allergen_declaration
BEGIN
    UPDATE item_modifier_options SET allergen_declaration = NULL WHERE id = NEW.id;
    INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at)
    VALUES (lower(hex(randomblob(16))), 'option', NEW.id, 'allergens_cleared',
            json_object('reason', 'renamed', 'was', json(OLD.allergen_declaration)), strftime('%Y-%m-%dT%H:%M:%SZ', 'now'));
END;
CREATE TRIGGER trg_allergens_group_renamed AFTER UPDATE OF name ON item_modifier_groups
WHEN NEW.name IS NOT OLD.name
BEGIN
    INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at)
    SELECT lower(hex(randomblob(16))), 'option', o.id, 'allergens_cleared',
           json_object('reason', 'group renamed', 'was', json(o.allergen_declaration)), strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
      FROM item_modifier_options o WHERE o.group_id = NEW.id AND o.allergen_declaration IS NOT NULL;
    UPDATE item_modifier_options SET allergen_declaration = NULL
     WHERE group_id = NEW.id AND allergen_declaration IS NOT NULL;
END;
