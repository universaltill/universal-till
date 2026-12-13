-- ut-docs#7692 (ADR-0136 D9.8): what the cashier chose for a journaled refund leg (per-line quantities and
-- the payment picked), so a reopened refund screen can fill in the open refund exactly. Till-local like
-- payment_leg_journal; no card data (payment ids and quantities only). Swept with its journal chain.
CREATE TABLE IF NOT EXISTS refund_leg_requests (
  request_id TEXT PRIMARY KEY,          -- the refund leg key, refund:<sale>:<method>:<attempt>:<digest>
  sale_id    TEXT NOT NULL,
  refund_leg TEXT NOT NULL DEFAULT '',  -- original payment id, 'all', or '' (one payment)
  qty_json   TEXT NOT NULL,             -- {"0":"1","2":"0.5"}: canonical quantity per line index, zeros omitted
  at         TEXT NOT NULL
);
