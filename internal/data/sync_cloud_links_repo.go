package data

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/logging"
)

// SyncCloudLinksVersionKey is the per-till setting (the `sync.` prefix is
// per-till, see PerTillSettingPrefixes) holding the fingerprint of the
// cloud-links bundle this replica last applied in full.
const SyncCloudLinksVersionKey = "sync.cloud_links_version"

const (
	// cloudLinksMaxIDLen bounds entity, cloud_id and local_id of an incoming
	// row (external input from the main till).
	cloudLinksMaxIDLen = 256
	// cloudLinksMaxBaseLen bounds an incoming base (JSON text of the upload
	// base).
	cloudLinksMaxBaseLen = 64 << 10
)

// cloudLinksApplyChunk is the most writes one apply transaction carries, so
// the write lock never approaches a sale's 5 s busy timeout (ADR-0161's
// reason). A var so a test can use a small chunk.
var cloudLinksApplyChunk = 500

// cloudLinksAfterChunk is a test hook run after each committed chunk
// (nil in production).
var cloudLinksAfterChunk func(committed int)

// CloudLinkRow is one row of the cloud-links bundle (ut-docs#7183): the main
// till's link with the columns that travel. gen, echo_version and
// updated_at are per till and never travel.
type CloudLinkRow struct {
	Entity  string  `json:"entity"`
	CloudID string  `json:"cloud_id"`
	LocalID string  `json:"local_id"`
	Version int64   `json:"version"`
	Base    *string `json:"base"` // JSON text of the upload base; nil = none
}

// CloudLinksBundle is the wire payload of GET /api/sync/cloud-links.
type CloudLinksBundle struct {
	Links []CloudLinkRow `json:"links"`
}

