package db

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/paths"
	"github.com/universaltill/universal-till/internal/secrets"
)

// A replica restores the primary's snapshot (which carries the primary's
// marketplace device id + "registered" marker). Applying the replica identity
// must overwrite the device id with this replica's own and clear the marker,
// so the till re-registers itself as a distinct device under the shared store.
func TestApplyReplicaIdentityReissuesDeviceID(t *testing.T) {
	// Applying the identity now also runs secrets.ClearLocalKeyFile(),
	// which touches paths.Data(...) — sandbox it so a passing test can
	// never be quietly reaching outside its own temp dir (ut-docs#1745
	// review finding).
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	// Simulate the inherited-from-primary settings the snapshot brought.
	for k, v := range map[string]string{
		"marketplace.device_id":         "till-primary",
		"marketplace.device_registered": "till-primary",
		"marketplace.store_id":          "store-shared",
		"marketplace.token":             "shared-token",
	} {
		if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane", DeviceID: "till-replica-xyz",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	applied, err := ApplyReplicaIdentity(d.DB, path)
	if err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	get := func(key string) string {
		var v string
		_ = d.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
		return v
	}
	if got := get("marketplace.device_id"); got != "till-replica-xyz" {
		t.Fatalf("device_id = %q, want the replica's own till-replica-xyz", got)
	}
	if got := get("marketplace.device_registered"); got != "" {
		t.Fatalf("device_registered = %q, want cleared so it re-registers", got)
	}
	// The shared store identity (which store the shop is) survives.
	if got := get("marketplace.store_id"); got != "store-shared" {
		t.Fatalf("store_id = %q, want the shared store-shared", got)
	}
	// ut-docs#2730 (reverses the earlier "keep the shared token" rule): the
	// main till's cloud credential never lives on a replica — defence at the
	// sink for a snapshot from a pre-fix main till that still carried it.
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'marketplace.token'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the main till's store token survived the join (rows=%d err=%v)", n, err)
	}
	// The fresh device id is recorded as minted for THIS till, so the
	// enrolment repair (internal/enroll) doesn't re-mint it at first boot.
	if got := get("marketplace.device_till_id"); got != "till-2" {
		t.Fatalf("device_till_id = %q, want till-2", got)
	}
}

// ut-docs#894: enrolment auto-provisions a register for the joining till on
// the primary, and the enroll response hands its id back. Applying the
// replica identity must pin sync.till_register_id to THAT register —
// overwriting the primary's own value the snapshot carried — so the replica
// resolves to its freshly-provisioned register instead of hitting
// ErrRegisterIdentityAmbiguous (2+ active registers, nothing persisted).
func TestApplyReplicaIdentitySetsProvisionedRegisterID(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	// The snapshot brought the PRIMARY's register identity.
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`,
		"sync.till_register_id", "regA-primarys-own"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane", RegisterID: "regB-provisioned",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	applied, err := ApplyReplicaIdentity(d.DB, path)
	if err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var v string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.till_register_id'`).Scan(&v); err != nil {
		t.Fatalf("expected sync.till_register_id set, got scan err: %v", err)
	}
	if v != "regB-provisioned" {
		t.Fatalf("sync.till_register_id = %q, want the auto-provisioned regB-provisioned", v)
	}
}

// The snapshot restore also carries the primary's OWN register identity
// (sync.till_register_id, ut-docs#268 — which register a Pfandrückgabe
// payout resolves against) baked into its settings row. When the primary
// sent no register id (an older primary, pre ut-docs#894), applying the
// replica identity must clear it, so this till re-resolves its own
// register (via pos.ResolveTillRegisterID) instead of starting life
// already believing it's the primary's register — which would misroute
// this replica's very first payout onto the wrong drawer (independent
// review finding, ut-docs#268 round 2).
func TestApplyReplicaIdentityClearsTillRegisterID(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`,
		"sync.till_register_id", "regA-primarys-own"); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	applied, err := ApplyReplicaIdentity(d.DB, path)
	if err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var v string
	scanErr := d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.till_register_id'`).Scan(&v)
	if scanErr == nil {
		t.Fatalf("expected sync.till_register_id cleared on join, still %q", v)
	}
}

