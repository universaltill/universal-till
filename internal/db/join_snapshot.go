// Join snapshot (ut-docs#426): the full-DB copy served to a joining replica
// over GET /api/sync/snapshot must NOT carry other tills' bearer_hash (nor the
// previous one a bearer rotation keeps, ut-docs#5198) — the sync-auth
// secret that must never leave the primary (same rule the D4
// admin-bundle redactCols in internal/data/sync_admin_repo.go enforces on
// every incremental pull). Real disaster-recovery backups (Snapshot) keep
// the real values: restoring one restores the shop's real till roster.
package db

import (
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// RedactedJoinSnapshot produces a throwaway, bearer_hash-redacted COPY of
// the live DB for serving to a joining replica over GET /api/sync/snapshot.
// It never touches the real backup snapshot Snapshot() produces (that one
// stays pristine — it's a real disaster-recovery artifact and appears in
// the settings-page backups list). Caller must call the returned cleanup
// func (defer it) once the copy has been served.
func RedactedJoinSnapshot(db *sql.DB, dbPath string) (string, func(), error) {
	snap, err := Snapshot(db, dbPath)
	if err != nil {
		return "", nil, err
	}
	dir, err := BackupDir(dbPath)
	if err != nil {
		return "", nil, err
	}
	// The name deliberately lacks the "unitill-pos-" backupPrefix, so the
	// copy is invisible to ListBackups()/ValidBackupName() — it is not a
	// backup and must never show up in (or be restored from) the settings
	// page. CreateTemp also keeps two same-second joins from colliding.
	tmp, err := os.CreateTemp(dir, "join-snapshot-*.db")
	if err != nil {
		return "", nil, fmt.Errorf("create join snapshot copy: %w", err)
	}
	copyPath := tmp.Name()
	cleanup := func() {
		_ = os.Remove(copyPath)
		// Defensive: sidecars would only exist if a pragma changed the
		// journal mode on the copy, but removing them is free.
		_ = os.Remove(copyPath + "-wal")
		_ = os.Remove(copyPath + "-shm")
	}
	src, err := os.Open(snap)
	if err != nil {
		tmp.Close()
		cleanup()
		return "", nil, fmt.Errorf("open snapshot for copy: %w", err)
	}
	// Load-bearing for ut-docs#636: a raw byte copy of the whole snapshot
	// file, never a per-table export — a joining replica must inherit
	// retained fiscal data (reset-archive tables) the same way it inherits
	// everything else. Redaction below stays limited to one column on one
	// table plus a fixed, named set of settings rows (TillCloudIdentityPrefixes,
	// ut-docs#2730) for the same reason: anything more selective here risks
	// quietly dropping data a future migration adds.
	_, copyErr := io.Copy(tmp, src)
	src.Close()
	if closeErr := tmp.Close(); copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("copy snapshot: %w", copyErr)
	}

	// Redact on the COPY only, over a dedicated connection — never the
	// original snapshot file, never the live DB. Zero rows is fine (a fresh
	// primary serving its first join): UPDATE simply affects nothing.
	//
	// secure_delete(1) is load-bearing, not defensive: a plain UPDATE only
	// changes what SQL reports — SQLite doesn't zero the bytes a shrunk
	// record frees, so the real bearer_hash strings stay physically present
	// in the file's page slack and are trivially recoverable with
	// strings/grep on the .db file the replica receives, defeating the
	// whole point of this redaction (ut-docs#426 review finding, confirmed
	// empirically: without this pragma, 3/4 seeded hashes survived in the
	// raw bytes despite every row reading back NULL over SQL). Setting it
	// via `_pragma=` in the DSN (not an Exec'd PRAGMA) applies it before
	// this connection's first write, per the same pooled-connection
	// reasoning documented in db.go — an Exec'd PRAGMA only binds the one
	// connection that ran it, which this single-use short-lived handle
	// happens to avoid, but the DSN form is the same guarantee openDB
	// already relies on elsewhere and costs nothing extra here.
	// temp_store(2) keeps this handle inside db.go's temp-dir-free
	// invariant (ut-docs#1239) — its current statements need no temp
	// b-tree, but Android has no writable temp dir to fall back on if
	// that ever changes.
	// escapeSQLiteURIPath (db.go, ut-docs#2030): copyPath inherits the data
	// dir verbatim via BackupDir, so it carries the same '#'/'?'/'%'
	// exposure Open()/OpenReadOnly() had. Unescaped, this isn't just a
	// wrong-file risk — a truncated DSN drops the query string entirely,
	// silently disabling secure_delete(1) above, which is exactly the
	// pragma this whole function exists to guarantee.
	cdb, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=secure_delete(1)&_pragma=temp_store(2)", escapeSQLiteURIPath(copyPath)))
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("open join snapshot copy: %w", err)
	}
	_, execErr := cdb.Exec(`UPDATE tills SET bearer_hash = NULL, bearer_prev_hash = NULL, device_id = NULL`)
	if execErr == nil {
		// ut-docs#2730: nor this till's own cloud identity — above all its
		// store token. The joining replica gets its own device id at
		// ApplyReplicaIdentity and the main till registers it in the cloud
		// (internal/enroll); no credential ever crosses the LAN. The same
		// secure_delete(1) guarantee applies: the token's bytes are zeroed.
		execErr = DeleteTillCloudIdentity(cdb)
	}
	if execErr == nil {
		// ut-docs#6538: nor the identity of this till's paired card readers
		// (bearer hashes, TLS pins) or the reader rows themselves: a reader
		// belongs to the main till it was approved on, never to a joining till.
		for _, q := range []string{
			`DELETE FROM card_reader_credentials`,
			// ut-docs#7098: the register<->device links are the main till's
			// own (ADR-0086); other tills' device ids never cross the LAN.
			`DELETE FROM register_devices`,
			// ut-docs#7596: which sales the main till accepted is per-till bookkeeping.
			`DELETE FROM sales_pushed`,
			`DELETE FROM card_readers WHERE source = 'paired'`,
		} {
			if _, execErr = cdb.Exec(q); execErr != nil {
				break
			}
		}
	}
	if execErr == nil {
		// ut-docs#5074: nor this till's sales-copy bookkeeping. A main till
		// that was once an additional till (promoted) still holds its copy
		// cursor, and every main till holds its change log and the other
		// tills' acknowledgements: inherited, the joining till would believe
		// it had copied up to that cursor and, if promoted later, serve
		// another till's acks. The copied rows themselves stay (they are
		// data, upserted by the joiner's first state re-sync). Empty tables
		// while the copy has never been on.
		execErr = resetSalesMirrorBookkeeping(cdb)
	}
	if execErr == nil {
		// ut-docs#8123, ADR-0254 §12: the main till's settings history is its
		// own; a joining till starts with none.
		_, execErr = cdb.Exec(`DELETE FROM setting_change_log`)
	}
	if execErr == nil {
		// ut-docs#5068: the main till's restore number floors, jump token and
		// marker are its own sequences' state, not the replica's.
		execErr = deleteSettingsPrefixes(cdb, []string{"restore."})
	}
	if execErr == nil {
		// ut-docs#7598, ADR-0239: the joiner has this snapshot's data, so it
		// has already seen the main till's journal epoch.
		execErr = carryJournalEpochAsSeen(cdb)
	}
	if execErr == nil {
		// ut-docs#6347: nor the main till's look (theme and its seeded marker).
		execErr = DeletePerTillLook(cdb)
	}
	if closeErr := cdb.Close(); execErr == nil {
		execErr = closeErr
	}
	if execErr != nil {
		cleanup()
		return "", nil, fmt.Errorf("redact tills in join snapshot: %w", execErr)
	}
	return copyPath, cleanup, nil
}

