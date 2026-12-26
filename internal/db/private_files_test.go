//go:build unix

package db

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// openInstall makes an install as an earlier version left it, with the given
// modes, and returns the database path.
func openInstall(t *testing.T, file, dir os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "data", "unitill-pos.db")
	b := filepath.Join(filepath.Dir(path), "backups")
	if err := os.MkdirAll(b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for p, m := range map[string]os.FileMode{path: file, b: dir} {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// startAndBackUp is a start of the till and one backup.
func startAndBackUp(t *testing.T, path string) {
	t.Helper()
	d, err := Open(path)
	if err != nil {
		t.Fatalf("the till does not start: %v", err)
	}
	defer d.Close()
	if _, err := Snapshot(d.DB, path); err != nil {
		t.Fatalf("no backup: %v", err)
	}
	if _, err := d.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES ('probe', 'x')`); err != nil {
		t.Fatalf("the till cannot write: %v", err)
	}
}

func TestFilesSharedOnPurposeStayShared(t *testing.T) {
	path := openInstall(t, 0o664, 0o775)
	startAndBackUp(t, path)
	if mode(t, path) != 0o664 || mode(t, filepath.Join(filepath.Dir(path), "backups")) != 0o775 {
		t.Errorf("shared files changed: %v", mode(t, path))
	}
}

// The folder is shared: a new backup stays readable for the other account.
func TestBackupsInASharedDataFolderStayReadable(t *testing.T) {
	path := openInstall(t, 0o644, 0o755)
	if err := os.Chmod(filepath.Dir(path), 0o775); err != nil {
		t.Fatal(err)
	}
	startAndBackUp(t, path)
	snaps, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "backups", "*.db"))
	if len(snaps) != 1 || mode(t, snaps[0])&0o044 == 0 {
		t.Errorf("backups %v", snaps)
	}
}

// A network or USB folder that refuses the change, or takes it and ignores it.
func TestAccessThatCannotChangeNeverStopsTheTill(t *testing.T) {
	for name, f := range map[string]func(string, os.FileMode) error{
		"refused": func(p string, _ os.FileMode) error { return &os.PathError{Op: "chmod", Path: p, Err: syscall.EPERM} },
		"read-only": func(p string, _ os.FileMode) error {
			return &os.PathError{Op: "chmod", Path: p, Err: syscall.EROFS}
		},
		"not supported": func(p string, _ os.FileMode) error {
			return &os.PathError{Op: "chmod", Path: p, Err: syscall.ENOTSUP}
		},
		"ignored": func(string, os.FileMode) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			chmodPath = f
			defer func() { chmodPath = nil }()
			path := openInstall(t, 0o644, 0o755)
			startAndBackUp(t, path)
			startAndBackUp(t, path)
			if _, noted := accessNoted.Load(path); !noted {
				t.Error("nothing in the log")
			}
		})
	}
}

// If the till could not open its own file after the change, the old rights
// come back.
func TestAccessIsPutBackWhenTheTillWouldLoseIt(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root opens everything")
	}
	chmodPath = func(p string, _ os.FileMode) error { return os.Chmod(p, 0) }
	defer func() { chmodPath = nil }()
	path := openInstall(t, 0o644, 0o755)
	startAndBackUp(t, path)
	if mode(t, path) != 0o644 {
		t.Errorf("mode %v, want the old one", mode(t, path))
	}
}

// Windows file modes always read as open to everyone; they are left alone.
func TestAccessIsNotTouchedOnWindows(t *testing.T) {
	hostGOOS = "windows"
	defer func() { hostGOOS = "" }()
	chmodPath = func(p string, _ os.FileMode) error { t.Errorf("chmod %s", p); return nil }
	defer func() { chmodPath = nil }()
	startAndBackUp(t, openInstall(t, 0o644, 0o755))
}

// A backups folder made read-only on purpose stays read-only; the till starts.
func TestReadOnlyBackupsFolderStaysAndTheTillStarts(t *testing.T) {
	path := openInstall(t, 0o644, 0o555)
	b := filepath.Join(filepath.Dir(path), "backups")
	t.Cleanup(func() { _ = os.Chmod(b, 0o700) })
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := BackupDir(path); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, b); m&0o200 != 0 {
		t.Errorf("made writable: %v", m)
	}
}
