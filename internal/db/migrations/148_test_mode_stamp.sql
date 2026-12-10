-- 148_test_mode_stamp.sql: ut-docs#8080 slice 2 (ADR-0204). Whether the shop
-- was a test shop when the row was written: 1 test, 0 real, NULL = written
-- before this column (readers fall back to the shop's current flag). Stamped
-- once at INSERT from this till's cached entitlement.test_shop, never updated
-- (no UPDATE of sales: sales-copy triggers, 094). No backfill. sales_archive
-- gets the column so a reset/restore round-trip keeps it (137 precedent).
-- Frozen at merge (ADR-0100).
ALTER TABLE sales ADD COLUMN test_mode INTEGER CHECK (test_mode IN (0, 1));
ALTER TABLE sales_archive ADD COLUMN test_mode INTEGER;
ALTER TABLE report_archive ADD COLUMN test_mode INTEGER CHECK (test_mode IN (0, 1));
