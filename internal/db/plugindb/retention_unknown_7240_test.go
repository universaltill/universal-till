package plugindb

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ut-docs#7240: a plugin whose retention manifests could not be read keeps its
// data with no end date (fail closed).

func seedUnknown(t *testing.T, m *Manager, id string) string {
	t.Helper()
	s, err := m.Open(ctx, id, Options{Migrations: migs()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Exec(ctx, `INSERT INTO log(note) VALUES('keep me')`); err != nil {
		t.Fatal(err)
	}
	dst, err := m.UninstallRetentionUnknown(id)
	if err != nil || dst == "" {
		t.Fatalf("UninstallRetentionUnknown = %q, %v", dst, err)
	}
	return dst
}

func TestUninstallRetentionUnknown_MarkerHoldsForever(t *testing.T) {
	m, _ := newMgr(t)
	dst := seedUnknown(t, m, "p")
	b, err := os.ReadFile(filepath.Join(dst, markerName))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["retention_unknown"] != true {
		t.Fatalf("marker %s lacks retention_unknown", b)
	}
	if raw["retain_until"] != "9999-01-01T00:00:00Z" {
		t.Fatalf("retain_until = %v", raw["retain_until"])
	}
	info, err := m.RemovedInfo("p")
	if err != nil || !info.Retained || !info.RetentionUnknown {
		t.Fatalf("RemovedInfo = %+v, %v", info, err)
	}
}

func TestPrune_NeverPurgesRetentionUnknown(t *testing.T) {
	m, clock := newMgr(t)
	dst := seedUnknown(t, m, "p")
	*clock = time.Date(9998, 6, 1, 0, 0, 0, 0, time.UTC)
	p, err := m.Prune()
	if err != nil || len(p) != 0 {
		t.Fatalf("Prune = %v, %v", p, err)
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("tree gone: %v", err)
	}
	// Even a clock past the far-future date: the explicit flag holds.
	*clock = time.Date(9999, 6, 1, 0, 0, 0, 0, time.UTC)
	if p, _ := m.Prune(); len(p) != 0 {
		t.Fatalf("Prune past 9999 = %v", p)
	}
}

func TestDeleteNow_RetentionUnknownRefused(t *testing.T) {
	m, clock := newMgr(t)
	dst := seedUnknown(t, m, "p")
	for _, at := range []time.Time{*clock, time.Date(9999, 6, 1, 0, 0, 0, 0, time.UTC)} {
		*clock = at
		err := m.DeleteNow("p")
		if !errors.Is(err, ErrRetentionUnknown) || !errors.Is(err, ErrRetained) {
			t.Fatalf("DeleteNow = %v, want ErrRetentionUnknown wrapping ErrRetained", err)
		}
	}
	if _, err := os.Stat(dst); err != nil {
		t.Fatalf("dir not intact: %v", err)
	}
}

func TestRestore_RetentionUnknownComesBack(t *testing.T) {
	m, _ := newMgr(t)
	seedUnknown(t, m, "p")
	if err := m.Restore("p"); err != nil {
		t.Fatalf("Restore = %v", err)
	}
	if _, err := os.Stat(filepath.Join(m.dir("p"), markerName)); !os.IsNotExist(err) {
		t.Fatalf("marker still present: %v", err)
	}
	s, err := m.Open(ctx, "p", Options{NoMigrate: true})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.conn.QueryRowContext(ctx, `SELECT count(*) FROM log WHERE note='keep me'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
}

func TestOldMarkerWithoutField_Unchanged(t *testing.T) {
	m, clock := newMgr(t)
	now := m.now().UTC()
	dir := filepath.Join(m.root, removedDir, "old-"+now.Format("20060102"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"plugin_id":"old","removed_at":"` + now.Format(time.RFC3339) + `","purge_after":"` + now.AddDate(0, 0, SoftDeleteDays).Format(time.RFC3339) + `"}`
	if err := os.WriteFile(filepath.Join(dir, markerName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, _ := m.Prune(); len(p) != 0 {
		t.Fatalf("pruned inside window: %v", p)
	}
	*clock = clock.AddDate(0, 0, SoftDeleteDays+1)
	if p, err := m.Prune(); err != nil || len(p) != 1 {
		t.Fatalf("Prune = %v, %v; want the old tree purged", p, err)
	}
}
