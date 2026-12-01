package data

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/notify"
)

// The notify.Store half of NotificationRepo (ADR-0193, ut-docs#6384): rows
// this till raises itself, and the viewer-scoped reads of the centre. The
// cloud half is in notifications_repo.go.

var _ notify.Store = (*NotificationRepo)(nil)

// evictRank: 0 read or dismissed, 1 expired, 2 unread non-critical
// non-pinned, 3 unread critical or pinned. One function for Mirror and Raise
// (ADR-0176 §3 order kept).
func evictRank(read, expired bool, sev string, pinned bool) int {
	switch {
	case read:
		return 0
	case expired:
		return 1
	case sev != string(notify.SevCritical) && !pinned:
		return 2
	}
	return 3
}

type evictCand struct {
	id      string
	size    int
	rank    int
	created string
	source  string
}

func sortCands(list []evictCand) {
	sort.Slice(list, func(i, j int) bool {
		if list[i].rank != list[j].rank {
			return list[i].rank < list[j].rank
		}
		if list[i].created != list[j].created {
			return list[i].created < list[j].created
		}
		return list[i].id < list[j].id
	})
}

// evict enforces, inside tx, the row and byte caps and (when source is
// non-empty and perSource > 0) the per-source cap, and returns the ids it
// deleted: lowest rank first, oldest created_at first within a rank, so a
// rank-3 row (unread critical or pinned) goes last.
func (r *NotificationRepo) evict(ctx context.Context, tx *sql.Tx, now time.Time, source string, perSource, maxRows, maxBytes int) ([]string, error) {
	// length(CAST(x AS BLOB)) counts bytes; length(x) on TEXT counts
	// characters, which would let a four-byte-per-rune body take 4x the
	// budget (ADR-0176 §3 is a byte bound).
	rows, err := tx.QueryContext(ctx, `SELECT id,
 length(CAST(title AS BLOB))+length(CAST(body AS BLOB))+length(CAST(link_json AS BLOB))+length(CAST(sender_name AS BLOB))
  +length(CAST(msg_params AS BLOB))+length(CAST(target_params AS BLOB))+length(CAST(dedupe_key AS BLOB))+length(CAST(msg_key AS BLOB)),
 severity, (read_at IS NOT NULL OR dismissed_at IS NOT NULL), expires_at <= ?, created_at, pinned, source FROM notifications`, noticeFmt(now))
	if err != nil {
		return nil, fmt.Errorf("notifications evict: %w", err)
	}
	var cs []evictCand
	total := 0
	for rows.Next() {
		var c evictCand
		var sev string
		var read, expired, pinned bool
		if err := rows.Scan(&c.id, &c.size, &sev, &read, &expired, &c.created, &pinned, &c.source); err != nil {
			_ = rows.Close()
			return nil, err
		}
		c.rank = evictRank(read, expired, sev, pinned)
		total += c.size
		cs = append(cs, c)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	var deleted []string
	del := func(c evictCand) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM notifications WHERE id = ?`, c.id); err != nil {
			return fmt.Errorf("notifications evict: %w", err)
		}
		deleted = append(deleted, c.id)
		total -= c.size
		return nil
	}
	if source != "" && perSource > 0 {
		var mine []evictCand
		for _, c := range cs {
			if c.source == source {
				mine = append(mine, c)
			}
		}
		sortCands(mine)
		gone := map[string]bool{}
		for len(mine) > perSource {
			if mine[0].rank == 3 {
				// Every candidate is unread critical or pinned: nothing may
				// be evicted to make room, so the raise is refused.
				return nil, notify.ErrProducerCap
			}
			if err := del(mine[0]); err != nil {
				return nil, err
			}
			gone[mine[0].id] = true
			mine = mine[1:]
		}
		if len(gone) > 0 {
			rest := cs[:0:0]
			for _, c := range cs {
				if !gone[c.id] {
					rest = append(rest, c)
				}
			}
			cs = rest
		}
	}
	sortCands(cs)
	for len(cs) > 0 && (len(cs) > maxRows || total > maxBytes) {
		if err := del(cs[0]); err != nil {
			return nil, err
		}
		cs = cs[1:]
	}
	return deleted, nil
}

func newLocalID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "l-" + hex.EncodeToString(b[:]), nil
}

// Upsert implements notify.Store.
func (r *NotificationRepo) Upsert(ctx context.Context, rec notify.Record, lim notify.Limits, now time.Time) (string, bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("notifications upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	expires := notify.NoExpiry
	if !rec.ExpiresAt.IsZero() {
		expires = noticeFmt(rec.ExpiresAt)
	}
	changed := false
	var id, oVariant, oParams, oTarget, oTParams, oSev, oPerm string
	var oPinned bool
	err = tx.QueryRowContext(ctx, `SELECT id, msg_key, msg_params, target_route, target_params, severity, pinned, required_permission
 FROM notifications WHERE kind = ? AND dedupe_key = ? AND source <> 'cloud_notice'`, rec.Kind, rec.Key).
		Scan(&id, &oVariant, &oParams, &oTarget, &oTParams, &oSev, &oPinned, &oPerm)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if id, err = newLocalID(); err != nil {
			return "", false, fmt.Errorf("notifications upsert: %w", err)
		}
		ts := noticeFmt(now)
		if _, err = tx.ExecContext(ctx, `INSERT INTO notifications
 (id, source, kind, dedupe_key, msg_key, msg_params, target_route, target_params, pinned, required_permission,
  severity, starts_at, expires_at, created_at, received_at)
 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			id, string(rec.Source), rec.Kind, rec.Key, rec.Variant, rec.ParamsJSON, rec.Target, rec.TargetParams,
			rec.Pinned, rec.Permission, string(rec.Severity), ts, expires, ts, ts); err != nil {
			return "", false, fmt.Errorf("notifications upsert: %w", err)
		}
		changed = true
	case err != nil:
		return "", false, fmt.Errorf("notifications upsert: %w", err)
	default:
		if oVariant != rec.Variant || oParams != rec.ParamsJSON || oTarget != rec.Target || oTParams != rec.TargetParams ||
			oSev != string(rec.Severity) || oPinned != rec.Pinned || oPerm != rec.Permission {
			// read_at / dismissed_at are kept: the same fact, refreshed.
			if _, err = tx.ExecContext(ctx, `UPDATE notifications SET msg_key=?, msg_params=?, target_route=?, target_params=?,
 severity=?, pinned=?, required_permission=? WHERE id = ?`,
				rec.Variant, rec.ParamsJSON, rec.Target, rec.TargetParams, string(rec.Severity), rec.Pinned, rec.Permission, id); err != nil {
				return "", false, fmt.Errorf("notifications upsert: %w", err)
			}
			changed = true
		}
	}
	if rec.Supersedes {
		res, err := tx.ExecContext(ctx, `DELETE FROM notifications WHERE kind = ? AND dedupe_key <> ? AND source <> 'cloud_notice'`, rec.Kind, rec.Key)
		if err != nil {
			return "", false, fmt.Errorf("notifications upsert: %w", err)
		}
		if n, _ := res.RowsAffected(); n > 0 {
			changed = true
		}
	}
	if !changed {
		return id, false, nil
	}
	deleted, err := r.evict(ctx, tx, now, string(rec.Source), lim.MaxPerSource, lim.MaxRows, lim.MaxBytes)
	if err != nil {
		return "", false, err
	}
	for _, d := range deleted {
		if d == id {
			// The new row was the first thing the caps would remove: the
			// store holds only unread critical or pinned rows (or the
			// producer's own quota is all of them). Drop the raise.
			if lim.MaxPerSource > 0 && sourceFull(ctx, tx, string(rec.Source), lim.MaxPerSource) {
				return "", false, notify.ErrProducerCap
			}
			return "", false, notify.ErrFull
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("notifications upsert: %w", err)
	}
	return id, true, nil
}

