package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/recovery"
)

func TestBootIdentityLine(t *testing.T) {
	got := bootIdentityLine("1.2.3", `C:\UT\unitill-pos.exe`, `C:\UT\data`)
	want := `unitill-pos starting: version=1.2.3 exe=C:\UT\unitill-pos.exe data_dir=C:\UT\data`
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := bootIdentityLine("dev", "", "d"); got != "unitill-pos starting: version=dev exe=unknown data_dir=d" {
		t.Fatalf("empty exe not 'unknown': %q", got)
	}
}

// bootEnv points Run at a temp data dir and a temp till.log (ut-docs#7911).
func bootEnv(t *testing.T) (dataDir, logPath string) {
	t.Helper()
	dataDir = t.TempDir()
	logPath = filepath.Join(t.TempDir(), "till.log")
	t.Setenv("UT_DATA_DIR", dataDir)
	t.Setenv("UT_LOG_FILE", logPath)
	t.Setenv("UT_ENV_FILE", filepath.Join(t.TempDir(), "does-not-exist.env"))
	t.Setenv("UT_OPEN_BROWSER", "false")
	t.Setenv("UT_LISTEN_ADDR", "127.0.0.1:0")
	return dataDir, logPath
}

func readLog(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read till.log: %v", err)
	}
	return string(b)
}

// A boot that fails into recovery mode has already logged the identity line
// by the time recovery is entered.
func TestRun_LogsIdentityBeforeRecovery(t *testing.T) {
	dataDir, logPath := bootEnv(t)
	d, err := db.Open(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		t.Fatal(err)
	}
	var max int
	if err := d.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&max); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO schema_migrations(version, name, checksum) VALUES (?, ?, ?)`, max+1, "future.sql", "x"); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	orig := recoveryServe
	t.Cleanup(func() { recoveryServe = orig })
	var atRecovery string
	recoveryServe = func(ctx context.Context, cfg *config.Config, failure recovery.Failure) (recovery.Result, error) {
		atRecovery = readLog(t, logPath)
		return recovery.Shutdown, nil
	}
	_ = Run(context.Background())
	if !strings.Contains(atRecovery, "unitill-pos starting: version=") {
		t.Fatalf("till.log at recovery entry lacks the identity line:\n%s", atRecovery)
	}
}

// A refused second instance leaves its reason in till.log, not only stderr.
func TestRun_LogsDataDirLockRefusal(t *testing.T) {
	dataDir, logPath := bootEnv(t)
	lock, err := db.AcquireDataDirLock(filepath.Join(dataDir, "unitill-pos.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()

	err = Run(context.Background())
	if !errors.Is(err, db.ErrDataDirLocked) {
		t.Fatalf("Run = %v, want ErrDataDirLocked", err)
	}
	got := readLog(t, logPath)
	if !strings.Contains(got, "unitill-pos starting: version=") || !strings.Contains(got, "already running") || !strings.Contains(got, dataDir) {
		t.Fatalf("till.log lacks identity or lock refusal naming %s:\n%s", dataDir, got)
	}
}
