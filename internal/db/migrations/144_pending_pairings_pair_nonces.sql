-- 144_pending_pairings_pair_nonces.sql: ut-docs#7345 (ADR-0228 S-1, ADR-0033
-- amended 2026-12-04): commit-then-reveal pairing code. A joining till sends
-- only a commitment to a nonce with its pair request; the main till answers
-- with its own nonce and keeps both; the joining till then reveals its nonce,
-- and only a revealed row shows a code or can be approved.
--
--   nonce_commitment  hex SHA-256 of the joiner's nonce; '' = a legacy request
--                     (an older till, a card reader): the original code.
--   main_nonce        the main till's nonce, fixed for the row's life.
--   joiner_nonce      the joiner's revealed nonce; '' = not revealed yet.
--
-- Till-local like the rest of pending_pairings: never admin-synced. Stored in
-- the database (not memory) because pending rows survive a restart.
ALTER TABLE pending_pairings ADD COLUMN nonce_commitment TEXT NOT NULL DEFAULT '';
ALTER TABLE pending_pairings ADD COLUMN main_nonce TEXT NOT NULL DEFAULT '';
ALTER TABLE pending_pairings ADD COLUMN joiner_nonce TEXT NOT NULL DEFAULT '';
