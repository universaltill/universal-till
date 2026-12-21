package data

import (
	"context"
	"fmt"
	"time"
)

// A paid shop's promotions held in the cloud (ADR-0276, ADR-0255 class 3b).
// promotions has no rev column and the table is small, so the ledger
// promotions_cloud_uploads (migration 166) keeps the revision and content
// hash the cloud accepted per promo code; the uploader hashes the rows it
// would send and sends what differs. A promotion is deactivated, never
// deleted, so there are no tombstones.

// PromotionCloud is one promotion as the cloud holds it: every stored column
// except the sample-data flag (seeded sample promotions are not shop data).
type PromotionCloud struct {
	Code        string
	Type        string
	Value       int64
	Description string
	StartsAt    string
	EndsAt      string
	CustomerID  string
	IsActive    bool
}

// PromotionCloudLedger is what the cloud accepted for one code, and the last
// content it refused (RefusedHash, RefusedAt; "" when none).
type PromotionCloudLedger struct {
	Rev         int
	Hash        string
	RefusedHash string
	RefusedAt   string
}

// PromotionsForCloud lists every non-sample promotion, by code.
func (r *POSRepo) PromotionsForCloud(ctx context.Context) ([]PromotionCloud, error) {
	rows, err := r.db.QueryContext(ctx, `
SELECT code, type, value, COALESCE(description,''), COALESCE(starts_at,''), COALESCE(ends_at,''), COALESCE(customer_id,''), is_active
FROM promotions WHERE is_sample_data = 0 ORDER BY code`)
	if err != nil {
		return nil, fmt.Errorf("promotions for cloud: %w", err)
	}
	defer rows.Close()
	var out []PromotionCloud
	for rows.Next() {
		var p PromotionCloud
		var active int
		if err := rows.Scan(&p.Code, &p.Type, &p.Value, &p.Description, &p.StartsAt, &p.EndsAt, &p.CustomerID, &active); err != nil {
			return nil, fmt.Errorf("scan promotion for cloud: %w", err)
		}
		p.IsActive = active == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// PromotionsCloudLedger reads the whole ledger.
func (r *POSRepo) PromotionsCloudLedger(ctx context.Context) (map[string]PromotionCloudLedger, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT code, rev, content_hash, COALESCE(refused_hash, ''), COALESCE(refused_at, '') FROM promotions_cloud_uploads`)
	if err != nil {
		return nil, fmt.Errorf("promotions cloud ledger: %w", err)
	}
	defer rows.Close()
	out := map[string]PromotionCloudLedger{}
	for rows.Next() {
		var code string
		var l PromotionCloudLedger
		if err := rows.Scan(&code, &l.Rev, &l.Hash, &l.RefusedHash, &l.RefusedAt); err != nil {
			return nil, err
		}
		out[code] = l
	}
	return out, rows.Err()
}

// RecordPromotionCloudUpload upserts the ledger row for a code the cloud
// accepted.
func (r *POSRepo) RecordPromotionCloudUpload(ctx context.Context, code string, rev int, hash string, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO promotions_cloud_uploads (code, rev, content_hash, uploaded_at) VALUES (?, ?, ?, ?)
ON CONFLICT (code) DO UPDATE SET rev = excluded.rev, content_hash = excluded.content_hash, uploaded_at = excluded.uploaded_at,
  refused_hash = NULL, refused_at = NULL`,
		code, rev, hash, at.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("record promotion cloud upload: %w", err)
	}
	return nil
}

// RecordPromotionCloudRefused marks content the cloud refused for a code: the
// accepted rev and hash stay (0 and "" for a code it never held), so the code
// is not held in that form; it is offered again after the back-off or when it
// changes.
func (r *POSRepo) RecordPromotionCloudRefused(ctx context.Context, code, hash string, at time.Time) error {
	ts := at.UTC().Format(time.RFC3339)
	_, err := r.db.ExecContext(ctx, `
INSERT INTO promotions_cloud_uploads (code, rev, content_hash, uploaded_at, refused_hash, refused_at) VALUES (?, 0, '', ?, ?, ?)
ON CONFLICT (code) DO UPDATE SET refused_hash = excluded.refused_hash, refused_at = excluded.refused_at`,
		code, ts, hash, ts)
	if err != nil {
		return fmt.Errorf("record promotion cloud refused: %w", err)
	}
	return nil
}

// PromotionCloudRev is the revision the cloud holds for a code (0 = none).
func (r *POSRepo) PromotionCloudRev(ctx context.Context, code string) (int, error) {
	l, err := r.PromotionsCloudLedger(ctx)
	return l[code].Rev, err
}

// ResetPromotionsCloud forgets what the cloud holds (the till moved shops).
func (r *POSRepo) ResetPromotionsCloud(ctx context.Context) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM promotions_cloud_uploads`); err != nil {
		return fmt.Errorf("reset promotions cloud: %w", err)
	}
	return nil
}
