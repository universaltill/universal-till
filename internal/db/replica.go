// Replica identity rewrite (ADR-0011 D2): joining a shop replaces this
// till's DB with the primary's snapshot (staged restore). The join writes
// an identity file BEFORE the restart; this applies it into the restored
// DB right after Open, so the replica keeps its own sync credentials and
// receipt prefix instead of becoming a byte-clone of the primary.
package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/universaltill/universal-till/internal/fxlevel"
	"github.com/universaltill/universal-till/internal/secrets"
)

const replicaIdentityName = "replica-identity.json"

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

// JoinSnapshotPushedAt is the sales_pushed.pushed_at of the sales a joining
// till received in its snapshot: the main till's own, never pushed by this
// till. It sorts before every real push time, so the re-queue after a
// main-till restore (data.ApplyMainJournalEpoch deletes markers stamped at or
// after cut - 24 h, ut-docs#7598) leaves them alone. Stamped with the join
// time, a till that joined in the day before the backup would send the main
// till's whole history back, ahead of its own new sales.
const JoinSnapshotPushedAt = "0001-01-01T00:00:00Z"

// ReplicaIdentity is written by the join flow next to the DB file.
type ReplicaIdentity struct {
	PrimaryURL    string `json:"primary_url"`
	TillID        string `json:"till_id"`
	Bearer        string `json:"bearer"`
	ReceiptPrefix string `json:"receipt_prefix"`
	TillName      string `json:"till_name"`
	// DeviceID is a fresh marketplace device id for this replica, so the
	// store's fleet lists distinct devices (ADR-0013 two-tier enrolment). The
	// shared store id travels; the primary's device identity and store token
	// do not (ut-docs#2730, TillCloudIdentityPrefixes).
	DeviceID string `json:"device_id"`
	// RegisterID is the register the primary auto-provisioned for this till
	// during enrolment (ut-docs#894). Empty when joining an older primary
	// that doesn't auto-provision.
	RegisterID string `json:"register_id"`
	// TillRole is the role the main till enrolled this till as
	// (ut-docs#2781: additional | satellite), kept as sync.till_role. Empty
	// when joining an older main till: the first admin pull fills it in.
	TillRole string `json:"till_role,omitempty"`
	// PrimaryCertPin is the main till's LAN TLS pin the joining till saw at
	// pairing, kept as sync.primary_cert_pin (ADR-0114 §7, ut-docs#4091).
	// Empty when the pairing ran over plain HTTP (a main till without TLS,
	// or the paste-a-code join): the replica learns it later through the
	// primary-proof handshake.
	PrimaryCertPin string `json:"primary_cert_pin,omitempty"`
}

// ReplicaIdentityPath locates the identity file for a DB path.
func ReplicaIdentityPath(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), replicaIdentityName)
}

// StageReplicaIdentity persists the identity for the post-restart apply.
func StageReplicaIdentity(dbPath string, id ReplicaIdentity) error {
	raw, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return os.WriteFile(ReplicaIdentityPath(dbPath), raw, 0o600)
}

