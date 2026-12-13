package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/fxlevel"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// openMigratedDB gives each side of the sync a real, fully migrated schema.
func openMigratedDB(t *testing.T, name string) *db.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

// openReplicaDB is openMigratedDB for a till that applies admin bundles:
// ApplyAdminWithResult refuses on a till without sync.primary_url
// (ut-docs#5896), so every apply target is marked as a replica.
func openReplicaDB(t *testing.T, name string) *db.DB {
	t.Helper()
	d := openMigratedDB(t, name)
	markReplica(t, d)
	return d
}

func markReplica(t *testing.T, d *db.DB) {
	t.Helper()
	mustExec(t, d, `INSERT INTO settings (key, value) VALUES ('sync.primary_url', 'http://primary:8080')
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`)
}

func mustExec(t *testing.T, d *db.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("exec %q: %v", q, err)
	}
}

// warnfContaining reports whether logging.Recent() holds a WARN entry whose
// message contains substr. Callers must logging.ResetRecent() (captureLogs
// does) before the action under test, since Recent() is a process-global
// ring buffer shared by every test in this binary.
func warnfContaining(substr string) bool {
	for _, p := range logging.Recent() {
		if p.Level == "WARN" && strings.Contains(p.Msg, substr) {
			return true
		}
	}
	return false
}

// logCapture collects every log line (any level) while installed.
type logCapture struct {
	mu sync.Mutex
	b  strings.Builder
}

func (c *logCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.Write(p)
}

// infoContaining reports whether an INFO line containing every substr was
// logged since captureLogs.
func (c *logCapture) infoContaining(substrs ...string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, line := range strings.Split(c.b.String(), "\n") {
		if !strings.HasPrefix(line, "[INFO] ") {
			continue
		}
		all := true
		for _, sub := range substrs {
			all = all && strings.Contains(line, sub)
		}
		if all {
			return true
		}
	}
	return false
}

func (c *logCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.b.String()
}

// captureLogs resets the Problems ring and captures log lines at every
// level until the test ends — deleteMissing's satellite-divergence prune
// note is INFO (ut-docs#2798), which the Problems ring never holds.
func captureLogs(t *testing.T) *logCapture {
	t.Helper()
	logging.ResetRecent()
	c := &logCapture{}
	t.Cleanup(logging.CaptureForTest(c))
	return c
}

// wireTrip simulates the HTTP hop: numbers become float64, like on a replica.
func wireTrip(t *testing.T, b AdminBundle) AdminBundle {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatalf("marshal bundle: %v", err)
	}
	var out AdminBundle
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal bundle: %v", err)
	}
	return out
}

func TestAdminDumpApplyRoundTrip(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// Primary's admin state: category, item + barcode, user, shop setting,
	// a per-till setting that must NOT travel, and a translation override.
	mustExec(t, primary, `INSERT INTO categories (id, name) VALUES ('cat1', 'Drinks')`)
	mustExec(t, primary, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm1', 'COLA', 'Cola Can', 120)`)
	mustExec(t, primary, `INSERT INTO item_barcodes (barcode, item_id, is_primary) VALUES ('500123', 'itm1', 1)`)
	mustExec(t, primary, `INSERT INTO users (id, username, display_name, role) VALUES ('u1', 'jo', 'Jo', 'cashier')`)
	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES ('shop.name', 'Corner Shop')`)
	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES ('printer.host', '10.0.0.9')`)
	mustExec(t, primary, `INSERT INTO translation_overrides (locale, key, value, updated_at) VALUES ('en', 'nav.home', 'Till', '2026-07-14')`)

	// Replica's own state: per-till keys that must survive, plus a LOCAL
	// item squatting on the primary's SKU under a different id — the prune
	// pass has to clear it before the upsert lands (UNIQUE sku).
	mustExec(t, replica, `INSERT INTO settings (key, value) VALUES ('printer.host', '10.0.0.77')`)
	mustExec(t, replica, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-local', 'COLA', 'Local Cola', 999)`)

	repo := NewSyncAdminRepo(primary.DB)
	bundle, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if bundle.Fingerprint() == "" {
		t.Fatal("empty fingerprint")
	}
	again, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("re-dump: %v", err)
	}
	if bundle.Fingerprint() != again.Fingerprint() {
		t.Fatal("fingerprint not stable across identical dumps")
	}
	for _, rec := range bundle.Tables["settings"] {
		if rec["key"] == "printer.host" {
			t.Fatal("per-till setting leaked into the dump")
		}
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var name string
	var price int64
	if err := replica.QueryRow(`SELECT name, base_price FROM items WHERE id = 'itm1'`).
		Scan(&name, &price); err != nil {
		t.Fatalf("synced item missing: %v", err)
	}
	if name != "Cola Can" || price != 120 {
		t.Fatalf("synced item wrong: %s %d", name, price)
	}
	var n int
	_ = replica.QueryRow(`SELECT COUNT(*) FROM items WHERE id = 'itm-local'`).Scan(&n)
	if n != 0 {
		t.Fatal("replica-local SKU squatter survived the prune")
	}
	var v string
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'shop.name'`).Scan(&v); err != nil || v != "Corner Shop" {
		t.Fatalf("shop setting not synced: %q %v", v, err)
	}
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'printer.host'`).Scan(&v); err != nil || v != "10.0.0.77" {
		t.Fatalf("replica per-till setting clobbered: %q %v", v, err)
	}
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'sync.primary_url'`).Scan(&v); err != nil || v != "http://primary:8080" {
		t.Fatalf("replica sync identity clobbered: %q %v", v, err)
	}
	if err := replica.QueryRow(`SELECT value FROM translation_overrides WHERE locale = 'en' AND key = 'nav.home'`).Scan(&v); err != nil || v != "Till" {
		t.Fatalf("translation override not synced: %q %v", v, err)
	}

	// Drift: primary renames + deletes the barcode; fingerprint changes and
	// the deletion propagates.
	mustExec(t, primary, `UPDATE items SET name = 'Cola 330ml' WHERE id = 'itm1'`)
	mustExec(t, primary, `DELETE FROM item_barcodes WHERE barcode = '500123'`)
	drift, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("drift dump: %v", err)
	}
	if drift.Fingerprint() == bundle.Fingerprint() {
		t.Fatal("fingerprint did not change with content")
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, drift)); err != nil {
		t.Fatalf("drift apply: %v", err)
	}
	if err := replica.QueryRow(`SELECT name FROM items WHERE id = 'itm1'`).Scan(&name); err != nil || name != "Cola 330ml" {
		t.Fatalf("rename not applied: %q %v", name, err)
	}
	_ = replica.QueryRow(`SELECT COUNT(*) FROM item_barcodes WHERE barcode = '500123'`).Scan(&n)
	if n != 0 {
		t.Fatal("deleted barcode survived on the replica")
	}
}

// ut-docs#268 round 2 (independent review): sync.till_register_id is this
// till's own register identity (pos.ResolveTillRegisterID) and must NEVER
// travel between tills — a bare "till."-prefixed key would have been
// missed by PerTillSettingPrefixes entirely (till.name is the deliberate,
// documented exception; a same-shaped register-identity key is not), and
// the first version of this key shipped without the "sync." prefix,
// caught here before merge. A primary and a replica each pick their OWN
// register from the same shop-wide registers table, and an admin pull in
// either direction must leave both untouched.
func TestAdminDumpApplyRoundTrip_TillRegisterIDNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// registers doesn't admin-sync (ut-docs#1584 — per-till), so this test
	// seeds the same rows by hand on both sides to simulate the shop-wide
	// roster a real till would have (e.g. from the initial full-DB-snapshot
	// join) — but each till has resolved a DIFFERENT one as its own.
	for _, d := range []*db.DB{primary, replica} {
		mustExec(t, d, `INSERT INTO registers (id, name, is_active) VALUES ('regA', 'Front Till', 1)`)
		mustExec(t, d, `INSERT INTO registers (id, name, is_active) VALUES ('regB', 'Back Till', 1)`)
	}
	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES ('sync.till_register_id', 'regA')`)
	mustExec(t, replica, `INSERT INTO settings (key, value) VALUES ('sync.till_register_id', 'regB')`)

	repo := NewSyncAdminRepo(primary.DB)
	bundle, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		if rec["key"] == "sync.till_register_id" {
			t.Fatal("till register identity leaked into the admin dump")
		}
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var v string
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'sync.till_register_id'`).Scan(&v); err != nil || v != "regB" {
		t.Fatalf("replica's own register identity clobbered by an admin pull from the primary: got %q, want regB (err=%v)", v, err)
	}

	// And the reverse direction: applying the REPLICA's bundle (e.g. after
	// a promotion) must not clobber whichever till receives it either —
	// defense in depth (ApplyAdmin's own per-till skip), not just DumpAdmin.
	replicaBundle, err := NewSyncAdminRepo(replica.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump replica: %v", err)
	}
	// The receiving till must be a replica (ut-docs#5896).
	markReplica(t, primary)
	if _, err := NewSyncAdminRepo(primary.DB).ApplyAdminWithResult(ctx, wireTrip(t, replicaBundle)); err != nil {
		t.Fatalf("apply to primary: %v", err)
	}
	if err := primary.QueryRow(`SELECT value FROM settings WHERE key = 'sync.till_register_id'`).Scan(&v); err != nil || v != "regA" {
		t.Fatalf("primary's own register identity clobbered by an admin pull from a replica: got %q, want regA (err=%v)", v, err)
	}
}

// ut-docs#844: fiscal.pending_sign_retries (common.KeyPendingFiscalSignRetries)
// is inherently per-till, tender-time bookkeeping — it was never something
// that should sync between tills — but was missing from PerTillSettingPrefixes.
// During a mixed-version rollout a pre-1.4.0 primary could re-seed its stale
// retry queue onto an already-migrated 1.4.0 replica after that replica's
// one-time boot migration (pages.dropStaleFiscalSignRetryQueue, ADR-0056) had
// already cleared it — the migration only runs at boot, not on every sync.
func TestAdminDumpApplyRoundTrip_FiscalPendingSignRetriesNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// The pre-1.4.0 primary still carries a stale retry queue.
	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES ('fiscal.pending_sign_retries', '["sale-1","sale-2"]')`)

	repo := NewSyncAdminRepo(primary.DB)
	bundle, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		if rec["key"] == "fiscal.pending_sign_retries" {
			t.Fatal("fiscal.pending_sign_retries leaked into the admin dump")
		}
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var n int
	_ = replica.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'fiscal.pending_sign_retries'`).Scan(&n)
	if n != 0 {
		t.Fatal("stale pre-1.4.0 retry queue re-synced onto the replica after an admin pull")
	}
}

// ut-docs#2726: update.auto_last_attempt records when THIS till tried its
// nightly update. Synced shop-wide, the main till's 03:0x attempt landed on
// every replica as "already attempted today" and silently cancelled theirs.
// The schedule itself (update.auto_enabled / update.auto_time) stays shop-wide.
func TestAdminDumpApplyRoundTrip_AutoUpdateLastAttemptNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES ('update.auto_last_attempt', '2026-09-25'), ('update.auto_enabled', 'false')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var n int
	_ = replica.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'update.auto_last_attempt'`).Scan(&n)
	if n != 0 {
		t.Fatal("the main till's update attempt date synced onto the replica")
	}
	var v string
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'update.auto_enabled'`).Scan(&v); err != nil || v != "false" {
		t.Fatalf("the shop's auto-update switch must still sync: got %q err=%v", v, err)
	}
}

// ut-docs#2950: three key families #2791 left shop-wide only because the
// admin bundle carried them are one till's own state. diagnostics.* is this
// till's ADR-0092 support session (a synced diagnostics.active switched a
// replica's session on or off with the main till's); cloudsync.* is the
// hash of what THIS till last pushed to the cloud (synced, every main-till
// snapshot moved the admin fingerprint and sent every replica into a full
// re-pull); install.* is this machine's one-time OS provisioning marker.
// Both ends enforce it, as for the theme below. The keys #2950 reviewed and
// kept shop-wide still sync.
func TestAdminDumpApplyRoundTrip_TillLocalStateNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	perTill := []string{
		"diagnostics.active", "diagnostics.session_id", "diagnostics.next_seq",
		"cloudsync.snapshot_hash", "cloudsync.order_tracking_hash",
		"install.desktop_kiosk_overlay_provisioned",
	}
	shopWide := []string{
		"setup.completed", "lan_discovery.till_id",
		"fiscal.tse_provisioning_state", "till.name", "menu.restored_keys",
	}
	for _, k := range perTill {
		mustExec(t, primary, `INSERT INTO settings (key, value) VALUES (?, 'main')`, k)
		mustExec(t, replica, `INSERT INTO settings (key, value) VALUES (?, 'replica')`, k)
	}
	for _, k := range shopWide {
		mustExec(t, primary, `INSERT OR REPLACE INTO settings (key, value) VALUES (?, 'main')`, k)
	}

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		for _, k := range perTill {
			if rec["key"] == k {
				t.Errorf("%s leaked into the admin dump", k)
			}
		}
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, k := range perTill {
		var v string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil || v != "replica" {
			t.Errorf("replica's own %s overwritten by an admin pull: got %q, want replica (err=%v)", k, v, err)
		}
	}
	for _, k := range shopWide {
		var v string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil || v != "main" {
			t.Errorf("shop-wide %s must still sync: got %q, want main (err=%v)", k, v, err)
		}
	}

	// Defence in depth: a pre-fix main till still sends these rows; the
	// replica must not apply them.
	legacy := AdminBundle{Tables: map[string][]map[string]any{}}
	for k, v := range bundle.Tables {
		legacy.Tables[k] = v
	}
	legacy.Tables["settings"] = append(append([]map[string]any{}, bundle.Tables["settings"]...),
		map[string]any{"key": "diagnostics.active", "value": "main"},
		map[string]any{"key": "cloudsync.snapshot_hash", "value": "main"})
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, legacy)); err != nil {
		t.Fatalf("apply legacy bundle: %v", err)
	}
	for _, k := range []string{"diagnostics.active", "cloudsync.snapshot_hash"} {
		var v string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil || v != "replica" {
			t.Errorf("replica applied %s from a pre-fix main till's bundle: got %q (err=%v)", k, v, err)
		}
	}
}

// ut-docs#2783: the theme is per station (product-owner decision
// 2026-09-25). Synced shop-wide, a theme picked on a joined till was
// overwritten by the main till's value on the next admin pull whose
// fingerprint moved (every ~2 min on a busy shop), and the page's
// /ui/theme-sync poll then flipped the open screen back. Both ends enforce
// it: the main till never dumps it, and a replica never applies it from a
// pre-fix main till that still sends it.
func TestAdminDumpApplyRoundTrip_ThemeIsPerTillAndNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT OR REPLACE INTO settings (key, value) VALUES ('theme', 'monarch'), ('store.currency', 'EUR')`)
	mustExec(t, replica, `INSERT OR REPLACE INTO settings (key, value) VALUES ('theme', 'slate')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		if rec["key"] == ThemeSettingsKey {
			t.Fatal("the main till's theme leaked into the admin dump")
		}
	}

	// A pre-fix main till still sends its theme row: the replica must
	// ignore it at the sink too.
	legacy := wireTrip(t, bundle)
	legacy.Tables["settings"] = append(legacy.Tables["settings"], map[string]any{"key": "theme", "value": "monarch", "updated_at": "2026-09-25T16:05:28Z"})
	for i := 0; i < 3; i++ { // repeated pulls, as the 30 s drift loop does
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, legacy); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	var v string
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'theme'`).Scan(&v); err != nil || v != "slate" {
		t.Fatalf("replica's own theme overwritten by an admin pull: got %q, want slate (err=%v)", v, err)
	}
	if err := replica.QueryRow(`SELECT value FROM settings WHERE key = 'store.currency'`).Scan(&v); err != nil || v != "EUR" {
		t.Fatalf("shop-wide settings must still sync: store.currency = %q err=%v", v, err)
	}
}

