package data

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// PluginOpenPaymentRepo answers whether money may still be moving through a
// payment plugin (ADR-0287): such a plugin is not switched to another version
// by itself.
type PluginOpenPaymentRepo struct{ db *sql.DB }

func NewPluginOpenPaymentRepo(db *sql.DB) *PluginOpenPaymentRepo {
	return &PluginOpenPaymentRepo{db: db}
}

// HasOpenPayment is true while a payment or refund leg of one of the plugin's
// tenders has no final state in the payment leg journal, or any tap payment
// waits for a manager. Tap attempts carry a provider name and no plugin id,
// so one of another provider blocks too: the safe direction.
func (r *PluginOpenPaymentRepo) HasOpenPayment(ctx context.Context, pluginID string, now time.Time) (bool, error) {
	var open bool
	// NOT IN the final states, so a state added later blocks until somebody
	// decides that it is final.
	err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM payment_leg_journal j
  JOIN payment_methods m ON m.id = j.method_id
  WHERE m.plugin_id = ?
    AND j.seq = (SELECT MAX(seq) FROM payment_leg_journal WHERE request_id = j.request_id)
    AND j.state NOT IN (`+legTerminalSQL+`))`, pluginID).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("open payment legs of %s: %w", pluginID, err)
	}
	if open {
		return true, nil
	}
	attempts, err := NewPaymentAttemptRepo(r.db).ListNeedingAttention(ctx, now, "", 1)
	if err != nil {
		return false, err
	}
	return len(attempts) > 0, nil
}

// ActiveTenders counts the switched-on payment methods the plugin owns.
func (r *PluginOpenPaymentRepo) ActiveTenders(ctx context.Context, pluginID string) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_methods WHERE plugin_id = ? AND is_active = 1`, pluginID).Scan(&n); err != nil {
		return 0, fmt.Errorf("tenders of %s: %w", pluginID, err)
	}
	return n, nil
}
