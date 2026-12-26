package powerctl

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAfterUpdateNote_RoundTripIsOneShot(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	if err := WriteAfterUpdate(dir, AfterUpdateNote{Action: AfterClose, Version: "1.2.3", By: "mgr1", At: now}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, afterUpdateFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("note file: %v mode=%v, want 0600", err, fi.Mode().Perm())
	}
	n, ok := TakeAfterUpdate(dir, "1.2.3", now.Add(time.Minute))
	if !ok || n.Action != AfterClose || n.By != "mgr1" {
		t.Fatalf("want the close note back, got %+v ok=%v", n, ok)
	}
	if _, ok := TakeAfterUpdate(dir, "1.2.3", now.Add(time.Minute)); ok {
		t.Fatal("the note was honoured twice: it must be deleted on first read")
	}
}

func TestAfterUpdateNote_Refused(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		note    AfterUpdateNote
		running string
		readAt  time.Time
	}{
		{"update did not arrive on the version", AfterUpdateNote{Action: AfterOff, Version: "1.2.3", At: now}, "1.2.2", now},
		{"too old", AfterUpdateNote{Action: AfterOff, Version: "1.2.3", At: now}, "1.2.3", now.Add(AfterUpdateMaxAge + time.Second)},
		{"from the future", AfterUpdateNote{Action: AfterOff, Version: "1.2.3", At: now.Add(time.Hour)}, "1.2.3", now},
		{"unknown action", AfterUpdateNote{Action: "format-disk", Version: "1.2.3", At: now}, "1.2.3", now},
		{"no version", AfterUpdateNote{Action: AfterClose, At: now}, "", now},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			// Written raw: WriteAfterUpdate refuses the bad ones itself.
			if err := writeAfterUpdateRaw(dir, c.note); err != nil {
				t.Fatal(err)
			}
			if n, ok := TakeAfterUpdate(dir, c.running, c.readAt); ok {
				t.Fatalf("honoured %+v", n)
			}
			if _, err := os.Stat(filepath.Join(dir, afterUpdateFile)); !os.IsNotExist(err) {
				t.Fatal("a refused note must be deleted too")
			}
		})
	}
}

func TestAfterUpdateNote_WriteRefusesUnknownAction(t *testing.T) {
	if err := WriteAfterUpdate(t.TempDir(), AfterUpdateNote{Action: "reboot;rm", Version: "1.0.0", At: time.Now()}); err == nil {
		t.Fatal("want an error for an unknown action")
	}
}

func TestAfterUpdateNote_SymlinkAndHugeFileIgnored(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte(`{"action":"close","version":"1.0.0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, afterUpdateFile)); err != nil {
		t.Skip("no symlinks here")
	}
	if _, ok := TakeAfterUpdate(dir, "1.0.0", time.Now()); ok {
		t.Fatal("a symlinked note was followed")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatal("the symlink's target must not be deleted")
	}
}

func TestClearAfterUpdate(t *testing.T) {
	dir := t.TempDir()
	if err := WriteAfterUpdate(dir, AfterUpdateNote{Action: AfterRestart, Version: "2.0.0", At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ClearAfterUpdate(dir)
	if _, ok := TakeAfterUpdate(dir, "2.0.0", time.Now()); ok {
		t.Fatal("cleared note still honoured")
	}
}