// ut-docs#5198: the rotation state of a till's bearer (when it was issued,
// the previous hash and its expiry) is as private to the main till as the
// hash itself -- it must neither travel in the dump nor survive on a replica
// that already holds it from a full-DB join snapshot.
func TestAdminDumpApplyRoundTrip_TillsRosterRedactsBearerRotationColumns(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	const rotated = `INSERT INTO tills (id, name, bearer_hash, bearer_issued_at, bearer_prev_hash, bearer_prev_expires_at)
VALUES ('till-a', 'Front Counter', 'realhash-a', '2026-10-01T00:00:00Z', 'oldhash-a', '2026-10-01T00:10:00Z')`
	mustExec(t, primary, rotated)
	mustExec(t, replica, rotated)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["tills"] {
		for _, c := range []string{"bearer_issued_at", "bearer_prev_hash", "bearer_prev_expires_at"} {
			if _, ok := rec[c]; ok {
				t.Fatalf("%s must never appear in a dumped tills row, got %+v", c, rec)
			}
		}
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var issued, prev, exp sql.NullString
	if err := replica.QueryRow(`SELECT bearer_issued_at, bearer_prev_hash, bearer_prev_expires_at FROM tills WHERE id = 'till-a'`).
		Scan(&issued, &prev, &exp); err != nil {
		t.Fatal(err)
	}
	if issued.Valid || prev.Valid || exp.Valid {
		t.Fatalf("rotation columns survived an admin apply on the replica: %v %v %v", issued, prev, exp)
	}
	var kept string
	if err := primary.QueryRow(`SELECT bearer_prev_hash FROM tills WHERE id = 'till-a'`).Scan(&kept); err != nil || kept != "oldhash-a" {
		t.Fatalf("primary's own bearer_prev_hash must be unchanged: %q %v", kept, err)
	}
}

// ut-docs#405: the shop's till roster now syncs like any other admin
// table, but bearer_hash is that row's sync-auth secret and must never
// leave the primary — redactCols strips it out of the dump, and migration
// 030 relaxed the column to nullable so the resulting upsert (which force-
// nulls it) doesn't violate NOT NULL. Two tills landing on a replica with
// no bearer_hash at all must not collide against the UNIQUE index either
// (SQLite treats every NULL as distinct).
func TestAdminDumpApplyRoundTrip_TillsRosterRedactsBearerHash(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO tills (id, name, bearer_hash) VALUES ('till-a', 'Front Counter', 'realhash-a')`)
	mustExec(t, primary, `INSERT INTO tills (id, name, bearer_hash) VALUES ('till-b', 'Back Counter', 'realhash-b')`)

	repo := NewSyncAdminRepo(primary.DB)
	bundle, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["tills"] {
		if _, ok := rec["bearer_hash"]; ok {
			t.Fatalf("bearer_hash must never appear in a dumped tills row, got %+v", rec)
		}
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	rows, err := replica.Query(`SELECT id, name, bearer_hash FROM tills ORDER BY id`)
	if err != nil {
		t.Fatalf("query replica tills: %v", err)
	}
	defer rows.Close()
	var got []struct {
		id, name string
		hash     sql.NullString
	}
	for rows.Next() {
		var r struct {
			id, name string
			hash     sql.NullString
		}
		if err := rows.Scan(&r.id, &r.name, &r.hash); err != nil {
			t.Fatalf("scan: %v", err)
		}
		got = append(got, r)
	}
	if len(got) != 2 {
		t.Fatalf("expected both tills to land on the replica, got %d", len(got))
	}
	for _, r := range got {
		if r.hash.Valid {
			t.Fatalf("till %s: bearer_hash leaked to the replica: %q", r.id, r.hash.String)
		}
	}

	// Primary's own copy is untouched — dumping never mutates the source.
	var stillReal string
	if err := primary.QueryRow(`SELECT bearer_hash FROM tills WHERE id = 'till-a'`).Scan(&stillReal); err != nil || stillReal != "realhash-a" {
		t.Fatalf("primary's own bearer_hash must be unchanged: %q %v", stillReal, err)
	}
}

// ut-docs#405 (independent review finding): a replica doesn't only learn
// about tills through this incremental sync — the enrolment snapshot
// (ut-docs#368) is a full-DB copy, so a freshly-joined replica ALREADY has
// every till's REAL bearer_hash the moment it joins, before this table's
// sync ever runs once. skipCols's "leave whatever's there alone" (the
// payment_methods.plugin_id semantics) would let that real secret sit on
// the replica forever, untouched by every subsequent pull — redactCols
// must actively NULL it out on every apply, not merely avoid setting a
// new one, exactly BECAUSE a real value can already be there through a
// path other than this table's own sync.
func TestAdminApplyTills_RedactsPreExistingBearerHash(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO tills (id, name, bearer_hash) VALUES ('till-a', 'Front', 'realhash-a')`)
	// Simulates a snapshot-joined replica: it already holds the primary's
	// real row verbatim, from BEFORE any incremental admin-bundle sync.
	mustExec(t, replica, `INSERT INTO tills (id, name, bearer_hash) VALUES ('till-a', 'Front', 'realhash-a')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var hash sql.NullString
	if err := replica.QueryRow(`SELECT bearer_hash FROM tills WHERE id = 'till-a'`).Scan(&hash); err != nil {
		t.Fatalf("query: %v", err)
	}
	if hash.Valid {
		t.Fatalf("a pre-existing REAL bearer_hash survived an admin-bundle apply on the replica: %q", hash.String)
	}
}

// ut-docs#405 (independent review finding): same staleness problem as
// bearer_hash, for a non-secret reason — a snapshot-joined replica starts
// with the primary's real last_seen_at timestamps baked in, and nothing
// but the primary ever updates them again. Left as skipCols (the first
// draft of this fix), that stale timestamp would sit on the replica
// forever, rendered as if it were live. redactCols means every replica
// honestly shows "—" for a sibling's last-seen time instead.
func TestAdminApplyTills_RedactsPreExistingLastSeenAt(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO tills (id, name, bearer_hash, last_seen_at) VALUES ('till-a', 'Front', 'hash-a', '2026-08-07T10:00:00Z')`)
	// Simulates a snapshot-joined replica holding a much older timestamp
	// than the primary's current one, from before any incremental sync.
	mustExec(t, replica, `INSERT INTO tills (id, name, bearer_hash, last_seen_at) VALUES ('till-a', 'Front', 'hash-a', '2026-01-01T00:00:00Z')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var lastSeen sql.NullString
	if err := replica.QueryRow(`SELECT last_seen_at FROM tills WHERE id = 'till-a'`).Scan(&lastSeen); err != nil {
		t.Fatalf("query: %v", err)
	}
	if lastSeen.Valid {
		t.Fatalf("a stale pre-existing last_seen_at survived an admin-bundle apply on the replica: %q", lastSeen.String)
	}
}

// ut-docs#405 (independent review finding): TillByBearerHash bumps
// tills.last_seen_at as a side effect of every single authenticated sync
// call (see syncTill / registerSyncAdmin's admin-bundle endpoint) — if
// that column were part of the dump, the bundle's whole-shop fingerprint
// would move on every tick, permanently defeating the ?have=
// unchanged-poll optimisation for EVERY table, not just tills, the moment
// any till has ever synced once. last_seen_at must never enter the dump
// at all (skipCols, not redactCols — a replica just never learns a
// sibling's live last-seen time, which the UI already renders as "—").
func TestAdminDumpFingerprint_StableAcrossTillAuthTouch(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	mustExec(t, primary, `INSERT INTO tills (id, name, bearer_hash) VALUES ('till-a', 'Replica 1', 'hash-a')`)

	repo := NewSyncAdminRepo(primary.DB)
	before, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}

	// Exactly what every authenticated sync call does.
	if _, ok, err := NewTillsRepo(primary.DB).TillByBearerHashAt(ctx, "hash-a", time.Now()); err != nil || !ok {
		t.Fatalf("auth: ok=%v err=%v", ok, err)
	}

	after, err := repo.DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("re-dump: %v", err)
	}
	if before.Fingerprint() != after.Fingerprint() {
		t.Fatalf("fingerprint moved after a mere sync-auth touch (last_seen_at leaked into the dump): %s -> %s",
			before.Fingerprint(), after.Fingerprint())
	}
}

// The nasty compound case: a replica-local item BOTH holds the primary's
// SKU under a different id AND is FK-pinned by local history. The prune
// can't delete it, so retiring it must also release the SKU or the upsert
// UNIQUE-violates and every subsequent pull rolls back forever.
func TestAdminApplyRetiresFKPinnedSKUSquatter(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm1', 'COLA', 'Cola Can', 120)`)
	mustExec(t, replica, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-local', 'COLA', 'Local Cola', 999)`)
	mustExec(t, replica, `INSERT INTO stock_locations (id, name) VALUES ('loc1', 'Main')`)
	mustExec(t, replica, `INSERT INTO stock_movements (id, item_id, location_id, type, quantity) VALUES ('mv1', 'itm-local', 'loc1', 'sale', -1)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	// Apply TWICE: the second pass proves the mangle is idempotent and the
	// retired row no longer poisons subsequent pulls.
	for i := range 2 {
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
			t.Fatalf("apply #%d: %v", i+1, err)
		}
	}
	var name string
	if err := replica.QueryRow(`SELECT name FROM items WHERE id = 'itm1'`).Scan(&name); err != nil || name != "Cola Can" {
		t.Fatalf("primary item did not land: %q %v", name, err)
	}
	var sku string
	var active int
	if err := replica.QueryRow(`SELECT sku, is_active FROM items WHERE id = 'itm-local'`).Scan(&sku, &active); err != nil {
		t.Fatalf("FK-pinned squatter vanished: %v", err)
	}
	if active != 0 || sku != "COLA~itm-local" {
		t.Fatalf("squatter not retired correctly: sku=%q active=%d", sku, active)
	}
}

// Shared plugin settings (Farshid's "change the secret key once, every till
// gets it"): GLOBAL-scope plugin settings follow the primary; register/user
// scoped rows and replica-only plugins stay local; settings of a plugin the
// replica hasn't installed are skipped, not an FK bomb.
func TestAdminSyncSharedPluginSettings(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	seedPlugin := func(d *db.DB, id string) {
		mustExec(t, d, `INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at) VALUES (?, '1.0.0', ?, 'wasm', 'plugin.wasm', 'https://mp/x', 'deadbeef', '0.1.0', '1', '2026-07-17')`, id, id)
		mustExec(t, d, `INSERT INTO plugins (id, name, version, entrypoint, runtime) VALUES (?, ?, '1.0.0', 'plugin.wasm', 'wasm')`, id, id)
	}
	// Stripe on both tills; "other" only on the primary; "local" only here.
	seedPlugin(primary, "com.ut.stripe")
	seedPlugin(primary, "com.ut.other")
	seedPlugin(replica, "com.ut.stripe")
	seedPlugin(replica, "com.ut.local")

	mustExec(t, primary, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('p1', 'com.ut.stripe', 'stripe_secret_key', '"sk_live_new"', 'global')`)
	mustExec(t, primary, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('p2', 'com.ut.stripe', 'currency', '"gbp"', 'global')`)
	mustExec(t, primary, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, scope_id) VALUES ('p3', 'com.ut.stripe', 'stripe_reader_id', '"tmr_primary"', 'register', 'till-primary')`)
	mustExec(t, primary, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('p4', 'com.ut.other', 'endpoint', '"https://x"', 'global')`)

	mustExec(t, replica, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('r1', 'com.ut.stripe', 'stripe_secret_key', '"sk_stale"', 'global')`)
	mustExec(t, replica, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope, scope_id) VALUES ('r2', 'com.ut.stripe', 'stripe_reader_id', '"tmr_replica"', 'register', 'till-replica')`)
	mustExec(t, replica, `INSERT INTO plugin_settings (id, plugin_id, key, value_json, scope) VALUES ('r3', 'com.ut.local', 'theme', '"dark"', 'global')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["plugin_settings"] {
		if rec["scope"] != "global" {
			t.Fatalf("non-global plugin setting leaked into the dump: %v", rec)
		}
	}

	// Apply twice: the second pass proves delete-then-insert is idempotent.
	for i := range 2 {
		if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
			t.Fatalf("apply #%d: %v", i+1, err)
		}
	}

	var v string
	var n int
	if err := replica.QueryRow(`SELECT value_json FROM plugin_settings WHERE plugin_id = 'com.ut.stripe' AND key = 'stripe_secret_key' AND scope = 'global'`).Scan(&v); err != nil || v != `"sk_live_new"` {
		t.Fatalf("shared secret key not synced: %q %v", v, err)
	}
	_ = replica.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = 'com.ut.stripe' AND key = 'stripe_secret_key'`).Scan(&n)
	if n != 1 {
		t.Fatalf("stale global row not replaced, %d rows", n)
	}
	if err := replica.QueryRow(`SELECT value_json FROM plugin_settings WHERE id = 'r2'`).Scan(&v); err != nil || v != `"tmr_replica"` {
		t.Fatalf("replica register-scoped reader id clobbered: %q %v", v, err)
	}
	if err := replica.QueryRow(`SELECT value_json FROM plugin_settings WHERE id = 'r3'`).Scan(&v); err != nil || v != `"dark"` {
		t.Fatalf("replica-only plugin setting clobbered: %q %v", v, err)
	}
	_ = replica.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = 'com.ut.other'`).Scan(&n)
	if n != 0 {
		t.Fatal("settings landed for a plugin the replica has not installed")
	}
	_ = replica.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = 'com.ut.stripe' AND scope = 'register' AND scope_id = 'till-primary'`).Scan(&n)
	if n != 0 {
		t.Fatal("primary's register-scoped row leaked to the replica")
	}

	// The primary drops one global key: the deletion propagates, and the
	// fingerprint moves so the pull loop notices.
	mustExec(t, primary, `DELETE FROM plugin_settings WHERE id = 'p2'`)
	drift, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("drift dump: %v", err)
	}
	if drift.Fingerprint() == bundle.Fingerprint() {
		t.Fatal("fingerprint did not change with plugin setting content")
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, drift)); err != nil {
		t.Fatalf("drift apply: %v", err)
	}
	_ = replica.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = 'com.ut.stripe' AND key = 'currency'`).Scan(&n)
	if n != 0 {
		t.Fatal("deleted global plugin setting survived on the replica")
	}
}