// ut-docs#1745: a till that was standalone (and so already generated its own
// internal/secrets.KeyStore file, e.g. from configuring a Stripe key before
// ever joining a shop) must not keep using that key after joining — applying
// the replica identity has to clear the local key file too, so the next
// Load fetches the shop's own key from the primary (GET
// /api/sync/secrets-key) instead of silently re-sealing/reading everything
// under the wrong, till-local key.
func TestApplyReplicaIdentityClearsLocalSecretsKey(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	// Simulate this till's pre-join standalone life: it already minted and
	// persisted its own key.
	ks := secrets.NewKeyStore(nil)
	if _, err := ks.Load(t.Context()); err != nil {
		t.Fatalf("seed a standalone key: %v", err)
	}
	if !ks.Exists() {
		t.Fatal("test setup: standalone key file must exist before join")
	}
	// Pin the path itself under this test's own temp dir: if paths.Init
	// above ever regressed, this test would otherwise silently operate on
	// (and delete) a real cwd-relative key file while still passing.
	if dir := paths.DataDir(); !strings.HasPrefix(ks.Path(), dir) {
		t.Fatalf("test setup: key path %q is not under the test data dir %q", ks.Path(), dir)
	}

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	applied, err := ApplyReplicaIdentity(d.DB, path)
	if err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	if ks.Exists() {
		t.Fatal("standalone-generated secrets key must be cleared on replica join")
	}
	if _, err := os.Stat(ks.Path()); !os.IsNotExist(err) {
		t.Fatalf("stat key path after join: %v, want not-exist", err)
	}
}

// A till joining for the first time never had a standalone key — applying
// the identity must not error just because there is nothing to clear.
func TestApplyReplicaIdentitySucceedsWithNoLocalSecretsKey(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	if secrets.NewKeyStore(nil).Exists() {
		t.Fatal("test setup: no standalone key should exist yet")
	}

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
}

// Independent-review finding (ut-docs#1745): on a long-lived process that
// can run ApplyReplicaIdentity a second time without a real process
// restart (Android's in-process app.Run reuse, mobile/mobile.go), a
// secrets.KeyStore registered by an EARLIER run may already hold the stale
// standalone key cached in memory — KeyStore.Load never re-stats the file
// once cached, so deleting the file on disk alone would not stop that
// already-registered store from keeping serving it. Applying the identity
// must also invalidate whatever store is currently registered, so nothing
// can read a cached stale key in the window before the fresh KeyStore for
// THIS run is registered later in startup (internal/app.Run).
func TestApplyReplicaIdentityInvalidatesRegisteredKeyStore(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	prev := secrets.Default()
	t.Cleanup(func() { secrets.SetDefault(prev) })

	// A previous run's store, already holding a cached key in memory —
	// deliberately NOT at the canonical paths.Data(...) location, to prove
	// the invalidation isn't just "did the file at that path disappear".
	stale := secrets.NewKeyStoreAt(filepath.Join(t.TempDir(), "stale-key.bin"), nil)
	if _, err := stale.Load(t.Context()); err != nil {
		t.Fatalf("seed stale store: %v", err)
	}
	secrets.SetDefault(stale)

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	if secrets.Default() != nil {
		t.Fatal("a previously-registered KeyStore must be invalidated on replica join, not left serving a cached stale key")
	}
}

// ADR-0119 §1 (ut-docs#2859): the join snapshot copies the primary's
// settings rows verbatim, including its display.effects_* rows — its
// explicit effects level and its host detection. Applying the replica
// identity drops them all, so the new till starts at auto and detects its
// own hardware at its next boot; other display.* rows are left alone.
func TestApplyReplicaIdentityClearsInheritedEffectsLevel(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	for k, v := range map[string]string{
		"display.effects_level":       "full",
		"display.effects_detected":    "full",
		"display.effects_reason":      "cores=16,ram=32g",
		"display.effects_fingerprint": "c16|r32|-|linux/amd64",
		"display.ui_scale":            "1.2",
		// '_' is a LIKE wildcard: a key that only matches "display.effects%"
		// through it must survive.
		"display.effectsXlevel": "keep",
	} {
		if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE substr(key, 1, 16) = 'display.effects_'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the main till's display.effects_* rows survived the join (rows=%d err=%v)", n, err)
	}
	for _, k := range []string{"display.ui_scale", "display.effectsXlevel"} {
		var v string
		if err := d.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil {
			t.Fatalf("%s was deleted too (err=%v) — only display.effects_* may go", k, err)
		}
	}
}

