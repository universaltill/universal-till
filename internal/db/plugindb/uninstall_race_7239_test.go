package plugindb

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// ut-docs#7239: a db call racing uninstall must not recreate an empty
// plugin-data/<id>/, which would block the reinstall's Restore (ErrExists)
// and hide the kept data.

func TestOpenAfterUninstallIsRefusedAndCreatesNothing(t *testing.T) {
	m, _ := newMgr(t)
	s, err := m.Open(ctx, "p", Options{Migrations: migs()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(ctx, `INSERT INTO log(note) VALUES('keep me')`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UninstallRetained("p", 0, ""); err != nil {
		t.Fatal(err)
	}
	// The runtime path (db_exec/db_query open with NoMigrate).
	if _, err := m.Open(ctx, "p", Options{NoMigrate: true}); !errors.Is(err, ErrUninstalled) {
		t.Fatalf("Open after uninstall = %v, want ErrUninstalled", err)
	}
	if _, err := os.Lstat(m.dir("p")); !os.IsNotExist(err) {
		t.Fatalf("live dir recreated after uninstall (Lstat err = %v)", err)
	}
	// Reinstall: the kept data comes back and the plugin may open it again.
	if err := m.Restore("p"); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	s, err = m.Open(ctx, "p", Options{NoMigrate: true})
	if err != nil {
		t.Fatalf("Open after Restore = %v", err)
	}
	var n int
	if err := s.conn.QueryRowContext(ctx, `SELECT count(*) FROM log WHERE note='keep me'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("restored rows = %d, %v; want 1", n, err)
	}
}

func TestUninstallWithoutDataStillRefusesOpenUntilRestore(t *testing.T) {
	m, _ := newMgr(t)
	if _, err := m.UninstallRetained("p", 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Open(ctx, "p", Options{NoMigrate: true}); !errors.Is(err, ErrUninstalled) {
		t.Fatalf("Open = %v, want ErrUninstalled", err)
	}
	// A fresh install with nothing kept: Restore reports ErrNotRemoved but
	// the plugin may use its database again.
	if err := m.Restore("p"); !errors.Is(err, ErrNotRemoved) {
		t.Fatalf("Restore = %v, want ErrNotRemoved", err)
	}
	if _, err := m.Open(ctx, "p", Options{NoMigrate: true}); err != nil {
		t.Fatalf("Open after reinstall = %v", err)
	}
}

func TestConcurrentDBExecDuringUninstallKeepsRestorable(t *testing.T) {
	for round := 0; round < 20; round++ {
		m, _ := newMgr(t)
		s, err := m.Open(ctx, "p", Options{Migrations: migs()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Exec(ctx, `INSERT INTO log(note) VALUES('keep me')`); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		stop := make(chan struct{})
		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					// What wasm_db.go's openDBStore + db_exec do.
					if st, err := m.Open(ctx, "p", Options{NoMigrate: true}); err == nil {
						_, _ = st.Exec(ctx, `SELECT 1`)
					}
				}
			}()
		}
		if _, err := m.UninstallRetained("p", 0, ""); err != nil {
			close(stop)
			wg.Wait()
			t.Fatal(err)
		}
		close(stop)
		wg.Wait()
		if _, err := os.Lstat(m.dir("p")); !os.IsNotExist(err) {
			t.Fatalf("round %d: a racing call recreated plugin-data/p (Lstat err = %v)", round, err)
		}
		if err := m.Restore("p"); err != nil {
			t.Fatalf("round %d: Restore = %v, want the kept data back", round, err)
		}
		m.CloseAll()
	}
}

// A Restore that fails for another reason (here a symlinked .removed) must
// keep the refusal: the plugin may still be running (failed-uninstall undo)
// and would otherwise recreate the empty dir (#7239 review).
func TestFailedRestoreKeepsTheRefusal(t *testing.T) {
	m, _ := newMgr(t)
	if _, err := m.Open(ctx, "p", Options{Migrations: migs()}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.UninstallRetained("p", 0, ""); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(m.root, removedDir)
	moved := real + "-real"
	if err := os.Rename(real, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, real); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if err := m.Restore("p"); err == nil || errors.Is(err, ErrNotRemoved) || errors.Is(err, ErrExists) {
		t.Fatalf("Restore through a symlinked .removed = %v, want another error", err)
	}
	if _, err := m.Open(ctx, "p", Options{NoMigrate: true}); !errors.Is(err, ErrUninstalled) {
		t.Fatalf("Open after a failed Restore = %v, want ErrUninstalled", err)
	}
	if err := os.Remove(real); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(moved, real); err != nil {
		t.Fatal(err)
	}
	if err := m.Restore("p"); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	if _, err := m.Open(ctx, "p", Options{NoMigrate: true}); err != nil {
		t.Fatalf("Open after Restore = %v", err)
	}
}
