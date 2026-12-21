-- 163_customer_cloud_tombstones.sql: ADR-0273 (builds ADR-0255 class 1). A
-- customer erased on the main till is DELETED from `customers`, so the cloud
-- copy of a paid shop needs a record to erase it too: one row per erased
-- customer id, written in the erasure's own transaction, sent to the cloud
-- as an erasure tombstone (POST /v1/stores/customers, erased=true) and then
-- stamped sent_at. The row holds an id and two times only: no name, contact
-- or other personal data (the salted email/phone hashes stay in
-- customer_erasure_hashes). Main-till bookkeeping, never synced to other
-- tills. Frozen once merged (ADR-0100).
CREATE TABLE IF NOT EXISTS customer_cloud_tombstones (
    customer_id TEXT PRIMARY KEY,
    erased_at   TEXT NOT NULL,
    sent_at     TEXT
);
