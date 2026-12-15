package db

import (
	"path/filepath"
	"testing"
)

// ut-docs#7101: gallery_file_state is download bookkeeping. It has NO trigger,
// so a state flip or a last_used_at touch never bumps sell_screen_version
// (which would refresh every open sell screen).
func TestMigration141_GalleryFileState_NoSellScreenTrigger(t *testing.T) {
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "g.db"), 141)
	defer d.Close()
	gen := func() int {
		var g int
		if err := d.DB.QueryRow(`SELECT generation FROM sell_screen_version WHERE id=1`).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	before := gen()
	for _, s := range []string{
		`INSERT INTO gallery_file_state (path, sha256, state) VALUES ('/public/assets/items/i1/g-2-aaaaaaaaaaaaaaaa.jpg', 'x', 'pending')`,
		`UPDATE gallery_file_state SET state='ready', bytes=10, last_used_at=5`,
		`DELETE FROM gallery_file_state`,
	} {
		if _, err := d.DB.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if after := gen(); after != before {
		t.Fatalf("sell_screen_version.generation after 3 gallery_file_state writes = %d, want unchanged %d", after, before)
	}
}

func TestMigration141_GalleryFileState_RefusesUnknownState(t *testing.T) {
	d := openMigratedTo(t, filepath.Join(t.TempDir(), "g.db"), 141)
	defer d.Close()
	if _, err := d.DB.Exec(`INSERT INTO gallery_file_state (path, sha256, state) VALUES ('/p', 'x', 'bogus')`); err == nil {
		t.Fatal("a state outside pending|ready|evicted|failed must be refused")
	}
}
