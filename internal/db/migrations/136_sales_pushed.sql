-- 136_sales_pushed.sql: ut-docs#7596. A replica's own sales the main till has
-- accepted (HTTP 200 on a batch holding them), one row per sale. Replaces the
-- wall-clock sync.push_cursor as the definition of "still to push": a sale
-- stamped earlier than an already-pushed one (clock stepped back) is still
-- unpushed. Side table, never a sales column: an UPDATE of sales could fire the
-- sales-copy trigger (094). No FK: a future sales rebuild must not cascade-wipe
-- it; an orphan row is harmless (read only by NOT EXISTS on the sale id).
CREATE TABLE IF NOT EXISTS sales_pushed (
    sale_id   TEXT PRIMARY KEY,
    pushed_at TEXT NOT NULL
) WITHOUT ROWID;

-- The push queue walks own completed sales in (created_at, id) order.
CREATE INDEX IF NOT EXISTS idx_sales_own_completed
    ON sales (created_at, id) WHERE till_id = '' AND status = 'completed';

-- Upgrade backfill (R6): sales at or before the stored cursor, inserted no
-- later than the cursor sale, count as already pushed. A sale inserted after
-- the cursor sale but stamped earlier (clock stepped back) stays unmarked.
WITH c AS (
    SELECT trim(value) AS v FROM settings
    WHERE key = 'sync.push_cursor' AND trim(value) <> ''
), k AS (
    SELECT CASE WHEN instr(v, '|') > 0 THEN substr(v, 1, instr(v, '|') - 1) ELSE v END AS at,
           CASE WHEN instr(v, '|') > 0 THEN substr(v, instr(v, '|') + 1) ELSE '' END AS cid
    FROM c
)
INSERT OR IGNORE INTO sales_pushed (sale_id, pushed_at)
SELECT s.id, strftime('%Y-%m-%dT%H:%M:%SZ', 'now')
FROM sales s, k
WHERE s.till_id = ''
  AND (s.created_at < k.at OR (k.cid <> '' AND s.created_at = k.at AND s.id <= k.cid))
  AND (k.cid = ''
       OR NOT EXISTS (SELECT 1 FROM sales x WHERE x.id = k.cid)
       OR s.rowid <= (SELECT x.rowid FROM sales x WHERE x.id = k.cid));
