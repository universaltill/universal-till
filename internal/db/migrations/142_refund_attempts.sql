-- 142_refund_attempts.sql — ut-docs#7846: which refund attempt (the
-- refund_attempt_id the refund form carries, ut-docs#2415) already became a
-- recorded return of which original sale. Written inside the return sale's own
-- CompleteSale transaction, so a row exists exactly when the return committed;
-- a declined, unknown or rolled-back attempt leaves none and may be retried.
-- POST /api/refund refuses an attempt id that has a row (409). Till-local
-- (like refund_leg_refunds): never synced; ids only. Append-only (ADR-0100).
CREATE TABLE IF NOT EXISTS refund_attempts (
  original_sale_id  TEXT NOT NULL,
  refund_attempt_id TEXT NOT NULL,
  return_sale_id    TEXT NOT NULL,
  created_at        TEXT NOT NULL DEFAULT (datetime('now')),
  PRIMARY KEY (original_sale_id, refund_attempt_id)
);
