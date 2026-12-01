package db

import (
	"os"
	"testing"
)

// Migration 139 (ut-docs#6988 T2, #7308): replay-safe, and its backfills:
// old delivery orders never print an automatic ticket, note counts include
// line notes, a collected-then-partially-refunded order has ended.
func TestMigration139_BackfillsAndReplays(t *testing.T) {
	d := openTest(t, testDBPath(t))
	for _, q := range []string{
		`INSERT INTO channel_orders (id, connection_id, plugin_key, external_order_id, revision, placed_at, created_at, updated_at,
		   order_kind, status, fulfilment_rank, note, status_changed_at) VALUES
		   ('a','c','p','a',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','delivery','accepted',1,'ab','2026-01-01T00:00:00Z'),
		   ('b','c','p','b',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','delivery','partially_refunded',4,'','2026-01-02T00:00:00Z'),
		   ('c','c','p','c',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','delivery','partially_refunded',2,'','2026-01-02T00:00:00Z'),
		   ('w','c','p','w',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','webshop','accepted',1,'',''),
		   ('n','c','p','n',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','delivery','new',0,'','')`,
		`INSERT INTO channel_order_lines (id, order_id, line_id, qty, note) VALUES ('la','a','1',1,'xyz'), ('lb','b','1',1,'q')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	sql, err := os.ReadFile("migrations/139_delivery_ticket_writeback.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM schema_migrations WHERE version = 139`); err != nil {
		t.Fatal(err)
	}
	if err := runMigrationSQL(t, d, 139, string(sql)); err != nil {
		t.Fatalf("replaying 139 on a database that has its columns: %v", err)
	}
	type row struct {
		printed, terminal string
		present, chars    int
	}
	get := func(id string) row {
		var r row
		if err := d.QueryRow(`SELECT ticket_printed_at, terminal_at, note_present, note_chars FROM channel_orders WHERE id=?`, id).
			Scan(&r.printed, &r.terminal, &r.present, &r.chars); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := get("a"); r.printed == "" || r.present != 1 || r.chars != 5 || r.terminal != "" {
		t.Errorf("a = %+v (want printed, 1 present, 5 chars, live)", r)
	}
	if r := get("b"); r.terminal != "2026-01-02T00:00:00Z" {
		t.Errorf("b (collected then partially refunded) terminal_at = %q", r.terminal)
	}
	if r := get("c"); r.terminal != "" {
		t.Errorf("c (partial refund while preparing) ended: %q", r.terminal)
	}
	// ut-docs#6988 review: an order still new at upgrade was never accepted,
	// so it must still print automatically once it is.
	if r := get("n"); r.printed != "" {
		t.Errorf("an order still new got a ticket stamp and would never print: %+v", r)
	}
	if r := get("w"); r.printed != "" {
		t.Errorf("a webshop order got a ticket stamp: %+v", r)
	}
}
