-- Plugin data handover: cap on "progress" answers (ut-docs#7241, ADR-0121
-- amendment 2026-11-28). A handler that answers {"done":false,"progress":true}
-- for ever was asked once a minute for ever. progress_count counts those
-- answers for the plugin version in asked_version; core stops asking at the
-- cap (the version rule restarts the count after an upgrade). Nothing is
-- deleted. Rows from before this migration read 0.
ALTER TABLE plugin_handover ADD COLUMN progress_count INTEGER NOT NULL DEFAULT 0;
