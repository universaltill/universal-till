-- 152_standard_address.sql -- the standard address shape everywhere (owner
-- decision 2026-12-12): company, line1..line4, postcode, city, region, country.
-- Additive and append-only: new columns and keys; the old street + number
-- settings and the old customers.address / billing_address / delivery_address /
-- company_name stay readable until fiscal, receipt and e-invoice code has been
-- moved over. Values the owner already typed are never overwritten (every fold
-- fills an EMPTY new field only).
--
-- Shop details: address line 1 = "<number> <street>" (number first, the default)
-- when the shop has a street or number and no line 1 yet.
INSERT INTO settings (key, value)
SELECT 'shop.details.line1',
       TRIM(COALESCE((SELECT value FROM settings WHERE key = 'shop.details.number'), '') || ' ' ||
            COALESCE((SELECT value FROM settings WHERE key = 'shop.details.street'), ''))
 WHERE NOT EXISTS (SELECT 1 FROM settings WHERE key = 'shop.details.line1' AND TRIM(value) <> '')
   AND TRIM(COALESCE((SELECT value FROM settings WHERE key = 'shop.details.number'), '') || ' ' ||
            COALESCE((SELECT value FROM settings WHERE key = 'shop.details.street'), '')) <> ''
ON CONFLICT(key) DO UPDATE SET value = excluded.value WHERE TRIM(settings.value) = '';

-- Customers: three addresses (main, billing, delivery), each in the standard shape.

ALTER TABLE customers ADD COLUMN address_company TEXT;
ALTER TABLE customers ADD COLUMN address_line1 TEXT;
ALTER TABLE customers ADD COLUMN address_line2 TEXT;
ALTER TABLE customers ADD COLUMN address_line3 TEXT;
ALTER TABLE customers ADD COLUMN address_line4 TEXT;
ALTER TABLE customers ADD COLUMN address_city TEXT;
ALTER TABLE customers ADD COLUMN address_region TEXT;
ALTER TABLE customers ADD COLUMN address_country TEXT;
ALTER TABLE customers ADD COLUMN billing_company TEXT;
ALTER TABLE customers ADD COLUMN billing_line1 TEXT;
ALTER TABLE customers ADD COLUMN billing_line2 TEXT;
ALTER TABLE customers ADD COLUMN billing_line3 TEXT;
ALTER TABLE customers ADD COLUMN billing_line4 TEXT;
ALTER TABLE customers ADD COLUMN billing_postcode TEXT;
ALTER TABLE customers ADD COLUMN billing_city TEXT;
ALTER TABLE customers ADD COLUMN billing_region TEXT;
ALTER TABLE customers ADD COLUMN billing_country TEXT;
ALTER TABLE customers ADD COLUMN delivery_company TEXT;
ALTER TABLE customers ADD COLUMN delivery_line1 TEXT;
ALTER TABLE customers ADD COLUMN delivery_line2 TEXT;
ALTER TABLE customers ADD COLUMN delivery_line3 TEXT;
ALTER TABLE customers ADD COLUMN delivery_line4 TEXT;
ALTER TABLE customers ADD COLUMN delivery_postcode TEXT;
ALTER TABLE customers ADD COLUMN delivery_city TEXT;
ALTER TABLE customers ADD COLUMN delivery_region TEXT;
ALTER TABLE customers ADD COLUMN delivery_country TEXT;

-- Fold the old free-text addresses once: the first line becomes line 1, the rest
-- (line breaks turned into ", ") line 2. The invoice company name moves to the
-- billing address's company. Fills empty new fields only.
UPDATE customers SET
  address_line1 = CASE WHEN instr(address, char(10)) > 0 THEN substr(address, 1, instr(address, char(10)) - 1) ELSE address END,
  address_line2 = CASE WHEN instr(address, char(10)) > 0 THEN replace(replace(trim(substr(address, instr(address, char(10)) + 1)), char(13), ''), char(10), ', ') END
 WHERE address_line1 IS NULL AND TRIM(COALESCE(address, '')) <> '';
UPDATE customers SET
  billing_line1 = CASE WHEN instr(billing_address, char(10)) > 0 THEN substr(billing_address, 1, instr(billing_address, char(10)) - 1) ELSE billing_address END,
  billing_line2 = CASE WHEN instr(billing_address, char(10)) > 0 THEN replace(replace(trim(substr(billing_address, instr(billing_address, char(10)) + 1)), char(13), ''), char(10), ', ') END
 WHERE billing_line1 IS NULL AND TRIM(COALESCE(billing_address, '')) <> '';
UPDATE customers SET
  delivery_line1 = CASE WHEN instr(delivery_address, char(10)) > 0 THEN substr(delivery_address, 1, instr(delivery_address, char(10)) - 1) ELSE delivery_address END,
  delivery_line2 = CASE WHEN instr(delivery_address, char(10)) > 0 THEN replace(replace(trim(substr(delivery_address, instr(delivery_address, char(10)) + 1)), char(13), ''), char(10), ', ') END
 WHERE delivery_line1 IS NULL AND TRIM(COALESCE(delivery_address, '')) <> '';
UPDATE customers SET billing_company = company_name WHERE billing_company IS NULL AND TRIM(COALESCE(company_name, '')) <> '';
