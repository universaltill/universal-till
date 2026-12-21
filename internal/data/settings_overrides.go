package data

import (
	"context"
	"database/sql"
	"time"

	"github.com/universaltill/universal-till/internal/shopoverrides"
)

// The settings write path keeps the shop's overrides document in step
// (ADR-0254 decision 8, ut-docs#8123): a save of a template-defaultable key
// whose value changed becomes an override when it differs from the baseline
// the shop type gave, and drops it when it is back at the baseline. It runs
// in the same transaction as the write, on the main or single till only (an
// additional till receives the document with the admin bundle), and not when
// the writer supplies the document itself (a reset, a tile hide, a mirror).

func txGet(ctx context.Context, tx SyncQuerier, key string) (string, error) {
	var v string
	err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// trackedOverrideChanges returns the flagged keys of kv whose stored value is
// about to change, with their new values; nil when nothing needs tracking.
func trackedOverrideChanges(ctx context.Context, tx SyncQuerier, kv map[string]string) (map[string]string, error) {
	if _, supplied := kv[shopoverrides.Key]; supplied {
		return nil, nil
	}
	var out map[string]string
	for k, nv := range kv {
		if !shopoverrides.IsTemplateDefault(k) {
			continue
		}
		old, err := txGet(ctx, tx, k)
		if err != nil {
			return nil, err
		}
		if old == nv {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = nv
	}
	if out == nil {
		return nil, nil
	}
	if primary, err := txGet(ctx, tx, "sync.primary_url"); err != nil || primary != "" {
		return nil, err // an additional till never edits the shop's document
	}
	return out, nil
}

// writeOverrideChanges applies changed to the stored document (after the
// values themselves were written).
func writeOverrideChanges(ctx context.Context, tx SyncQuerier, kv, changed map[string]string, now time.Time) error {
	ledger, ok := kv[shopoverrides.LedgerKey]
	if !ok {
		var err error
		if ledger, err = txGet(ctx, tx, shopoverrides.LedgerKey); err != nil {
			return err
		}
	}
	baseline, have := shopoverrides.LedgerSeeded(ledger)
	if !have {
		return nil
	}
	raw, err := txGet(ctx, tx, shopoverrides.Key)
	if err != nil {
		return err
	}
	doc := shopoverrides.Parse(raw)
	if !shopoverrides.ApplyValueChanges(&doc, true, baseline, changed, now) {
		return nil
	}
	_, err = tx.ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at
`, shopoverrides.Key, doc.Encode(), now)
	return err
}
