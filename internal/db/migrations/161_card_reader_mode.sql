-- 161_card_reader_mode.sql — ADR-0260 (Stripe App connect, card #8204): the
-- mode a card reader was found in ('test' or 'live'; '' = not known, e.g. a
-- reader typed by hand or added before this column). The till refuses a
-- reader of one mode while the shop's connection is in the other, with no
-- provider call. Till-local like the rest of card_readers.
ALTER TABLE card_readers ADD COLUMN mode TEXT NOT NULL DEFAULT '';
