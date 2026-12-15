package db

import (
	"database/sql"
	"slices"
	"testing"
)

// ut-docs#7598, ADR-0239.

func TestRestoreDropsJournalEpoch_7598(t *testing.T) {
	for _, k := range []string{"sync.journal_epoch", "sync.journal_epoch_cut"} {
		if !slices.Contains(RestoreDropKeys, k) {
			t.Errorf("RestoreDropKeys lacks %s", k)
		}
	}
	// The flag is an ordinary setting: it stays the backup's value.
	if slices.Contains(RestoreDropKeys, "sync.journal_epoch.enabled") {
		t.Error("RestoreDropKeys must not drop sync.journal_epoch.enabled")
	}
}

func TestJoinSnapshotRedactsJournalEpoch_7598(t *testing.T) {
	read := func(t *testing.T, path string) map[string]string {
		t.Helper()
		sd, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer sd.Close()
		rows, err := sd.Query(`SELECT key, value FROM settings WHERE key LIKE 'sync.%journal_epoch%'`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var k, v string
			if err := rows.Scan(&k, &v); err != nil {
				t.Fatal(err)
			}
			out[k] = v
		}
		return out
	}
	t.Run("main with an epoch", func(t *testing.T) {
		path := testDBPath(t)
		d := openTest(t, path)
		for k, v := range map[string]string{
			"sync.journal_epoch":         "E-main",
			"sync.journal_epoch_cut":     "2030-01-01T00:00:00Z",
			"sync.journal_epoch.enabled": "1",
			"sync.seen_journal_epoch":    "S-old",
		} {
			if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES (?, ?)`, k, v); err != nil {
				t.Fatal(err)
			}
		}
		copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		got := read(t, copyPath)
		if len(got) != 1 || got["sync.seen_journal_epoch"] != "E-main" {
			t.Fatalf("snapshot journal-epoch rows = %v, want only seen = E-main", got)
		}
	})
	t.Run("main without an epoch", func(t *testing.T) {
		path := testDBPath(t)
		d := openTest(t, path)
		if _, err := d.Exec(`INSERT INTO settings (key, value) VALUES ('sync.seen_journal_epoch', 'S-old')`); err != nil {
			t.Fatal(err)
		}
		copyPath, cleanup, err := RedactedJoinSnapshot(d.DB, path)
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if got := read(t, copyPath); len(got) != 0 {
			t.Fatalf("snapshot journal-epoch rows = %v, want none", got)
		}
	})
}
