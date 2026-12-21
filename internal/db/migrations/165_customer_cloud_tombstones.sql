-- 165_customer_cloud_tombstones.sql: ADR-0276 (builds ADR-0255 class 1). A
-- customer erased on the main till is DELETED from `customers`, so the cloud
-- copy of a paid shop needs a record to erase it too: one row per erased
-- customer id, written in the erasure's own transaction, sent to the cloud
-- as an erasure tombstone (POST /v1/stores/customers, erased=true) and then
-- stamped sent_at (refused_at: the cloud refused it; retried after a
-- back-off). The row holds an id and two times only: no name, contact
-- or other personal data (the salted email/phone hashes stay in
-- customer_erasure_hashes). Main-till bookkeeping, never synced to other
-- tills. Frozen once merged (ADR-0100).
CREATE TABLE IF NOT EXISTS customer_cloud_tombstones (
    customer_id TEXT PRIMARY KEY,
    erased_at   TEXT NOT NULL,
    sent_at     TEXT,
    refused_at  TEXT
);

-- customer_cloud_refusals: a customer revision the cloud refused (not held;
-- sent again after a back-off or when the customer changes). Id, rev and a
-- time only.
CREATE TABLE IF NOT EXISTS customer_cloud_refusals (
    customer_id TEXT PRIMARY KEY,
    rev         INTEGER NOT NULL,
    refused_at  TEXT NOT NULL
);

-- customer_cloud_requests: the customer a save_customer change request from
-- my. created, keyed by its request id and written in the create's own
-- transaction, so a request delivered again (a crash before its result was
-- stored) never creates the customer twice. Ids and a time only.
CREATE TABLE IF NOT EXISTS customer_cloud_requests (
    request_id  TEXT PRIMARY KEY,
    customer_id TEXT NOT NULL,
    created_at  TEXT NOT NULL
);
