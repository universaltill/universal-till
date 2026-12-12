package data

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/universaltill/universal-till/internal/shopoverrides"
)

func historyRepo(t *testing.T) (*SettingsRepo, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE settings (key TEXT PRIMARY KEY, value TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	_, thisFile, _, _ := runtime.Caller(0) // other tests change the working directory
	for _, name := range []string{"149_setting_change_log.sql", "155_shop_type_default_and_history_origin.sql"} {
		sqlText, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "db", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(sqlText)); err != nil {
			t.Fatal(err)
		}
	}
	return NewSettingsRepo(db), db
}

func rowsOf(t *testing.T, r *SettingsRepo) []ChangeLogRow {
	t.Helper()
	rows, err := r.ChangeLogSince(context.Background(), time.Now().Add(-time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func asManager(ctx context.Context) context.Context {
	return WithChange(ctx, ChangeContext{ActorRole: "manager", ActorRef: "u-1"})
}

func TestHistory_UserSaveRecordsOldNewWhoAndSource(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := context.Background()
	_ = r.Set(ctx, "sale.browsing_mode", "category_tabs") // no actor: a background write, no row
	if n := len(rowsOf(t, r)); n != 0 {
		t.Fatalf("a write with no user recorded %d rows, want 0", n)
	}
	if err := r.Set(asManager(ctx), "sale.browsing_mode", "strip_overflow"); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, r)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	g := rows[0]
	if g.Key != "sale.browsing_mode" || g.OldValue != "category_tabs" || g.NewValue != "strip_overflow" ||
		g.Source != ChangeSourceUser || g.ActorRole != "manager" || g.ActorRef != "u-1" || g.Scope != "shop" || g.EntryID == "" || g.SyncState != "local" || g.Rev != 1 {
		t.Fatalf("row = %+v", g)
	}
	// An unchanged save records nothing.
	_ = r.Set(asManager(ctx), "sale.browsing_mode", "strip_overflow")
	if n := len(rowsOf(t, r)); n != 1 {
		t.Fatalf("an unchanged save added a row: %d", n)
	}
}

func TestHistory_SourcesAndOneGroupPerAction(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := WithChange(context.Background(), ChangeContext{Source: ChangeSourceShopTypeApply, GroupID: "g-1", ActorRole: "manager", ActorRef: "u-1", TemplateID: "retail", TemplateVersion: 2})
	if err := r.SetMany(ctx, map[string]string{"shop.type": "retail", "sale.browsing_mode": "all_filter_chips"}); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, r)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, g := range rows {
		if g.GroupID != "g-1" || g.Source != "shop_type_apply" || g.TemplateID != "retail" || g.TemplateVersion != 2 {
			t.Fatalf("row = %+v, want one group g-1, source shop_type_apply, template retail v2", g)
		}
	}
	for _, src := range []string{ChangeSourceReset, ChangeSourceUndo, ChangeSourceTemplate} {
		c := WithChange(context.Background(), ChangeContext{Source: src, ActorRole: "manager"})
		_ = r.Set(c, "sell.ask_staff", "true"+src)
		_ = r.Set(c, "sell.ask_staff", "x")
	}
	seen := map[string]bool{}
	for _, g := range rowsOf(t, r) {
		seen[g.Source] = true
	}
	for _, src := range []string{"reset", "undo", "template_version", "shop_type_apply"} {
		if !seen[src] {
			t.Errorf("no row with source %q", src)
		}
	}
}

func TestHistory_DeniedAndPersonalKeysRecordNoValue(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := asManager(context.Background())
	for k, v := range map[string]string{"payments.provider": "secretco", "tax.default_rate": "20", "store.name": "My Shop", "staff.shift_rule": "x", "receipt.header_text": "Hi Bob"} {
		if err := r.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
	}
	rows := rowsOf(t, r)
	if len(rows) != 5 {
		t.Fatalf("rows = %d, want 5 (key recorded, value withheld)", len(rows))
	}
	for _, g := range rows {
		if !g.Redacted || g.OldValue != "" || g.NewValue != "" {
			t.Errorf("%s: redacted=%v old=%q new=%q, want redacted with no values", g.Key, g.Redacted, g.OldValue, g.NewValue)
		}
	}
}

func TestHistory_MachineryKeysAreNotLogged(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := asManager(context.Background())
	for _, k := range []string{"sync.primary_url", "tour.done.u1", "shop.template_applied", "shop.template_undo", "cloudsync.last_checkin_at", "menu.something"} {
		_ = r.Set(ctx, k, "v")
	}
	if n := len(rowsOf(t, r)); n != 0 {
		t.Fatalf("machinery keys recorded %d rows, want 0", n)
	}
}

func TestHistory_MenuTileOverridesAreRows(t *testing.T) {
	r, _ := historyRepo(t)
	ctx := asManager(context.Background())
	var d shopoverrides.Doc
	_ = d.Set(shopoverrides.KindMenu, "/shifts", shopoverrides.TileHidden, time.Now())
	if err := r.Set(ctx, shopoverrides.Key, d.Encode()); err != nil {
		t.Fatal(err)
	}
	rows := rowsOf(t, r)
	if len(rows) != 1 || rows[0].Kind != "menu" || rows[0].Key != "/shifts" || rows[0].NewValue != "hidden" || !rows[0].OldDefault {
		t.Fatalf("rows = %+v, want one menu row /shifts default -> hidden", rows)
	}
	if err := r.Set(ctx, shopoverrides.Key, ""); err != nil {
		t.Fatal(err)
	}
	rows = rowsOf(t, r)
	if len(rows) != 2 || rows[0].OldValue != "hidden" || !rows[0].NewDefault {
		t.Fatalf("rows = %+v, want a second row hidden -> default", rows)
	}
}

func TestHistory_RetentionIsSevenDaysWithARowCeiling(t *testing.T) {
	r, db := historyRepo(t)
	now := time.Now().UTC()
	n := 0
	ins := func(at time.Time) {
		n++
		_, err := db.Exec(`INSERT INTO setting_change_log (entry_id, at, key, source, updated_at) VALUES (?,?,?,?,?)`,
			fmt.Sprintf("e%d", n), at.Format(time.RFC3339), "k", "user", at.Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
	}
	ins(now.Add(-100 * 24 * time.Hour))
	ins(now.Add(-8 * 24 * time.Hour))
	ins(now.Add(-7*24*time.Hour - time.Minute))
	ins(now.Add(-6 * 24 * time.Hour))
	ins(now.Add(-time.Hour))
	removed, err := r.PruneChangeLog(context.Background(), now)
	var left int
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&left)
	if err != nil || removed != 3 || left != 2 {
		t.Fatalf("removed=%d left=%d err=%v, want the 3 rows older than 7 days removed", removed, left, err)
	}
	for i := 0; i < 8; i++ {
		ins(now.Add(-time.Duration(i+2) * time.Minute))
	}
	removed, err = r.pruneChangeLog(context.Background(), now, ChangeLogRetention, 6)
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&left)
	if err != nil || left != 6 || removed != 4 {
		t.Fatalf("ceiling: removed=%d left=%d err=%v, want 6 left", removed, left, err)
	}
}

func TestHistory_UndoBackLinkBumpsRev(t *testing.T) {
	r, _ := historyRepo(t)
	_ = r.Set(asManager(context.Background()), "sale.browsing_mode", "strip_overflow")
	first := rowsOf(t, r)[0]
	if err := r.MarkChangeUndone(context.Background(), first.EntryID, "undo-entry"); err != nil {
		t.Fatal(err)
	}
	got := rowsOf(t, r)[0]
	if got.UndoneBy != "undo-entry" || got.Rev != 2 {
		t.Fatalf("row = %+v, want undone_by undo-entry and rev 2", got)
	}
}