// Fingerprint identifies the bundle content (same scheme as AdminBundle;
// rows are ordered by (entity, cloud_id), so equal state hashes equal).
func (b CloudLinksBundle) Fingerprint() string {
	raw, _ := json.Marshal(b.Links)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

// SyncCloudLinksRepo serves and applies the cloud-links bundle (ut-docs#7183,
// ADR-0162 §4 amendment 2026-12-10): the main till publishes its cloud_links
// mapping read-only, a replica mirrors it so a promoted replica holds the
// link of every row the main created and uploaded after the join.
type SyncCloudLinksRepo struct {
	db *sql.DB

	mu         sync.Mutex
	cacheGen   int64
	cache      CloudLinksBundle
	cacheFP    string
	cacheValid bool
}

// NewSyncCloudLinksRepo returns the repository.
func NewSyncCloudLinksRepo(db *sql.DB) *SyncCloudLinksRepo { return &SyncCloudLinksRepo{db: db} }

// Dump returns the bundle and its fingerprint, cached per
// cloud_links_sync_version.generation. The generation is read BEFORE the
// scan (as SyncAdminRepo.ensureCached does): a write between the two leaves
// the cache keyed on the older generation, never serving a stale scan under
// a newer one. A missing counter row is never cached.
func (r *SyncCloudLinksRepo) Dump(ctx context.Context) (CloudLinksBundle, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var gen int64
	tracked := true
	if err := r.db.QueryRowContext(ctx, `SELECT generation FROM cloud_links_sync_version WHERE id = 1`).Scan(&gen); err != nil {
		if err != sql.ErrNoRows {
			logging.L().Warnf("cloud links: read cloud_links_sync_version failed, scanning: %v", err)
		}
		tracked = false
	}
	if tracked && r.cacheValid && r.cacheGen == gen {
		return r.cache, r.cacheFP, nil
	}
	rows, err := r.db.QueryContext(ctx,
		`SELECT entity, cloud_id, local_id, version, base FROM cloud_links ORDER BY entity, cloud_id`)
	if err != nil {
		return CloudLinksBundle{}, "", fmt.Errorf("dump cloud links: %w", err)
	}
	defer rows.Close()
	b := CloudLinksBundle{Links: []CloudLinkRow{}}
	for rows.Next() {
		var l CloudLinkRow
		var base sql.NullString
		if err := rows.Scan(&l.Entity, &l.CloudID, &l.LocalID, &l.Version, &base); err != nil {
			return CloudLinksBundle{}, "", fmt.Errorf("dump cloud links: %w", err)
		}
		if base.Valid {
			s := base.String
			l.Base = &s
		}
		b.Links = append(b.Links, l)
	}
	if err := rows.Err(); err != nil {
		return CloudLinksBundle{}, "", fmt.Errorf("dump cloud links: %w", err)
	}
	fp := b.Fingerprint()
	if tracked {
		r.cache, r.cacheGen, r.cacheFP, r.cacheValid = b, gen, fp, true
	} else {
		r.cacheValid = false
	}
	return b, fp, nil
}

// Generation reads the cheap change marker of the bundle (the counter
// Dump caches on). tracked is false when the row is missing or unreadable —
// callers then skip, never fail (a damaged counter must not take the watch
// down; the replica's own poll still converges).
func (r *SyncCloudLinksRepo) Generation(ctx context.Context) (gen int64, tracked bool) {
	if err := r.db.QueryRowContext(ctx, `SELECT generation FROM cloud_links_sync_version WHERE id = 1`).Scan(&gen); err != nil {
		if err != sql.ErrNoRows {
			logging.L().Warnf("cloud links: read cloud_links_sync_version failed: %v", err)
		}
		return 0, false
	}
	return gen, true
}

type cloudLinkKey struct{ entity, cloudID string }

type cloudLinkState struct {
	localID string
	version int64
	base    *string
}

func (s cloudLinkState) equals(l CloudLinkRow) bool {
	if s.localID != l.LocalID || s.version != l.Version {
		return false
	}
	if (s.base == nil) != (l.Base == nil) {
		return false
	}
	return s.base == nil || *s.base == *l.Base
}

// validCloudLinkRow bounds one incoming row (external input).
func validCloudLinkRow(l CloudLinkRow) bool {
	for _, s := range []string{l.Entity, l.CloudID, l.LocalID} {
		if s == "" || len(s) > cloudLinksMaxIDLen || !utf8.ValidString(s) {
			return false
		}
	}
	if l.Version < 0 {
		return false
	}
	if l.Base != nil && (len(*l.Base) > cloudLinksMaxBaseLen || !json.Valid([]byte(*l.Base))) {
		return false
	}
	return true
}

// Apply makes this replica's cloud_links equal to b (ut-docs#7183) and
// records version as sync.cloud_links_version. Chunked: at most
// cloudLinksApplyChunk writes per transaction. Each chunk's transaction
// first runs requireReplica (ErrNotReplica: nothing more is written, a
// promote always wins). The version setting is written in the last chunk's
// transaction only, so an interrupted apply re-fetches next tick.
//
// A row that fails validation is skipped, and an existing local link of the
// same key is kept, never deleted on the strength of a bad row. gen is
// per till: a new link starts at 0 and an existing one keeps its own. A
// link whose version or base changes gets echo_version reset to 0.
func (r *SyncCloudLinksRepo) Apply(ctx context.Context, b CloudLinksBundle, version string) error {
	incoming := make(map[cloudLinkKey]CloudLinkRow, len(b.Links))
	keep := map[cloudLinkKey]bool{}
	skipped := 0
	for _, l := range b.Links {
		k := cloudLinkKey{l.Entity, l.CloudID}
		if !validCloudLinkRow(l) {
			skipped++
			keep[k] = true
			continue
		}
		incoming[k] = l // the last occurrence of a duplicate key wins
	}
	if skipped > 0 {
		logging.L().Warnf("cloud links: %d invalid row(s) from the main till skipped", skipped)
	}

	current := map[cloudLinkKey]cloudLinkState{}
	rows, err := r.db.QueryContext(ctx, `SELECT entity, cloud_id, local_id, version, base FROM cloud_links`)
	if err != nil {
		return fmt.Errorf("cloud links apply: read current: %w", err)
	}
	for rows.Next() {
		var k cloudLinkKey
		var s cloudLinkState
		var base sql.NullString
		if err := rows.Scan(&k.entity, &k.cloudID, &s.localID, &s.version, &base); err != nil {
			rows.Close()
			return fmt.Errorf("cloud links apply: read current: %w", err)
		}
		if base.Valid {
			v := base.String
			s.base = &v
		}
		current[k] = s
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("cloud links apply: read current: %w", err)
	}
	rows.Close()

	var upserts []CloudLinkRow
	for k, l := range incoming {
		if cur, ok := current[k]; !ok || !cur.equals(l) {
			upserts = append(upserts, l)
		}
	}
	var deletes []cloudLinkKey
	for k := range current {
		if _, ok := incoming[k]; !ok && !keep[k] {
			deletes = append(deletes, k)
		}
	}
	// Deterministic order, so an interrupted apply resumes the same way.
	sortCloudLinkRows(upserts)
	sortCloudLinkKeys(deletes)

	type op struct {
		up  *CloudLinkRow
		del *cloudLinkKey
	}
	// Order: every delete first, then the upserts. A link that moves to a
	// different local id is deleted and re-inserted (gen is per till and
	// restarts at 0), so no committed intermediate state, e.g. after a chunk
	// when a promote lands between chunks, holds two links for one local id
	// (a swap of two rows included).
	repoint := make([]cloudLinkKey, 0)
	for _, l := range upserts {
		k := cloudLinkKey{l.Entity, l.CloudID}
		if cur, ok := current[k]; ok && cur.localID != l.LocalID {
			repoint = append(repoint, k)
		}
	}
	sortCloudLinkKeys(repoint)
	ops := make([]op, 0, len(upserts)+len(deletes)+len(repoint))
	for i := range deletes {
		ops = append(ops, op{del: &deletes[i]})
	}
	for i := range repoint {
		ops = append(ops, op{del: &repoint[i]})
	}
	for i := range upserts {
		ops = append(ops, op{up: &upserts[i]})
	}

	var curVersion string
	if v, _, err := AgentSettingRaw(ctx, r.db, SyncCloudLinksVersionKey); err == nil {
		curVersion = v
	}
	writeVersion := curVersion != version

	chunk := cloudLinksApplyChunk
	if chunk < 1 {
		chunk = 1
	}
	now := time.Now().UTC().Format(time.RFC3339)
	committed := 0
	for start := 0; start < len(ops) || (start == 0 && writeVersion); start += chunk {
		end := start + chunk
		if end > len(ops) {
			end = len(ops)
		}
		last := end >= len(ops)
		if err := ctx.Err(); err != nil {
			return err
		}
		tx, err := r.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("cloud links apply: %w", err)
		}
		if err := requireReplica(ctx, tx); err != nil {
			tx.Rollback()
			return err
		}
		for _, o := range ops[start:end] {
			if o.up != nil {
				l := o.up
				var base any
				if l.Base != nil {
					base = *l.Base
				}
				_, err = tx.ExecContext(ctx, `
INSERT INTO cloud_links (entity, cloud_id, local_id, version, gen, updated_at, base, echo_version)
VALUES (?, ?, ?, ?, 0, ?, ?, 0)
ON CONFLICT(entity, cloud_id) DO UPDATE SET local_id = excluded.local_id,
    version = excluded.version, base = excluded.base, updated_at = excluded.updated_at,
    echo_version = 0`, l.Entity, l.CloudID, l.LocalID, l.Version, now, base)
			} else {
				_, err = tx.ExecContext(ctx, `DELETE FROM cloud_links WHERE entity = ? AND cloud_id = ?`, o.del.entity, o.del.cloudID)
			}
			if err != nil {
				tx.Rollback()
				return fmt.Errorf("cloud links apply: %w", err)
			}
		}
		if last && writeVersion {
			if _, err = tx.ExecContext(ctx, `
INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				SyncCloudLinksVersionKey, version, time.Now().UTC()); err != nil {
				tx.Rollback()
				return fmt.Errorf("cloud links apply: record version: %w", err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("cloud links apply: %w", err)
		}
		committed++
		if last && writeVersion {
			invalidateCachedSetting(r.db, SyncCloudLinksVersionKey)
		}
		if cloudLinksAfterChunk != nil {
			cloudLinksAfterChunk(committed)
		}
		if last {
			break
		}
	}
	if len(upserts)+len(deletes) > 0 {
		logging.L().Infof("cloud links: %d added/changed, %d removed from the main till (%s)", len(upserts), len(deletes), version)
	}
	return nil
}

func sortCloudLinkRows(s []CloudLinkRow) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].Entity != s[j].Entity {
			return s[i].Entity < s[j].Entity
		}
		return s[i].CloudID < s[j].CloudID
	})
}

func sortCloudLinkKeys(s []cloudLinkKey) {
	sort.Slice(s, func(i, j int) bool {
		if s[i].entity != s[j].entity {
			return s[i].entity < s[j].entity
		}
		return s[i].cloudID < s[j].cloudID
	})
}
