-- Demo catalogue removal (ut-docs#539). Requires demo_ids.sql to have run
-- first on the same connection (it creates the temp demo_seed_* ID tables).
-- Executed verbatim by DemoSeedRepo.RemoveDemoCatalogue (until the
-- ADR-0074 migration squash, ut-docs#1425, this was also shared verbatim
-- by migration 036_demo_seed_opt_in.sql, now deleted).
--
-- "Untouched" safety rule: a demo item may only be deleted when it is still
-- flagged is_sample_data = 1 AND still PRISTINE — its sku/name/base_price
-- still match the values it was seeded with (ut-docs#566: a shop that
-- renamed/repriced a demo item before ever selling or stock-adjusting it
-- has already made it real, and trading history alone missed that) — AND
-- nothing in sale_lines or stock_movements references it, LIVE OR ARCHIVED —
-- directly or through one of its variants (sale_lines and stock_movements
-- have no ON DELETE CASCADE, so deleting a sold/adjusted item would either
-- fail the FK or orphan real trading history; the *_archive twins carry no
-- FK to items at all, so deleting the item there would silently orphan the
-- archived reference instead of failing loudly) — AND no HELD (parked) sale
-- references it either, the same signal remove_demo_customers_promos.sql
-- already checks for demo customers (ut-docs#633): a held_sales row is an
-- in-progress basket that hasn't reached sale_lines/stock_movements yet, but
-- still FK-fails on tender if the item (or variant) it was parked against no
-- longer exists. A demo category/brand goes only when, after the item pass,
-- no remaining row (demo or operator-created) still references it.
--
-- The *_archive clauses (ut-docs#640) close the same gap
-- ErrArchiveReferencesRemoved documents (internal/data/reset_archive_repo.go):
-- right after a reset-transactions run, the live sale_lines/stock_movements
-- tables are empty, so the live-only clauses above see nothing — the real
-- references sit in sale_lines_archive/stock_movements_archive instead.
-- Without this, "Remove sample data" could delete a demo item a still-
-- restorable archive batch depends on, and a later RestoreResetBatch would
-- then hit a live FK it can no longer satisfy.
DROP TABLE IF EXISTS temp.demo_seed_removable;
CREATE TEMP TABLE demo_seed_removable AS
SELECT i.id FROM items i
JOIN demo_seed_items d ON d.id = i.id
WHERE i.is_sample_data = 1
  AND i.sku IS d.sku
  AND i.name = d.name
  AND i.base_price = d.base_price
  AND NOT EXISTS (SELECT 1 FROM sale_lines sl WHERE sl.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM sale_lines sl
                  JOIN item_variants v ON v.id = sl.variant_id
                  WHERE v.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM stock_movements sm WHERE sm.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM stock_movements sm
                  JOIN item_variants v ON v.id = sm.variant_id
                  WHERE v.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM sale_lines_archive sl WHERE sl.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM sale_lines_archive sl
                  JOIN item_variants v ON v.id = sl.variant_id
                  WHERE v.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM stock_movements_archive sm WHERE sm.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM stock_movements_archive sm
                  JOIN item_variants v ON v.id = sm.variant_id
                  WHERE v.item_id = i.id)
  -- age_verifications (ut-docs#3340 review): a demo item an ID check was
  -- recorded against (typically REFUSED, so it never reached sale_lines/
  -- stock_movements) still has an item_id FK row there with no ON DELETE
  -- action — deleting it would fail the FK and roll back the whole removal.
  -- The _archive clause is the same reset-archive reasoning as above.
  AND NOT EXISTS (SELECT 1 FROM age_verifications av WHERE av.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM age_verifications_archive av WHERE av.item_id = i.id)
  -- shrinkage_events (ut-docs#3394): a demo item that was only ever
  -- voided/comped/wasted has an item_id FK row there (no ON DELETE action)
  -- but no sale_lines/stock_movements — same FK-rollback failure as above.
  -- The _archive clause: reset-transactions archives shrinkage_events
  -- since ut-docs#3452 — same reset-archive reasoning as above.
  AND NOT EXISTS (SELECT 1 FROM shrinkage_events se WHERE se.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM shrinkage_events_archive se WHERE se.item_id = i.id)
  AND NOT EXISTS (SELECT 1 FROM held_sales h
                  WHERE h.payload LIKE '%"item_id":"' || i.id || '"%')
  AND NOT EXISTS (SELECT 1 FROM held_sales h
                  JOIN item_variants v ON v.item_id = i.id
                  WHERE h.payload LIKE '%"variant_id":"' || v.id || '"%')
  -- held_sales_archive (ut-docs#640 review follow-up): a held sale parked
  -- against a demo item, then swept into the archive by a reset before
  -- ever being tendered, is worse than the sale_lines/stock_movements gap
  -- above — held_sales_archive.payload carries no FK at all, so deleting
  -- the item here would let RestoreResetBatch succeed silently, and the
  -- shop owner would only discover the break as a raw "FOREIGN KEY
  -- constraint failed" the moment they try to tender the restored basket.
  AND NOT EXISTS (SELECT 1 FROM held_sales_archive h
                  WHERE h.payload LIKE '%"item_id":"' || i.id || '"%')
  AND NOT EXISTS (SELECT 1 FROM held_sales_archive h
                  JOIN item_variants v ON v.item_id = i.id
                  WHERE h.payload LIKE '%"variant_id":"' || v.id || '"%');

-- inventory and price_history reference items/variants WITHOUT cascade, so
-- clear them explicitly (variant rows first, via the parent item).
DELETE FROM inventory
 WHERE item_id IN (SELECT id FROM demo_seed_removable)
    OR variant_id IN (SELECT v.id FROM item_variants v
                      WHERE v.item_id IN (SELECT id FROM demo_seed_removable));
DELETE FROM price_history
 WHERE item_id IN (SELECT id FROM demo_seed_removable)
    OR variant_id IN (SELECT v.id FROM item_variants v
                      WHERE v.item_id IN (SELECT id FROM demo_seed_removable));

-- Modifier groups are shop-wide (ADR-0101, migration 034): the item delete
-- below cascades only the demo items' own item_modifier_group_links and
-- item_modifier_group_opt_outs rows. A group a demo item used is never
-- deleted with it — it stays, unassigned if that was its only item.

-- The item delete cascades to item_barcodes, item_images, item_variants
-- (-> variant_barcodes), shortcut_buttons, related_items, item_modifiers
-- (+ item_modifier_group_links) and item_station_routes (all declared ON
-- DELETE CASCADE).
DELETE FROM items WHERE id IN (SELECT id FROM demo_seed_removable);

-- Categories: children before parents (self-referencing parent_id FK has no
-- cascade and single-statement delete order is unspecified). A category
-- survives if any remaining item still uses it, or if any remaining
-- category — including an operator-created one — still nests under it.
DELETE FROM categories
 WHERE id IN (SELECT id FROM demo_seed_categories)
   AND parent_id IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM items i WHERE i.category_id = categories.id)
   AND NOT EXISTS (SELECT 1 FROM categories c WHERE c.parent_id = categories.id);
DELETE FROM categories
 WHERE id IN (SELECT id FROM demo_seed_categories)
   AND parent_id IS NULL
   AND NOT EXISTS (SELECT 1 FROM items i WHERE i.category_id = categories.id)
   AND NOT EXISTS (SELECT 1 FROM categories c WHERE c.parent_id = categories.id);

DELETE FROM brands
 WHERE id IN (SELECT id FROM demo_seed_brands)
   AND NOT EXISTS (SELECT 1 FROM items i WHERE i.brand_id = brands.id);

-- The demo tax code (ut-docs#167) goes only when no remaining item — a
-- kept demo item or an operator's own — uses it (items.tax_code_id is a
-- live FK), no modifier option does (item_modifier_options.tax_code_id is
-- one too), and only while still pristine. The pristine rule is NOT
-- relaxed in the relaxed variant: a changed rate is shop tax configuration,
-- not a sample row. A leftover takeaway_rate_overrides entry in the German
-- tax plugin's settings for a removed code is inert (it keys a code no
-- item has) and shows as an orphan row in that plugin's editor.
-- A single-item "Remove anyway" (DemoSeedRepo.RemoveDemoItem) does not
-- sweep it, same as it leaves demo categories/brands; the next bulk
-- removal does.
-- ADR-0275: a code the till re-rated for the shop's country
-- (data.ApplyStarterTaxCodes) is still pristine while it holds exactly the
-- values that change's audit row wrote; a later edit makes it the shop's.
DELETE FROM tax_codes
 WHERE (EXISTS (SELECT 1 FROM demo_seed_tax_codes d
               WHERE d.id = tax_codes.id
                 AND d.name = tax_codes.name
                 AND d.rate_basis_points = tax_codes.rate_basis_points
                 AND d.takeaway_rate_basis_points IS tax_codes.takeaway_rate_basis_points)
     OR (tax_codes.id IN (SELECT id FROM demo_seed_tax_codes)
         AND EXISTS (SELECT 1 FROM audit_log a
                     WHERE a.entity_type = 'tax_code' AND a.entity_id = tax_codes.id
                       AND a.action = 'starter_rates_applied'
                       AND json_extract(a.data_json, '$.to.name') = tax_codes.name
                       AND json_extract(a.data_json, '$.to.rate_bp') = tax_codes.rate_basis_points
                       AND json_extract(a.data_json, '$.to.takeaway_rate_bp') IS tax_codes.takeaway_rate_basis_points)))
   AND NOT EXISTS (SELECT 1 FROM items i WHERE i.tax_code_id = tax_codes.id)
   AND NOT EXISTS (SELECT 1 FROM item_modifier_options o WHERE o.tax_code_id = tax_codes.id);

-- TEMP tables are per-connection: drop them so a later run on the same
-- pooled connection starts clean.
DROP TABLE IF EXISTS temp.demo_seed_removable;
DROP TABLE IF EXISTS temp.demo_seed_items;
DROP TABLE IF EXISTS temp.demo_seed_categories;
DROP TABLE IF EXISTS temp.demo_seed_brands;
DROP TABLE IF EXISTS temp.demo_seed_tax_codes;
