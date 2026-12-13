-- ut-docs#7320: ManagedPayees / bundle apply / Worker filter look the archive up by cashier_id;
-- 001_init only indexed reset_batch_id. worker_allocations(cashier_id) is already indexed.
CREATE INDEX IF NOT EXISTS idx_worker_allocations_archive_cashier ON worker_allocations_archive (cashier_id);