// StageRestoreFromReader stages a downloaded snapshot as the pending
// restore (applied by ApplyPendingRestore on next start).
func StageRestoreFromReader(dbPath string, r io.Reader) error {
	clearRestoreRefused(dbPath)
	pending := filepath.Join(filepath.Dir(dbPath), restorePendingName)
	f, err := os.OpenFile(pending, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := io.Copy(f, r); err != nil {
		os.Remove(pending)
		return err
	}
	return nil
}

// UnstageJoin withdraws a join staged by StageRestoreFromReader and
// StageReplicaIdentity, so the next start keeps this till's own DB
// (ut-docs#4560: a sale landed while the join was being staged). A file
// that is already gone is not an error. Both removals are always tried;
// the identity goes first, because an identity left without its restore
// would point this till's own DB at the main till (half-joined), while a
// restore left without its identity is no worse than before #4560.
func UnstageJoin(dbPath string) error {
	var errs []error
	for _, p := range []string{
		ReplicaIdentityPath(dbPath),
		filepath.Join(filepath.Dir(dbPath), restorePendingName),
	} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ApplyReplicaIdentity runs after Open when an identity file exists:
// writes the sync settings, clears sessions (the snapshot carries the
// primary's), and removes the file. Returns whether it applied.
func ApplyReplicaIdentity(sqlDB *sql.DB, dbPath string) (bool, error) {
	path := ReplicaIdentityPath(dbPath)
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var id ReplicaIdentity
	if err := json.Unmarshal(raw, &id); err != nil {
		return false, fmt.Errorf("parse replica identity: %w", err)
	}
	set := func(key, val string) error {
		_, err := sqlDB.Exec(`
INSERT INTO settings (key, value) VALUES (?, ?)
ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, val)
		return err
	}
	for k, v := range map[string]string{
		"sync.primary_url":    id.PrimaryURL,
		"sync.till_id":        id.TillID,
		"sync.bearer":         id.Bearer,
		"sync.receipt_prefix": id.ReceiptPrefix,
		"sync.till_name":      id.TillName,
		// Always written, empty too: a till re-joining a main till must
		// not keep trusting the previous main till's pin.
		"sync.primary_cert_pin": id.PrimaryCertPin,
		// A next pin (key rotation, ut-docs#4409) belongs to the pin it
		// was announced under: never carried across a pairing.
		"sync.primary_cert_next_pin": "",
	} {
		if err := set(k, v); err != nil {
			return false, fmt.Errorf("apply identity %s: %w", k, err)
		}
	}
	// The stored offline order-number till number (data.OrderNoTillNoKey,
	// ut-docs#8210) was granted by the previous main till: another shop's
	// main may have given the same number to a different till.
	// The mark of a former main till (handover.SettingWasMain) speaks of the
	// sales this copy has just replaced.
	if _, err := sqlDB.Exec(`DELETE FROM settings WHERE key IN ('sync.order_no_till_no', 'sync.was_main_device_id')`); err != nil {
		return false, fmt.Errorf("apply identity: clear order till no: %w", err)
	}
	if id.TillRole != "" {
		if err := set("sync.till_role", id.TillRole); err != nil {
			return false, fmt.Errorf("apply identity sync.till_role: %w", err)
		}
	}
	// This till may already have minted its own plugin-settings secrets key
	// (internal/secrets.KeyStore) from a standalone life before joining —
	// that file lives outside the DB, so the snapshot restore above didn't
	// touch it. Clear it now so the next Load fetches the shop's own key
	// from the primary instead of continuing to use the stale standalone
	// one (ut-docs#1745).
	if err := secrets.ClearLocalKeyFile(); err != nil {
		return false, fmt.Errorf("apply identity: %w", err)
	}
	// Deleting the file is not enough on its own: a long-lived process that
	// can reach ApplyReplicaIdentity a second time without a real restart
	// (Android's in-process app.Run reuse, mobile/mobile.go) may already
	// have a secrets.KeyStore registered from the earlier run, still
	// serving the stale key from its in-memory cache — KeyStore.Load never
	// re-stats the file once cached. Invalidate whatever is registered so
	// nothing can read a cached stale key before the fresh KeyStore for
	// THIS run is registered later in startup (internal/app.Run) —
	// independent-review finding, ut-docs#1745.
	secrets.SetDefault(nil)
	// Give this replica its own marketplace device id (the snapshot may have
	// carried the primary's), so it registers as a distinct device under the
	// shared store. ut-docs#2730: drop ALL of the primary's cloud identity
	// first — above all its store token — in case a pre-fix primary's
	// snapshot still carried it (a current primary strips it at source,
	// RedactedJoinSnapshot). The main till registers this replica's device
	// in the cloud (internal/enroll); no credential crosses the LAN.
	if err := DeleteTillCloudIdentity(sqlDB); err != nil {
		return false, fmt.Errorf("clear inherited cloud identity: %w", err)
	}
	// ut-docs#6347: the theme is per till and never synced (ut-docs#2783); the
	// snapshot's copy is the main till's look. Drop it and its seeded marker so
	// this till's own template seed runs on an unset theme.
	if err := DeletePerTillLook(sqlDB); err != nil {
		return false, fmt.Errorf("clear inherited theme: %w", err)
	}
	if id.DeviceID != "" {
		if err := set("marketplace.device_id", id.DeviceID); err != nil {
			return false, fmt.Errorf("apply identity device: %w", err)
		}
		// Recorded as minted for THIS till, so the enrolment repair
		// (internal/enroll.repairCopiedIdentity) keeps it.
		if err := set("marketplace.device_till_id", id.TillID); err != nil {
			return false, fmt.Errorf("apply identity device till: %w", err)
		}
	}
	// Sales before the join came in the snapshot — push only what THIS
	// till sells from now on.
	// sync.push_cursor is now only the high-water mark (ut-docs#7596); the
	// queue is "no sales_pushed marker", so mark every own-looking sale
	// present at join: it came in the snapshot, never push it back (R5).
	if err := set("sync.push_cursor", nowUTC()); err != nil {
		return false, fmt.Errorf("apply identity cursor: %w", err)
	}
	// ut-docs#7598 (ADR-0239): stamped JoinSnapshotPushedAt, not the join
	// time, so a later main-till restore never queues the snapshot's sales.
	if _, err := sqlDB.Exec(`INSERT OR IGNORE INTO sales_pushed (sale_id, pushed_at) SELECT id, ? FROM sales WHERE till_id = ''`, JoinSnapshotPushedAt); err != nil {
		return false, fmt.Errorf("apply identity sales marker: %w", err)
	}
	// Same for the primary's no-sale drawer opens (ut-docs#3562): they came
	// in the snapshot with an empty till_id, so without this the replica
	// would journal them back to the primary as its own. The cursor is
	// "<created_at>|<id>" (pages.parseNoSalePushCursor); an empty id sorts
	// before every real one at the join instant.
	if err := set("sync.no_sale_push_cursor", nowUTC()+"|"); err != nil {
		return false, fmt.Errorf("apply identity no-sale cursor: %w", err)
	}
	// And for the primary's cleared baskets (ut-docs#4711), same reasoning.
	if err := set("sync.cleared_basket_push_cursor", nowUTC()+"|"); err != nil {
		return false, fmt.Errorf("apply identity cleared-basket cursor: %w", err)
	}
	// And for the primary's own comp/waste stock movements (owner
	// 2026-12-20): they came in the copy; only this till's removals from
	// now on travel to the main till.
	if err := set("sync.shrinkage_stock_push_cursor", nowUTC()+"|"); err != nil {
		return false, fmt.Errorf("apply identity shrinkage stock cursor: %w", err)
	}
	// And for the primary's day closes in report_archive (ut-docs#5074 M7):
	// only this till's own closes from now on go to the main till for the
	// sales copy. (The main till also refuses any close id it holds itself.)
	// In report_archive.created_at's own text form ("YYYY-MM-DD HH:MM:SS",
	// UTC), so the string comparison orders it correctly against them.
	if err := set("sync.close_push_cursor", time.Now().UTC().Format("2006-01-02 15:04:05")+"|"); err != nil {
		return false, fmt.Errorf("apply identity close cursor: %w", err)
	}
	// The snapshot carried the primary's own register identity
	// (sync.till_register_id, ut-docs#268) baked into its settings row —
	// this replica must NOT start life believing it's the primary's
	// register, which would misroute its first Pfandrückgabe payout onto
	// the wrong drawer before a manager ever gets a chance to set it
	// explicitly (independent review finding, ut-docs#268 round 2). The key
	// already carries the "sync." prefix that keeps ordinary admin-sync
	// pulls from re-clobbering it (PerTillSettingPrefixes) — this join-time
	// rewrite is the other half: the ONE path that legitimately inherits a
	// whole settings row via snapshot restore rather than an admin-bundle
	// apply. Two cases (ut-docs#894):
	//   - The primary auto-provisioned a register for this till during
	//     enrolment and sent its id: pin the setting to it, so this till
	//     resolves to its OWN register instead of tripping
	//     pos.ErrRegisterIdentityAmbiguous now that 2+ registers exist.
	//   - Older primary, no id sent: clear the setting so this replica
	//     re-resolves via pos.ResolveTillRegisterID (pre-#894 behaviour).
	if id.RegisterID != "" {
		if err := set("sync.till_register_id", id.RegisterID); err != nil {
			return false, fmt.Errorf("apply till register identity: %w", err)
		}
	} else if _, err := sqlDB.Exec(`DELETE FROM settings WHERE key = 'sync.till_register_id'`); err != nil {
		return false, fmt.Errorf("clear till register identity: %w", err)
	}
	// ADR-0119 §1 (ut-docs#2859): the snapshot carried the primary's
	// visual effects level and its hardware detection. This till starts at
	// auto and detects its own hardware at its next boot. A prefix match
	// via substr, not LIKE: '_' is a LIKE wildcard.
	if _, err := sqlDB.Exec(`DELETE FROM settings WHERE substr(key, 1, length(?)) = ?`,
		fxlevel.SettingsPrefix, fxlevel.SettingsPrefix); err != nil {
		return false, fmt.Errorf("clear inherited effects level: %w", err)
	}
	// ut-docs#2950: the primary's ADR-0092 support session (diagnostics.*)
	// and the hashes of what it last pushed to the cloud (cloudsync.*) are
	// its own state; admin pulls no longer overwrite them, so drop the
	// snapshot's copy here. install.* stays: it is this machine's
	// provisioning marker, and clearing it would re-run provisioning over
	// the owner's window mode. Prefix match via substr, as above.
	// restore.* (ut-docs#5068) is the main till's backup-restore number
	// floors, jump token and report marker: copied here they would make this
	// till's first Z claim a restore and jump its Z numbers.
	for _, p := range []string{"diagnostics.", "cloudsync.", "restore."} {
		if _, err := sqlDB.Exec(`DELETE FROM settings WHERE substr(key, 1, length(?)) = ?`, p, p); err != nil {
			return false, fmt.Errorf("clear inherited %s* settings: %w", p, err)
		}
	}
	// ut-docs#5177: a joined till is no longer a restored copy; the marker of
	// one (enroll.clearClonedIdentity) must not make a later re-join rewrite
	// the register of entries this till makes as a normal joined till.
	if _, err := sqlDB.Exec(`DELETE FROM settings WHERE key = 'sync.restored_since'`); err != nil {
		return false, fmt.Errorf("clear restored-copy marker: %w", err)
	}
	// The snapshot brought the primary's sessions; they mean nothing here.
	if _, err := sqlDB.Exec(`DELETE FROM sessions`); err != nil {
		return false, fmt.Errorf("clear sessions: %w", err)
	}
	return true, os.Remove(path)
}
