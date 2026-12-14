package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ItemPhotoOutboxRepo is the additional till's queue of item photos not yet
// handed to the main till (migration 159). One row per item: a newer photo
// replaces the older one still waiting.
type ItemPhotoOutboxRepo struct{ db *sql.DB }

func NewItemPhotoOutboxRepo(db *sql.DB) *ItemPhotoOutboxRepo { return &ItemPhotoOutboxRepo{db: db} }

// QueuedItemPhoto is one waiting photo.
type QueuedItemPhoto struct {
	ItemID    string
	PNG       []byte
	CreatedAt string
}

// Put queues (or replaces) the photo for itemID.
func (r *ItemPhotoOutboxRepo) Put(ctx context.Context, itemID string, png []byte, now time.Time) error {
	if itemID == "" || len(png) == 0 {
		return errors.New("item photo outbox: item id and photo required")
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO item_photo_outbox (item_id, png, created_at, attempts) VALUES (?, ?, ?, 0)
		 ON CONFLICT(item_id) DO UPDATE SET png = excluded.png, created_at = excluded.created_at, attempts = 0`,
		itemID, png, now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("item photo outbox put: %w", err)
	}
	return nil
}

// List returns up to limit waiting photos, oldest first.
func (r *ItemPhotoOutboxRepo) List(ctx context.Context, limit int) ([]QueuedItemPhoto, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT item_id, png, created_at FROM item_photo_outbox ORDER BY created_at, item_id LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("item photo outbox list: %w", err)
	}
	defer rows.Close()
	var out []QueuedItemPhoto
	for rows.Next() {
		var q QueuedItemPhoto
		if err := rows.Scan(&q.ItemID, &q.PNG, &q.CreatedAt); err != nil {
			return nil, fmt.Errorf("item photo outbox list: %w", err)
		}
		out = append(out, q)
	}
	return out, rows.Err()
}

// Delete removes the row only when it still holds the version the caller
// sent (createdAt), so a photo queued meanwhile stays queued.
func (r *ItemPhotoOutboxRepo) Delete(ctx context.Context, itemID, createdAt string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM item_photo_outbox WHERE item_id = ? AND created_at = ?`, itemID, createdAt)
	return err
}

// Failed counts one failed attempt (informational).
func (r *ItemPhotoOutboxRepo) Failed(ctx context.Context, itemID string) {
	_, _ = r.db.ExecContext(ctx, `UPDATE item_photo_outbox SET attempts = attempts + 1 WHERE item_id = ?`, itemID)
}

// dropPendingItemPhotos removes from the bundle's item_images rows of items
// whose photo this till still has to hand to the main: the pull must neither
// prune the local thumbnail row nor replace it with the main's older one.
func dropPendingItemPhotos(ctx context.Context, tx *sql.Tx, bundle *AdminBundle) error {
	recs, ok := bundle.Tables["item_images"]
	if !ok || len(recs) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT item_id FROM item_photo_outbox`)
	if err != nil {
		return fmt.Errorf("pending item photos: %w", err)
	}
	pending := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		pending[id] = true
	}
	rows.Close()
	if len(pending) == 0 {
		return nil
	}
	kept := make([]map[string]any, 0, len(recs))
	for _, rec := range recs {
		if !pending[fmt.Sprint(rec["item_id"])] {
			kept = append(kept, rec)
		}
	}
	bundle.Tables["item_images"] = kept
	return nil
}