// A stale pre-#785 primary (or any other future writer with the same bug)
// could in principle hand the sync apply path a bundle with two global-scope
// rows for the same (plugin_id, key). Before ut-docs#807, that aborted the
// ENTIRE admin-bundle apply — not just plugin_settings — against
// ux_plugin_settings_global (migration 053), on every pull, until the
// primary itself was fixed. applyPluginSettings now dedupes defensively
// (dedupeGlobalPluginSettings) before ever inserting: the loser is dropped,
// the winner applies, and the rest of the bundle (catalog, users, tax
// codes, …) is unaffected. The raw index itself still rejects a genuine
// duplicate INSERT at the DB level — see
// TestUxPluginSettingsGlobalRejectsDuplicateRow in internal/db.
func TestAdminSyncSharedPluginSettingsDedupesDuplicateGlobalRowsInBundle(t *testing.T) {
	ctx := context.Background()
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, replica, `INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at) VALUES ('com.ut.dup', '1.0.0', 'com.ut.dup', 'wasm', 'plugin.wasm', 'https://mp/x', 'deadbeef', '0.1.0', '1', '2026-07-17')`)
	mustExec(t, replica, `INSERT INTO plugins (id, name, version, entrypoint, runtime) VALUES ('com.ut.dup', 'com.ut.dup', '1.0.0', 'plugin.wasm', 'wasm')`)

	// Two rows for the same key, plus an unrelated key that must survive
	// untouched — the dedupe must be scoped to the actual (plugin_id, key)
	// collision, not the whole plugin. The older row (dup-old) is the
	// tiebreak-losing candidate on BOTH signals (older updated_at AND a
	// lexicographically-smaller id), AND it's listed SECOND (after the
	// winner) — a degenerate "last row in wins" implementation (ignoring
	// updated_at/id entirely) would still pick dup-old here and fail this
	// assertion; only TestAdminSyncSharedPluginSettingsDedupeTiebreaksOnIDWhenUpdatedAtTies's
	// winner-listed-last ordering would let that degenerate implementation
	// slip through — the two tests together pin the real direction either
	// way the rows happen to arrive in a bundle.
	bundle := AdminBundle{Tables: map[string][]map[string]any{
		"plugin_settings": {
			{"id": "dup-new", "plugin_id": "com.ut.dup", "key": "k", "value_json": `"configured"`, "scope": "global", "updated_at": "2026-08-12T00:00:00Z"},
			{"id": "dup-old", "plugin_id": "com.ut.dup", "key": "k", "value_json": `"stale"`, "scope": "global", "updated_at": "2026-08-10T00:00:00Z"},
			{"id": "solo", "plugin_id": "com.ut.dup", "key": "other", "value_json": `"untouched"`, "scope": "global", "updated_at": "2026-08-01T00:00:00Z"},
		},
	}}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var v string
	if err := replica.QueryRow(`SELECT value_json FROM plugin_settings WHERE plugin_id = 'com.ut.dup' AND key = 'k'`).Scan(&v); err != nil {
		t.Fatalf("query surviving row: %v", err)
	}
	if v != `"configured"` {
		t.Fatalf("surviving value = %q, want the newer row's %q", v, `"configured"`)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM plugin_settings WHERE plugin_id = 'com.ut.dup' AND key = 'k'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows for the colliding key = %d, want exactly 1 (loser must be dropped, not both kept)", n)
	}
	if err := replica.QueryRow(`SELECT value_json FROM plugin_settings WHERE id = 'solo'`).Scan(&v); err != nil || v != `"untouched"` {
		t.Fatalf("unrelated key was affected by the dedupe: %q %v", v, err)
	}
}

// A tie on updated_at (the bundle rows collided at second-resolution, same
// as migration 052's own comment anticipates) must still pick a single,
// deterministic winner — id DESC, same tiebreak 052 uses — not silently
// keep both or panic.
func TestAdminSyncSharedPluginSettingsDedupeTiebreaksOnIDWhenUpdatedAtTies(t *testing.T) {
	ctx := context.Background()
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, replica, `INSERT INTO plugin_catalog (id, version, name, runtime, entrypoint, package_url, sha256, min_pos_version, api_version, published_at) VALUES ('com.ut.tie', '1.0.0', 'com.ut.tie', 'wasm', 'plugin.wasm', 'https://mp/x', 'deadbeef', '0.1.0', '1', '2026-07-17')`)
	mustExec(t, replica, `INSERT INTO plugins (id, name, version, entrypoint, runtime) VALUES ('com.ut.tie', 'com.ut.tie', '1.0.0', 'plugin.wasm', 'wasm')`)

	bundle := AdminBundle{Tables: map[string][]map[string]any{
		"plugin_settings": {
			{"id": "a-loses", "plugin_id": "com.ut.tie", "key": "k", "value_json": `"a"`, "scope": "global", "updated_at": "2026-08-12T00:00:00Z"},
			{"id": "z-wins", "plugin_id": "com.ut.tie", "key": "k", "value_json": `"z"`, "scope": "global", "updated_at": "2026-08-12T00:00:00Z"},
		},
	}}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var id string
	if err := replica.QueryRow(`SELECT id FROM plugin_settings WHERE plugin_id = 'com.ut.tie' AND key = 'k'`).Scan(&id); err != nil {
		t.Fatalf("query surviving row: %v", err)
	}
	if id != "z-wins" {
		t.Fatalf("surviving id = %q, want %q (id DESC tiebreak)", id, "z-wins")
	}
}

func TestAdminApplyDeactivatesUndeletable(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// The replica sold this item (stock movement references it), so when the
	// primary deletes it the prune must fall back to is_active = 0.
	for _, d := range []*db.DB{primary, replica} {
		mustExec(t, d, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm9', 'BREAD', 'Bread', 110)`)
	}
	mustExec(t, replica, `INSERT INTO stock_locations (id, name) VALUES ('loc1', 'Main')`)
	mustExec(t, replica, `INSERT INTO stock_movements (id, item_id, location_id, type, quantity) VALUES ('mv1', 'itm9', 'loc1', 'sale', -1)`)
	mustExec(t, primary, `DELETE FROM items WHERE id = 'itm9'`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var active int
	if err := replica.QueryRow(`SELECT is_active FROM items WHERE id = 'itm9'`).Scan(&active); err != nil {
		t.Fatalf("undeletable item vanished (FK should have blocked): %v", err)
	}
	if active != 0 {
		t.Fatal("undeletable item not deactivated")
	}
}

// ut-docs#1546, reported from the pilot pair on 2026-09-04: "I added a table
// in the main till but it didn't sync with the secondary (pi)."
//
// The floor plan and kitchen routing are shop-wide setup, not per-till state,
// and were simply absent from adminTables — so a satellite could not see the
// tables at all, could therefore neither take nor settle a table order, and
// sent kitchen tickets nowhere. This is a coverage test as much as a
// regression test: the failure mode is a table being forgotten, so it asserts
// the data actually lands rather than that some code path ran.
func TestAdminDumpApplyRoundTrip_FloorPlanAndKitchenRouting(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO categories (id, name) VALUES ('cat-hot', 'Hot Drinks')`)
	mustExec(t, primary, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-esp', 'ESP', 'Espresso', 250)`)
	mustExec(t, primary, `INSERT INTO tables (id, label, area_zone, seat_count, created_at, updated_at)
		VALUES ('tbl-1', 'Table 1', 'Terrace', 4, '2026-09-04', '2026-09-04')`)
	mustExec(t, primary, `INSERT INTO kitchen_stations (id, name, destination_type, created_at, updated_at)
		VALUES ('stn-bar', 'Bar', 'printer', '2026-09-04', '2026-09-04')`)
	mustExec(t, primary, `INSERT INTO item_station_routes (item_id, station_id) VALUES ('itm-esp', 'stn-bar')`)
	mustExec(t, primary, `INSERT INTO category_station_routes (category_id, station_id) VALUES ('cat-hot', 'stn-bar')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var label, zone string
	var seats int
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT label, area_zone, seat_count FROM tables WHERE id = 'tbl-1'`).Scan(&label, &zone, &seats); err != nil {
		t.Fatalf("the floor plan did not reach the satellite — it cannot take a table order at all: %v", err)
	}
	if label != "Table 1" || zone != "Terrace" || seats != 4 {
		t.Errorf("table synced with wrong content: %q / %q / %d", label, zone, seats)
	}

	var station string
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT name FROM kitchen_stations WHERE id = 'stn-bar'`).Scan(&station); err != nil {
		t.Fatalf("kitchen stations did not sync — tickets from the satellite go nowhere: %v", err)
	}

	for _, q := range []struct{ what, sql string }{
		{"item→station route", `SELECT COUNT(*) FROM item_station_routes WHERE item_id='itm-esp' AND station_id='stn-bar'`},
		{"category→station route", `SELECT COUNT(*) FROM category_station_routes WHERE category_id='cat-hot' AND station_id='stn-bar'`},
	} {
		var n int
		if err := replica.DB.QueryRowContext(ctx, q.sql).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s did not sync (n=%d, err=%v) — the satellite would print to the wrong station or none", q.what, n, err)
		}
	}

	// And a deletion on the primary must propagate, not leave a ghost table
	// an operator can still seat customers at.
	mustExec(t, primary, `DELETE FROM tables WHERE id = 'tbl-1'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle2); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	var n int
	if err := replica.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tables WHERE id='tbl-1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a table removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
}

