-- 171_plugin_cloud_snapshot_retry.sql — ut-docs#8637, ADR-0270 section 4.
-- The upload step's retry time for a refused snapshot rev. '' = the cloud
-- refused this content for good (a new put makes a new rev and clears it);
-- a time = the refusal may pass (the plan or the switch changed), so the
-- same rev is tried again once after it.
ALTER TABLE plugin_cloud_snapshot ADD COLUMN retry_at TEXT NOT NULL DEFAULT '';
