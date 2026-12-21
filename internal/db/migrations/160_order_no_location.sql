-- 160_order_no_location.sql — ADR-0259 (order numbers: one sequence per shop
-- location, issued by the main till). Both tables are till-local bookkeeping,
-- never synced.
-- till_capabilities: what each enrolled till reported on its last ping (a
-- space separated list such as "order_no.location.v1"). The main till starts
-- the shared sequence only when every enrolled till reports the capability.
CREATE TABLE IF NOT EXISTS till_capabilities (
    till_id    TEXT PRIMARY KEY,
    caps       TEXT NOT NULL DEFAULT '',
    updated_at TEXT NOT NULL
);

-- order_no_issued: the order number the main till gave to a sale id, so a
-- retry from an additional till returns the same number (idempotency token)
-- and a restart never issues two. Not an audit record: a row whose reply was
-- lost simply stays unused.
CREATE TABLE IF NOT EXISTS order_no_issued (
    sale_id     TEXT PRIMARY KEY,
    location_id TEXT NOT NULL DEFAULT '',
    display_no  TEXT NOT NULL,
    issued_at   TEXT NOT NULL
);
