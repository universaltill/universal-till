package data

import (
	"context"
	"fmt"
)

// WithdrawReplace undoes a replace-enrolment (ut-docs#7087) without deleting
// the row: last_seen_at goes back to what it was before the replace (""
// = never seen), the bearer becomes deadHash (the hash of random bytes nobody
// holds), the previous bearer and the TLS pin are cleared, and device_id goes
// back to prevDeviceID (the replace moved it to the joining device; NULL when
// there was none or another row holds it now, device ids are unique per row).
// The row, its name, receipt prefix and register stay. An unknown id is an
// error.
func (r *TillsRepo) WithdrawReplace(ctx context.Context, id, prevLastSeen, prevDeviceID, deadHash string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("withdraw replace: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `
UPDATE tills SET last_seen_at = NULLIF(?, ''), bearer_hash = ?, bearer_prev_hash = NULL, bearer_prev_expires_at = NULL,
  device_id = CASE WHEN EXISTS (SELECT 1 FROM tills o WHERE o.device_id = ? AND o.id <> ?) THEN NULL ELSE NULLIF(?, '') END
WHERE id = ?`, prevLastSeen, deadHash, prevDeviceID, id, prevDeviceID, id)
	if err != nil {
		return fmt.Errorf("withdraw replace: update: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("withdraw replace: till %s not found", id)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM till_tls_pinned WHERE till_id = ?`, id); err != nil {
		return fmt.Errorf("withdraw replace: clear pin: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("withdraw replace: commit: %w", err)
	}
	return nil
}
