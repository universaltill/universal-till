package powerctl

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// "Update and close" (ADR-0290): the till writes a one-shot note, runs the
// normal update, and the NEW version reads the note at start and then closes,
// turns the device off or does nothing more. So a device is only switched
// off after the new version has started.
//
// The note can name one of three fixed actions and nothing else: no command,
// no release. It lives in the till's data folder (mode 0600), is deleted on
// the first read whatever it says, and is honoured only when it is young and
// names the version that is now running.

// AfterAction is what follows a finished update.
type AfterAction string

const (
	AfterRestart AfterAction = "restart" // nothing more: the update's own restart was it
	AfterClose   AfterAction = "close"
	AfterOff     AfterAction = "off"
)

func (a AfterAction) valid() bool { return a == AfterRestart || a == AfterClose || a == AfterOff }

// AfterUpdateNote is the stored request.
type AfterUpdateNote struct {
	Action  AfterAction `json:"action"`
	Version string      `json:"version"` // the version the update installs
	By      string      `json:"by"`      // the approving manager's user id (audit)
	At      time.Time   `json:"at"`
}

// AfterUpdateMaxAge bounds how long after the press a note is honoured: a
// download, an install and a restart fit well inside it, and a note left by
// a failed update can never close a till during the next day's trading.
const AfterUpdateMaxAge = 15 * time.Minute

const (
	afterUpdateFile    = "power-after-update.json"
	afterUpdateMaxSize = 4096
)

// WriteAfterUpdate stores the note in dir (the till's data folder).
func WriteAfterUpdate(dir string, n AfterUpdateNote) error {
	if !n.Action.valid() || strings.TrimSpace(n.Version) == "" {
		return fmt.Errorf("powerctl: not a valid after-update note")
	}
	return writeAfterUpdateRaw(dir, n)
}

func writeAfterUpdateRaw(dir string, n AfterUpdateNote) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, afterUpdateFile)
	_ = os.Remove(path) // never write through a planted link
	return os.WriteFile(path, b, 0o600)
}

// ClearAfterUpdate removes the note (the update failed or was refused).
func ClearAfterUpdate(dir string) { _ = os.Remove(filepath.Join(dir, afterUpdateFile)) }

// PeekAfterUpdate reads the note without consuming it (the progress route).
func PeekAfterUpdate(dir string) (AfterUpdateNote, bool) { return readAfterUpdate(dir) }

func readAfterUpdate(dir string) (AfterUpdateNote, bool) {
	path := filepath.Join(dir, afterUpdateFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > afterUpdateMaxSize {
		return AfterUpdateNote{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return AfterUpdateNote{}, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, afterUpdateMaxSize+1))
	if err != nil || len(b) > afterUpdateMaxSize {
		return AfterUpdateNote{}, false
	}
	var n AfterUpdateNote
	if json.Unmarshal(b, &n) != nil {
		return AfterUpdateNote{}, false
	}
	return n, true
}

// TakeAfterUpdate reads and deletes the note. ok is true only for a valid
// action, written at most AfterUpdateMaxAge before now (and not in the
// future), naming exactly the running version.
func TakeAfterUpdate(dir, running string, now time.Time) (AfterUpdateNote, bool) {
	path := filepath.Join(dir, afterUpdateFile)
	info, err := os.Lstat(path)
	if err != nil {
		return AfterUpdateNote{}, false
	}
	if !info.Mode().IsRegular() {
		// A link or a folder is not ours: remove the name only, never follow.
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return AfterUpdateNote{}, false
		}
		return AfterUpdateNote{}, false
	}
	n, ok := readAfterUpdate(dir)
	_ = os.Remove(path)
	if !ok || !n.Action.valid() {
		return AfterUpdateNote{}, false
	}
	v := strings.TrimPrefix(strings.TrimSpace(n.Version), "v")
	if v == "" || v != strings.TrimPrefix(strings.TrimSpace(running), "v") {
		return AfterUpdateNote{}, false
	}
	age := now.Sub(n.At)
	if age < -time.Minute || age > AfterUpdateMaxAge {
		return AfterUpdateNote{}, false
	}
	return n, true
}
