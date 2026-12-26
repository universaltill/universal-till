package pages

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/db"
)

// A HEAD request only asks whether the backup is there: it must not write a
// copy. A file that cannot be copied proves that none was tried.
func TestBackupDownloadHeadMakesNoCopy(t *testing.T) {
	mux, _, dbPath := newBackupCopyChipMux(t, time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC))
	dir, err := db.BackupDir(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "unitill-pos-20260101-000000.db"
	if err := os.WriteFile(filepath.Join(dir, name), []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	for method, want := range map[string]int{http.MethodHead: http.StatusOK, http.MethodGet: http.StatusInternalServerError} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(httptest.NewRequest(method, "/api/backup/download/"+name, nil), mgrUser))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", method, rec.Code, want)
		}
	}
}

// Making the copy needs space on the till's own disk: when there is none the
// answer says so, whichever layer noticed it first.
func TestBackupFailureNamesAFullDisk(t *testing.T) {
	const space = "settings.backup.save_failed_space"
	for _, err := range []error{
		fmt.Errorf("copy backup: %w", &os.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}),
		errors.New("copy backup: database or disk is full (13)"),
	} {
		if got := backupDownloadFailureKey(err); got != space {
			t.Errorf("download, %v: %s", err, got)
		}
		if got := backupSaveFailureKey(err); got != space {
			t.Errorf("save, %v: %s", err, got)
		}
	}
	if got := backupDownloadFailureKey(errors.New("file is not a database")); got != "settings.backup.download_failed" {
		t.Errorf("other failure: %s", got)
	}
}
