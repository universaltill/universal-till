package db

import (
	"os"
	"path/filepath"
	"testing"
)

// connectedTill opens a till connected to the cloud, with a cashier, a
// customer, a sale the main till already has and one still to send.
func connectedTill(t *testing.T, path string) *DB {
	t.Helper()
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"marketplace.token": "made-up-credential-a", "marketplace.device_id": "till-a", "marketplace.device_registered": "till-a",
		"marketplace.store_id": "store-a", "marketplace.paired_at": "2026-01-01T00:00:00Z", "till_identity.install_id": "install-a",
	} {
		setSetting(t, d.DB, k, v)
	}
	for _, q := range []string{
		`INSERT INTO users (id, username, display_name, role, pin_hash) VALUES ('u1', 'cash1', 'Cashier One', 'cashier', 'made-up-hash')`,
		`INSERT INTO customers (id, name) VALUES ('c1', 'Made-up Customer')`,
		`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('sent', 'R-1', 100, 100), ('unsent', 'R-2', 200, 200)`,
		`INSERT INTO sales_pushed (sale_id, pushed_at) VALUES ('sent', '2026-01-01T00:00:00Z')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return d
}

func count(t *testing.T, d *DB, q string) int {
	t.Helper()
	var n int
	if err := d.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// checkShopData: sales, customers and PINs came back, and the sale that was
// still to send is still to send.
func checkShopData(t *testing.T, d *DB) {
	t.Helper()
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM users WHERE username = 'cash1' AND pin_hash = 'made-up-hash'`:                                   1,
		`SELECT COUNT(*) FROM customers WHERE id = 'c1' AND name = 'Made-up Customer'`:                                        1,
		`SELECT COUNT(*) FROM sales WHERE id IN ('sent', 'unsent')`:                                                           2,
		`SELECT COUNT(*) FROM sales s WHERE NOT EXISTS (SELECT 1 FROM sales_pushed p WHERE p.sale_id = s.id) AND id='unsent'`: 1,
	} {
		if got := count(t, d, q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
}

// leavingCopy is the backup file as it leaves the till: from this
// version or from another one.
func leavingCopy(t *testing.T, d *DB, path string, cleaned bool) string {
	t.Helper()
	snap, err := Snapshot(d.DB, path)
	if err != nil {
		t.Fatal(err)
	}
	src := snap
	if cleaned {
		out, done, err := ExportCopy(snap)
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		src = out
	}
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "from-usb.db")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// uploadAndRestore is Settings → Backups → upload, restore, restart.
func uploadAndRestore(t *testing.T, path, file string) *DB {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	imp, err := ImportBackupFile(path, f, 1<<30, "")
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := StageRestore(path, imp.Name); err != nil {
		t.Fatal(err)
	}
	if ok, err := ApplyPendingRestore(path); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	return openTest(t, path)
}

func TestBackupThatLeftTheTillRestoresOnTheSameTill(t *testing.T) {
	for name, cleaned := range map[string]bool{"cleaned": true, "old": false} {
		t.Run(name, func(t *testing.T) {
			path := testDBPath(t)
			d := connectedTill(t, path)
			file := leavingCopy(t, d, path, cleaned)
			if _, err := d.Exec(`INSERT INTO sales (id, receipt_no, subtotal, total) VALUES ('later', 'R-3', 300, 300)`); err != nil {
				t.Fatal(err)
			}
			d.Close()
			r := uploadAndRestore(t, path, file)
			checkShopData(t, r)
			if v, _ := getSetting(t, r.DB, "marketplace.token"); v != "made-up-credential-a" {
				t.Errorf("the till lost its own connection: %q", v)
			}
			if v, ok := getSetting(t, r.DB, "till_identity.restored_at"); ok {
				t.Errorf("a till that is still connected asks to be connected: %q", v)
			}
			// The sale made after the backup is in the copy the restore set aside.
			aside, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", preRestorePrefix+"*.db"))
			if len(aside) != 1 {
				t.Fatalf("set-aside copies: %v", aside)
			}
			old := openTest(t, aside[0])
			if count(t, old, `SELECT COUNT(*) FROM sales WHERE id = 'later'`) != 1 {
				t.Error("the later sale is lost")
			}
		})
	}
}

func TestBackupThatLeftTheTillRestoresOnANewMachine(t *testing.T) {
	for name, cleaned := range map[string]bool{"cleaned": true, "old": false} {
		t.Run(name, func(t *testing.T) {
			first := testDBPath(t)
			d := connectedTill(t, first)
			file := leavingCopy(t, d, first, cleaned)
			d.Close()
			path := testDBPath(t)
			fresh := openTest(t, path)
			fresh.Close()
			r := uploadAndRestore(t, path, file)
			checkShopData(t, r)
			for _, k := range []string{"marketplace.token", "marketplace.device_id", "marketplace.device_registered", "till_identity.install_id"} {
				if v, ok := getSetting(t, r.DB, k); ok {
					t.Errorf("%s = %q is the first till's", k, v)
				}
			}
			if v, _ := getSetting(t, r.DB, "till_identity.restored_at"); v == "" {
				t.Error("nothing tells the owner that this till must be connected again")
			}
		})
	}
}

// The current database is damaged and the only backup left is the one on the
// USB stick, put into backups/ by hand.
func TestCleanedBackupOverADamagedDatabaseAsksToConnect(t *testing.T) {
	path := testDBPath(t)
	d := connectedTill(t, path)
	file := leavingCopy(t, d, path, true)
	d.Close()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	const name = "unitill-pos-20260101-000000.db"
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), "backups", name), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("damaged, not a database, long enough to be read as a header"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = os.Remove(path+"-wal"), os.Remove(path+"-shm")
	if err := StageRestore(path, name); err != nil {
		t.Fatal(err)
	}
	if ok, err := ApplyPendingRestore(path); err != nil || !ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	r := openTest(t, path)
	checkShopData(t, r)
	if v, _ := getSetting(t, r.DB, "till_identity.restored_at"); v == "" {
		t.Error("nothing tells the owner that this till must be connected again")
	}
}
