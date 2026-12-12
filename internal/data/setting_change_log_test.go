package data

import (
	"context"
	"database/sql"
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
	sqlText, err := os.ReadFile(filepath.Join(filepath.Dir(thisFile), "..", "db", "migrations", "149_setting_change_log.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(sqlText)); err != nil {
		t.Fatal(err)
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

func TestHistory_RetentionBoundedByAgeAndRows(t *testing.T) {
	r, db := historyRepo(t)
	now := time.Now().UTC()
	ins := func(i int, at time.Time) {
		_, err := db.Exec(`INSERT INTO setting_change_log (entry_id, at, key, source, updated_at) VALUES (?,?,?,?,?)`,
			"e"+time.Duration(i).String()+at.Format(time.RFC3339Nano), at.Format(time.RFC3339), "k", "user", at.Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
	}
	ins(1, now.Add(-100*24*time.Hour)) // too old: pruned
	ins(2, now.Add(-91*24*time.Hour))  // too old: pruned
	ins(3, now.Add(-30*24*time.Hour))  // kept
	ins(4, now.Add(-time.Hour))        // kept
	n, err := r.PruneChangeLog(context.Background(), now)
	if err != nil || n != 2 {
		t.Fatalf("prune = %d, %v; want 2 rows older than 90 days removed", n, err)
	}
	// Row cap: 12 rows with a cap of 5 and a 7-day floor: only rows older than 7 days beyond the cap go.
	for i := 0; i < 10; i++ {
		ins(100+i, now.Add(-time.Duration(10+i)*24*time.Hour))
	}
	for i := 0; i < 3; i++ {
		ins(200+i, now.Add(-time.Duration(i+1)*time.Hour)) // younger than 7 days: never pruned
	}
	removed, err := r.pruneChangeLog(context.Background(), now, ChangeLogMaxAge, 5, ChangeLogMinKeep)
	if err != nil {
		t.Fatal(err)
	}
	var left int
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&left)
	// 15 rows, cap 5: the 10 oldest by id are candidates, but the row from an hour ago (id 4)
	// is younger than 7 days and stays, so 9 go and 6 remain.
	if left != 6 || removed != 9 {
		t.Fatalf("left=%d removed=%d, want 6 left and 9 removed (cap 5, the 7-day floor keeps one extra)", left, removed)
	}
	var young int
	_ = db.QueryRow(`SELECT COUNT(*) FROM setting_change_log WHERE at > ?`, now.Add(-7*24*time.Hour).Format(time.RFC3339)).Scan(&young)
	if young != 4 {
		t.Fatalf("rows younger than 7 days = %d, want 4 untouched", young)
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
