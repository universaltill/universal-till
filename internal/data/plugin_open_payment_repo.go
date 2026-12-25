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

// pluginMethodsSQL lists the payment method ids of a plugin's tenders: the
// method rows it owns, and its payment entries (payment_methods.id is the
// entry key), so a method row without an owner still counts (review L1).
// Takes the plugin id twice.
const pluginMethodsSQL = `SELECT id FROM payment_methods WHERE plugin_id = ?
  UNION SELECT key FROM plugin_entries WHERE plugin_id = ? AND type = 'payment'`

// holdFinalSQL are the final states of a held payment (payment_holds, PR 3143,
// ADR-0201 section 3). Every other state is money on a card or an unclear
// answer, so it is open: placing, held, capturing, releasing, unknown.
const holdFinalSQL = `'captured','released','gone','declined'`

// HasOpenPayment is true while a payment or refund leg of one of the plugin's
// tenders has no final state in the payment leg journal, a hold of one of its
// tenders is not final (money held on a card waiting to be captured), or any
// tap payment waits for a manager. Tap attempts carry a provider name and no
// plugin id, so one of another provider blocks too: the safe direction.
func (r *PluginOpenPaymentRepo) HasOpenPayment(ctx context.Context, pluginID string, now time.Time) (bool, error) {
	var open bool
	// NOT IN the final states, so a state added later blocks until somebody
	// decides that it is final.
	err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM payment_leg_journal j
  WHERE j.method_id IN (`+pluginMethodsSQL+`)
    AND j.seq = (SELECT MAX(seq) FROM payment_leg_journal WHERE request_id = j.request_id)
    AND j.state NOT IN (`+legTerminalSQL+`))`, pluginID, pluginID).Scan(&open)
	if err != nil {
		return false, fmt.Errorf("open payment legs of %s: %w", pluginID, err)
	}
	if open {
		return true, nil
	}
	if open, err = r.hasOpenHold(ctx, pluginID); err != nil || open {
		return open, err
	}
	attempts, err := NewPaymentAttemptRepo(r.db).ListNeedingAttention(ctx, now, "", 1)
	if err != nil {
		return false, err
	}
	return len(attempts) > 0, nil
}

// hasOpenHold reads payment_holds when the table exists. It comes with held
// payments (PR 3143); until that merges there is nothing to read.
func (r *PluginOpenPaymentRepo) hasOpenHold(ctx context.Context, pluginID string) (bool, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'payment_holds'`).Scan(&n); err != nil {
		return false, fmt.Errorf("look for payment_holds: %w", err)
	}
	if n == 0 {
		return false, nil
	}
	var open bool
	if err := r.db.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM payment_holds
  WHERE method_id IN (`+pluginMethodsSQL+`) AND state NOT IN (`+holdFinalSQL+`))`, pluginID, pluginID).Scan(&open); err != nil {
		return false, fmt.Errorf("open holds of %s: %w", pluginID, err)
	}
	return open, nil
}

// ActiveTenders counts the switched-on payment methods the plugin owns.
func (r *PluginOpenPaymentRepo) ActiveTenders(ctx context.Context, pluginID string) (int, error) {
	var n int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_methods WHERE plugin_id = ? AND is_active = 1`, pluginID).Scan(&n); err != nil {
		return 0, fmt.Errorf("tenders of %s: %w", pluginID, err)
	}
	return n, nil
}
