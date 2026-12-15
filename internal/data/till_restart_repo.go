package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// TillRestart is the last manager restart's audit row, minus who approved it
// (ut-docs#8118): the approver is never selected.
type TillRestart struct {
	At        time.Time
	Mechanism string // raw payload value; the caller sanitises
	Platform  string
}

// LastTillRestartSince returns the newest settings/till_restart audit row at
// or after since. ok is false (with a nil error) when there is none. A
// missing or malformed payload yields empty Mechanism/Platform, still ok.
func (r *POSRepo) LastTillRestartSince(ctx context.Context, since time.Time) (TillRestart, bool, error) {
	var created string
	var payload sql.NullString
	err := r.db.QueryRowContext(ctx, `
SELECT created_at, data_json FROM audit_log
WHERE entity_type = 'settings' AND action = 'till_restart'
  AND datetime(created_at) >= datetime(?)
ORDER BY datetime(created_at) DESC, rowid DESC LIMIT 1`,
		since.UTC().Format(time.RFC3339)).Scan(&created, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return TillRestart{}, false, nil
	}
	if err != nil {
		return TillRestart{}, false, fmt.Errorf("last till restart: %w", err)
	}
	at, perr := time.Parse(time.RFC3339, created)
	if perr != nil {
		return TillRestart{}, false, nil
	}
	out := TillRestart{At: at.UTC()}
	if payload.Valid {
		var p struct {
			Mechanism string `json:"mechanism"`
			Platform  string `json:"platform"`
		}
		if json.Unmarshal([]byte(payload.String), &p) == nil {
			out.Mechanism, out.Platform = p.Mechanism, p.Platform
		}
	}
	return out, true, nil
}
