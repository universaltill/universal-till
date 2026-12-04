package db

import (
	"os"
	"testing"
)

// Migration 143 (ut-docs#7870, ADR-0246): replay-safe (the fiscal
// signing-key tests rewind the ledger and re-run every later migration), a
// replay keeps the rows already there, and deleting an item takes its tag
// links with it while the vocabulary row stays for the data layer's sweep.
func TestMigration143Idempotent(t *testing.T) {
	d := openTest(t, testDBPath(t))
	for _, q := range []string{
		`INSERT INTO items (id, sku, name, base_price) VALUES ('i1', 'SKU-1', 'Mug', 500), ('i2', 'SKU-2', 'Cup', 300)`,
		`INSERT INTO tags (id, label, tag_key, created_at) VALUES ('t1', 'Summer', 'summer', '2026-01-01T00:00:00Z')`,
		`INSERT INTO item_tags (item_id, tag_id, position) VALUES ('i1', 't1', 0), ('i2', 't1', 0)`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	sql, err := os.ReadFile("migrations/143_item_tags.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE version = 143`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrationSQL(t, d, 143, string(sql)); err != nil {
		t.Fatalf("replaying 143 on a database that has its tables: %v", err)
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := d.QueryRow(q).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	if got := count(`SELECT COUNT(*) FROM item_tags`); got != 2 {
		t.Fatalf("item_tags rows after the replay = %d, want the 2 that were there", got)
	}

	// The same key under another id is refused: one row per tag.
	if _, err := d.Exec(`INSERT INTO tags (id, label, tag_key, created_at) VALUES ('t2', 'SUMMER', 'summer', '2026-01-01T00:00:00Z')`); err == nil {
		t.Error("a second tags row with the same tag_key must be refused")
	}
	// A link to a tag or an item that does not exist is refused.
	if _, err := d.Exec(`INSERT INTO item_tags (item_id, tag_id, position) VALUES ('i1', 'no-such-tag', 1)`); err == nil {
		t.Error("a link to a missing tag must be refused")
	}
	if _, err := d.Exec(`INSERT INTO item_tags (item_id, tag_id, position) VALUES ('no-such-item', 't1', 1)`); err == nil {
		t.Error("a link to a missing item must be refused")
	}

	// Deleting an item removes its links only.
	if _, err := d.Exec(`DELETE FROM items WHERE id = 'i1'`); err != nil {
		t.Fatal(err)
	}
	if got := count(`SELECT COUNT(*) FROM item_tags`); got != 1 {
		t.Errorf("item_tags rows after deleting one item = %d, want 1", got)
	}
	if got := count(`SELECT COUNT(*) FROM tags`); got != 1 {
		t.Errorf("tags rows after deleting one item = %d, want 1", got)
	}
	// Deleting a tag removes its links.
	if _, err := d.Exec(`DELETE FROM tags WHERE id = 't1'`); err != nil {
		t.Fatal(err)
	}
	if got := count(`SELECT COUNT(*) FROM item_tags`); got != 0 {
		t.Errorf("item_tags rows after deleting the tag = %d, want 0", got)
	}

	// Every write to either table moves the replica sync counter.
	gen := func() int { return count(`SELECT generation FROM sync_admin_version WHERE id = 1`) }
	before := gen()
	if _, err := d.Exec(`INSERT INTO tags (id, label, tag_key, created_at) VALUES ('t3', 'Gifts', 'gifts', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO item_tags (item_id, tag_id, position) VALUES ('i2', 't3', 0)`); err != nil {
		t.Fatal(err)
	}
	if got := gen(); got != before+2 {
		t.Errorf("sync_admin_version moved by %d, want 2 (one per insert)", got-before)
	}
}
