package mobile

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/procrestart"
)

// A till that sells in whole Rwandan francs restores an older backup whose
// RWF sales were written with two decimals and which holds no stored
// decision. The app restarts inside the same process: what the till knew
// before the restore must not decide how the restored amounts are read
// (ut-docs#8878).
func TestProcrestart_RestoredBackupDecidesItsOwnCurrencyDecimals(t *testing.T) {
	defer httpx.SnapshotStateForTests()()
	ctx := context.Background()
	dataDir := mobileTestEnv(t)
	dbPath := filepath.Join(dataDir, "unitill-pos.db")
	t.Setenv("UT_DB_PATH", dbPath)
	const decision = "store.currency_decimals_in_force"

	seed := func(path string, withSale bool) {
		t.Helper()
		d, err := db.Open(path)
		if err != nil {
			t.Fatalf("open %s: %v", path, err)
		}
		defer d.Close()
		if err := data.NewSettingsRepo(d.DB).Set(ctx, "store.currency", "RWF"); err != nil {
			t.Fatal(err)
		}
		if withSale {
			if _, err := d.DB.Exec(`INSERT INTO sales (id, receipt_no, status, subtotal, total, created_at) VALUES ('s1', 'R-1', 'completed', 150000, 150000, '2026-03-20 17:45:00')`); err != nil {
				t.Fatal(err)
			}
		}
		if _, found, err := data.NewSettingsRepo(d.DB).Get(ctx, decision); err != nil || found {
			t.Fatalf("%s already holds a decision (found=%v err=%v)", path, found, err)
		}
	}

	seed(dbPath, false)
	addr, err := Start(dataDir)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := httpx.FormatMoney(1500, "en-GB"); got != "FRw 1,500" {
		t.Fatalf("before the restore the till shows %q, want %q", got, "FRw 1,500")
	}

	backup := filepath.Join(t.TempDir(), "old-backup.db")
	seed(backup, true)
	f, err := os.Open(backup)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := db.StageRestoreFromReader(dbPath, f); err != nil {
		t.Fatalf("stage restore: %v", err)
	}
	procrestart.Restart()

	deadline := time.Now().Add(60 * time.Second)
	client := &http.Client{Timeout: time.Second}
	for {
		if !db.PendingRestore(dbPath) && IsRunning() {
			if resp, err := client.Get("http://" + addr + "/healthz"); err == nil {
				ok := resp.StatusCode == http.StatusOK
				resp.Body.Close()
				if ok {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the till never came back with the restored backup")
		}
		time.Sleep(100 * time.Millisecond)
	}

	if got := httpx.FormatMoney(150000, "en-GB"); got != "RWF 1,500.00" {
		t.Errorf("a restored sale of 1,500 francs shows %q, want %q", got, "RWF 1,500.00")
	}
	Stop()
	d, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, _, err := data.NewSettingsRepo(d.DB).Get(ctx, decision); err != nil || v != "RWF:2" {
		t.Errorf("stored decision = %q (err=%v), want %q", v, err, "RWF:2")
	}
}
