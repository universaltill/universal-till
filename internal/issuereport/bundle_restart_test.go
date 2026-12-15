package issuereport

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func withRestartHook(t *testing.T, fn func(since time.Time) (Restart, bool, error)) {
	t.Helper()
	orig, origNow := LastRestartLookup, restartNow
	t.Cleanup(func() { LastRestartLookup, restartNow = orig, origNow })
	LastRestartLookup = fn
}

func rawMeta(t *testing.T, id string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(PendingDir, id, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSaveRecordsLastRestart(t *testing.T) {
	withTempPendingDir(t)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	withRestartHook(t, func(time.Time) (Restart, bool, error) {
		return Restart{At: at, Mechanism: "reexec", Platform: "linux"}, true, nil
	})
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var m Meta
	if err := json.Unmarshal(rawMeta(t, id), &m); err != nil {
		t.Fatal(err)
	}
	if m.LastRestart == nil || !m.LastRestart.At.Equal(at) || m.LastRestart.Mechanism != "reexec" || m.LastRestart.Platform != "linux" {
		t.Fatalf("last_restart = %+v", m.LastRestart)
	}
}

func TestSaveOmitsLastRestartWhenNone(t *testing.T) {
	withTempPendingDir(t)
	withRestartHook(t, func(time.Time) (Restart, bool, error) { return Restart{}, false, nil })
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMeta(t, id)), "last_restart") {
		t.Fatal("last_restart key present")
	}
}

func TestSaveOmitsLastRestartWhenHookNil(t *testing.T) {
	withTempPendingDir(t)
	withRestartHook(t, nil)
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMeta(t, id)), "last_restart") {
		t.Fatal("last_restart key present")
	}
}

func TestSaveSucceedsWhenLastRestartLookupErrors(t *testing.T) {
	withTempPendingDir(t)
	withRestartHook(t, func(time.Time) (Restart, bool, error) { return Restart{}, false, errors.New("db closed") })
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMeta(t, id)), "last_restart") {
		t.Fatal("last_restart key present")
	}
}

func TestSaveOmitsRestartOlderThanWindow(t *testing.T) {
	withTempPendingDir(t)
	withRestartHook(t, func(time.Time) (Restart, bool, error) {
		return Restart{At: time.Now().UTC().Add(-25 * time.Hour), Mechanism: "reexec", Platform: "linux"}, true, nil
	})
	id, err := SaveReport(SaveInput{Note: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawMeta(t, id)), "last_restart") {
		t.Fatal("stale restart recorded")
	}
}

func TestSaveAsksLookupForWindowStart(t *testing.T) {
	withTempPendingDir(t)
	var gotSince time.Time
	withRestartHook(t, func(s time.Time) (Restart, bool, error) { gotSince = s; return Restart{}, false, nil })
	fixed := time.Now().UTC()
	restartNow = func() time.Time { return fixed }
	if _, err := SaveReport(SaveInput{Note: "x"}); err != nil {
		t.Fatal(err)
	}
	if !gotSince.Equal(fixed.Add(-24 * time.Hour)) {
		t.Fatalf("since = %v", gotSince)
	}
}

func TestSanitizeRestart_ClosedSets(t *testing.T) {
	at := time.Now()
	cases := []struct{ in, wantM, wantP string }{
		{"reexec", "reexec", "linux"},
		{"in_process", "in_process", "windows"},
		{"x\ny", "other", strings.Repeat("a", 10240)},
		{"re_exec", "other", "linux\tx"},
		{"", "other", ""},
	}
	for _, c := range cases {
		p := c.wantP
		got := sanitizeRestart(Restart{At: at, Mechanism: c.in, Platform: p})
		wantP := p
		if wantP != "linux" && wantP != "windows" {
			wantP = "other"
		}
		if got.Mechanism != c.wantM || got.Platform != wantP {
			t.Errorf("%q/%q -> %+v", c.in, p[:min(len(p), 8)], got)
		}
	}
}

func TestRestartLine_ResanitisesTamperedMeta(t *testing.T) {
	r := Restart{At: time.Now(), Mechanism: "x\ny", Platform: "lin\tux"}
	if got := r.Line(); got != "mechanism=other platform=other" {
		t.Fatalf("Line = %q", got)
	}
	if got := (Restart{Mechanism: "reexec", Platform: "linux"}).Line(); got != "mechanism=reexec platform=linux" {
		t.Fatalf("Line = %q", got)
	}
}

// Only the two mechanisms the restart handler writes pass; anything else,
// however plausible, is "other" (closes a surviving mutation, ut-docs#8118).
func TestSanitizeRestart_OnlyKnownMechanismsPass(t *testing.T) {
	for _, m := range []string{"x", "other", "REEXEC", "reexec ", "in-process", "exec", "restart"} {
		if got := sanitizeRestart(Restart{Mechanism: m, Platform: "linux"}).Mechanism; got != "other" {
			t.Errorf("mechanism %q passed as %q", m, got)
		}
	}
}
