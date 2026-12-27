package data

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// OptionTaxCodeCap is the capability an additional till reports on its ping
// once it charges the tax code of a modifier option (ADR-0294).
const OptionTaxCodeCap = "tax.option_code.v1"

// OptionTaxMinTillVersion is the first release with OptionTaxCodeCap, for texts.
const OptionTaxMinTillVersion = "0.47.0"

// optionTaxSilentAfter: a till not heard from for this long counts as too old
// until a person confirms that it is no longer used.
const optionTaxSilentAfter = 30 * 24 * time.Hour

// OptionTaxTill is an additional till that stands in the way of a tax code on
// an option.
type OptionTaxTill struct {
	ID, Name, DeviceID string
	Silent             bool // not heard from for optionTaxSilentAfter; may be confirmed as unused
	Old                bool // does not report OptionTaxCodeCap: charges the item's tax code
}

// OptionTaxTills lists, by name, the enrolled tills that do not charge an
// option's tax code or have been silent for long. A till confirmed as unused is
// left out until it is heard from again.
func (r *TillsRepo) OptionTaxTills(ctx context.Context, now time.Time) ([]OptionTaxTill, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT t.id, t.name, COALESCE(t.device_id, ''), COALESCE(t.last_seen_at, t.enrolled_at), COALESCE(c.caps, ''), COALESCE(c.unused_at, '')
FROM tills t LEFT JOIN till_capabilities c ON c.till_id = t.id ORDER BY t.name, t.id`)
	if err != nil {
		return nil, fmt.Errorf("option tax tills: %w", err)
	}
	defer rows.Close()
	var out []OptionTaxTill
	for rows.Next() {
		var t OptionTaxTill
		var seen, caps, unused string
		if err := rows.Scan(&t.ID, &t.Name, &t.DeviceID, &seen, &caps, &unused); err != nil {
			return nil, fmt.Errorf("option tax tills: %w", err)
		}
		at := parseBearerTime(seen)
		if at.IsZero() { // never seen since it joined: enrolled_at is SQLite's own form
			at, _ = time.Parse(time.DateTime, seen)
		}
		t.Silent = now.Sub(at) > optionTaxSilentAfter
		t.Old = !strings.Contains(" "+caps+" ", " "+OptionTaxCodeCap+" ")
		if (!t.Silent && !t.Old) || (unused != "" && !at.After(parseBearerTime(unused))) {
			continue
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ConfirmTillUnused records that a person said a long silent till is no longer
// used. false = there is no such till, or it is not silent.
func (r *TillsRepo) ConfirmTillUnused(ctx context.Context, id string, now time.Time) (bool, error) {
	list, err := r.OptionTaxTills(ctx, now)
	if err != nil {
		return false, err
	}
	for _, t := range list {
		if t.ID != id || !t.Silent {
			continue
		}
		at := now.UTC().Format(time.RFC3339)
		if _, err := r.db.ExecContext(ctx, `
INSERT INTO till_capabilities (till_id, updated_at, unused_at) VALUES (?, ?, ?)
ON CONFLICT(till_id) DO UPDATE SET unused_at = excluded.unused_at`, id, at, at); err != nil {
			return false, fmt.Errorf("confirm till unused: %w", err)
		}
		return true, nil
	}
	return false, nil
}

// TillsWithoutOptionTax names the tills that charge the item's tax code
// although an option of the shop has its own; none while no option has one.
func (r *TillsRepo) TillsWithoutOptionTax(ctx context.Context, now time.Time) ([]string, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM item_modifier_options WHERE tax_code_id IS NOT NULL LIMIT 1`).Scan(&one)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tills without option tax: %w", err)
	}
	list, err := r.OptionTaxTills(ctx, now)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, t := range list {
		if t.Old {
			names = append(names, t.Name)
		}
	}
	return names, nil
}
