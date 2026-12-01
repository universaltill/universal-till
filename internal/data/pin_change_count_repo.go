package data

import (
	"context"
	"fmt"
	"time"
)

// pinChangeActions are the audit actions that count toward the per-user PIN
// change cap (ut-docs#7600): a processed change (own or by a manager) and a
// refusal because the new PIN belongs to someone else.
var pinChangeActions = []string{"pin_changed", "user_pin_set", "pin_change_taken", "user_pin_set_taken"}

// CountPINChangesSince counts the PIN-change audit rows for one user at or
// after since (audit_log.created_at is RFC3339 UTC, like InsertAudit writes).
func (r *POSRepo) CountPINChangesSince(ctx context.Context, userID string, since time.Time) (int, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM audit_log
WHERE entity_type = 'user' AND entity_id = ?
  AND action IN (?, ?, ?, ?) AND created_at >= ?`,
		userID, pinChangeActions[0], pinChangeActions[1], pinChangeActions[2], pinChangeActions[3],
		since.UTC().Format(time.RFC3339)).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count pin changes: %w", err)
	}
	return n, nil
}