// sourceFull reports whether source holds lim rows.
func sourceFull(ctx context.Context, tx *sql.Tx, source string, lim int) bool {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE source = ?`, source).Scan(&n); err != nil {
		return false
	}
	return n >= lim
}

// DeleteKind implements notify.Store (key "" = every row of the kind).
func (r *NotificationRepo) DeleteKind(ctx context.Context, kind, key string) (int64, error) {
	q, args := `DELETE FROM notifications WHERE kind = ? AND source <> 'cloud_notice'`, []any{kind}
	if key != "" {
		q += ` AND dedupe_key = ?`
		args = append(args, key)
	}
	res, err := r.db.ExecContext(ctx, q, args...)
	if err != nil {
		return 0, fmt.Errorf("notifications resolve: %w", err)
	}
	return res.RowsAffected()
}

// ListKeys implements notify.Store.
func (r *NotificationRepo) ListKeys(ctx context.Context, kind string) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT dedupe_key FROM notifications WHERE kind = ? AND source <> 'cloud_notice' ORDER BY dedupe_key`, kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Undismiss implements notify.Store: only when dismissed_at is not before notBefore.
func (r *NotificationRepo) Undismiss(ctx context.Context, id string, notBefore time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE notifications SET dismissed_at = NULL WHERE id = ? AND dismissed_at >= ?`, id, noticeFmt(notBefore))
	return err
}

// scope builds the viewer-scoped WHERE fragment shared by every centre read.
func scope(q notify.Query) (string, []any) {
	ts := noticeFmt(q.Now)
	w := ` starts_at <= ? AND expires_at > ?`
	args := []any{ts, ts}
	if len(q.Allowed) == 0 {
		w += ` AND 0`
	} else {
		w += ` AND required_permission IN (` + placeholders(len(q.Allowed)) + `)`
		args = append(args, anyArgs(q.Allowed)...)
	}
	if !q.CloudVisible {
		w += ` AND source <> 'cloud_notice'`
	}
	return w, args
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func anyArgs(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

// MarkAllRead implements notify.Store: unread, visible, non-pinned rows only;
// never sets dismissed_at.
func (r *NotificationRepo) MarkAllRead(ctx context.Context, q notify.Query, at time.Time) error {
	w, args := scope(q)
	_, err := r.db.ExecContext(ctx, `UPDATE notifications SET read_at = ? WHERE read_at IS NULL AND dismissed_at IS NULL AND pinned = 0 AND`+w,
		append([]any{noticeFmt(at)}, args...)...)
	return err
}

// Count implements notify.Store.
func (r *NotificationRepo) Count(ctx context.Context, q notify.Query) (notify.Badge, error) {
	w, args := scope(q)
	where := ` WHERE read_at IS NULL AND dismissed_at IS NULL AND` + w
	var b notify.Badge
	cq := `SELECT COUNT(*), COALESCE(SUM(severity = 'critical'),0) FROM notifications` + where
	if len(q.NonCounting) > 0 {
		cq += ` AND kind NOT IN (` + placeholders(len(q.NonCounting)) + `)`
	}
	cargs := append(append([]any{}, args...), anyArgs(q.NonCounting)...)
	var crit int
	if err := r.db.QueryRowContext(ctx, cq, cargs...).Scan(&b.Unread, &crit); err != nil {
		return b, err
	}
	b.Critical = crit > 0
	if len(q.DotKinds) > 0 {
		var n int
		dq := `SELECT COUNT(*) FROM notifications` + where + ` AND kind IN (` + placeholders(len(q.DotKinds)) + `)`
		if err := r.db.QueryRowContext(ctx, dq, append(append([]any{}, args...), anyArgs(q.DotKinds)...)...).Scan(&n); err != nil {
			return b, err
		}
		b.Dot = n > 0
	}
	return b, nil
}

const rowCols = `id, source, kind, dedupe_key, msg_key, msg_params, target_route, target_params, pinned, required_permission,
 rev, sender_kind, sender_name, severity, title, body, link_json, created_at, expires_at, read_at, dismissed_at, acked_at`

func scanRow(s noticeScanner) (notify.Row, error) {
	var r notify.Row
	var src, sev, mp, tp, title, body, link, sk, sn, cr, ex string
	var rev int
	var rd, dm, ak sql.NullString
	if err := s.Scan(&r.ID, &src, &r.Kind, &r.Key, &r.Variant, &mp, &r.Target, &tp, &r.Pinned, &r.RequiredPermission,
		&rev, &sk, &sn, &sev, &title, &body, &link, &cr, &ex, &rd, &dm, &ak); err != nil {
		return r, err
	}
	r.Source, r.Severity = notify.Source(src), notify.Severity(sev)
	r.Params, r.TargetParams = decodeParams(mp), decodeParams(tp)
	r.CreatedAt, r.ExpiresAt = noticeParse(cr), noticeParse(ex)
	opt := func(v sql.NullString) *time.Time {
		if !v.Valid || v.String == "" {
			return nil
		}
		t := noticeParse(v.String)
		return &t
	}
	r.ReadAt, r.DismissedAt, r.AckedAt = opt(rd), opt(dm), opt(ak)
	if r.Source == notify.SourceCloudNotice {
		r.Cloud = &notify.CloudText{Title: title, Body: body, LinkJSON: link, SenderKind: sk, SenderName: sn, Rev: rev}
	}
	return r, nil
}

func decodeParams(s string) map[string]string {
	if s == "" {
		return nil
	}
	var m map[string]string
	if json.Unmarshal([]byte(s), &m) != nil {
		return nil
	}
	return m
}

// List implements notify.Store.
func (r *NotificationRepo) List(ctx context.Context, q notify.Query, tab notify.Tab) ([]notify.Row, error) {
	w, args := scope(q)
	where := ` WHERE dismissed_at IS NULL AND`
	if tab == notify.Archive {
		where = ` WHERE dismissed_at IS NOT NULL AND`
	}
	rows, err := r.db.QueryContext(ctx, `SELECT `+rowCols+` FROM notifications`+where+w+
		` ORDER BY pinned DESC, (severity = 'critical' AND read_at IS NULL AND dismissed_at IS NULL) DESC, created_at DESC, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []notify.Row
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// Row implements notify.Store: by id, whoever may see it.
func (r *NotificationRepo) Row(ctx context.Context, id string) (notify.Row, bool, error) {
	row, err := scanRow(r.db.QueryRowContext(ctx, `SELECT `+rowCols+` FROM notifications WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

// Get implements notify.Store: one row the viewer may see.
func (r *NotificationRepo) Get(ctx context.Context, q notify.Query, id string) (notify.Row, bool, error) {
	w, args := scope(q)
	row, err := scanRow(r.db.QueryRowContext(ctx, `SELECT `+rowCols+` FROM notifications WHERE id = ? AND`+w, append([]any{id}, args...)...))
	if errors.Is(err, sql.ErrNoRows) {
		return row, false, nil
	}
	return row, err == nil, err
}

// PurgeLocal implements notify.Store: local rows past expires_at, or read or
// dismissed longer ago than retention. Cloud rows are never touched here.
func (r *NotificationRepo) PurgeLocal(ctx context.Context, now time.Time, retention time.Duration) (int64, error) {
	res, err := r.db.ExecContext(ctx, `DELETE FROM notifications WHERE source <> 'cloud_notice'
 AND (expires_at <= ? OR COALESCE(read_at, dismissed_at) <= ?)`, noticeFmt(now), noticeFmt(now.Add(-retention)))
	if err != nil {
		return 0, fmt.Errorf("notifications purge: %w", err)
	}
	return res.RowsAffected()
}
