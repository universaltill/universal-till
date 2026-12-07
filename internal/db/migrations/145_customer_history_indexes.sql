-- 145_customer_history_indexes.sql (ut-docs#7946): the Customers page reads a
-- customer's visits from sales UNION sales_archive and their lines from both line
-- tables; the archive twins had no index on these columns. Also speeds
-- EraseCustomer's archive unlink.
CREATE INDEX IF NOT EXISTS idx_sales_archive_customer_id ON sales_archive (customer_id);
CREATE INDEX IF NOT EXISTS idx_sale_lines_archive_sale ON sale_lines_archive (sale_id);