// ut-docs#2950: diagnostics.* and cloudsync.* are per-till, so an admin pull
// no longer overwrites them — but the join snapshot is a whole-DB copy and
// still carries the main till's rows. Joined while the main till had an
// ADR-0092 support session open, the new till would boot believing that
// session is its own and keep capturing until someone stopped it there.
// install.* is left alone: it is this machine's provisioning marker and a
// cleared marker would re-run provisioning over the owner's window mode.
func TestApplyReplicaIdentityClearsInheritedTillLocalState(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	for k, v := range map[string]string{
		"diagnostics.active":                        "true",
		"diagnostics.session_id":                    "main-session",
		"cloudsync.snapshot_hash":                   "abc",
		"cloudsync.order_tracking_hash":             "def",
		"install.desktop_kiosk_overlay_provisioned": "2026-09-01T00:00:00Z",
		"store.name":                                "Shop",
	} {
		if _, err := d.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}

	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE substr(key, 1, 12) = 'diagnostics.' OR substr(key, 1, 10) = 'cloudsync.'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the main till's diagnostics.*/cloudsync.* rows survived the join (rows=%d err=%v)", n, err)
	}
	for _, k := range []string{"install.desktop_kiosk_overlay_provisioned", "store.name"} {
		var v string
		if err := d.QueryRow(`SELECT value FROM settings WHERE key = ?`, k).Scan(&v); err != nil {
			t.Fatalf("%s was deleted too (err=%v)", k, err)
		}
	}
}

// ut-docs#3307 (review finding): defence at the sink, like the device id and
// store token above — a snapshot from a main till that was itself once
// joined carries that till's kept cloud id (till_identity.cloud_id). The
// joiner must never inherit it: discovery.ReportedTillID would report the
// main till's own id whenever this till's sync.till_id is blank, and the
// cloud would retire or flag the main till's device row.
func TestApplyReplicaIdentityClearsInheritedCloudID(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('till_identity.cloud_id', 'main-kept-id')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane", DeviceID: "till-replica-xyz",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'till_identity.cloud_id'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the main till's kept cloud id survived the join (rows=%d err=%v)", n, err)
	}
	var tid string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.till_id'`).Scan(&tid); err != nil || tid != "till-2" {
		t.Fatalf("sync.till_id = %q (err %v), want till-2", tid, err)
	}
}

// ut-docs#3562: the join snapshot carries the primary's own no_sale_events
// (till_id empty, so they look local). Applying the replica identity must
// start the no-sale journal cursor at the join — like sync.push_cursor for
// sales — or the replica pushes the primary's opens back under its own
// till id, re-inserting any the primary has since archived.
func TestApplyReplicaIdentityStartsNoSalePushCursorAtJoin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	inherited := "2026-01-02T03:04:05Z"
	if _, err := d.Exec(`INSERT INTO no_sale_events (id, created_at) VALUES ('primary-open', ?)`, inherited); err != nil {
		t.Fatalf("seed inherited open: %v", err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var cursor string
	_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.no_sale_push_cursor'`).Scan(&cursor)
	at, id, ok := strings.Cut(cursor, "|")
	if !ok || id != "" || at <= inherited {
		t.Fatalf("sync.no_sale_push_cursor = %q, want \"<join time>|\" after the inherited open %s", cursor, inherited)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM no_sale_events
WHERE (till_id IS NULL OR till_id = '') AND (created_at > ? OR (created_at = ? AND id > ?))`, at, at, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("inherited opens past the join cursor = %d (err %v), want 0", n, err)
	}
}

// ut-docs#4091: the main till's LAN TLS pin learned at pairing becomes the
// per-till sync.primary_cert_pin; a join that learned none (plain HTTP, or a
// paste-a-code join) clears whatever pin an earlier main till left behind.
func TestApplyReplicaIdentityWritesPrimaryCertPin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	get := func() string {
		var v string
		_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.primary_cert_pin'`).Scan(&v)
		return v
	}
	for _, pin := range []string{"ab12cd", ""} {
		if err := StageReplicaIdentity(path, ReplicaIdentity{
			PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
			ReceiptPrefix: "T2-", TillName: "Back lane", DeviceID: "till-replica-xyz",
			PrimaryCertPin: pin,
		}); err != nil {
			t.Fatalf("stage: %v", err)
		}
		if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
			t.Fatalf("apply: applied=%v err=%v", applied, err)
		}
		if got := get(); got != pin {
			t.Fatalf("sync.primary_cert_pin = %q, want %q", got, pin)
		}
	}
}

