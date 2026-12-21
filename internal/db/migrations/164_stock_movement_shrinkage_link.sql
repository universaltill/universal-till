-- 164_stock_movement_shrinkage_link.sql: removing a basket line as comp or
-- waste takes the item out of stock (void does not: it was an entry mistake).
-- That stock movement is written in the same transaction as its
-- shrinkage_events row and links back to it. The partial unique index makes
-- the link idempotent: one shrinkage event can never move stock twice, even
-- on a retry or a double tap. NULL = every other movement (sale, receive...).
ALTER TABLE stock_movements ADD COLUMN shrinkage_event_id TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS ux_stock_movements_shrinkage_event
    ON stock_movements (shrinkage_event_id) WHERE shrinkage_event_id IS NOT NULL;
