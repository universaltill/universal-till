-- 178_online_orders.sql — ut-docs#1418 (ADR-0285): orders for pickup placed
-- on the shop's website, waiting for a person at the main till to accept.
--
-- id is the cloud's GuestOrder id. lines_json is the order as decoded from
-- the directive (item, variant, option ids, quantity): it is priced again
-- from the till's catalogue when somebody accepts. preview_json is what the
-- screen shows. No customer name, phone or address: the cloud asks for none.
-- Money is integer minor units. Main-till bookkeeping, never synced; rows are
-- dropped after seven days (OnlineOrdersRepo.Add).
CREATE TABLE IF NOT EXISTS online_orders (
    id               TEXT PRIMARY KEY,
    directive_id     TEXT NOT NULL,
    state            TEXT NOT NULL CHECK (state IN ('waiting', 'accepted', 'refused', 'expired')),
    lines_json       TEXT NOT NULL,
    preview_json     TEXT NOT NULL,
    locale           TEXT NOT NULL DEFAULT '',
    quoted_minor     INTEGER NOT NULL,
    total_minor      INTEGER NOT NULL,
    currency         TEXT NOT NULL,
    received_at      TEXT NOT NULL,
    expires_at       TEXT NOT NULL,
    decided_at       TEXT NOT NULL DEFAULT '',
    refusal          TEXT NOT NULL DEFAULT '',
    ready_at         TEXT NOT NULL DEFAULT '',
    counter_order_id TEXT NOT NULL DEFAULT '',
    display_no       TEXT NOT NULL DEFAULT '',
    tracking_token   TEXT NOT NULL DEFAULT '',
    stage            TEXT NOT NULL DEFAULT '' CHECK (stage IN ('', 'preparing', 'ready', 'cancelled')),
    stage_at         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_online_orders_state ON online_orders(state, expires_at);

-- What the website shows once an order is accepted.
ALTER TABLE guest_order_results ADD COLUMN tracking_token TEXT NOT NULL DEFAULT '';
ALTER TABLE guest_order_results ADD COLUMN ready_at TEXT NOT NULL DEFAULT '';