// ut-docs#1546 review: a kitchen station's name and routing are shop-wide, but
// its printer_address is till-local — the field takes a network address OR a
// device path, and a satellite inheriting the primary's "/dev/usb/lp0" prints
// to whatever is plugged into its own first USB port, or nowhere.
func TestAdminDumpApplyRoundTrip_KitchenStationPrinterAddressStaysLocal(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO kitchen_stations (id, name, destination_type, printer_address, created_at, updated_at)
		VALUES ('stn-kitchen', 'Kitchen', 'printer', '/dev/usb/lp0', '2026-09-04', '2026-09-04')`)
	mustExec(t, replica, `INSERT INTO kitchen_stations (id, name, destination_type, printer_address, created_at, updated_at)
		VALUES ('stn-kitchen', 'Old name', 'printer', '192.168.1.50:9100', '2026-09-04', '2026-09-04')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var name, addr string
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT name, printer_address FROM kitchen_stations WHERE id = 'stn-kitchen'`).Scan(&name, &addr); err != nil {
		t.Fatalf("station missing after apply: %v", err)
	}
	if name != "Kitchen" {
		t.Errorf("the station's shop-wide name should follow the primary, got %q", name)
	}
	if addr != "192.168.1.50:9100" {
		t.Errorf("printer_address must stay the satellite's own — it inherited %q from the primary, so its kitchen tickets go to the wrong device or nowhere", addr)
	}
}

// ut-docs#1554: role_permissions is the security-relevant half of that
// card — a manager revoking a grant on the primary must actually reach
// every satellite, not just a newly-granted permission. Both DBs already
// carry the identical migration-seeded roles/permission_actions/
// role_permissions rows (that's the fragility #1554 called out: they only
// match "because every till seeds them identically"), so this test proves
// the two properties that seeding alone can never cover: a NEW grant made
// on the primary reaches the satellite, and a REVOKED grant does too.
func TestAdminDumpApplyRoundTrip_RolePermissions(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// 'cashier' isn't seeded with 'audit' by migration 001_init.sql — grant
	// it on the primary, as the permission matrix editor's
	// AuthRepo.SetRolePermission would.
	mustExec(t, primary, `INSERT INTO role_permissions (role, action, granted) VALUES ('cashier', 'audit', 1)
		ON CONFLICT (role, action) DO UPDATE SET granted = excluded.granted`)
	// A seeded grant, revoked on the primary — this is the actual bug
	// #1554 fixed: before this change, nothing propagated this to a
	// satellite at all.
	mustExec(t, primary, `UPDATE role_permissions SET granted = 0 WHERE role = 'admin' AND action = 'refund'`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	// wireTrip: role_permissions.granted is the one INTEGER column this test
	// asserts on, so it must cross the same JSON hop a real replica sees
	// (numbers becoming float64) — every other ApplyAdmin call in this file
	// does the same (see wireTrip's own doc comment above).
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var granted int
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT granted FROM role_permissions WHERE role = 'cashier' AND action = 'audit'`).Scan(&granted); err != nil {
		t.Fatalf("new grant did not sync to the satellite: %v", err)
	}
	if granted != 1 {
		t.Errorf("cashier/audit should be granted on the satellite, got granted=%d", granted)
	}

	if err := replica.DB.QueryRowContext(ctx,
		`SELECT granted FROM role_permissions WHERE role = 'admin' AND action = 'refund'`).Scan(&granted); err != nil {
		t.Fatalf("admin/refund row missing on satellite after apply: %v", err)
	}
	if granted != 0 {
		t.Errorf("admin/refund was revoked on the primary but the satellite still grants it (granted=%d) — this is the exact security gap #1554 fixed", granted)
	}
}

// ut-docs#1589 (found in #1554's own review): a replica one release ahead
// of its primary has extra migration-seeded roles/permission_actions/
// role_permissions rows the primary's dump doesn't mention at all — before
// this fix, deleteMissing's generic prune phase silently deleted them on
// every pull, with no warning. Simulates that skew directly: the replica
// gets a role, an action and a grant the primary has never heard of, and
// they must all survive an ApplyAdmin pull unpruned.
func TestAdminDumpApplyRoundTrip_RolePermissions_SurvivesReplicaAheadOfPrimarySkew(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// The replica is running a migration the primary hasn't reached yet: a
	// new role, a new permission action, and a grant tying them together —
	// none of which exist on the primary, so none appear in its dump.
	mustExec(t, replica, `INSERT INTO roles (role) VALUES ('shift_lead')`)
	mustExec(t, replica, `INSERT INTO permission_actions (action) VALUES ('inventory_count')`)
	mustExec(t, replica, `INSERT INTO role_permissions (role, action, granted) VALUES ('shift_lead', 'refund', 1)`)
	mustExec(t, replica, `INSERT INTO role_permissions (role, action, granted) VALUES ('cashier', 'inventory_count', 1)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var count int
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM roles WHERE role = 'shift_lead'`).Scan(&count); err != nil {
		t.Fatalf("query roles: %v", err)
	}
	if count != 1 {
		t.Errorf("replica's own newer-migration role 'shift_lead' was pruned by a sync pull from an older primary (count=%d) — version-skew data loss", count)
	}

	if err := replica.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM permission_actions WHERE action = 'inventory_count'`).Scan(&count); err != nil {
		t.Fatalf("query permission_actions: %v", err)
	}
	if count != 1 {
		t.Errorf("replica's own newer-migration action 'inventory_count' was pruned by a sync pull from an older primary (count=%d) — version-skew data loss", count)
	}

	var granted int
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT granted FROM role_permissions WHERE role = 'shift_lead' AND action = 'refund'`).Scan(&granted); err != nil {
		t.Errorf("shift_lead/refund grant was pruned by a sync pull from an older primary that has never heard of 'shift_lead': %v", err)
	} else if granted != 1 {
		t.Errorf("shift_lead/refund should still be granted, got granted=%d", granted)
	}

	if err := replica.DB.QueryRowContext(ctx,
		`SELECT granted FROM role_permissions WHERE role = 'cashier' AND action = 'inventory_count'`).Scan(&granted); err != nil {
		t.Errorf("cashier/inventory_count grant was pruned by a sync pull from an older primary that has never heard of 'inventory_count': %v", err)
	} else if granted != 1 {
		t.Errorf("cashier/inventory_count should still be granted, got granted=%d", granted)
	}
}

// ut-docs#1589 review finding: the skew fix above must NOT blanket-exempt
// role_permissions the way roles/permission_actions are exempted, or it
// silently reopens #1554's own bug in the opposite (over-permissive)
// direction — a grant a satellite fabricated locally, for a role and
// action the primary already knows about perfectly well, would then
// survive every sync pull forever instead of being healed back to the
// primary's (absent) state. Both DBs here are on the IDENTICAL migration —
// no skew at all — so 'cashier' and 'audit' are known to both sides; only
// the grant row itself is satellite-local.
func TestAdminDumpApplyRoundTrip_RolePermissions_PrunesSameVersionLocalDrift(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// A satellite-local edit (or a bug) grants 'cashier'/'audit' on the
	// replica only — the primary has no opinion on this pairing at all.
	mustExec(t, replica, `INSERT INTO role_permissions (role, action, granted) VALUES ('cashier', 'audit', 1)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var count int
	if err := replica.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM role_permissions WHERE role = 'cashier' AND action = 'audit'`).Scan(&count); err != nil {
		t.Fatalf("query role_permissions: %v", err)
	}
	if count != 0 {
		t.Errorf("a satellite-local grant for a role/action the primary already knows about must still be pruned (primary wins) — got count=%d, ut-docs#1589's skew fix must not survive this case", count)
	}
}

// A table hard-removed on the primary while the SATELLITE still has a local
// sale referencing it (found in review, ut-docs#1546) — the plain DELETE
// above can never hit this path because tbl-1 has no referencing rows
// anywhere. Here the satellite's own history makes the delete FK-blocked
// locally, exactly the "sales history" case every other adminTable's
// hasIsActive fallback already exists for; tables must retire in place
// (enabled=0) the same way, not silently keep a full ghost row an operator
// could still seat customers at.
func TestAdminApply_TableRetiredInPlaceWhenFKBlockedBySatelliteSaleHistory(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO tables (id, label, area_zone, seat_count, created_at, updated_at)
		VALUES ('tbl-1', 'Table 1', 'Terrace', 4, '2026-09-04', '2026-09-04')`)
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// The satellite took an order at this table before the primary removed it.
	mustExec(t, replica, `INSERT INTO sales (id, receipt_no, subtotal, total, table_id)
		VALUES ('sale-1', 'R-0001', 500, 500, 'tbl-1')`)

	mustExec(t, primary, `DELETE FROM tables WHERE id = 'tbl-1'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle2); err != nil {
		t.Fatalf("second apply: %v", err)
	}

	var enabled int
	err = replica.DB.QueryRowContext(ctx, `SELECT enabled FROM tables WHERE id='tbl-1'`).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the table row is gone entirely — the satellite's own sale (sale-1) now references a nonexistent table")
	}
	if err != nil {
		t.Fatalf("query retired table: %v", err)
	}
	if enabled != 0 {
		t.Errorf("a table the primary removed, but the satellite has sale history against, must retire in place (enabled=0) — got enabled=%d, an operator could still seat customers at it", enabled)
	}
}

