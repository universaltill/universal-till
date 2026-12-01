-- 138_delivery_ticket_writeback.sql — ADR-0215 amendment 2026-11-30 items 5,
-- 7 and 9, ut-docs#6988 (T2) and #7308: the kitchen ticket of a delivery
-- order, the platform write-back state and the erasure fixes.
--
-- ticket_printed_at: when the till sent (or tried to send) the order's
--   kitchen ticket automatically; '' while not yet due. Set once, before the
--   send, so a restart never prints the same order twice.
-- ticket_print_failed_at: the last automatic or manual print that failed;
--   '' after a later print succeeded. A failure never blocks the order.
-- redacted: the cloud erased the note on an erasure request (contract
--   top-level `redacted: true`); the order carries no note from then on.
-- expired_by_platform: the platform ended the order itself because nobody
--   accepted in time (`delivery.expired_by_platform`); it counts as ended for
--   the note erasure clock.
-- writeback: `delivery.writeback` as last received (pending | confirmed |
--   failed, '' where the connection has no order_status push).
-- origin_channel / aggregator: the contract's informational slugs (for
--   example "deliveroo" via "deliverect"), printed on the kitchen ticket
--   header. Slugs only, never a name or contact.
ALTER TABLE channel_orders ADD COLUMN ticket_printed_at TEXT NOT NULL DEFAULT '';
ALTER TABLE channel_orders ADD COLUMN ticket_print_failed_at TEXT NOT NULL DEFAULT '';
ALTER TABLE channel_orders ADD COLUMN redacted INTEGER NOT NULL DEFAULT 0;
ALTER TABLE channel_orders ADD COLUMN expired_by_platform INTEGER NOT NULL DEFAULT 0;
ALTER TABLE channel_orders ADD COLUMN writeback TEXT NOT NULL DEFAULT '';
ALTER TABLE channel_orders ADD COLUMN origin_channel TEXT NOT NULL DEFAULT '';
ALTER TABLE channel_orders ADD COLUMN aggregator TEXT NOT NULL DEFAULT '';

-- Orders already past `new` before this release never get an automatic
-- ticket (nothing printed them before): an upgrade must not print a pile of
-- old orders at once. An order still `new` was never accepted, so it keeps
-- '' and prints once it is.
UPDATE channel_orders SET ticket_printed_at = created_at
 WHERE order_kind = 'delivery' AND ticket_printed_at = '' AND status <> 'new';

-- note_present / note_chars count line notes too (#7308): recomputed for
-- every order whose notes are still held (an erased order keeps its audit).
UPDATE channel_orders
   SET note_present = 1,
       note_chars = MAX(note_chars, length(note) + (SELECT COALESCE(SUM(length(l.note)), 0) FROM channel_order_lines l WHERE l.order_id = channel_orders.id))
 WHERE order_kind = 'delivery' AND note_erased_at = ''
   AND (note <> '' OR EXISTS (SELECT 1 FROM channel_order_lines l WHERE l.order_id = channel_orders.id AND l.note <> ''));

-- A collected order that was then partially refunded had ended (#7308); 134's
-- backfill left it on the 14-day backstop.
UPDATE channel_orders
   SET terminal_at = CASE WHEN status_changed_at <> '' THEN status_changed_at ELSE updated_at END
 WHERE order_kind = 'delivery' AND terminal_at = '' AND status = 'partially_refunded' AND fulfilment_rank >= 4;
