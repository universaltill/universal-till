-- 173_payment_holds.sql — ut-docs#8590 (ADR-0201 §3 amendment 2026-12-24,
-- payment-provider-contract.md section C): money reserved on a customer's card
-- that is not a sale and not a payment. No receipt, no fiscal signature, no
-- revenue: a sale captures it later, or it is released.
--
-- One row per hold. The row is its own journal: a capture or release is written
-- down (state capturing/releasing, op_seq + 1, op_amount_minor) BEFORE the
-- plugin is asked, in one compare-and-set from state held, so two screens, a
-- double tap or a restart can never start a second one. While that outcome is
-- unknown only the same event id (capture:<id>:<op_seq> or release:<id>:<op_seq>)
-- with the same amount is sent again.
--
-- States: placing (asked to place, no answer yet), held, capturing, captured,
-- releasing, released, gone (the provider ended it, nothing captured),
-- declined (the provider refused to place it), unknown (the place answer was
-- not clear: a manager checks it).
CREATE TABLE IF NOT EXISTS payment_holds (
  id                   TEXT PRIMARY KEY,
  method_id            TEXT NOT NULL,
  amount_minor         INTEGER NOT NULL CHECK (amount_minor > 0),
  currency             TEXT NOT NULL,
  authorize_request_id TEXT NOT NULL UNIQUE,
  transaction_ref      TEXT NOT NULL DEFAULT '',
  reader_ref           TEXT NOT NULL DEFAULT '',
  state                TEXT NOT NULL
                       CHECK (state IN ('placing','held','capturing','captured','releasing','released','gone','declined','unknown')),
  op_seq               INTEGER NOT NULL DEFAULT 0 CHECK (op_seq >= 0),
  op_amount_minor      INTEGER NOT NULL DEFAULT 0 CHECK (op_amount_minor >= 0),
  captured_minor       INTEGER NOT NULL DEFAULT 0 CHECK (captured_minor >= 0 AND captured_minor <= amount_minor),
  capture_ref          TEXT NOT NULL DEFAULT '',
  sale_id              TEXT NOT NULL DEFAULT '',
  expires_at           TEXT NOT NULL DEFAULT '',
  reason               TEXT NOT NULL DEFAULT '',
  actor_id             TEXT NOT NULL DEFAULT '',
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_payment_holds_state ON payment_holds(state, created_at);
