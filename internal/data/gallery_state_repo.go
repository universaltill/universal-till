package data

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Gallery file states (migration 141, ut-docs#7101). A picture file that has
// no gallery_file_state row (the primary thumb.png, or a file from before the
// table existed) counts as GalleryReady.
const (
	GalleryPending = "pending"
	GalleryReady   = "ready"
	GalleryEvicted = "evicted"
	GalleryFailed  = "failed"
)

// MaxGalleryExtrasPerTill bounds the downloaded extra pictures on one till
// (the cloud's per-store cap, ADR-0218); the least recently used go first.
const MaxGalleryExtrasPerTill = 500

// GalleryFileState is one extra picture's download state.
type GalleryFileState struct {
	Path       string
	SHA256     string
	Bytes      int64
	State      string
	Attempts   int
	LastUsedAt int64
}

// GalleryFileSpec is one picture a directive says the gallery holds.
type GalleryFileSpec struct {
	Path   string
	SHA256 string
}

// GalleryTotals sums the state table: Files and Bytes are the downloaded
// (ready) extras, Pending and Failed their counts.
type GalleryTotals struct {
	Files, Bytes, Pending, Failed int64
}

// GalleryView is one picture as the viewer shows it.
type GalleryView struct {
	Position int
	Path     string
	Alt      string
	State    string
}

// scopeMatch selects the paths under a prefix. substr, not LIKE: ids may
// contain '_' or '%'.
const scopeMatch = `substr(path, 1, ?) = ?`

// SyncGalleryStates makes the state rows under scope (a path prefix such as
// "/public/assets/items/<id>/g-" or ".../v-<variant>-") match specs: a path
// not listed is dropped, a new one starts pending, one already known keeps its
// state unless it failed (a new directive resets failed to pending).
func (r *CatalogRepo) SyncGalleryStates(ctx context.Context, scope string, specs []GalleryFileSpec) error {
	if scope == "" {
		return errors.New("scope required")
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("gallery states: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	want := map[string]bool{}
	for _, s := range specs {
		if !strings.HasPrefix(s.Path, scope) {
			return fmt.Errorf("gallery file %q is outside %q", s.Path, scope)
		}
		want[s.Path] = true
	}
	rows, err := tx.QueryContext(ctx, `SELECT path FROM gallery_file_state WHERE `+scopeMatch, len(scope), scope)
	if err != nil {
		return fmt.Errorf("gallery states: read: %w", err)
	}
	var drop []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		if !want[p] {
			drop = append(drop, p)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, p := range drop {
		if _, err := tx.ExecContext(ctx, `DELETE FROM gallery_file_state WHERE path = ?`, p); err != nil {
			return fmt.Errorf("gallery states: drop: %w", err)
		}
	}
	for _, s := range specs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO gallery_file_state (path, sha256, state) VALUES (?, ?, 'pending')
			 ON CONFLICT(path) DO UPDATE SET
			   sha256 = excluded.sha256,
			   state = CASE WHEN state = 'failed' THEN 'pending' ELSE state END,
			   attempts = CASE WHEN state = 'failed' THEN 0 ELSE attempts END`, s.Path, s.SHA256); err != nil {
			return fmt.Errorf("gallery states: upsert: %w", err)
		}
	}
	return tx.Commit()
}

// GalleryStates returns the state rows of the given paths (missing = untracked).
func (r *CatalogRepo) GalleryStates(ctx context.Context, paths []string) (map[string]GalleryFileState, error) {
	out := make(map[string]GalleryFileState, len(paths))
	for _, p := range paths {
		var s GalleryFileState
		err := r.db.QueryRowContext(ctx,
			`SELECT path, sha256, bytes, state, attempts, last_used_at FROM gallery_file_state WHERE path = ?`, p).
			Scan(&s.Path, &s.SHA256, &s.Bytes, &s.State, &s.Attempts, &s.LastUsedAt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return nil, fmt.Errorf("gallery states: read: %w", err)
		}
		out[p] = s
	}
	return out, nil
}

// PendingGalleryFiles returns up to limit pending files, oldest path first.
func (r *CatalogRepo) PendingGalleryFiles(ctx context.Context, limit int) ([]GalleryFileState, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT path, sha256, bytes, state, attempts, last_used_at FROM gallery_file_state
		 WHERE state = 'pending' AND sha256 <> '' ORDER BY path LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("gallery states: pending: %w", err)
	}
	defer rows.Close()
	return scanGalleryStates(rows)
}

// EvictCandidates returns up to limit ready files, least recently used first.
func (r *CatalogRepo) EvictCandidates(ctx context.Context, limit int) ([]GalleryFileState, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT path, sha256, bytes, state, attempts, last_used_at FROM gallery_file_state
		 WHERE state = 'ready' ORDER BY last_used_at, path LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("gallery states: candidates: %w", err)
	}
	defer rows.Close()
	return scanGalleryStates(rows)
}

type galleryStateRows interface {
	Next() bool
	Scan(...any) error
	Err() error
}

func scanGalleryStates(rows galleryStateRows) ([]GalleryFileState, error) {
	var out []GalleryFileState
	for rows.Next() {
		var s GalleryFileState
		if err := rows.Scan(&s.Path, &s.SHA256, &s.Bytes, &s.State, &s.Attempts, &s.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// SetGalleryState records a download outcome for one tracked file. An unknown
// path is a no-op (the gallery was replaced meanwhile).
func (r *CatalogRepo) SetGalleryState(ctx context.Context, path, state string, bytes int64, attempts int, now int64) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE gallery_file_state SET state = ?, bytes = ?, attempts = ?, last_used_at = ? WHERE path = ?`,
		state, bytes, attempts, now, path); err != nil {
		return fmt.Errorf("gallery states: set: %w", err)
	}
	return nil
}

// RegisterReadyGalleryFile tracks a file already on disk that has no state row
// (an extra picture saved before migration 141) so the disk budget covers it.
func (r *CatalogRepo) RegisterReadyGalleryFile(ctx context.Context, path string, bytes, now int64) error {
	if _, err := r.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO gallery_file_state (path, sha256, bytes, state, last_used_at) VALUES (?, '', ?, 'ready', ?)`,
		path, bytes, now); err != nil {
		return fmt.Errorf("gallery states: register: %w", err)
	}
	return nil
}

// TouchGalleryFile stamps last_used_at, only when the stored stamp is more
// than an hour old, so viewing a picture is not a write per view.
func (r *CatalogRepo) TouchGalleryFile(ctx context.Context, path string, now int64) error {
	if _, err := r.db.ExecContext(ctx,
		`UPDATE gallery_file_state SET last_used_at = ? WHERE path = ? AND last_used_at < ?`, now, path, now-3600); err != nil {
		return fmt.Errorf("gallery states: touch: %w", err)
	}
	return nil
}

// RequeueGalleryFile asks the fetcher to download an evicted or failed file
// again (state pending, attempts 0). The caller asks only for a picture whose
// file is not on disk, so a "ready" row is requeued too: its file went missing
// (removed by hand, a restore without the asset folder). False when the file
// is unknown, already pending, or has no known checksum.
func (r *CatalogRepo) RequeueGalleryFile(ctx context.Context, path string) (bool, error) {
	res, err := r.db.ExecContext(ctx,
		`UPDATE gallery_file_state SET state = 'pending', attempts = 0
		 WHERE path = ? AND state IN ('evicted','failed','ready') AND sha256 <> ''`, path)
	if err != nil {
		return false, fmt.Errorf("gallery states: requeue: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// GalleryTotals sums the state table.
func (r *CatalogRepo) GalleryTotals(ctx context.Context) (GalleryTotals, error) {
	var t GalleryTotals
	err := r.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(state='ready'),0), COALESCE(SUM(CASE WHEN state='ready' THEN bytes ELSE 0 END),0),
		        COALESCE(SUM(state='pending'),0), COALESCE(SUM(state='failed'),0) FROM gallery_file_state`).
		Scan(&t.Files, &t.Bytes, &t.Pending, &t.Failed)
	if err != nil {
		return t, fmt.Errorf("gallery states: totals: %w", err)
	}
	return t, nil
}

// UntrackedGalleryPaths lists gallery/variant picture paths that have no
// state row (pictures saved before migration 141), up to limit.
func (r *CatalogRepo) UntrackedGalleryPaths(ctx context.Context, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT i.path FROM item_images i LEFT JOIN gallery_file_state g ON g.path = i.path
		 WHERE i.role IN ('gallery','variant') AND g.path IS NULL ORDER BY i.path LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("gallery states: untracked: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GalleryItemIDs lists items that have gallery rows (for the manifest pass).
func (r *CatalogRepo) GalleryItemIDs(ctx context.Context) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT item_id FROM item_images WHERE role IN ('gallery','variant') ORDER BY item_id`)
	if err != nil {
		return nil, fmt.Errorf("gallery states: items: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// VariantGalleryIDs lists the variants of an item that have gallery rows.
func (r *CatalogRepo) VariantGalleryIDs(ctx context.Context, itemID string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT variant_id FROM item_images WHERE item_id = ? AND role = 'variant' ORDER BY variant_id`, itemID)
	if err != nil {
		return nil, fmt.Errorf("gallery states: variants: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *CatalogRepo) withStates(ctx context.Context, imgs []GalleryImage) ([]GalleryView, error) {
	paths := make([]string, len(imgs))
	for i, g := range imgs {
		paths[i] = g.Path
	}
	st, err := r.GalleryStates(ctx, paths)
	if err != nil {
		return nil, err
	}
	out := make([]GalleryView, len(imgs))
	for i, g := range imgs {
		state := GalleryReady
		if s, ok := st[g.Path]; ok {
			state = s.State
		}
		out[i] = GalleryView{Position: g.Position, Path: g.Path, Alt: g.Alt, State: state}
	}
	return out, nil
}

// ItemGalleryView is ItemGallery with each picture's download state.
func (r *CatalogRepo) ItemGalleryView(ctx context.Context, itemID string) ([]GalleryView, error) {
	imgs, err := r.ItemGallery(ctx, itemID)
	if err != nil {
		return nil, err
	}
	return r.withStates(ctx, imgs)
}

// VariantGalleryView is VariantGallery with each picture's download state.
func (r *CatalogRepo) VariantGalleryView(ctx context.Context, itemID, variantID string) ([]GalleryView, error) {
	imgs, err := r.VariantGallery(ctx, itemID, variantID)
	if err != nil {
		return nil, err
	}
	return r.withStates(ctx, imgs)
}

// ItemIDsWithGallery reports which of itemIDs have more than one picture
// (a 'gallery' row beyond the primary thumbnail), for the sell screen's
// "Photos" tile action (ut-docs#7101). The caller chunks large id sets.
func (r *CatalogRepo) ItemIDsWithGallery(ctx context.Context, itemIDs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(itemIDs) == 0 {
		return out, nil
	}
	ph, args := inPlaceholders(itemIDs)
	rows, err := r.db.QueryContext(ctx,
		`SELECT DISTINCT item_id FROM item_images WHERE role = 'gallery' AND item_id IN (`+ph+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("item ids with gallery: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// GalleryPathListed reports whether an item_images row still names path (the
// item and its gallery still exist). Indexed by item_id.
func (r *CatalogRepo) GalleryPathListed(ctx context.Context, itemID, path string) (bool, error) {
	var one int
	err := r.db.QueryRowContext(ctx, `SELECT 1 FROM item_images WHERE item_id = ? AND path = ? LIMIT 1`, itemID, path).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("gallery states: listed: %w", err)
	}
	return true, nil
}

// DropGalleryState forgets one tracked file (its gallery row is gone).
func (r *CatalogRepo) DropGalleryState(ctx context.Context, path string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM gallery_file_state WHERE path = ?`, path); err != nil {
		return fmt.Errorf("gallery states: drop: %w", err)
	}
	return nil
}

// OrphanGalleryStates lists up to limit tracked paths no item_images row names
// any more (the item was deleted: item_images cascades, this table has no
// foreign key), for the fetcher's start-up pass to drop with their files.
func (r *CatalogRepo) OrphanGalleryStates(ctx context.Context, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT g.path FROM gallery_file_state g
		 WHERE NOT EXISTS (SELECT 1 FROM item_images i WHERE i.path = g.path) ORDER BY g.path LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("gallery states: orphans: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
