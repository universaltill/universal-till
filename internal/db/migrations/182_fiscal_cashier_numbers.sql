-- ut-docs#8926: a signer gets a number for the cashier, never the name. One row
-- per user, made at the first signed sale. No foreign key and never deleted: a
-- number that is on a signed record is not given to somebody else.
CREATE TABLE IF NOT EXISTS fiscal_cashier_numbers (
    user_id    TEXT PRIMARY KEY,
    number     INTEGER NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