// ut-docs#1590: registers and stock_locations flipped from excluded
// (ut-docs#1584) to synced now that /registers and /locations gate
// create/rename/activate to primary-only (registers_page.go/
// locations_page.go's requirePrimary — see adminTables' own top comment
// for the full trace). This is the direct replacement for the old
// TestAdminApplyLeavesRegistersAndStockLocationsUntouched, which pinned
// the OLD (excluded) behaviour this same card intentionally reverses.
// Mirrors TestAdminDumpApplyRoundTrip_FloorPlanAndKitchenRouting's shape:
// both tables now dump, both sync to a replica that never heard of them,
// and a primary-side delete propagates (no FK-blocking history here).
func TestAdminDumpApplyRoundTrip_RegistersAndStockLocations(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO stock_locations (id, name, is_active) VALUES ('loc-hq', 'HQ Store', 1)`)
	mustExec(t, primary, `INSERT INTO registers (id, name, location_id, is_active) VALUES ('reg-front', 'Front Till', 'loc-hq', 1)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, ok := bundle.Tables["stock_locations"]; !ok {
		t.Fatal("stock_locations must appear in the admin dump now — ut-docs#1590 gated creation primary-only, making it safe to sync")
	}
	if _, ok := bundle.Tables["registers"]; !ok {
		t.Fatal("registers must appear in the admin dump now — ut-docs#1590 gated creation primary-only, making it safe to sync")
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var locName string
	if err := replica.QueryRow(`SELECT name FROM stock_locations WHERE id = 'loc-hq'`).Scan(&locName); err != nil || locName != "HQ Store" {
		t.Fatalf("stock location did not reach the satellite: got %q (err=%v)", locName, err)
	}
	var regName, regLoc string
	if err := replica.QueryRow(`SELECT name, location_id FROM registers WHERE id = 'reg-front'`).Scan(&regName, &regLoc); err != nil || regName != "Front Till" || regLoc != "loc-hq" {
		t.Fatalf("register did not reach the satellite (or its FK to stock_locations broke — insert order matters): name=%q location_id=%q err=%v", regName, regLoc, err)
	}

	// A primary-side delete must propagate, not leave a ghost register/
	// location an operator could still pick from the till's own settings.
	mustExec(t, primary, `DELETE FROM registers WHERE id = 'reg-front'`)
	mustExec(t, primary, `DELETE FROM stock_locations WHERE id = 'loc-hq'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle2)); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM registers WHERE id='reg-front'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a register removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM stock_locations WHERE id='loc-hq'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a stock location removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
}

// ut-docs#1667: item_modifier_groups/item_modifier_options are catalog
// structure, the same shape as ut-docs#1546's tables/kitchen_stations —
// created/edited on the primary, they must reach every satellite. Covers
// the full FK chain (item -> group -> option), an is_active edit
// propagating, and a primary-side delete propagating (deleteMissing).
func TestAdminDumpApplyRoundTrip_ItemModifiers(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	mustExec(t, primary, `INSERT INTO item_modifier_groups (id, name, required, min_select, max_select, sort_order, is_active) VALUES ('grp1', 'Extras', 0, 0, 2, 0, 1)`)
	mustExec(t, primary, `INSERT INTO item_modifier_options (id, group_id, name, price_delta_minor, sort_order, is_active) VALUES ('opt1', 'grp1', 'Extra shot', 50, 0, 1)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, ok := bundle.Tables["item_modifier_groups"]; !ok {
		t.Fatal("item_modifier_groups must appear in the admin dump now — ut-docs#1667 gated mutation primary-only, making it safe to sync")
	}
	if _, ok := bundle.Tables["item_modifier_options"]; !ok {
		t.Fatal("item_modifier_options must appear in the admin dump now — ut-docs#1667 gated mutation primary-only, making it safe to sync")
	}

	// The replica needs the item row too (item_modifier_groups FKs onto
	// it) — items already syncs via adminTables, exercised elsewhere; seed
	// it directly here since this test is scoped to the modifier tables.
	mustExec(t, replica, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var groupName string
	if err := replica.QueryRow(`SELECT name FROM item_modifier_groups WHERE id = 'grp1'`).Scan(&groupName); err != nil || groupName != "Extras" {
		t.Fatalf("modifier group did not reach the satellite: got %q (err=%v)", groupName, err)
	}
	var optName string
	var optDelta int64
	if err := replica.QueryRow(`SELECT name, price_delta_minor FROM item_modifier_options WHERE id = 'opt1'`).Scan(&optName, &optDelta); err != nil || optName != "Extra shot" || optDelta != 50 {
		t.Fatalf("modifier option did not reach the satellite (or its FK to item_modifier_groups broke — insert order matters): name=%q delta=%d err=%v", optName, optDelta, err)
	}

	// An edit (deactivate the option) must also propagate.
	mustExec(t, primary, `UPDATE item_modifier_options SET is_active = 0 WHERE id = 'opt1'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle2)); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	var optActive int
	if err := replica.QueryRow(`SELECT is_active FROM item_modifier_options WHERE id = 'opt1'`).Scan(&optActive); err != nil || optActive != 0 {
		t.Fatalf("modifier option deactivation did not reach the satellite: is_active=%d err=%v", optActive, err)
	}

	// A primary-side delete (of both group and option, children first) must
	// propagate — no ghost modifier left selectable on the satellite.
	mustExec(t, primary, `DELETE FROM item_modifier_options WHERE id = 'opt1'`)
	mustExec(t, primary, `DELETE FROM item_modifier_groups WHERE id = 'grp1'`)
	bundle3, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("third dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle3)); err != nil {
		t.Fatalf("third apply: %v", err)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_options WHERE id='opt1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a modifier option removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_groups WHERE id='grp1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a modifier group removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
}

// ut-docs#2236: item_modifier_group_links, category_modifier_group_links and
// item_modifier_group_opt_outs (ADR-0090/ADR-0094) were all added to
// adminTables (migrations 025/031) but, unlike item_modifier_groups/options
// above, never had their own DumpAdmin/ApplyAdmin round-trip test — filed
// after an independent reviewer on #2210 flagged "a multi-till satellite
// reading a stale synced-down copy of these links" as an unconfirmed
// hypothesis. This test proves both directions for all three tables (add
// AND remove) and, critically, that a replica seeded ONLY via ApplyAdmin —
// never written to directly, since mutation is primary-only
// (catalog/handlers.go's requirePrimary) — resolves ModifierRepo.
// ResolveGroupsForItem() identically to the primary at every step, i.e. the
// resolver reads the synced tables themselves rather than some stale cache.
// No gap found: this is a regression test for an already-correct mechanism.
func TestAdminDumpApplyRoundTrip_ModifierGroupLinks(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	primaryModifiers := NewModifierRepo(primary.DB)
	replicaModifiers := NewModifierRepo(replica.DB)

	seed := func(d *db.DB) {
		mustExec(t, d, `INSERT INTO categories (id, name) VALUES ('cat1', 'Drinks')`)
		mustExec(t, d, `INSERT INTO items (id, name, base_price, category_id) VALUES ('itm1', 'Flat White', 320, 'cat1')`)
		mustExec(t, d, `INSERT INTO items (id, name, base_price) VALUES ('itm-anchor', 'Anchor', 100)`)
	}
	seed(primary)
	seed(replica) // items/categories sync via their own adminTables entries, exercised elsewhere — seeded directly here to keep this test scoped to the three link tables.

	// grp1: directly linked to itm1.
	if _, err := primaryModifiers.CreateGroup(ctx, "grp1", "Extras", false, 0, 2, 0); err != nil {
		t.Fatalf("CreateGroup grp1: %v", err)
	}
	if err := primaryModifiers.LinkGroupToItem(ctx, "itm1", "grp1", 0); err != nil {
		t.Fatalf("LinkGroupToItem grp1: %v", err)
	}
	// grp2: shop-wide, offered to itm1 only via its CATEGORY (cat1) — and then opted out.
	if _, err := primaryModifiers.CreateGroup(ctx, "grp2", "Sizes", false, 0, 1, 0); err != nil {
		t.Fatalf("CreateGroup grp2: %v", err)
	}
	if err := primaryModifiers.LinkGroupToCategory(ctx, "cat1", "grp2", 0); err != nil {
		t.Fatalf("LinkGroupToCategory: %v", err)
	}
	if err := primaryModifiers.OptOutItemFromGroup(ctx, "itm1", "grp2"); err != nil {
		t.Fatalf("OptOutItemFromGroup: %v", err)
	}

	assertResolvedIDs := func(t *testing.T, repo *ModifierRepo, want ...string) {
		t.Helper()
		groups, err := repo.ResolveGroupsForItem(ctx, "itm1")
		if err != nil {
			t.Fatalf("ResolveGroupsForItem: %v", err)
		}
		got := make([]string, len(groups))
		for i, g := range groups {
			got[i] = g.ID
		}
		if len(got) != len(want) {
			t.Fatalf("ResolveGroupsForItem(itm1) = %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("ResolveGroupsForItem(itm1) = %v, want %v", got, want)
			}
		}
	}

	// Sanity: the primary itself resolves grp1 only (grp2 is opted out).
	assertResolvedIDs(t, primaryModifiers, "grp1")

	// --- Round 1: ADD direction for all three link tables ---
	bundle1, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump 1: %v", err)
	}
	for _, tbl := range []string{"item_modifier_group_links", "category_modifier_group_links", "item_modifier_group_opt_outs"} {
		if _, ok := bundle1.Tables[tbl]; !ok {
			t.Fatalf("%s must appear in the admin dump — it is in adminTables", tbl)
		}
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle1)); err != nil {
		t.Fatalf("apply 1: %v", err)
	}

	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_links WHERE item_id='itm1' AND group_id='grp1'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("item_modifier_group_links(itm1,grp1) did not reach the satellite: n=%d err=%v", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM category_modifier_group_links WHERE category_id='cat1' AND group_id='grp2'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("category_modifier_group_links(cat1,grp2) did not reach the satellite: n=%d err=%v", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_opt_outs WHERE item_id='itm1' AND group_id='grp2'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("item_modifier_group_opt_outs(itm1,grp2) did not reach the satellite: n=%d err=%v", n, err)
	}
	// The replica never wrote these tables itself — this proves the resolver
	// reads the synced copy correctly, not a stale/cached view.
	assertResolvedIDs(t, replicaModifiers, "grp1")

	// --- Round 2: remove the DIRECT item link, and opt back IN (removes the
	// opt-out row) — grp2 should now surface via inheritance on both sides. ---
	if err := primaryModifiers.UnlinkGroupFromItem(ctx, "itm1", "grp1"); err != nil {
		t.Fatalf("UnlinkGroupFromItem: %v", err)
	}
	if err := primaryModifiers.OptInItemToGroup(ctx, "itm1", "grp2"); err != nil {
		t.Fatalf("OptInItemToGroup: %v", err)
	}
	assertResolvedIDs(t, primaryModifiers, "grp2")

	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump 2: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle2)); err != nil {
		t.Fatalf("apply 2: %v", err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_links WHERE item_id='itm1' AND group_id='grp1'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a direct item-group link removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_group_opt_outs WHERE item_id='itm1' AND group_id='grp2'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("an opt-out reversed on the primary still shows opted-out on the satellite (n=%d, err=%v)", n, err)
	}
	assertResolvedIDs(t, replicaModifiers, "grp2")

	// --- Round 3: remove the CATEGORY link — itm1 must lose grp2 entirely. ---
	if err := primaryModifiers.UnlinkGroupFromCategory(ctx, "cat1", "grp2"); err != nil {
		t.Fatalf("UnlinkGroupFromCategory: %v", err)
	}
	assertResolvedIDs(t, primaryModifiers)

	bundle3, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump 3: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle3)); err != nil {
		t.Fatalf("apply 3: %v", err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM category_modifier_group_links WHERE category_id='cat1' AND group_id='grp2'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("a category-group link removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
	assertResolvedIDs(t, replicaModifiers)
}

// Mirrors TestAdminApply_TableRetiredInPlaceWhenFKBlockedBySatelliteSaleHistory:
// a register the primary removed, but that the satellite has already opened
// a shift against, can't be hard-deleted (shifts.register_id FK) — it must
// retire in place (is_active=0) instead, or the satellite's own shift now
// references a nonexistent register.
func TestAdminApply_RegisterRetiredInPlaceWhenFKBlockedBySatelliteShiftHistory(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO registers (id, name, is_active) VALUES ('reg-1', 'Front Till', 1)`)
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// The satellite opened a shift on this register before the primary
	// removed it.
	mustExec(t, replica, `INSERT INTO users (id, username, display_name) VALUES ('u1', 'cashier1', 'Cashier One')`)
	mustExec(t, replica, `INSERT INTO shifts (id, register_id, cashier_id) VALUES ('shift-1', 'reg-1', 'u1')`)

	mustExec(t, primary, `DELETE FROM registers WHERE id = 'reg-1'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle2); err != nil {
		t.Fatalf("second apply: %v", err)
	}

	var active int
	err = replica.QueryRow(`SELECT is_active FROM registers WHERE id='reg-1'`).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the register row is gone entirely — the satellite's own shift (shift-1) now references a nonexistent register")
	}
	if err != nil {
		t.Fatalf("query retired register: %v", err)
	}
	if active != 0 {
		t.Errorf("a register the primary removed, but the satellite has shift history against, must retire in place (is_active=0) — got is_active=%d", active)
	}

	// ut-docs#1610: the retire also mangles registers.name to "Front
	// Till~reg-1" to free the UNIQUE constraint. The /registers management
	// page (ListRegistersForAdmin lists inactive registers too) must show the
	// real name, never the raw mangled value.
	admin, err := NewPOSRepo(replica.DB).ListRegistersForAdmin(ctx)
	if err != nil {
		t.Fatalf("ListRegistersForAdmin: %v", err)
	}
	found := false
	for _, reg := range admin {
		if reg.ID == "reg-1" {
			found = true
			if reg.Name != "Front Till" {
				t.Errorf("ListRegistersForAdmin name for retired register = %q, want %q", reg.Name, "Front Till")
			}
			if reg.IsActive {
				t.Errorf("ListRegistersForAdmin IsActive for retired register = true, want false")
			}
		}
	}
	if !found {
		t.Errorf("ListRegistersForAdmin must still list the retired register; got %+v", admin)
	}

	// ut-docs#1592: retiring a pre-existing satellite-local register must
	// warn, naming the table, row and action, so a shop owner can connect a
	// "my till lost its register" report to this one-time reconciliation.
	if !logs.infoContaining("pruned pre-existing satellite-local registers row", "retired in place") || warnfContaining("pruned pre-existing satellite-local") {
		t.Errorf("expected an INFO line (not a WARN problem, ut-docs#2798) naming registers + retired-in-place for reg-1, got log: %s, problems: %+v", logs, logging.Recent())
	}
}

// Same fallback, for stock_locations: inventory.location_id FK-blocks the
// hard delete, same shape as the register/shift case above.
func TestAdminApply_StockLocationRetiredInPlaceWhenFKBlockedBySatelliteInventoryHistory(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO stock_locations (id, name, is_active) VALUES ('loc-1', 'Back Room', 1)`)
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// The satellite recorded inventory at this location before the primary
	// removed it.
	mustExec(t, replica, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm-1', 'SKU-1', 'Widget', 100)`)
	mustExec(t, replica, `INSERT INTO inventory (id, item_id, location_id, quantity) VALUES ('inv-1', 'itm-1', 'loc-1', 5)`)

	mustExec(t, primary, `DELETE FROM stock_locations WHERE id = 'loc-1'`)
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle2); err != nil {
		t.Fatalf("second apply: %v", err)
	}

	var active int
	err = replica.QueryRow(`SELECT is_active FROM stock_locations WHERE id='loc-1'`).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the stock location row is gone entirely — the satellite's own inventory row (inv-1) now references a nonexistent location")
	}
	if err != nil {
		t.Fatalf("query retired stock location: %v", err)
	}
	if active != 0 {
		t.Errorf("a stock location the primary removed, but the satellite has inventory against, must retire in place (is_active=0) — got is_active=%d", active)
	}

	// ut-docs#1610: the retire also mangles stock_locations.name to "Back
	// Room~loc-1". Both readers that surface a location's name to staff —
	// the pickers (ListStockLocations, no active filter) and the /locations
	// management page (ListStockLocationsForAdmin) — must show the real name.
	pos := NewPOSRepo(replica.DB)
	picker, err := pos.ListStockLocations(ctx)
	if err != nil {
		t.Fatalf("ListStockLocations: %v", err)
	}
	found := false
	for _, l := range picker {
		if l.ID == "loc-1" {
			found = true
			if l.Name != "Back Room" {
				t.Errorf("ListStockLocations name for retired location = %q, want %q", l.Name, "Back Room")
			}
		}
	}
	if !found {
		t.Errorf("ListStockLocations must still list the retired location (it has no active filter); got %+v", picker)
	}
	admin, err := pos.ListStockLocationsForAdmin(ctx)
	if err != nil {
		t.Fatalf("ListStockLocationsForAdmin: %v", err)
	}
	found = false
	for _, l := range admin {
		if l.ID == "loc-1" {
			found = true
			if l.Name != "Back Room" {
				t.Errorf("ListStockLocationsForAdmin name for retired location = %q, want %q", l.Name, "Back Room")
			}
			if l.IsActive {
				t.Errorf("ListStockLocationsForAdmin IsActive for retired location = true, want false")
			}
		}
	}
	if !found {
		t.Errorf("ListStockLocationsForAdmin must still list the retired location; got %+v", admin)
	}

	// ut-docs#1592: same warning requirement as the register case above.
	if !logs.infoContaining("pruned pre-existing satellite-local stock_locations row", "retired in place") || warnfContaining("pruned pre-existing satellite-local") {
		t.Errorf("expected an INFO line (not a WARN problem, ut-docs#2798) naming stock_locations + retired-in-place for loc-1, got log: %s, problems: %+v", logs, logging.Recent())
	}
}

// ut-docs#1592: the hard-delete path (no FK history at all) must warn too,
// not just the retire-in-place fallback above — a register/stock location
// that's satellite-local AND has never had a shift/inventory row against it
// is hard-deleted outright, and that's exactly the "predates ut-docs#1590"
// case this card exists to surface.
func TestAdminApply_RegisterHardDeletedPreExistingLogsWarning(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// Empty bundle from the primary (it never knew about this register) is
	// enough to trigger the prune — no primary-side insert/delete needed.
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	// Simulates a register created directly on a satellite before
	// ut-docs#1590 gated /registers to primary-only, with no shift history
	// against it yet.
	mustExec(t, replica, `INSERT INTO registers (id, name, is_active) VALUES ('reg-orphan', 'Satellite Local', 1)`)

	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM registers WHERE id='reg-orphan'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected reg-orphan to be hard-deleted (no history to FK-block it): n=%d err=%v", n, err)
	}
	if !logs.infoContaining("pruned pre-existing satellite-local registers row", "hard-deleted") || warnfContaining("pruned pre-existing satellite-local") {
		t.Errorf("expected an INFO line (not a WARN problem, ut-docs#2798) naming registers + hard-deleted for reg-orphan, got log: %s, problems: %+v", logs, logging.Recent())
	}
}

// Mirrors TestAdminApply_RegisterHardDeletedPreExistingLogsWarning for
// stock_locations.
func TestAdminApply_StockLocationHardDeletedPreExistingLogsWarning(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	mustExec(t, replica, `INSERT INTO stock_locations (id, name, is_active) VALUES ('loc-orphan', 'Satellite Local', 1)`)

	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM stock_locations WHERE id='loc-orphan'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected loc-orphan to be hard-deleted (no history to FK-block it): n=%d err=%v", n, err)
	}
	if !logs.infoContaining("pruned pre-existing satellite-local stock_locations row", "hard-deleted") || warnfContaining("pruned pre-existing satellite-local") {
		t.Errorf("expected an INFO line (not a WARN problem, ut-docs#2798) naming stock_locations + hard-deleted for loc-orphan, got log: %s, problems: %+v", logs, logging.Recent())
	}
}

