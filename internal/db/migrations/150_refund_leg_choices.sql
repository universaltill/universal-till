-- 150_refund_leg_choices.sql — ut-docs#7692: what the refund form asked for
-- (per original sale line quantities, method, chosen payment) beside the
-- journal leg it opened, so reopening /refund/{receipt} while that refund is
-- unconfirmed can fill the form in and a re-submit reproduces the same key.
-- One row per refund leg (request_id = the journal key), first ask wins.
-- Till-local (like refund_leg_refunds): never synced. Original payment ids and
-- sale_lines ids only, no card data (ADR-0127). Append-only (ADR-0100).
CREATE TABLE IF NOT EXISTS refund_leg_choices (
  request_id TEXT PRIMARY KEY,
  sale_id    TEXT NOT NULL,
  method_id  TEXT NOT NULL,
  refund_leg TEXT NOT NULL DEFAULT '',
  qty_json   TEXT NOT NULL,
  at         TEXT NOT NULL
);
