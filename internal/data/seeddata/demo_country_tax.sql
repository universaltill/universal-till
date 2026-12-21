-- Per-country tax codes for the sample catalogue (ADR-0275). The sample
-- items in demo_catalogue.sql are linked to the UK's codes (VAT Notice
-- 701/14: most food zero-rated; crisps, nuts and confectionery
-- standard-rated). In another country those links are wrong, so
-- data.ApplyStarterTaxCodes moves a sample item from from_code to to_code
-- for the shop's country, only while the item is still sample data on
-- from_code and to_code already carries the country's starter rate.
-- Data only: core holds no country list (ADR-0121 §11). A country with no
-- rows keeps the seeded links. Add a country only with a cited source.
--
-- Shape: a WITH clause only (no temp table, no write), so the Tax codes
-- page can count the moves with plain reads (review S2); the Go side
-- appends its SELECT. One row per line, starting "  ('CC', " (the Go side
-- reads the countries that have rows from that).
--
-- DE: §12 Abs. 2 Nr. 1 UStG with Anlage 2: food (dairy, bread and bakery,
-- cereals, fruit and vegetables, pasta, rice, oils, sauces, sugar, cocoa
-- and chocolate, nuts, crisps, coffee and tea, ice cream) is 7 %
-- (tax_red). Beverages are not in Anlage 2 except milk and milk drinks
-- (Nr. 4, Nr. 35) and tap water, so bottled water, juice, cola and energy
-- drinks are 19 % (tax_std). Non-food stays 19 %. The sample café code
-- (tax_demo_cafe) is re-rated, not re-linked.
WITH demo_country_tax (country, item_id, from_code, to_code) AS (VALUES
  ('DE', 'itm003', 'tax_zero', 'tax_std'),  -- Sparkling Water
  ('DE', 'itm004', 'tax_zero', 'tax_std'),  -- Still Water
  ('DE', 'itm005', 'tax_zero', 'tax_std'),  -- Orange Juice
  ('DE', 'itm006', 'tax_zero', 'tax_std'),  -- Apple Juice
  ('DE', 'itm007', 'tax_zero', 'tax_red'),  -- Semi-Skimmed Milk
  ('DE', 'itm008', 'tax_zero', 'tax_red'),  -- Whole Milk
  ('DE', 'itm009', 'tax_zero', 'tax_red'),  -- Butter
  ('DE', 'itm010', 'tax_zero', 'tax_red'),  -- Cheddar Cheese
  ('DE', 'itm011', 'tax_zero', 'tax_red'),  -- White Bread
  ('DE', 'itm012', 'tax_zero', 'tax_red'),  -- Brown Bread
  ('DE', 'itm013', 'tax_zero', 'tax_red'),  -- Croissants
  ('DE', 'itm014', 'tax_zero', 'tax_red'),  -- Chocolate Muffins
  ('DE', 'itm015', 'tax_std',  'tax_red'),  -- Crisps
  ('DE', 'itm016', 'tax_std',  'tax_red'),  -- Crisps
  ('DE', 'itm017', 'tax_std',  'tax_red'),  -- Salted Peanuts
  ('DE', 'itm018', 'tax_std',  'tax_red'),  -- Mixed Nuts
  ('DE', 'itm019', 'tax_std',  'tax_red'),  -- Milk Chocolate
  ('DE', 'itm020', 'tax_std',  'tax_red'),  -- Dark Chocolate
  ('DE', 'itm021', 'tax_zero', 'tax_red'),  -- Cornflakes
  ('DE', 'itm022', 'tax_zero', 'tax_red'),  -- Granola
  ('DE', 'itm023', 'tax_zero', 'tax_red'),  -- Frozen Peas
  ('DE', 'itm024', 'tax_zero', 'tax_red'),  -- Frozen Chips
  ('DE', 'itm025', 'tax_zero', 'tax_red'),  -- Ice Cream
  ('DE', 'itm026', 'tax_zero', 'tax_red'),  -- Bananas
  ('DE', 'itm027', 'tax_zero', 'tax_red'),  -- Apples
  ('DE', 'itm028', 'tax_zero', 'tax_red'),  -- Tomatoes
  ('DE', 'itm029', 'tax_zero', 'tax_red'),  -- Onions
  ('DE', 'itm030', 'tax_zero', 'tax_red'),  -- Potatoes
  ('DE', 'itm031', 'tax_zero', 'tax_red'),  -- Baked Beans
  ('DE', 'itm032', 'tax_zero', 'tax_red'),  -- Ketchup
  ('DE', 'itm033', 'tax_zero', 'tax_red'),  -- Spaghetti
  ('DE', 'itm034', 'tax_zero', 'tax_red'),  -- Rice
  ('DE', 'itm035', 'tax_zero', 'tax_red'),  -- Olive Oil
  ('DE', 'itm047', 'tax_std',  'tax_red'),  -- Protein Bar
  ('DE', 'itm048', 'tax_zero', 'tax_red'),  -- Instant Coffee
  ('DE', 'itm049', 'tax_zero', 'tax_red'),  -- Tea Bags
  ('DE', 'itm050', 'tax_zero', 'tax_red')   -- Sugar
)