// ut-docs#1667's own review: a satellite-created modifier group genuinely
// worked pre-fix (ListGroupsForItem reads locally, the picker renders it,
// sale_line_modifiers snapshots it at checkout) — arguably a stronger case
// than registers/stock_locations, since an unsynced tables/kitchen_stations
// row was largely unusable anyway. Nothing FKs onto item_modifier_groups
// with a real constraint (sale_line_modifiers.group_id is a bare TEXT, no
// FK — see 001_init.sql), so the retire-in-place path never fires; only
// the hard-delete case is reachable, mirrored from
// TestAdminApply_RegisterHardDeletedPreExistingLogsWarning.
func TestAdminApply_ItemModifierGroupHardDeletedPreExistingLogsWarning(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	// Simulates a modifier group created directly on a satellite before
	// ut-docs#1667 gated /api/catalog/modifier-group to primary-only.
	mustExec(t, replica, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	mustExec(t, replica, `INSERT INTO item_modifier_groups (id, name, required, min_select, max_select, sort_order, is_active) VALUES ('grp-orphan', 'Satellite Local', 0, 0, 1, 0, 1)`)

	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_modifier_groups WHERE id='grp-orphan'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected grp-orphan to be hard-deleted (no FK to block it): n=%d err=%v", n, err)
	}
	if !logs.infoContaining("pruned pre-existing satellite-local item_modifier_groups row", "hard-deleted") || warnfContaining("pruned pre-existing satellite-local") {
		t.Errorf("expected an INFO line (not a WARN problem, ut-docs#2798) naming item_modifier_groups + hard-deleted for grp-orphan, got log: %s, problems: %+v", logs, logging.Recent())
	}
}

// ut-docs#1592: the new Warnf must be scoped to divergencePruneTables ONLY
// (registers/stock_locations, and since ut-docs#1667 also
// item_modifier_groups/item_modifier_options) — every other adminTable
// prunes routinely, and logging every one of those would just be noise (and
// would defeat the purpose: a shop owner could no longer tell "routine
// sync" apart from "pre-existing divergence worth a look"). tax_codes is a
// plain hasIsActive table with no special gating, so a satellite-local row
// hits the exact same retire-in-place code path as the tests above — it
// must NOT warn.
func TestAdminApply_OrdinaryTablePruneDoesNotLogSatelliteDivergenceWarning(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	mustExec(t, replica, `INSERT INTO tax_codes (id, name, rate_basis_points, is_active) VALUES ('tax-orphan', 'Local Rate', 0, 1)`)

	logs := captureLogs(t)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, bundle); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM tax_codes WHERE id='tax-orphan'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("expected tax-orphan to be hard-deleted: n=%d err=%v", n, err)
	}
	if strings.Contains(logs.String(), "pruned pre-existing satellite-local") {
		t.Errorf("tax_codes is not registers/stock_locations — must not log the satellite-divergence prune note, got: %s", logs)
	}
}

// ut-docs#1670: plugin_storage is generic plugin-private KV storage, but
// its fiscal_register: prefix backs the shop-wide German TSE till-register
// (ADR-0072/ut-docs#1106) and must sync primary->satellite. The whole
// TABLE must NOT sync -- it holds every other installed plugin's private
// state too -- so this proves all three things at once: the scoped
// (plugin_id AND prefix) row travels, an unrelated plugin's row under a
// DIFFERENT key is never even inspected, and — the review finding this
// test was extended to cover — a DIFFERENT plugin's row that happens to
// share the exact same fiscal_register: prefix is ALSO never touched
// (prefix alone is not the namespace boundary; plugin_id is).
// The real fiscal_register: row is seeded via PluginRepo.StorageSet's
// real []byte write path (not a SQL string literal) so plugin_storage.value
// genuinely has SQLite storage class BLOB here, the same as production —
// a literal string INSERT stores class TEXT instead and would let a
// BLOB-vs-TEXT regression in scanGenericCols' []byte->string conversion
// slip past this test undetected.
func TestAdminDumpApplyRoundTrip_FiscalRegisterStorage(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	if err := NewPluginRepo(primary.DB).StorageSet(ctx, FiscalRegisterDEPluginID, FiscalRegisterDEKeyPrefix+"entry-1", []byte(`{"id":"entry-1","eas_serial":"eas-1"}`)); err != nil {
		t.Fatalf("seed fiscal_register entry via real write path: %v", err)
	}
	// An unrelated plugin's own private state under a DIFFERENT key,
	// present on BOTH sides before the apply -- if this table ever synced
	// whole, the replica's own copy would be pruned as "missing from the
	// primary's dump" (the primary only has a fiscal_register: row, not
	// this key).
	mustExec(t, primary, `INSERT INTO plugin_storage (plugin_id, key, value) VALUES ('com.example.other', 'other:setting', 'primary-value')`)
	mustExec(t, replica, `INSERT INTO plugin_storage (plugin_id, key, value) VALUES ('com.example.other', 'other:setting', 'replica-local-value')`)
	// A DIFFERENT plugin's row that happens to share the exact SAME
	// fiscal_register: prefix -- the actual gap a prefix-only scope would
	// have left open (found in review): its own genuinely private state
	// must never be deleted, and must never be broadcast in the dump.
	mustExec(t, primary, `INSERT INTO plugin_storage (plugin_id, key, value) VALUES ('com.example.other', 'fiscal_register:entry-1', 'not-the-real-tax-de-entry')`)
	mustExec(t, replica, `INSERT INTO plugin_storage (plugin_id, key, value) VALUES ('com.example.other', 'fiscal_register:entry-1', 'replica-local-collision-value')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	recs, ok := bundle.Tables["plugin_storage"]
	if !ok {
		t.Fatal("plugin_storage must appear in the admin dump now — ut-docs#1670")
	}
	for _, rec := range recs {
		if fmt.Sprint(rec["plugin_id"]) != FiscalRegisterDEPluginID {
			t.Fatalf("dump leaked a plugin_storage row belonging to a different plugin: %+v", rec)
		}
		if !strings.HasPrefix(fmt.Sprint(rec["key"]), FiscalRegisterDEKeyPrefix) {
			t.Fatalf("dump leaked a non-fiscal_register plugin_storage row: %+v", rec)
		}
	}
	if len(recs) != 1 {
		t.Fatalf("dump should carry exactly the one real tax-de entry, got %d: %+v", len(recs), recs)
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var value string
	if err := replica.QueryRow(`SELECT value FROM plugin_storage WHERE plugin_id = ? AND key = ?`, FiscalRegisterDEPluginID, FiscalRegisterDEKeyPrefix+"entry-1").Scan(&value); err != nil {
		t.Fatalf("fiscal_register entry did not reach the satellite: %v", err)
	}
	if !strings.Contains(value, "eas-1") {
		t.Fatalf("fiscal_register entry value mismatch: %q", value)
	}

	// The unrelated plugin's row (different key) must be completely
	// untouched -- still its OWN replica-local value, not overwritten, not
	// deleted.
	var otherValue string
	if err := replica.QueryRow(`SELECT value FROM plugin_storage WHERE plugin_id = 'com.example.other' AND key = 'other:setting'`).Scan(&otherValue); err != nil {
		t.Fatalf("unrelated plugin_storage row was removed by a supposedly-scoped sync: %v", err)
	}
	if otherValue != "replica-local-value" {
		t.Fatalf("unrelated plugin_storage row was overwritten by a supposedly-scoped sync: got %q", otherValue)
	}

	// The colliding-prefix row from a DIFFERENT plugin must ALSO be
	// completely untouched -- this is the actual N1 review finding: prefix
	// alone is not the namespace boundary.
	var collisionValue string
	if err := replica.QueryRow(`SELECT value FROM plugin_storage WHERE plugin_id = 'com.example.other' AND key = ?`, FiscalRegisterDEKeyPrefix+"entry-1").Scan(&collisionValue); err != nil {
		t.Fatalf("a different plugin's same-prefix row was removed by the sync — plugin_id scoping regressed: %v", err)
	}
	if collisionValue != "replica-local-collision-value" {
		t.Fatalf("a different plugin's same-prefix row was overwritten by the sync — plugin_id scoping regressed: got %q", collisionValue)
	}

	// A primary-side delete of the fiscal_register: row must propagate
	// (delete-then-insert semantics, same as applyPluginSettings) -- a
	// decommissioned-and-removed entry must not remain a ghost on a
	// satellite forever.
	mustExec(t, primary, `DELETE FROM plugin_storage WHERE plugin_id = ? AND key = ?`, FiscalRegisterDEPluginID, FiscalRegisterDEKeyPrefix+"entry-1")
	bundle2, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle2)); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM plugin_storage WHERE plugin_id = ? AND key = ?`, FiscalRegisterDEPluginID, FiscalRegisterDEKeyPrefix+"entry-1").Scan(&n); err != nil || n != 0 {
		t.Errorf("a fiscal_register entry removed on the primary is still on the satellite (n=%d, err=%v)", n, err)
	}
	// The colliding-prefix row must survive the delete-then-insert too —
	// an empty scoped recs set must still never touch a different plugin_id.
	if err := replica.QueryRow(`SELECT value FROM plugin_storage WHERE plugin_id = 'com.example.other' AND key = ?`, FiscalRegisterDEKeyPrefix+"entry-1").Scan(&collisionValue); err != nil {
		t.Fatalf("a different plugin's same-prefix row was removed by the second (empty-recs) scoped apply: %v", err)
	}
	if collisionValue != "replica-local-collision-value" {
		t.Fatalf("a different plugin's same-prefix row was overwritten by the second scoped apply: got %q", collisionValue)
	}
	// The unrelated row must STILL be untouched after the second apply too.
	if err := replica.QueryRow(`SELECT value FROM plugin_storage WHERE plugin_id = 'com.example.other' AND key = 'other:setting'`).Scan(&otherValue); err != nil {
		t.Fatalf("unrelated plugin_storage row was removed by the second scoped apply: %v", err)
	}
	if otherValue != "replica-local-value" {
		t.Fatalf("unrelated plugin_storage row was overwritten by the second scoped apply: got %q", otherValue)
	}
}

