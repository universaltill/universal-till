-- ut-docs#8927: the signatures of signed receipts that are not a sale (start
-- receipt, zero receipt, day closing, cash movement), as the provider sent
-- them. One row per receipt, never changed or deleted.
CREATE TABLE IF NOT EXISTS fiscal_other_receipts (
    receipt_ref     TEXT NOT NULL,
    kind            TEXT NOT NULL CHECK (kind IN ('start','check','day_close','cash_movement')),
    provider        TEXT NOT NULL,
    environment     TEXT NOT NULL,
    receipt_no      TEXT NOT NULL DEFAULT '',
    queue_id        TEXT NOT NULL DEFAULT '',
    signed_at       TEXT NOT NULL DEFAULT '',
    signatures_json TEXT NOT NULL DEFAULT '[]',
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (provider, environment, receipt_ref)
);