// ut-docs#4409: a next pin announced by an earlier main till (a key
// rotation in progress) must not survive a (re-)pairing: it is cleared
// with every join, whatever pin the join learned.
func TestApplyReplicaIdentityClearsPrimaryCertNextPin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.primary_cert_next_pin', 'ffff')`); err != nil {
		t.Fatal(err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b",
		ReceiptPrefix: "T2-", TillName: "Back lane", PrimaryCertPin: "ab12cd",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	var v string
	_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.primary_cert_next_pin'`).Scan(&v)
	if v != "" {
		t.Fatalf("sync.primary_cert_next_pin = %q after pairing, want it cleared", v)
	}
}

// ut-docs#4560: withdrawing a staged join removes both the restore and the
// identity, and is a no-op when nothing (or only one of them) is staged.
func TestUnstageJoinRemovesRestoreAndIdentity(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "till.db")
	if err := StageRestoreFromReader(dbPath, strings.NewReader("snapshot")); err != nil {
		t.Fatal(err)
	}
	if err := StageReplicaIdentity(dbPath, ReplicaIdentity{PrimaryURL: "http://main:8080", TillID: "t2"}); err != nil {
		t.Fatal(err)
	}
	if err := UnstageJoin(dbPath); err != nil {
		t.Fatalf("unstage: %v", err)
	}
	if PendingRestore(dbPath) {
		t.Error("the staged restore must be gone")
	}
	if _, err := os.Stat(ReplicaIdentityPath(dbPath)); !os.IsNotExist(err) {
		t.Errorf("the staged identity must be gone (stat err %v)", err)
	}
	if err := UnstageJoin(dbPath); err != nil {
		t.Errorf("nothing staged must not be an error: %v", err)
	}
}

