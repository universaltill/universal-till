package db

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// ut-docs#6988 T2 / #7308: a customer's delivery note never rides in a backup
// file, and every pooled connection of the live database securely deletes.

const backupNote = "ZZ-UNIQUE-ALLERGY-NOTE-7308"

func seedDeliveryNote(t *testing.T, d *DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO channel_orders (id, connection_id, plugin_key, external_order_id, revision, placed_at, created_at, updated_at,
		   order_kind, note, note_present, note_chars) VALUES ('o1','c1','p','e1',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z',
		   'delivery', '` + backupNote + `-order', 1, 30)`,
		`INSERT INTO channel_order_lines (id, order_id, line_id, qty, note) VALUES ('l1','o1','x',1,'` + backupNote + `-line')`,
		`INSERT INTO channel_orders (id, connection_id, plugin_key, external_order_id, revision, placed_at, created_at, updated_at,
		   order_kind) VALUES ('o2','c1','p','e2',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','delivery')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
}

func TestSnapshot_BlanksDeliveryNotesInTheCopyOnly(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	seedDeliveryNote(t, d)
	snap, err := Snapshot(d.DB, path)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snap)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(backupNote)) {
		t.Fatal("the note text is in the backup file's bytes")
	}
	sd := openTest(t, snap)
	var note, by, lnote string
	if err := sd.QueryRow(`SELECT note, note_erased_by FROM channel_orders WHERE id='o1'`).Scan(&note, &by); err != nil {
		t.Fatal(err)
	}
	_ = sd.QueryRow(`SELECT note FROM channel_order_lines WHERE id='l1'`).Scan(&lnote)
	if note != "" || lnote != "" || by != "backup" {
		t.Fatalf("copy: note %q line %q erased_by %q", note, lnote, by)
	}
	var by2 string
	_ = sd.QueryRow(`SELECT note_erased_by FROM channel_orders WHERE id='o2'`).Scan(&by2)
	if by2 != "" {
		t.Fatalf("an order with no note was marked erased: %q", by2)
	}
	// The live database keeps the note (its own clock erases it).
	if err := d.QueryRow(`SELECT note FROM channel_orders WHERE id='o1'`).Scan(&note); err != nil || note == "" {
		t.Fatalf("live note changed: %q %v", note, err)
	}
	// No work-in-progress file is left beside the backups.
	dir, _ := BackupDir(path)
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if m, _ := filepath.Match("snapshot-wip-*", e.Name()); m {
			t.Fatalf("left behind: %s", e.Name())
		}
	}
	// The join snapshot is built from the same copy.
	js, cleanup, err := RedactedJoinSnapshot(d.DB, path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if raw, _ := os.ReadFile(js); bytes.Contains(raw, []byte(backupNote)) {
		t.Fatal("the note text is in the join snapshot")
	}
}

// A backup taken before this release may still hold notes: the restore blanks
// them before the file becomes the live database.
func TestApplyPendingRestore_BlanksNotesOfAnOlderBackup(t *testing.T) {
	path := testDBPath(t)
	d := openTest(t, path)
	seedDeliveryNote(t, d)
	dir, _ := BackupDir(path)
	old := filepath.Join(dir, backupPrefix+"20200101-000000.db")
	if _, err := d.Exec(`VACUUM INTO ?`, old); err != nil { // an old-style copy, notes and all
		t.Fatal(err)
	}
	if err := StageRestore(path, filepath.Base(old)); err != nil {
		t.Fatal(err)
	}
	d.Close()
	if ok, err := ApplyPendingRestore(path); err != nil || !ok {
		t.Fatalf("apply: %v %v", ok, err)
	}
	r := openTest(t, path)
	var note, lnote string
	_ = r.QueryRow(`SELECT note FROM channel_orders WHERE id='o1'`).Scan(&note)
	_ = r.QueryRow(`SELECT note FROM channel_order_lines WHERE id='l1'`).Scan(&lnote)
	if note != "" || lnote != "" {
		t.Fatalf("restored notes: %q %q", note, lnote)
	}
}

func TestOpen_SecureDeleteOnEveryPooledConnection(t *testing.T) {
	d := openTest(t, testDBPath(t))
	d.SetMaxOpenConns(4)
	conns := make([]interface{ Close() error }, 0, 4)
	for i := 0; i < 4; i++ {
		c, err := d.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		var v int
		if err := c.QueryRowContext(t.Context(), `PRAGMA secure_delete`).Scan(&v); err != nil || v != 1 {
			t.Fatalf("connection %d: secure_delete = %d %v", i, v, err)
		}
	}
	for _, c := range conns {
		_ = c.Close()
	}
}
