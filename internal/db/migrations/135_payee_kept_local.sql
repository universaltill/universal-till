-- 135_payee_kept_local.sql — ADR-0063 amendment 1 (ut-docs#7306, fix round 3).
-- A till that follows a main till may Remove a retired payee row only when the
-- main till's admin bundle does not carry it; a row the bundle carries comes
-- back with the next pull. The admin-bundle apply records that fact here:
-- one row per payee id the bundle lacked at its last apply. Local to the till
-- and never synced (not an admin table), so it cannot travel to another till.
CREATE TABLE IF NOT EXISTS payee_kept_local (
    user_id TEXT PRIMARY KEY
);