// TestAdminDumpApplyRoundTrip_CountrySettings is ut-docs#1669: country_settings
// (per-jurisdiction tax/currency/retention defaults) is shop-wide config, same
// shape as settings/tax_codes, and must sync like them now that #1586's
// schema-drift guard flagged it as unclassified. Every migrated DB already
// seeds the builtin countries (001_init.sql, plus PT from 051), so this exercises real
// UPDATE/prune paths against pre-existing rows rather than fresh INSERTs.
func TestAdminDumpApplyRoundTrip_CountrySettings(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// Primary and replica start with the same seeded GB row (tax_rate_bp
	// 2000). Diverge both, then let a primary edit win on sync -- proves
	// the row actually travels, not just that it was already equal.
	mustExec(t, primary, `UPDATE country_settings SET tax_rate_bp = 2200 WHERE code = 'GB'`)
	mustExec(t, replica, `UPDATE country_settings SET tax_rate_bp = 1750 WHERE code = 'GB'`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, ok := bundle.Tables["country_settings"]; !ok {
		t.Fatal("country_settings must appear in the admin dump now — ut-docs#1669")
	}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var taxRateBP int64
	if err := replica.QueryRow(`SELECT tax_rate_bp FROM country_settings WHERE code = 'GB'`).Scan(&taxRateBP); err != nil {
		t.Fatalf("synced country_settings row missing: %v", err)
	}
	if taxRateBP != 2200 {
		t.Fatalf("replica's local edit survived sync (primary should win): got tax_rate_bp=%d, want 2200", taxRateBP)
	}

	// An operator-created (non-builtin) country, present on both sides,
	// then removed on the primary -- the delete must propagate shop-wide,
	// same as any other adminTables row. (Unlike a BUILTIN country, whose
	// own Delete() restores defaults rather than ever leaving it absent
	// from the primary's dump -- this is deliberately a non-builtin code.)
	mustExec(t, primary,
		`INSERT INTO country_settings (code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale)
		 VALUES ('ZZ', '', 'ZZZ', '', 500, 1, 3650, 0, '2026-09-07T00:00:00Z', '')`)
	mustExec(t, replica,
		`INSERT INTO country_settings (code, name_key, currency, currency_symbol, tax_rate_bp, tax_inclusive, archive_min_days, is_builtin, updated_at, default_locale)
		 VALUES ('ZZ', '', 'ZZZ', '', 500, 1, 3650, 0, '2026-09-07T00:00:00Z', '')`)
	mustExec(t, primary, `DELETE FROM country_settings WHERE code = 'ZZ'`)
	final, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("final dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, final)); err != nil {
		t.Fatalf("final apply: %v", err)
	}
	var n int
	_ = replica.QueryRow(`SELECT COUNT(*) FROM country_settings WHERE code = 'ZZ'`).Scan(&n)
	if n != 0 {
		t.Fatal("operator-created country deleted on primary survived on the replica — prune did not propagate")
	}
}

// TestAdminApplyCountrySettings_ClampsArchiveMinDaysToGlobalFloor is
// ut-docs#1669: ApplyAdmin's generic upsert path writes raw column values
// directly, bypassing CountrySettingsRepo.Upsert()'s own ADR-0040 floor
// validation entirely — so a rolled-back or buggy primary must not be able
// to push a satellite below the retention floor via sync. Build the bundle
// by hand (not via CountrySettingsRepo.Upsert, which would refuse a
// below-floor value at the source) to simulate exactly that, for a
// non-builtin code with no pre-existing seeded row (so success can only
// come from ApplyAdmin actually writing it).
func TestAdminApplyCountrySettings_ClampsArchiveMinDaysToGlobalFloor(t *testing.T) {
	ctx := context.Background()
	replica := openReplicaDB(t, "replica.db")

	bundle := AdminBundle{Tables: map[string][]map[string]any{
		"country_settings": {
			{
				"code": "ZZ", "name_key": "", "currency": "ZZZ",
				"currency_symbol": "", "tax_rate_bp": int64(500), "tax_inclusive": int64(1),
				"archive_min_days": int64(30), // below GlobalArchiveMinDays (3650)
				"is_builtin":       int64(0), "updated_at": "2026-09-07T00:00:00Z", "default_locale": "",
			},
		},
	}}

	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var days int64
	if err := replica.QueryRow(`SELECT archive_min_days FROM country_settings WHERE code = 'ZZ'`).Scan(&days); err != nil {
		t.Fatalf("synced country_settings row missing: %v", err)
	}
	if days != GlobalArchiveMinDays {
		t.Fatalf("below-floor archive_min_days applied as-is instead of clamped: got %d, want %d (ADR-0040 floor)", days, GlobalArchiveMinDays)
	}
}

// TestAdminApplyCountrySettings_RatchetsShadowCustomerDocuments is ADR-0124
// §1 (ut-docs#3169): ApplyAdmin writes columns raw, so a buggy, rolled-back
// or crafted primary bundle could otherwise turn a market whose compiled
// default is "forbidden" back to "allowed" on a satellite. An incoming
// "allowed" for such a code is written as "forbidden"; every other code
// passes through exactly as sent, in both directions.
func TestAdminApplyCountrySettings_RatchetsShadowCustomerDocuments(t *testing.T) {
	ctx := context.Background()
	replica := openReplicaDB(t, "replica.db")

	row := func(code, nameKey, shadow string) map[string]any {
		return map[string]any{
			"code": code, "name_key": nameKey, "currency": "EUR",
			"currency_symbol": "", "tax_rate_bp": int64(2000), "tax_inclusive": int64(1),
			"archive_min_days": int64(GlobalArchiveMinDays), "is_builtin": int64(1),
			"updated_at": "2026-10-01T00:00:00Z", "default_locale": "",
			"shadow_customer_documents": shadow,
		}
	}
	bundle := AdminBundle{Tables: map[string][]map[string]any{
		"country_settings": {
			row("PT", "setup.country.pt", "allowed"),   // must be ratcheted
			row("FR", "setup.country.fr", "allowed"),   // passes through
			row("ES", "setup.country.es", "forbidden"), // passes through (tightening is fine)
		},
	}}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	want := map[string]string{"PT": "forbidden", "FR": "allowed", "ES": "forbidden"}
	for code, w := range want {
		var got string
		if err := replica.QueryRow(`SELECT shadow_customer_documents FROM country_settings WHERE code = ?`, code).Scan(&got); err != nil {
			t.Fatalf("%s: %v", code, err)
		}
		if got != w {
			t.Errorf("%s: shadow_customer_documents = %q after sync, want %q", code, got, w)
		}
	}
}

// ADR-0099 Decision 2 (ut-docs#2348, resolving ut-docs#1671): price_history
// stays OUT of adminTables, so a satellite that already holds an open
// price_history row (ends_at IS NULL) for an item/variant keeps charging
// that row's price forever — ResolveCurrentPrice prefers an open row over
// the freshly-synced items.base_price / item_variants.price, and nothing
// ever revisited the row. Every ApplyAdmin must now close every locally-
// open row for a synced item/variant so the lookup falls through to the
// synced price. Covers, per the ADR's Consequences: a currently-active
// stale row, a FUTURE-dated one (which an earlier ADR draft scoped out and
// which would otherwise activate later with no sync guaranteed to run at
// that moment), both the item and the variant statement separately, and
// that an already-closed row is left exactly as it was.
func TestAdminApply_InvalidatesStaleOpenPriceHistory(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	// Primary: the item/variant at their NEW prices.
	mustExec(t, primary, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm1', 'COLA', 'Cola Can', 150)`)
	mustExec(t, primary, `INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('var1', 'itm1', 'COLA-L', 'Large', 550)`)

	// Satellite: the same rows at their OLD prices, plus the stale open
	// price_history overrides that ADR-0099 exists to neutralise.
	mustExec(t, replica, `INSERT INTO items (id, sku, name, base_price) VALUES ('itm1', 'COLA', 'Cola Can', 120)`)
	mustExec(t, replica, `INSERT INTO item_variants (id, item_id, sku, name, price) VALUES ('var1', 'itm1', 'COLA-L', 'Large', 500)`)
	const closedEndsAt = "2020-01-01 00:00:00"
	for _, row := range []struct {
		id, col, ref string
		price        int64
		startsAt     string
		endsAt       any
	}{
		{"ph-item-active", "item_id", "itm1", 120, "datetime('now', '-1 hour')", nil},
		{"ph-item-future", "item_id", "itm1", 130, "datetime('now', '+1 hour')", nil},
		{"ph-var-active", "variant_id", "var1", 500, "datetime('now', '-1 hour')", nil},
		{"ph-var-future", "variant_id", "var1", 510, "datetime('now', '+1 hour')", nil},
		{"ph-item-closed", "item_id", "itm1", 100, "datetime('now', '-3 hours')", closedEndsAt},
	} {
		mustExec(t, replica,
			`INSERT INTO price_history (id, `+row.col+`, price, starts_at, ends_at) VALUES (?, ?, ?, `+row.startsAt+`, ?)`,
			row.id, row.ref, row.price, row.endsAt)
	}

	pos := NewPOSRepo(replica.DB)
	resolve := func(itemID, variantID string) int64 {
		t.Helper()
		p, err := pos.ResolveCurrentPrice(ctx, itemID, variantID)
		if err != nil {
			t.Fatalf("resolve price item=%q variant=%q: %v", itemID, variantID, err)
		}
		return p
	}
	// Precondition — proves the setup really is the divergence the ADR
	// describes: before the sync, the stale open rows win over base_price.
	if got := resolve("itm1", ""); got != 120 {
		t.Fatalf("precondition: stale open item row should win before sync, got %d", got)
	}
	if got := resolve("", "var1"); got != 500 {
		t.Fatalf("precondition: stale open variant row should win before sync, got %d", got)
	}

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, ok := bundle.Tables["price_history"]; ok {
		t.Fatal("price_history must NOT travel in the admin bundle (ADR-0099 Decision 1)")
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}

	// The user-visible property: checkout now resolves the synced price.
	if got := resolve("itm1", ""); got != 150 {
		t.Errorf("item: satellite still resolves stale price_history override after sync: got %d, want synced base_price 150", got)
	}
	if got := resolve("", "var1"); got != 550 {
		t.Errorf("variant: satellite still resolves stale price_history override after sync: got %d, want synced price 550", got)
	}

	// Every previously-open row — active AND future-dated, item AND variant
	// — is now closed.
	for _, id := range []string{"ph-item-active", "ph-item-future", "ph-var-active", "ph-var-future"} {
		var endsAt sql.NullString
		if err := replica.QueryRow(`SELECT ends_at FROM price_history WHERE id = ?`, id).Scan(&endsAt); err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if !endsAt.Valid {
			t.Errorf("%s: still open (ends_at IS NULL) after sync", id)
		}
	}

	// The future-dated rows must stay dead once their starts_at arrives —
	// simulate that moment passing and check the lookup still falls
	// through to the synced price (this is the case the ADR's first draft
	// got wrong by closing only currently-active rows).
	mustExec(t, replica, `UPDATE price_history SET starts_at = datetime('now', '-1 minute') WHERE id IN ('ph-item-future', 'ph-var-future')`)
	if got := resolve("itm1", ""); got != 150 {
		t.Errorf("item: future-dated stale row came back to life once its starts_at arrived: got %d, want 150", got)
	}
	if got := resolve("", "var1"); got != 550 {
		t.Errorf("variant: future-dated stale row came back to life once its starts_at arrived: got %d, want 550", got)
	}

	// An already-closed row is inert and must be left exactly as it was —
	// proves the step closes open rows only, not every row unconditionally.
	var got string
	if err := replica.QueryRow(`SELECT ends_at FROM price_history WHERE id = 'ph-item-closed'`).Scan(&got); err != nil {
		t.Fatalf("read closed row: %v", err)
	}
	if got != closedEndsAt {
		t.Errorf("already-closed row was touched: ends_at %q, want untouched %q", got, closedEndsAt)
	}
}

// ut-docs#2730: the marketplace (cloud) identity is per-till. Before this
// fix every marketplace.* key rode the admin bundle, so every replica
// checked in to the cloud as the MAIN till's device, carrying the main
// till's token. The device identity, the credential and the pinned signing
// key must never leave a till in either direction; the store-level values
// (which store the shop is, the owner's telemetry choice) still sync.
func TestAdminDumpApplyRoundTrip_MarketplaceIdentityNeverSyncs(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	perTill := map[string][2]string{ // key -> {primary value, replica value}
		"marketplace.device_id":         {"till-main", "till-replica"},
		"marketplace.device_registered": {"till-main", "till-replica"},
		"marketplace.device_till_id":    {"", "till-2"},
		"marketplace.token":             {"store-secret", "device-secret"},
		"marketplace.token_kind":        {"", "device"},
		"marketplace.enrolled_at":       {"2026-09-03T17:16:22Z", "2026-09-25T10:00:00Z"},
		"marketplace.public_key":        {"aa", "bb"},
	}
	for k, v := range perTill {
		mustExec(t, primary, `INSERT INTO settings (key, value) VALUES (?, ?)`, k, v[0])
		mustExec(t, replica, `INSERT INTO settings (key, value) VALUES (?, ?)`, k, v[1])
	}
	storeLevel := map[string]string{
		"marketplace.store_id":         "store-abc",
		"marketplace.merchant_id":      "store-abc",
		"marketplace.telemetry_opt_in": "true",
	}
	for k, v := range storeLevel {
		mustExec(t, primary, `INSERT INTO settings (key, value) VALUES (?, ?)`, k, v)
	}

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	dumped := map[string]bool{}
	for _, rec := range bundle.Tables["settings"] {
		dumped[fmt.Sprint(rec["key"])] = true
	}
	for k := range perTill {
		if dumped[k] {
			t.Errorf("%s leaked into the admin dump", k)
		}
	}
	for k := range storeLevel {
		if !dumped[k] {
			t.Errorf("store-level %s missing from the admin dump", k)
		}
	}

	// Apply side, defense in depth: a pre-fix main till still sends its
	// marketplace identity; the replica must ignore it.
	legacy := wireTrip(t, bundle)
	for k, v := range perTill {
		legacy.Tables["settings"] = append(legacy.Tables["settings"], map[string]any{"key": k, "value": v[0]})
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, legacy); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for k, v := range perTill {
		var got string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&got); err != nil || got != v[1] {
			t.Errorf("replica's own %s clobbered by the main till's admin bundle: got %q, want %q (err=%v)", k, got, v[1], err)
		}
	}
	for k, v := range storeLevel {
		var got string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&got); err != nil || got != v {
			t.Errorf("store-level %s not applied on the replica: got %q, want %q (err=%v)", k, got, v, err)
		}
	}
}

