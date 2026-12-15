-- 146_report_archive_cloud_park.sql (ut-docs#8072): a report_archive row the cloud refused
-- 409 content_conflict is parked: kept local and un-acked (ADR-0040, never pruned, the prune is
-- ack-only) but left out of the upload batch. cloud_parked_slot is the till_id slot it was refused
-- under ('' = the main-till slot); a row parked under another slot than the till's current one is
-- tried once more (a LAN join changes the slot).
ALTER TABLE report_archive ADD COLUMN cloud_parked_at TEXT;
ALTER TABLE report_archive ADD COLUMN cloud_parked_slot TEXT;
