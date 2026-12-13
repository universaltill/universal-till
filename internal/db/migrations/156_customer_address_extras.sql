-- 154_customer_address_extras.sql -- the delivery phone and instructions belong
-- to the Delivery address, the VAT number and billing contact to the Billing
-- address (owner 2026-12-12), so they ride on the customer_address row of that
-- kind and move to history with it. "Also use for billing" now writes a real
-- Billing row (a copy), so customers.billing_same is no longer needed. The
-- customers' free-text notes are copied as one note into the notes list (the old column stays for the caller screen). Additive and
-- append-only: every old value is folded into the new place, nothing is lost;
-- the old customers columns stay (unused).
ALTER TABLE customer_address ADD COLUMN phone        TEXT;
ALTER TABLE customer_address ADD COLUMN instructions TEXT;
ALTER TABLE customer_address ADD COLUMN vat_number   TEXT;
ALTER TABLE customer_address ADD COLUMN contact      TEXT;

-- A customer that ticked "same as address" gets a real Billing row: a copy of
-- the Delivery address.
INSERT INTO customer_address (id, customer_id, kind, company, line1, line2, line3, line4, postcode, city, region, country, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), c.id, 'billing', COALESCE(NULLIF(c.company_name, ''), a.company), a.line1, a.line2, a.line3, a.line4, a.postcode, a.city, a.region, a.country,
       a.valid_from, a.created_at, a.updated_at
  FROM customers c JOIN customer_address a ON a.customer_id = c.id AND a.kind = 'address' AND a.valid_to IS NULL
 WHERE c.billing_same = 1
   AND NOT EXISTS (SELECT 1 FROM customer_address b WHERE b.customer_id = c.id AND b.kind = 'billing' AND b.valid_to IS NULL);

-- VAT number or contact without any billing row: a Billing row that holds them.
INSERT INTO customer_address (id, customer_id, kind, company, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), c.id, 'billing', NULLIF(c.company_name, ''), COALESCE(c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now')),
       COALESCE(c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now')), strftime('%Y-%m-%dT%H:%M:%fZ','now')
  FROM customers c
 WHERE (TRIM(COALESCE(c.vat_number, '')) <> '' OR TRIM(COALESCE(c.billing_contact, '')) <> '')
   AND NOT EXISTS (SELECT 1 FROM customer_address b WHERE b.customer_id = c.id AND b.kind = 'billing' AND b.valid_to IS NULL);

-- Delivery phone or instructions without any Delivery row: a Delivery row that holds them.
INSERT INTO customer_address (id, customer_id, kind, valid_from, created_at, updated_at)
SELECT lower(hex(randomblob(16))), c.id, 'address', COALESCE(c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now')),
       COALESCE(c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now')), strftime('%Y-%m-%dT%H:%M:%fZ','now')
  FROM customers c
 WHERE (TRIM(COALESCE(c.delivery_phone, '')) <> '' OR TRIM(COALESCE(c.delivery_instructions, '')) <> '')
   AND NOT EXISTS (SELECT 1 FROM customer_address b WHERE b.customer_id = c.id AND b.kind = 'address' AND b.valid_to IS NULL);

UPDATE customer_address
   SET phone = NULLIF(TRIM((SELECT c.delivery_phone FROM customers c WHERE c.id = customer_address.customer_id)), ''),
       instructions = NULLIF(TRIM((SELECT c.delivery_instructions FROM customers c WHERE c.id = customer_address.customer_id)), '')
 WHERE kind = 'address' AND valid_to IS NULL;

UPDATE customer_address
   SET vat_number = NULLIF(TRIM((SELECT c.vat_number FROM customers c WHERE c.id = customer_address.customer_id)), ''),
       contact = NULLIF(TRIM((SELECT c.billing_contact FROM customers c WHERE c.id = customer_address.customer_id)), '')
 WHERE kind = 'billing' AND valid_to IS NULL;

-- The old free-text notes become one note in the notes list.
INSERT INTO customer_visit_notes (id, customer_id, sale_id, note, author_name, created_at, updated_at)
SELECT lower(hex(randomblob(16))), c.id, NULL, TRIM(c.notes), '', COALESCE(c.updated_at, c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now')),
       COALESCE(c.updated_at, c.created_at, strftime('%Y-%m-%dT%H:%M:%fZ','now'))
  FROM customers c
 WHERE TRIM(COALESCE(c.notes, '')) <> '' AND c.name <> '';
