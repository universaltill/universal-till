package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/logging"
)

// Seams for the cases a test cannot make real on every machine.
var (
	hostGOOS  string
	chmodPath func(string, os.FileMode) error
)

// accessNoted holds the paths whose access was already logged as unchanged.
var accessNoted sync.Map

// privateDir creates dir and gives it to the till's own OS account only.
func privateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	ownerOnly(dir, filepath.Dir(dir))
	return nil
}

// ownerOnly takes the read rights of group and others from path: it holds
// customers and PIN hashes. It must never lock
// the till out of its own files or stop a start, so it changes nothing, and
// says so once in the log, when
//   - group or others may write it or the data folder: somebody shares these
//     files on purpose;
//   - path belongs to another account than the data folder: made by another
//     account (root, once), and the till's own can only read it as "others";
//   - the file system refuses or ignores the change (network or USB folder);
//   - the till cannot open path afterwards: the old rights come back.
//
// Windows has no such rights in the file mode; the data folder inherits the
// access list of the user's profile there.
func ownerOnly(path, dataDir string) {
	goos := hostGOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "windows" {
		return
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm()&0o077 == 0 {
		return
	}
	perm := fi.Mode().Perm()
	keep := func(why string) {
		if _, seen := accessNoted.LoadOrStore(path, true); !seen {
			logging.L().Warnf("access to %s stays %v: %s", filepath.Base(path), perm, why)
		}
	}
	if perm&0o022 != 0 {
		keep("another account may write it")
		return
	}
	if dir, err := os.Stat(dataDir); err == nil {
		if dir.Mode().Perm()&0o022 != 0 {
			keep("another account may write the data folder")
			return
		}
		if !sameOwner(fi, dir) {
			keep("it belongs to another account than the data folder")
			return
		}
	}
	chmod := chmodPath
	if chmod == nil {
		chmod = os.Chmod
	}
	if err := chmod(path, perm&^0o077); err != nil {
		keep(err.Error())
		return
	}
	if err := canStillOpen(path, fi); err != nil {
		if rerr := os.Chmod(path, perm); rerr != nil {
			logging.L().Errorf("access to %s could not be put back: %v", filepath.Base(path), rerr)
		}
		keep("the till could not open it otherwise")
		return
	}
	if now, err := os.Stat(path); err == nil && now.Mode().Perm()&0o077 != 0 {
		keep("this file system does not keep the change")
	}
}

// canStillOpen opens path the way it could be opened before. -wal and -shm are
// not opened: closing them would drop the locks SQLite holds in this process,
// and they are changed only after the database itself passed.
func canStillOpen(path string, before os.FileInfo) error {
	if strings.HasSuffix(path, "-wal") || strings.HasSuffix(path, "-shm") {
		return nil
	}
	mode := os.O_RDONLY
	if before.Mode().IsRegular() && before.Mode().Perm()&0o200 != 0 {
		mode = os.O_RDWR
	}
	f, err := os.OpenFile(path, mode, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

// ExportCopy makes the copy of a backup that may leave this till: the shop's
// data without the till's cloud identity (StripCloudIdentityCopy), which a
// restore removes anyway. The caller calls done when it has read the copy; one
// left by a crash is removed by SweepOrphanedUploads.
//
// The copy gets an install id of its own. Put in place as the database by
// hand, not through Settings, it then reads as data from elsewhere
// (enroll.CheckRestoredInstall): the till says it must be connected again and
// jumps its receipt numbers.
func ExportCopy(backup string) (path string, done func(), err error) {
	fi, err := os.Stat(backup)
	if err != nil {
		return "", nil, err
	}
	connected, err := backupWasConnected(backup)
	if err != nil {
		return "", nil, fmt.Errorf("read backup: %w", err)
	}
	path = filepath.Join(filepath.Dir(backup), "upload-copy-"+uuid.NewString()+".part")
	if err := StripCloudIdentityCopy(backup, path); err != nil {
		return "", nil, fmt.Errorf("copy backup: %w", err)
	}
	if err := markExported(path, connected); err != nil {
		_ = os.Remove(path)
		return "", nil, fmt.Errorf("mark backup copy: %w", err)
	}
	_ = os.Chtimes(path, time.Now(), fi.ModTime())
	return path, func() { _ = os.Remove(path) }, nil
}

// backupWasConnected reports whether the backup is of a till that was
// connected to a shop in the cloud.
func backupWasConnected(backup string) (bool, error) {
	d, err := openBackupFile(backup)
	if err != nil {
		return false, err
	}
	defer d.Close()
	tx, err := d.Begin()
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	return hasSetting(tx, "marketplace.store_id", "marketplace.token", "marketplace.device_registered", restoredAtKey)
}

func markExported(path string, connected bool) error {
	d, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)", escapeSQLiteURIPath(path)))
	if err != nil {
		return err
	}
	defer d.Close()
	tx, err := d.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO settings (key, value) VALUES ('till_identity.install_id', ?)`, "exported-"+uuid.NewString()); err != nil {
		return err
	}
	if connected {
		if err := markToConnectAgain(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}