// carryJournalEpochAsSeen turns the main till's journal epoch into the
// joiner's seen epoch (data.SeenJournalEpochKey) and drops the main till's own
// epoch, cut and flag (data.JournalEpoch* keys, spelled out: this package
// cannot import data). The main till's own seen epoch, from its days as an
// additional till, goes too. Without this, a till joining soon after a main
// restore would take the snapshot's join-time sales markers for a re-send.
func carryJournalEpochAsSeen(cdb *sql.DB) error {
	if _, err := cdb.Exec(`DELETE FROM settings WHERE key = 'sync.seen_journal_epoch'`); err != nil {
		return fmt.Errorf("clear seen journal epoch: %w", err)
	}
	if _, err := cdb.Exec(`INSERT INTO settings (key, value) SELECT 'sync.seen_journal_epoch', value FROM settings WHERE key = 'sync.journal_epoch' AND TRIM(value) <> ''`); err != nil {
		return fmt.Errorf("carry journal epoch as seen: %w", err)
	}
	return deleteSettingsPrefixes(cdb, []string{"sync.journal_epoch"})
}

// TillCloudIdentityPrefixes are the settings that make up ONE till's cloud
// identity: its device id and registration markers (marketplace.device_*),
// its cloud credential (marketplace.token*), when it enrolled, and the id
// the cloud knows its device row by once promoted back to main
// (till_identity.cloud_id, data.TillIdentityCloudIDSettingsKey, ut-docs#3307).
// They never leave a till over the LAN — not in the join snapshot
// (RedactedJoinSnapshot) and not in the admin bundle
// (data.PerTillSettingPrefixes, which covers these;
// TestPerTillSettingsCoverTillCloudIdentity) — ut-docs#2730. The store-level
// marketplace keys (store_id, merchant_id, …) still travel.
//
// till_identity.* also covers till_identity.device_info_id
// (data.DeviceInfoIDSettingsKey, ADR-0140, ut-docs#3862), the stable id
// device_id_get hands a plugin: copied to a joining replica, two tills would
// report the same device id.
//
// marketplace.terms_* (ut-docs#4720) is the cloud-terms acceptance the
// operator gave on THIS till; a joining replica must accept for itself.
//
// cloudsync.unpaid_checkin.* (ut-docs#3673, ADR-0148 amendment §2) is the
// version and date of this till's last answered unpaid check-in: what the
// cloud last saw of this device. Copied to a joining replica, the main
// till's markers would cancel the replica's own first-run check-in.
var TillCloudIdentityPrefixes = []string{"marketplace.device_", "marketplace.token", "marketplace.endpoint", "marketplace.enrolled_at", "marketplace.paired_at", "marketplace.terms_", "till_identity.", "cloudsync.unpaid_checkin."}

