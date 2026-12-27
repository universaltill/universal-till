package data

import (
	"context"
	"fmt"
)

// SigningOutageExport is one outage as an export carries it (ut-docs#8218). An
// outage that still lasts has no end and no length.
type SigningOutageExport struct {
	ID              string  `json:"id"`
	StartedAt       string  `json:"started_at"`
	EndedAt         *string `json:"ended_at"`
	DurationSeconds *int64  `json:"duration_seconds"`
	Reason          string  `json:"reason"`
	UnsignedCount   int     `json:"unsigned_count"`
}

// SigningOutagesInDays lists the outages that overlap the days [from, to],
// oldest first, never nil; an empty bound is open. The days are UTC days, or
// the shop's local days with local.
func (r *POSRepo) SigningOutagesInDays(ctx context.Context, from, to string, local bool) ([]SigningOutageExport, error) {
	zone := ""
	if local {
		zone = ", 'localtime'"
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT o.id, o.started_at, COALESCE(o.ended_at, ''), o.reason,
       CASE WHEN o.ended_at IS NULL THEN
         (SELECT COUNT(DISTINCT a.entity_id) FROM audit_log a
          WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing'
            AND datetime(a.created_at) >= datetime(o.started_at))
       ELSE o.unsigned_count END
FROM fiscal_signing_outages o
WHERE (?1 = '' OR o.ended_at IS NULL OR date(o.ended_at`+zone+`) >= ?1)
  AND (?2 = '' OR date(o.started_at`+zone+`) <= ?2)
ORDER BY o.started_at, o.id`, from, to)
	if err != nil {
		return nil, fmt.Errorf("signing outages for export: %w", err)
	}
	defer rows.Close()
	out := []SigningOutageExport{}
	for rows.Next() {
		var o SigningOutage
		if err := rows.Scan(&o.ID, &o.StartedAt, &o.EndedAt, &o.Reason, &o.UnsignedCount); err != nil {
			return nil, fmt.Errorf("scan signing outage: %w", err)
		}
		e := SigningOutageExport{ID: o.ID, StartedAt: o.StartedAt, Reason: o.Reason, UnsignedCount: o.UnsignedCount}
		if o.EndedAt != "" {
			end := o.EndedAt
			e.EndedAt = &end
		}
		if d, ok := o.DurationSeconds(); ok {
			e.DurationSeconds = &d
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
