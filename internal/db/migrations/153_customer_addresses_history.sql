-- 153_customer_addresses_history.sql -- a customer has an Address and a Billing
-- address (owner 2026-12-12), each kept with its history: changing it either
-- corrects it in place (a typo) or closes the old row (valid_to) and opens a new
-- one (the customer moved). A sale that attaches a customer remembers which
-- address rows it used (sale_customer_address), so an old order keeps the
-- address it had. Additive and append-only: the earlier Invoice/Delivery blocks
-- of migration 152 are folded into these rows once, nothing is lost.
CREATE TABLE IF NOT EXISTS customer_address (
    id          TEXT PRIMARY KEY,
    customer_id TEXT NOT NULL REFERENCES customers (id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CHECK (kind IN ('address', 'billing')),
    company     TEXT,
    line1       TEXT,
    line2       TEXT,
    line3       TEXT,
    line4       TEXT,
    postcode    TEXT,
    city        TEXT,
    region      TEXT,
    country     TEXT,
    valid_from  TEXT NOT NULL,
    valid_to    TEXT,
    created_at  TEXT NOT NULL,
    updated_at  TEXT NOT NULL,
    rev         INTEGER NOT NULL DEFAULT 1,
    sync_state  TEXT NOT NULL DEFAULT 'local'
);
CREATE INDEX IF NOT EXISTS idx_customer_address_customer ON customer_address (customer_id, kind, valid_from);
-- One current row per customer and kind.
CREATE UNIQUE INDEX IF NOT EXISTS idx_customer_address_current ON customer_address (customer_id, kind) WHERE valid_to IS NULL;

CREATE TABLE IF NOT EXISTS sale_customer_address (
    sale_id            TEXT PRIMARY KEY,
    customer_id        TEXT NOT NULL,
    address_id         TEXT,
    billing_address_id TEXT,
    created_at         TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sale_customer_address_customer ON sale_customer_address (customer_id);
CREATE INDEX IF NOT EXISTS idx_sale_customer_address_address ON sale_customer_address (address_id);

ALTER TABLE customers ADD COLUMN billing_contact TEXT;
ALTER TABLE customers ADD COLUMN billing_same INTEGER NOT NULL DEFAULT 0;

CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_address_ins AFTER INSERT ON customer_address
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_address_upd AFTER UPDATE ON customer_address
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;
CREATE TRIGGER IF NOT EXISTS trg_sync_admin_version_customer_address_del AFTER DELETE ON customer_address
BEGIN
  UPDATE sync_admin_version SET generation = generation + 1 WHERE id = 1;
END;

-- Fold. The Address row comes from the main address; a customer with no main
-- address but a delivery address takes the delivery address as the Address.
INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), id, 'address', address_company, address_line1, address_line2, address_line3, address_line4, postcode, address_city, address_region, address_country,
       COALESCE(created_at, strftime('%Y-%m-%dT%H:%M:%SZ','now')), strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM customers
 WHERE name <> '' AND (TRIM(COALESCE(address_line1,'')) <> '' OR TRIM(COALESCE(address_line2,'')) <> '' OR TRIM(COALESCE(address_city,'')) <> '' OR TRIM(COALESCE(postcode,'')) <> '' OR TRIM(COALESCE(address,'')) <> '');

INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), id, 'address', delivery_company, COALESCE(delivery_line1, delivery_address), delivery_line2, delivery_line3, delivery_line4, delivery_postcode, delivery_city, delivery_region, delivery_country,
       COALESCE(created_at, strftime('%Y-%m-%dT%H:%M:%SZ','now')), strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM customers
 WHERE name <> '' AND (TRIM(COALESCE(delivery_line1,'')) <> '' OR TRIM(COALESCE(delivery_address,'')) <> '')
   AND NOT EXISTS (SELECT 1 FROM customer_address a WHERE a.customer_id = customers.id AND a.kind = 'address');

-- A delivery address that differs from the main one is kept as text in the
-- delivery instructions, so it is not lost.
UPDATE customers
   SET delivery_instructions = TRIM(COALESCE(delivery_instructions,'') || CASE WHEN TRIM(COALESCE(delivery_instructions,'')) = '' THEN '' ELSE char(10) END ||
         replace(trim(COALESCE(delivery_address, delivery_line1)), char(10), ', '))
 WHERE name <> '' AND TRIM(COALESCE(delivery_address,'')) <> '' AND TRIM(COALESCE(address,'')) <> ''
   AND replace(trim(delivery_address), char(10), ', ') <> replace(trim(address), char(10), ', ')
   AND instr(COALESCE(delivery_instructions,''), replace(trim(delivery_address), char(10), ', ')) = 0;

INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), id, 'billing', COALESCE(billing_company, company_name), billing_line1, billing_line2, billing_line3, billing_line4, billing_postcode, billing_city, billing_region, billing_country,
       COALESCE(created_at, strftime('%Y-%m-%dT%H:%M:%SZ','now')), strftime('%Y-%m-%dT%H:%M:%SZ','now'), strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM customers
 WHERE name <> '' AND (TRIM(COALESCE(billing_line1,'')) <> '' OR TRIM(COALESCE(billing_line2,'')) <> '' OR TRIM(COALESCE(billing_city,'')) <> '' OR TRIM(COALESCE(billing_postcode,'')) <> ''
        OR TRIM(COALESCE(billing_address,'')) <> '' OR TRIM(COALESCE(company_name,'')) <> '' OR TRIM(COALESCE(billing_company,'')) <> '');

-- Orders already made: they used the address the customer has now.
INSERT OR IGNORE INTO sale_customer_address (sale_id, customer_id, address_id, billing_address_id, created_at)
SELECT s.id, s.customer_id,
       (SELECT a.id FROM customer_address a WHERE a.customer_id = s.customer_id AND a.kind = 'address' AND a.valid_to IS NULL),
       (SELECT b.id FROM customer_address b WHERE b.customer_id = s.customer_id AND b.kind = 'billing' AND b.valid_to IS NULL),
       strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM sales s WHERE s.customer_id IS NOT NULL AND s.customer_id <> '';
INSERT OR IGNORE INTO sale_customer_address (sale_id, customer_id, address_id, billing_address_id, created_at)
SELECT s.id, s.customer_id,
       (SELECT a.id FROM customer_address a WHERE a.customer_id = s.customer_id AND a.kind = 'address' AND a.valid_to IS NULL),
       (SELECT b.id FROM customer_address b WHERE b.customer_id = s.customer_id AND b.kind = 'billing' AND b.valid_to IS NULL),
       strftime('%Y-%m-%dT%H:%M:%SZ','now')
  FROM sales_archive s WHERE s.customer_id IS NOT NULL AND s.customer_id <> '';