// DeleteTillCloudIdentity removes every TillCloudIdentityPrefixes row from
// the settings table behind exec: the join-snapshot copy served to a joining
// replica and, as defence at the sink, the replica's restored DB
// (ApplyReplicaIdentity). A prefix match via substr, not LIKE: '_' in
// "device_" is a LIKE wildcard.
func DeleteTillCloudIdentity(exec interface {
	Exec(query string, args ...any) (sql.Result, error)
}) error {
	return deleteSettingsPrefixes(exec, TillCloudIdentityPrefixes)
}

// PerTillLookKeys are this till's own look: its UI theme (ut-docs#2783, never
// synced) and the marker that a template seeded it (shoptemplate.ThemeSeededKey,
// pinned by TestPerTillLookKeysMatchShopTemplate). A joining till must not
// inherit the main till's, so its own template seed sees an unset theme
// (ut-docs#6347): dropped from the join snapshot copy and, as defence at the
// sink, from the replica's restored DB (ApplyReplicaIdentity). Exact keys.
var PerTillLookKeys = []string{"theme", "template.theme_seeded"}

// DeletePerTillLook removes the PerTillLookKeys rows behind exec.
func DeletePerTillLook(exec interface {
	Exec(query string, args ...any) (sql.Result, error)
}) error {
	for _, k := range PerTillLookKeys {
		if _, err := exec.Exec(`DELETE FROM settings WHERE key = ?`, k); err != nil {
			return fmt.Errorf("delete %s setting: %w", k, err)
		}
	}
	return nil
}

