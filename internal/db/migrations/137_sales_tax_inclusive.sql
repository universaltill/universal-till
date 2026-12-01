-- 137_sales_tax_inclusive.sql: ut-docs#7593 (SALE-2). The pricing mode a sale was
-- rung in: 1 inclusive, 0 exclusive, NULL = recorded before this column (readers
-- infer it from the header, pos.InferTaxInclusive). Written once by InsertSale,
-- never updated (no UPDATE of sales: sales-copy triggers, 094). No backfill: the
-- inference is the legacy rule. sales_archive gets the column so a reset/restore
-- round-trip keeps it (014/099 precedent). Frozen at merge (ADR-0100).
ALTER TABLE sales ADD COLUMN tax_inclusive INTEGER CHECK (tax_inclusive IN (0, 1));
ALTER TABLE sales_archive ADD COLUMN tax_inclusive INTEGER;