// A removal that fails is reported, and does not stop the other removal:
// the identity goes even when the restore can't (a half-joined till —
// identity without restore — is the worse state).
func TestUnstageJoinTriesBothAndReportsFailure(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "till.db")
	if err := StageReplicaIdentity(dbPath, ReplicaIdentity{TillID: "t2"}); err != nil {
		t.Fatal(err)
	}
	// A non-empty directory where the restore file goes: os.Remove fails.
	blocker := filepath.Join(dir, restorePendingName)
	if err := os.MkdirAll(filepath.Join(blocker, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := UnstageJoin(dbPath); err == nil {
		t.Fatal("expected the failed restore removal to be reported")
	}
	if _, err := os.Stat(ReplicaIdentityPath(dbPath)); !os.IsNotExist(err) {
		t.Errorf("the identity must still be removed (stat err %v)", err)
	}
}

// ut-docs#4711: same for the primary's cleared baskets — they came in the
// snapshot with an empty till_id and must not be journaled back as this
// replica's own.
func TestApplyReplicaIdentityStartsClearedBasketPushCursorAtJoin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()

	inherited := "2026-01-02T03:04:05Z"
	if _, err := d.Exec(`INSERT INTO cleared_baskets (id, created_at, local_date, line_count, total_minor) VALUES ('primary-clear', ?, '2026-01-02', 1, 100)`, inherited); err != nil {
		t.Fatalf("seed inherited clear: %v", err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}

	var cursor string
	_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.cleared_basket_push_cursor'`).Scan(&cursor)
	at, id, ok := strings.Cut(cursor, "|")
	if !ok || id != "" || at <= inherited {
		t.Fatalf("sync.cleared_basket_push_cursor = %q, want \"<join time>|\" after the inherited clear %s", cursor, inherited)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM cleared_baskets
WHERE (till_id IS NULL OR till_id = '') AND (created_at > ? OR (created_at = ? AND id > ?))`, at, at, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("inherited clears past the join cursor = %d (err %v), want 0", n, err)
	}
}

// ut-docs#5177: a restored copy records sync.restored_since; the snapshot a
// join restores can carry it (a re-join of a copy), and the joined till is no
// longer a restored copy, so applying the identity drops it.
func TestApplyReplicaIdentityClearsRestoredSince(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.restored_since', '2026-10-29T09:00:00Z')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'sync.restored_since'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sync.restored_since survived the join (rows=%d err=%v)", n, err)
	}
}

// ut-docs#5074 M7: same for the primary's day closes — report_archive rows
// came in the snapshot and must never be pushed back as this till's own.
// The cursor is in report_archive.created_at's text form, so a close this
// till makes later the same day still sorts after it.
func TestApplyReplicaIdentityStartsClosePushCursorAtJoin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })
	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	if _, err := d.Exec(`INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('main-z', 'eod', 'p1', '{}', datetime('now', '-1 hour'))`); err != nil {
		t.Fatal(err)
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-"}); err != nil {
		t.Fatal(err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	var cursor string
	_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.close_push_cursor'`).Scan(&cursor)
	at, id, ok := strings.Cut(cursor, "|")
	if !ok || id != "" {
		t.Fatalf("cursor = %q", cursor)
	}
	var inheritedAfter, laterAfter int
	_ = d.QueryRow(`SELECT COUNT(*) FROM report_archive WHERE created_at > ?`, at).Scan(&inheritedAfter)
	_ = d.QueryRow(`SELECT datetime('now', '+1 minute') > ?`, at).Scan(&laterAfter)
	if inheritedAfter != 0 || laterAfter != 1 {
		t.Fatalf("cursor %q: inherited closes after it = %d (want 0); a later close sorts after it = %d (want 1)", at, inheritedAfter, laterAfter)
	}
}

// ut-docs#5068: the main till's restore number floors, jump token and marker
// must not reach a joining replica (its first Z would claim a restore).
func TestApplyReplicaIdentityClearsInheritedRestoreState(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })
	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, k := range []string{"restore.receipt_floor", "restore.receipt_floor_prefix", "restore.z_floor.eod", "restore.marker", "restore.jump_token"} {
		if _, err := d.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES (?, 'x')`, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := StageReplicaIdentity(path, ReplicaIdentity{PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-", TillName: "Back"}); err != nil {
		t.Fatal(err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: %v %v", applied, err)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM settings WHERE substr(key, 1, 8) = 'restore.'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("restore.* rows survived the join: %d %v", n, err)
	}
}

// ut-docs#7596 (R5): every own-looking sale present at join came in the
// snapshot and is marked pushed; a sale completed afterwards is not.
func TestApplyReplicaIdentityMarksSnapshotSalesPushed(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	ins := func(id, status, till string) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, till_id)
VALUES (?, ?, ?, 'sale', 'GBP', 100, 0, 20, 120, '2026-01-02T03:04:05Z', ?)`, id, "R-"+id, status, till); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	ins("snap-done", "completed", "")
	ins("snap-void", "voided", "")
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	ins("after-join", "completed", "")
	var unmarked []string
	rows, err := d.Query(`SELECT id FROM sales s WHERE till_id = '' AND NOT EXISTS (SELECT 1 FROM sales_pushed p WHERE p.sale_id = s.id) ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		_ = rows.Scan(&id)
		unmarked = append(unmarked, id)
	}
	if len(unmarked) != 1 || unmarked[0] != "after-join" {
		t.Fatalf("unmarked own sales = %v, want only [after-join]", unmarked)
	}
	// ut-docs#7598: the snapshot's markers sort before any re-queue point,
	// the no-activity cut minus a day included, so a main-till restore never
	// sends the main till's own history back.
	var requeueable int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sales_pushed WHERE pushed_at >= '1969-12-31T00:00:00Z'`).Scan(&requeueable); err != nil {
		t.Fatal(err)
	}
	if requeueable != 0 {
		t.Fatalf("%d join-snapshot markers a main-till restore would re-queue, want 0", requeueable)
	}
}

// Owner 2026-12-20: the main till's own comp/waste stock movements arrive in
// the join copy; the replica must never journal them back as its own.
func TestApplyReplicaIdentityStartsShrinkageStockPushCursorAtJoin(t *testing.T) {
	paths.Init(t.TempDir())
	t.Cleanup(func() { paths.Init("") })

	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	d, err := Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer d.Close()
	if err := StageReplicaIdentity(path, ReplicaIdentity{
		PrimaryURL: "http://primary.local", TillID: "till-2", Bearer: "b", ReceiptPrefix: "T2-",
	}); err != nil {
		t.Fatalf("stage: %v", err)
	}
	if applied, err := ApplyReplicaIdentity(d.DB, path); err != nil || !applied {
		t.Fatalf("apply: applied=%v err=%v", applied, err)
	}
	var cursor string
	_ = d.QueryRow(`SELECT value FROM settings WHERE key = 'sync.shrinkage_stock_push_cursor'`).Scan(&cursor)
	if at, id, ok := strings.Cut(cursor, "|"); !ok || id != "" || at == "" {
		t.Fatalf("sync.shrinkage_stock_push_cursor = %q, want \"<join time>|\"", cursor)
	}
}