// deleteSettingsPrefixes removes every settings row whose key starts with
// one of prefixes. A prefix match via substr, not LIKE: '_' in "device_" is
// a LIKE wildcard.
func deleteSettingsPrefixes(exec interface {
	Exec(query string, args ...any) (sql.Result, error)
}, prefixes []string) error {
	for _, p := range prefixes {
		if _, err := exec.Exec(`DELETE FROM settings WHERE substr(key, 1, length(?)) = ?`, p, p); err != nil {
			return fmt.Errorf("delete %s* settings: %w", p, err)
		}
	}
	return nil
}

// joinSnapshotOrphanAge is how long a join-snapshot-*.db file may sit in the
// backup directory before SweepOrphanedJoinSnapshots treats it as orphaned by
// a crash between os.CreateTemp and cleanup() running in RedactedJoinSnapshot,
// rather than one still being served to a joining replica mid-request (which
// should complete in well under a second) — ut-docs#436.
const joinSnapshotOrphanAge = 5 * time.Minute

// SweepOrphanedJoinSnapshots removes join-snapshot-*.db files (and their
// -wal/-shm sidecars) left behind in the backup directory by a
// RedactedJoinSnapshot call whose cleanup() never ran, older than
// joinSnapshotOrphanAge. It never touches real backup snapshots
// (unitill-pos-*.db, backupPrefix) — a disjoint file namespace, matched by
// ListBackups/PruneBackups/ValidBackupName, never by this function. Intended
// to run once at startup, before the DB is opened (join-snapshot copies don't
// need a live connection to remove). Per-file removal errors are swallowed —
// same best-effort spirit as RedactedJoinSnapshot's own cleanup() — so one
// unremovable file can't stop the sweep or fail startup; only a failure to
// list the backup directory itself is returned. Returns the number of
// join-snapshot files removed.
func SweepOrphanedJoinSnapshots(dbPath string) (int, error) {
	dir, err := BackupDir(dbPath)
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("read backup dir: %w", err)
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		jm, _ := filepath.Match("join-snapshot-*.db", name)
		wm, _ := filepath.Match(snapshotWIPPrefix+"*.db", name) // a backup copy whose notes were never blanked (crash)
		if !jm && !wm {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < joinSnapshotOrphanAge {
			continue
		}
		path := filepath.Join(dir, name)
		// Sidecar removal errors stay swallowed (they're only ever present if
		// a pragma changed the copy's journal mode, same as cleanup() above),
		// but the primary .db removal must actually succeed before counting
		// this file as swept — otherwise a permission error/read-only volume
		// would still report a false "removed" count via the caller's log.
		if err := os.Remove(path); err != nil {
			continue
		}
		_ = os.Remove(path + "-wal")
		_ = os.Remove(path + "-shm")
		removed++
	}
	return removed, nil
}

// resetSalesMirrorBookkeeping empties the sales copy's local state and the
// change log on a join-snapshot copy (ut-docs#5074, see RedactedJoinSnapshot).
func resetSalesMirrorBookkeeping(cdb *sql.DB) error {
	for _, q := range []string{
		`DELETE FROM mirror_state`,         // sales-mirror:allow join snapshot never carries a copy cursor
		`DELETE FROM sales_mirror_log`,     // sales-mirror:allow nor the main till's change log
		`DELETE FROM sales_mirror_acks`,    // sales-mirror:allow nor other tills' acknowledgements
		`DELETE FROM mirror_sale_arrivals`, // sales-mirror:allow nor the main till's own-sale arrival times (ut-docs#5777)
	} {
		if _, err := cdb.Exec(q); err != nil {
			return fmt.Errorf("reset sales mirror bookkeeping: %w", err)
		}
	}
	return nil
}
