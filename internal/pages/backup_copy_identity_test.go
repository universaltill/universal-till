package pages

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
)

// A backup copy that leaves the till carries the shop's data, not this
// till's own cloud identity.
func TestBackupCopiesLeaveWithoutTheTillsCloudIdentity(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp, dbPath := newBackupTestDeps(t)
	d := dp.Db
	const token, shop = "made-up-device-credential-0001", "Made-up Corner Shop"
	st := data.NewSettingsRepo(d)
	for k, v := range map[string]string{"marketplace.token": token, "store.name": shop} {
		if err := st.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := db.Snapshot(d, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(snap)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, "Downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	check := func(what string, b []byte) {
		t.Helper()
		if !bytes.Contains(b, []byte(shop)) {
			t.Errorf("%s lacks the shop's data", what)
		}
		if bytes.Contains(b, []byte(token)) {
			t.Errorf("%s carries the till's cloud credential", what)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/backup/download/"+name, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("download = %d", rec.Code)
	}
	check("download", rec.Body.Bytes())
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/backup/save-copy/"+name, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("save-copy = %d %s", rec.Code, rec.Body)
	}
	saved, err := filepath.Glob(filepath.Join(home, "Downloads", "*.db"))
	if err != nil || len(saved) != 1 {
		t.Fatalf("saved copies = %v, %v", saved, err)
	}
	b, err := os.ReadFile(saved[0])
	if err != nil {
		t.Fatal(err)
	}
	check("saved copy", b)
	if b, err = os.ReadFile(snap); err != nil || !bytes.Contains(b, []byte(token)) {
		t.Errorf("the backup on the till changed (%v)", err)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(snap), "*"))
	if len(left) != 1 {
		t.Errorf("working files left in backups/: %v", left)
	}
}
