package enroll

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
)

// A backup copy that left the till is put in place as the database by hand,
// not through Settings. The till sees that the data came from elsewhere: it
// says it must be connected again and owes the receipt number jump.
func TestExportedCopyPutInPlaceByHandIsSeenAsRestored(t *testing.T) {
	restoreDir(t)
	ctx := context.Background()
	src := filepath.Join(t.TempDir(), "unitill-pos.db")
	d, err := db.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	st := data.NewSettingsRepo(d.DB)
	for k, v := range map[string]string{keyToken: "made-up-credential", keyDeviceID: "till-a", keyDeviceRegistered: "till-a", keyInstallID: "install-a"} {
		if err := st.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := db.Snapshot(d.DB, src)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	out, done, err := db.ExportCopy(snap)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	done()
	if err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "unitill-pos.db")
	if err := os.WriteFile(dst, b, 0o600); err != nil {
		t.Fatal(err)
	}
	n, err := db.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	kv, owed := data.NewSettingsRepo(n.DB), ""
	reset := CheckRestoredInstall(ctx, &config.Config{}, kv, nil, func(tok string) error { owed = tok; return nil })
	if !reset || !RestoredState(ctx, kv) {
		t.Errorf("reset %v, restored %v: the till does not say it must be connected again", reset, RestoredState(ctx, kv))
	}
	if owed == "" {
		t.Error("no receipt number jump owed: numbers could be issued twice")
	}
	if v, _, _ := kv.Get(ctx, keyToken); v != "" {
		t.Error("the copy carries a credential")
	}
}
