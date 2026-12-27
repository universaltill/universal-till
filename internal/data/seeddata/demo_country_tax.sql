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
-- drinks are 19 % (tax_std). Non-food stays 19 %.
-- Eaten in: §12 Abs. 2 Nr. 15 UStG: restaurant and catering services are
-- 7 % "mit Ausnahme der Abgabe von Getränken", for good since 1 January 2026
-- (Steueränderungsgesetz 2025, 22 Dec 2025, BGBl. 2025 I Nr. 363, Art. 4
-- Nr. 2 and Art. 12 Abs. 2). So the sandwich is 7 % eaten in and taken away
-- (tax_red). The latte keeps the sample café code, re-rated to 19 % eaten in
-- (a drink) and 7 % taken away (Anlage 2 Nr. 35: milk drinks with at least
-- 75 % milk). Read on gesetze-im-internet.de and recht.bund.de, 27 Dec 2026.
-- seeded_name: an item the shop renamed is the shop's own and never moves.
WITH demo_country_tax (country, item_id, from_code, to_code, seeded_name) AS (VALUES
  ('DE', 'itm003', 'tax_zero', 'tax_std', 'Sparkling Water 500ml'),
  ('DE', 'itm004', 'tax_zero', 'tax_std', 'Still Water 1.5L'),
  ('DE', 'itm005', 'tax_zero', 'tax_std', 'Orange Juice 1L'),
  ('DE', 'itm006', 'tax_zero', 'tax_std', 'Apple Juice 1L'),
  ('DE', 'itm007', 'tax_zero', 'tax_red', 'Semi-Skimmed Milk 2L'),
  ('DE', 'itm008', 'tax_zero', 'tax_red', 'Whole Milk 1L'),
  ('DE', 'itm009', 'tax_zero', 'tax_red', 'Butter 250g'),
  ('DE', 'itm010', 'tax_zero', 'tax_red', 'Cheddar Cheese 400g'),
  ('DE', 'itm011', 'tax_zero', 'tax_red', 'White Bread Loaf'),
  ('DE', 'itm012', 'tax_zero', 'tax_red', 'Brown Bread Loaf'),
  ('DE', 'itm013', 'tax_zero', 'tax_red', 'Croissant Pack x4'),
  ('DE', 'itm014', 'tax_zero', 'tax_red', 'Chocolate Muffin x2'),
  ('DE', 'itm015', 'tax_std',  'tax_red', 'Walkers Ready Salted 45g'),
  ('DE', 'itm016', 'tax_std',  'tax_red', 'Walkers Cheese & Onion 45g'),
  ('DE', 'itm017', 'tax_std',  'tax_red', 'Salted Peanuts 200g'),
  ('DE', 'itm018', 'tax_std',  'tax_red', 'Mixed Nuts 200g'),
  ('DE', 'itm019', 'tax_std',  'tax_red', 'Milk Chocolate Bar 100g'),
  ('DE', 'itm020', 'tax_std',  'tax_red', 'Dark Chocolate Bar 100g'),
  ('DE', 'itm021', 'tax_zero', 'tax_red', 'Kellogg''s Cornflakes 500g'),
  ('DE', 'itm022', 'tax_zero', 'tax_red', 'Oat Granola 750g'),
  ('DE', 'itm023', 'tax_zero', 'tax_red', 'Frozen Peas 1kg'),
  ('DE', 'itm024', 'tax_zero', 'tax_red', 'Frozen Chips 1.5kg'),
  ('DE', 'itm025', 'tax_zero', 'tax_red', 'Vanilla Ice Cream 1L'),
  ('DE', 'itm026', 'tax_zero', 'tax_red', 'Bananas'),
  ('DE', 'itm027', 'tax_zero', 'tax_red', 'Apples'),
  ('DE', 'itm028', 'tax_zero', 'tax_red', 'Tomatoes'),
  ('DE', 'itm029', 'tax_zero', 'tax_red', 'Onions'),
  ('DE', 'itm030', 'tax_zero', 'tax_red', 'Potatoes 2.5kg Bag'),
  ('DE', 'itm031', 'tax_zero', 'tax_red', 'Heinz Baked Beans 415g'),
  ('DE', 'itm032', 'tax_zero', 'tax_red', 'Tomato Ketchup 460g'),
  ('DE', 'itm033', 'tax_zero', 'tax_red', 'Pasta Spaghetti 500g'),
  ('DE', 'itm034', 'tax_zero', 'tax_red', 'Rice Basmati 1kg'),
  ('DE', 'itm035', 'tax_zero', 'tax_red', 'Olive Oil 500ml'),
  ('DE', 'itm047', 'tax_std',  'tax_red', 'Protein Bar 60g'),
  ('DE', 'itm048', 'tax_zero', 'tax_red', 'Instant Coffee 200g'),
  ('DE', 'itm049', 'tax_zero', 'tax_red', 'Tea Bags x80'),
  ('DE', 'itm050', 'tax_zero', 'tax_red', 'Sugar 1kg'),
  ('DE', 'itm052', 'tax_demo_cafe', 'tax_red', 'Ham & Cheese Sandwich')
)
