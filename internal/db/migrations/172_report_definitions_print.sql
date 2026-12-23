-- 172_report_definitions_print.sql — ut-docs#7947 (owner 2026-12-22): a
-- report definition says how it may be printed.
--
--   * print: JSON list of "receipt" (the till's receipt printer) and/or "a4";
--     '[]' = not printable. Checked again by reportspec on every list.
--
-- report_definitions is a cache (migration 171): the built-ins are seeded
-- again from this build's packed templates at start, so the stored ones are
-- dropped here and come back with their print value; the shop's own reports
-- are fetched again once the stored feed ETag is cleared.
ALTER TABLE report_definitions ADD COLUMN print TEXT NOT NULL DEFAULT '[]';
DELETE FROM report_definitions WHERE source = 'builtin';
DELETE FROM settings WHERE key = 'reports.feed_etag';
