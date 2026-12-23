-- 171_report_definitions.sql — ut-docs#7947 (owner 2026-12-22): reports are
-- data delivered to the till, never compiled into a release. Each row is one
-- declarative report definition (reportspec.Definition): the spec JSON is
-- run by the shared engine over the till's own sales, offline.
--
--   * (source, id) is the key: one live version per id and source, so a
--     row from the cloud can never replace a built-in of the same id.
--   * source: builtin (seeded from the till's packed templates) | shop (the
--     shop's own, from my., over the till's authenticated link). Report
--     plugins are read from plugin_entries, never copied here.
--   * plans: "all" (every plan, the free local one included) or the lowest
--     plan that may run it; checked at run time, never trusted from here.
--   * shop_types: JSON list of the shop types the report is offered to
--     (["all"] = every shop).
--   * catalogue_version: above the till's own catalogue the report is listed
--     as needing a till update and never run.
--   * sha256: integrity of a fetched shop entry.
CREATE TABLE IF NOT EXISTS report_definitions (
    source            TEXT NOT NULL,
    id                TEXT NOT NULL,
    version           INTEGER NOT NULL DEFAULT 1,
    title             TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    spec_json         TEXT NOT NULL,
    plans             TEXT NOT NULL DEFAULT 'local_plus',
    shop_types        TEXT NOT NULL DEFAULT '["all"]',
    catalogue_version INTEGER NOT NULL DEFAULT 1,
    sha256            TEXT NOT NULL DEFAULT '',
    fetched_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ','now')),
    PRIMARY KEY (source, id)
);