// ut-docs#2730: the admin bundle's per-till list must cover every prefix the
// join snapshot redacts (db.TillCloudIdentityPrefixes) — the two LAN paths a
// till's cloud credential could otherwise leave by.
func TestPerTillSettingsCoverTillCloudIdentity(t *testing.T) {
	for _, p := range db.TillCloudIdentityPrefixes {
		for _, k := range []string{p, p + "x"} {
			if !perTillSetting(k) {
				t.Errorf("%s (cloud identity prefix %q) is not per-till: the admin sync would carry it", k, p)
			}
		}
	}
}

// ADR-0140 (ut-docs#3862): the device_id_get identity belongs to ONE till.
// Never admin-synced (two tills would answer with the same id) and stripped
// from the join snapshot like the rest of the till's cloud identity.
func TestDeviceInfoIDSettingsKeyIsPerTill(t *testing.T) {
	if !perTillSetting(DeviceInfoIDSettingsKey) {
		t.Errorf("%s is not per-till (PerTillSettingPrefixes): the admin sync would carry it", DeviceInfoIDSettingsKey)
	}
	covered := false
	for _, p := range db.TillCloudIdentityPrefixes {
		if strings.HasPrefix(DeviceInfoIDSettingsKey, p) {
			covered = true
		}
	}
	if !covered {
		t.Errorf("%s is not under any db.TillCloudIdentityPrefixes entry: the join snapshot would copy it to a replica", DeviceInfoIDSettingsKey)
	}
	if strings.HasPrefix(DeviceInfoIDSettingsKey, "marketplace.") {
		t.Errorf("%s must not live under marketplace.* (re-pair rewrites those)", DeviceInfoIDSettingsKey)
	}
}

// ADR-0119 §1 (ut-docs#2859): the visual effects level and its host
// detection belong to one till's hardware. They never leave it in an admin
// dump, and an admin pull never overwrites them.
func TestAdminDumpApplyRoundTrip_EffectsLevelIsPerTill(t *testing.T) {
	keys := []string{fxlevel.KeyLevel, fxlevel.KeyDetected, fxlevel.KeyReason, fxlevel.KeyFingerprint}
	for _, k := range keys {
		if !perTillSetting(k) {
			t.Errorf("%s is not per-till (PerTillSettingPrefixes)", k)
		}
	}
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	for _, k := range keys {
		mustExec(t, primary, `INSERT INTO settings (key, value) VALUES (?, 'primary')`, k)
		mustExec(t, replica, `INSERT INTO settings (key, value) VALUES (?, 'replica')`, k)
	}
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		if k, _ := rec["key"].(string); strings.HasPrefix(k, fxlevel.SettingsPrefix) {
			t.Fatalf("%s leaked into the admin dump", k)
		}
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, k := range keys {
		var v string
		if err := replica.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil || v != "replica" {
			t.Errorf("%s on the replica = %q (err=%v), want its own value", k, v, err)
		}
	}
}

// ut-docs#2738: the replica-follow bookkeeping (update.follow_attempted /
// update.follow_error) and the pinged main-till version (sync.main_version)
// belong to ONE till. Synced, a till's "already attempted 1.4.0" would stop
// every other replica from trying it.
func TestAdminDumpApplyRoundTrip_UpdateFollowKeysNeverSync(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO settings (key, value) VALUES
		('update.follow_attempted', '1.4.0'), ('update.follow_error', 'failed:download'), ('sync.main_version', '1.4.0')`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["settings"] {
		if k, _ := rec["key"].(string); k == UpdateFollowAttemptedSettingsKey || k == UpdateFollowErrorSettingsKey || k == "sync.main_version" {
			t.Fatalf("the main till dumped its per-till %s", k)
		}
	}
	// A pre-fix main till that still sends them: the replica must not apply.
	bundle.Tables["settings"] = append(bundle.Tables["settings"],
		map[string]any{"key": "update.follow_attempted", "value": "1.4.0"},
		map[string]any{"key": "update.follow_error", "value": "failed:download"})
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var n int
	_ = replica.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'update.follow_%'`).Scan(&n)
	if n != 0 {
		t.Fatal("the main till's follow bookkeeping synced onto the replica")
	}
}

// ut-docs#5071: the backup-copy reminder is about THIS till's disk; the
// admin sync must never carry the main till's "last copied" to a replica.
func TestPerTillSettingsCoverBackupCopyReminder(t *testing.T) {
	for _, k := range []string{BackupCopiedAtSettingsKey, BackupCopySinceSettingsKey} {
		if !perTillSetting(k) {
			t.Errorf("%s is not per-till", k)
		}
	}
}

// ut-docs#5071: a restore drops the backup-copy reminder (an old backup's
// dates would show the chip right after a restore).
func TestRestoreDropsBackupCopyReminder(t *testing.T) {
	for _, k := range []string{BackupCopiedAtSettingsKey, BackupCopySinceSettingsKey} {
		if !slices.Contains(db.RestoreDropKeys, k) {
			t.Errorf("%s is not in db.RestoreDropKeys", k)
		}
	}
}

// ut-docs#6538 phase 2: whether THIS till takes phone readers, and which
// relayed phone THIS till used last, are the till's own. An admin dump never
// carries them and an admin pull never overwrites them, or one till's picker
// default (and, worse, the phone-pairing switch) would follow another's.
func TestPhoneReaderSettingsAreNeverSynced(t *testing.T) {
	for _, k := range []string{"card_readers.phone_pairing", "card_readers.relay_last_ref"} {
		if !perTillSetting(k) {
			t.Errorf("%s is not per-till (PerTillSettingPrefixes): the admin sync would carry it", k)
		}
	}
}

// ut-docs#7469: the location address columns travel with the whole-row
// stock_locations sync; no new sync field is needed.
func TestAdminDumpApply_StockLocationAddressTravels(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	mustExec(t, primary, `INSERT INTO stock_locations (id, name, is_active, address_street, address_postcode, address_city) VALUES ('loc-addr', 'Annex', 1, 'High St 1', 'AB1 2CD', 'Leeds')`)
	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var street, postcode, city string
	if err := replica.QueryRow(`SELECT address_street, address_postcode, address_city FROM stock_locations WHERE id = 'loc-addr'`).Scan(&street, &postcode, &city); err != nil {
		t.Fatalf("select: %v", err)
	}
	if street != "High St 1" || postcode != "AB1 2CD" || city != "Leeds" {
		t.Fatalf("address did not sync: %q/%q/%q", street, postcode, city)
	}
}

// Owner 2026-12-13: a photo added on the main till must show on a replica.
// Only the THUMBNAIL rows travel in the admin bundle (the files follow over
// /api/sync/assets); gallery/variant rows stay on the gallery fetcher's own
// path, so a replica's gallery rows survive a pull and are never sent.
func TestAdminDumpApplyRoundTrip_ItemThumbnails(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")

	for _, h := range []*db.DB{primary, replica} {
		mustExec(t, h, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	}
	mustExec(t, primary, `INSERT INTO item_images (id, item_id, role, path, sort_order) VALUES ('img-main', 'itm1', 'thumbnail', '/public/assets/items/itm1.jpg', 0)`)
	mustExec(t, primary, `INSERT INTO item_images (id, item_id, role, path, sort_order) VALUES ('img-gal', 'itm1', 'gallery', '/public/assets/items/gal.jpg', 2)`)
	// The replica holds its own gallery row (fetched from the cloud) and a
	// placeholder thumbnail it made itself.
	mustExec(t, replica, `INSERT INTO item_images (id, item_id, role, path, sort_order) VALUES ('img-rgal', 'itm1', 'gallery', '/public/assets/items/rgal.jpg', 3)`)
	mustExec(t, replica, `INSERT INTO item_images (id, item_id, role, path, sort_order) VALUES ('img-local', 'itm1', 'thumbnail', '/public/assets/category-icons/coffee.svg', 0)`)

	bundle, err := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if err != nil {
		t.Fatalf("dump: %v", err)
	}
	for _, rec := range bundle.Tables["item_images"] {
		if rec["role"] != "thumbnail" {
			t.Fatalf("only thumbnail rows may travel, got role %v", rec["role"])
		}
	}
	var before int64
	_ = replica.QueryRow(`SELECT generation FROM sell_screen_version WHERE id = 1`).Scan(&before)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var path string
	if err := replica.QueryRow(`SELECT path FROM item_images WHERE item_id='itm1' AND role='thumbnail'`).Scan(&path); err != nil || path != "/public/assets/items/itm1.jpg" {
		t.Fatalf("the main till's photo did not reach the replica: path=%q err=%v", path, err)
	}
	var n int
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_images WHERE id='img-rgal'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the replica's own gallery row must survive a pull (n=%d err=%v)", n, err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_images WHERE id='img-gal'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a gallery row must not travel in the admin bundle (n=%d err=%v)", n, err)
	}
	var after int64
	_ = replica.QueryRow(`SELECT generation FROM sell_screen_version WHERE id = 1`).Scan(&after)
	if after <= before {
		t.Fatalf("the sell-screen tile cache must be invalidated by the pull: %d -> %d", before, after)
	}

	// A photo removed on the main goes from the replica too.
	mustExec(t, primary, `DELETE FROM item_images WHERE id='img-main'`)
	bundle2, _ := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle2)); err != nil {
		t.Fatalf("second apply: %v", err)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_images WHERE role='thumbnail'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a photo removed on the main is still on the replica (n=%d)", n)
	}
	if err := replica.QueryRow(`SELECT COUNT(*) FROM item_images WHERE id='img-rgal'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("gallery row lost on prune (n=%d)", n)
	}
}

func TestSellScreenRepo_BumpGeneration(t *testing.T) {
	d := openMigratedDB(t, "bump.db")
	repo := NewSellScreenRepo(d.DB)
	before, _, _ := repo.SellGeneration(context.Background())
	if err := repo.BumpGeneration(context.Background()); err != nil {
		t.Fatal(err)
	}
	after, _, _ := repo.SellGeneration(context.Background())
	if after != before+1 {
		t.Fatalf("generation %d -> %d, want +1", before, after)
	}
}

// A photo taken on this replica and not yet handed to the main till is
// neither pruned nor replaced by a pull (and does not break the apply on the
// one-thumbnail-per-item unique index).
func TestAdminApply_PendingItemPhotoSurvivesAPull(t *testing.T) {
	ctx := context.Background()
	primary := openMigratedDB(t, "primary.db")
	replica := openReplicaDB(t, "replica.db")
	for _, h := range []*db.DB{primary, replica} {
		mustExec(t, h, `INSERT INTO items (id, name, base_price) VALUES ('itm1', 'Flat White', 320)`)
	}
	mustExec(t, primary, `INSERT INTO item_images (id, item_id, role, path) VALUES ('img-main', 'itm1', 'thumbnail', '/public/assets/items/itm1/old.png')`)
	mustExec(t, replica, `INSERT INTO item_images (id, item_id, role, path) VALUES ('img-new', 'itm1', 'thumbnail', '/public/assets/items/itm1/thumb.png')`)
	if err := NewItemPhotoOutboxRepo(replica.DB).Put(ctx, "itm1", []byte("png"), time.Now()); err != nil {
		t.Fatal(err)
	}
	bundle, _ := NewSyncAdminRepo(primary.DB).DumpAdmin(ctx)
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply: %v", err)
	}
	var path string
	if err := replica.QueryRow(`SELECT path FROM item_images WHERE item_id='itm1' AND role='thumbnail'`).Scan(&path); err != nil || path != "/public/assets/items/itm1/thumb.png" {
		t.Fatalf("the unsent photo was replaced or pruned: path=%q err=%v", path, err)
	}
	// Once the main has it, the main's row wins again.
	if err := NewItemPhotoOutboxRepo(replica.DB).Delete(ctx, "itm1", mustCreatedAt(t, replica)); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSyncAdminRepo(replica.DB).ApplyAdminWithResult(ctx, wireTrip(t, bundle)); err != nil {
		t.Fatalf("apply 2: %v", err)
	}
	if err := replica.QueryRow(`SELECT path FROM item_images WHERE item_id='itm1' AND role='thumbnail'`).Scan(&path); err != nil || path != "/public/assets/items/itm1/old.png" {
		t.Fatalf("main's photo did not win after delivery: path=%q err=%v", path, err)
	}
}

func mustCreatedAt(t *testing.T, h *db.DB) string {
	t.Helper()
	var s string
	if err := h.QueryRow(`SELECT created_at FROM item_photo_outbox WHERE item_id='itm1'`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}
