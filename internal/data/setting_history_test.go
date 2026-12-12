package data

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/shoptemplate"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// Settings history (ut-docs#8123, ADR-0254 §12-14).

func historyRepo(t *testing.T) (*SettingsRepo, *sql.DB) {
	t.Helper()
	dbh, err := db.Open(testsupport.MigratedDBFile(t, "hist.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { dbh.Close() })
	return NewSettingsRepo(dbh.DB), dbh.DB
}

type histRow struct {
	Group, Scope, Kind, Key, Source, Role, Ref string
	Old, New                                   sql.NullString
	OldDef, NewDef, Redacted                   int
	TemplateID                                 sql.NullString
	TemplateVer                                sql.NullInt64
}

func histRows(t *testing.T, d *sql.DB) []histRow {
	t.Helper()
	rows, err := d.Query(`SELECT group_id, scope, kind, key, source, actor_role, actor_ref, old_value, new_value,
		old_default, new_default, redacted, template_id, template_version FROM setting_change_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []histRow
	for rows.Next() {
		var h histRow
		if err := rows.Scan(&h.Group, &h.Scope, &h.Kind, &h.Key, &h.Source, &h.Role, &h.Ref, &h.Old, &h.New,
			&h.OldDef, &h.NewDef, &h.Redacted, &h.TemplateID, &h.TemplateVer); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	return out
}

func TestSettingHistoryClassOf(t *testing.T) {
	cases := map[string]HistoryClass{
		"sale.browsing_mode":           HistoryFull,
		"store.name":                   HistoryRedact,
		"payments.tips_enabled":        HistoryRedact,
		"receipt.footer":               HistoryRedact,
		"foo.bar":                      HistoryRedact,
		"shop.details.email":           HistoryRedact,
		"shop.notice.shown_count":      HistoryNone,
		"sync.last_pull":               HistoryNone,
		"registration.last_checkin_at": HistoryNone,
		"registration.stopped_at":      HistoryNone,
		"sync.user_change_nudge":       HistoryFull,
	}
	for k, want := range cases {
		if got := SettingHistoryClassOf(k); got != want {
			t.Errorf("SettingHistoryClassOf(%q) = %q, want %q", k, got, want)
		}
	}
}

func TestSettingHistoryClasses_CoverRegistry(t *testing.T) {
	reg := map[string]bool{}
	for _, s := range AgentSettings {
		reg[s.Key] = true
		if _, ok := settingHistoryClasses[s.Key]; !ok {
			t.Errorf("registry key %q has no settingHistoryClasses entry", s.Key)
		}
		if (s.Secret || s.Tier == SettingTierSecret || historyRedactPrefixed(s.Key)) && SettingHistoryClassOf(s.Key) == HistoryFull {
			t.Errorf("%q is secret or in a redact family but resolves full", s.Key)
		}
	}
	for k := range settingHistoryClasses {
		if !reg[k] {
			t.Errorf("settingHistoryClasses has %q, not a registry key", k)
		}
	}
	// Every family no template may seed (shoptemplate.seedDenyPrefixes) is redacted.
	for _, p := range historyRedactPrefixes {
		if shoptemplate.IsDeniedSeedKey(p+"x") && SettingHistoryClassOf(p+"x") != HistoryRedact {
			t.Errorf("denied seed family %q is not redacted", p)
		}
	}
	for _, p := range []string{"payment.", "payments.", "fiscal.", "tax.", "vat.", "auth.", "staff.", "pin.",
		"permission.", "security.", "cloud.", "registration.", "privacy.", "backup."} {
		if !shoptemplate.IsDeniedSeedKey(p + "x") {
			t.Fatalf("%q is no longer a denied seed family; update the history list", p)
		}
		if got := SettingHistoryClassOf(p + "x"); got == HistoryFull {
			t.Errorf("denied seed family %q resolves full", p)
		}
	}
}

func TestSetLogsChange(t *testing.T) {
	r, d := historyRepo(t)
	ctx := WithSettingActor(context.Background(), "manager", "u1")
	if err := r.Set(ctx, "sale.browsing_mode", "grid"); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, "sale.browsing_mode", "list"); err != nil {
		t.Fatal(err)
	}
	rows := histRows(t, d)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	a, b := rows[0], rows[1]
	if a.Key != "sale.browsing_mode" || a.Old.Valid || a.OldDef != 1 || a.New.String != "grid" || a.NewDef != 0 {
		t.Errorf("first row = %+v", a)
	}
	if b.Old.String != "grid" || b.OldDef != 0 || b.New.String != "list" || b.Kind != "setting" || b.Scope != "shop" {
		t.Errorf("second row = %+v", b)
	}
	if a.Group == "" || a.Group == b.Group {
		t.Errorf("groups %q %q: want non-empty and distinct per call", a.Group, b.Group)
	}
}

func TestSetSameValueNoRow(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	_ = r.Set(ctx, "sale.browsing_mode", "grid")
	_ = r.Set(ctx, "sale.browsing_mode", "grid")
	if n := len(histRows(t, d)); n != 1 {
		t.Fatalf("rows = %d, want 1", n)
	}
}

func TestDeleteLogs(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	if err := r.Delete(ctx, "sale.browsing_mode"); err != nil {
		t.Fatal(err)
	}
	if n := len(histRows(t, d)); n != 0 {
		t.Fatalf("delete of an absent key logged %d rows", n)
	}
	_ = r.Set(ctx, "sale.browsing_mode", "grid")
	if err := r.Delete(ctx, "sale.browsing_mode"); err != nil {
		t.Fatal(err)
	}
	rows := histRows(t, d)
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	if x := rows[1]; x.Old.String != "grid" || x.New.Valid || x.NewDef != 1 || x.OldDef != 0 {
		t.Errorf("delete row = %+v", x)
	}
	// A non-registry key deletes through the same path (redacted).
	_ = r.Set(ctx, "foo.bar", "x")
	_ = r.Delete(ctx, "foo.bar")
	if n := len(histRows(t, d)); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}
}

func TestSetManyOneGroup(t *testing.T) {
	r, d := historyRepo(t)
	err := r.SetMany(context.Background(), map[string]string{
		"sale.browsing_mode": "grid", "kiosk.idle_reset_seconds": "30", "sale.order_type_prompt": "true",
	})
	if err != nil {
		t.Fatal(err)
	}
	rows := histRows(t, d)
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for _, x := range rows {
		if x.Group == "" || x.Group != rows[0].Group {
			t.Fatalf("groups differ: %+v", rows)
		}
	}
}

func TestSetManyHookErrorRollsBack(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	boom := errors.New("boom")
	err := r.setMany(ctx, map[string]string{"sale.browsing_mode": "grid"}, setManyHooks{
		after: func(context.Context, SyncQuerier) error { return boom },
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if n := len(histRows(t, d)); n != 0 {
		t.Fatalf("rows = %d after rollback", n)
	}
	if _, ok, _ := r.Get(ctx, "sale.browsing_mode"); ok {
		t.Fatal("value written despite rollback")
	}
}

func TestSetTxRollbackNoRow(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	tx, _ := d.BeginTx(ctx, nil)
	if err := r.SetTx(ctx, tx, "sale.browsing_mode", "grid"); err != nil {
		t.Fatal(err)
	}
	tx.Rollback()
	if n := len(histRows(t, d)); n != 0 {
		t.Fatalf("rows = %d after rollback", n)
	}
	tx, _ = d.BeginTx(ctx, nil)
	if err := r.SetTx(ctx, tx, "sale.browsing_mode", "grid"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if n := len(histRows(t, d)); n != 1 {
		t.Fatalf("rows = %d after commit, want 1", n)
	}
}

func TestHistoryInsertFailureFailsWrite(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	if _, err := d.Exec(`CREATE TRIGGER hist_fail BEFORE INSERT ON setting_change_log BEGIN SELECT RAISE(ABORT,'x'); END`); err != nil {
		t.Fatal(err)
	}
	if err := r.Set(ctx, "sale.browsing_mode", "grid"); err == nil {
		t.Fatal("Set succeeded although the history insert failed")
	}
	if _, ok, _ := r.Get(ctx, "sale.browsing_mode"); ok {
		t.Fatal("value written although history failed")
	}
}

func TestRedaction(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	long := strings.Repeat("é", 257)
	_ = r.Set(ctx, "store.name", "Secret Shop")
	_ = r.Set(ctx, "foo.bar", "v")
	_ = r.Set(ctx, "sale.browsing_mode", long)
	_ = r.Set(ctx, "store.city", strings.Repeat("é", 256)) // redact family regardless
	_ = r.Set(ctx, "sale.order_type_prompt", strings.Repeat("é", 256))
	rows := histRows(t, d)
	if len(rows) != 5 {
		t.Fatalf("rows = %d", len(rows))
	}
	for i := 0; i < 3; i++ {
		if rows[i].Redacted != 1 || rows[i].Old.Valid || rows[i].New.Valid {
			t.Errorf("row %d (%s) not redacted: %+v", i, rows[i].Key, rows[i])
		}
	}
	if x := rows[4]; x.Redacted != 0 || x.New.String != strings.Repeat("é", 256) {
		t.Errorf("256-rune value not stored: redacted=%d len=%d", x.Redacted, len([]rune(x.New.String)))
	}
}

func TestReplicaLogsOnlyPerTill(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	if _, err := d.Exec(`INSERT INTO settings (key, value, updated_at) VALUES ('sync.primary_url','http://main',?)`, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	_ = r.Set(ctx, "sale.browsing_mode", "grid")
	if n := len(histRows(t, d)); n != 0 {
		t.Fatalf("replica logged a shop-wide key: %d rows", n)
	}
	if SettingScope("printer.receipt_policy") != SettingPerTill {
		t.Skip("printer.receipt_policy is not per-till in this build")
	}
	_ = r.Set(ctx, "printer.receipt_policy", "always")
	rows := histRows(t, d)
	if len(rows) != 1 || rows[0].Scope != "till" {
		t.Fatalf("rows = %+v, want one till-scope row", rows)
	}
	if err := r.SetIfReplica(ctx, map[string]string{"sale.order_type_prompt": "true"}); err != nil {
		t.Fatal(err)
	}
	if n := len(histRows(t, d)); n != 1 {
		t.Fatalf("SetIfReplica logged: %d rows", n)
	}
}

func TestActorAndSource(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	_ = r.Set(WithSettingActor(ctx, "manager", "u1"), "sale.browsing_mode", "grid")
	_ = r.Set(ctx, "sale.order_type_prompt", "true")
	actorCtx := WithSettingActor(ctx, "owner", "u9")
	if err := r.SetFromCloud(actorCtx, "kiosk.idle_reset_seconds", "45", nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = r.SetFromCloud(actorCtx, "foo.unregistered", "x", nil, nil) // non-registry fallback path
	rows := histRows(t, d)
	if len(rows) != 4 {
		t.Fatalf("rows = %d", len(rows))
	}
	if x := rows[0]; x.Source != "user" || x.Role != "manager" || x.Ref != "u1" {
		t.Errorf("row0 = %+v", x)
	}
	if x := rows[1]; x.Source != "user" || x.Role != "system" || x.Ref != "" {
		t.Errorf("row1 = %+v", x)
	}
	for _, x := range rows[2:] {
		if x.Source != "remote" || x.Role != "system" || x.Ref != "" {
			t.Errorf("remote row = %+v", x)
		}
	}
	// Template stamping.
	tctx := WithSettingGroup(WithSettingSource(ctx, SettingSourceShopTypeApply, "cafe", 3))
	_ = r.SetMany(tctx, map[string]string{"sale.browsing_mode": "list"})
	rows = histRows(t, d)
	if x := rows[len(rows)-1]; x.Source != "shop_type_apply" || x.TemplateID.String != "cafe" || x.TemplateVer.Int64 != 3 {
		t.Errorf("template row = %+v", x)
	}
}

func TestPruneSettingHistory(t *testing.T) {
	_, d := historyRepo(t)
	ctx := context.Background()
	now := time.Now().UTC()
	insert := func(n int, age time.Duration) {
		at := now.Add(-age).Format("2006-01-02T15:04:05.000Z")
		tx, _ := d.Begin()
		for i := 0; i < n; i++ {
			if _, err := tx.Exec(`INSERT INTO setting_change_log (entry_id, at, group_id, scope, kind, key, source)
				VALUES (lower(hex(randomblob(16))), ?, 'g', 'shop', 'setting', 'k', 'user')`, at); err != nil {
				t.Fatal(err)
			}
		}
		tx.Commit()
	}
	count := func() int {
		var n int
		d.QueryRow(`SELECT COUNT(*) FROM setting_change_log`).Scan(&n)
		return n
	}
	// 6,000 rows older than 7 days keep the newest 5,000.
	insert(6000, 10*24*time.Hour)
	res, err := PruneSettingHistory(ctx, d, now)
	if err != nil || res.Ceiling || count() != 5000 {
		t.Fatalf("after floor prune: n=%d res=%+v err=%v", count(), res, err)
	}
	// Rows older than 90 days go regardless of count.
	insert(10, 100*24*time.Hour)
	if _, err := PruneSettingHistory(ctx, d, now); err != nil || count() != 4990 { // the 10 aged rows count toward the newest 5,000, so 10 younger ones leave too
		t.Fatalf("after age prune: n=%d err=%v", count(), err)
	}
	var old int
	d.QueryRow(`SELECT COUNT(*) FROM setting_change_log WHERE at < ?`, now.Add(-90*24*time.Hour).Format("2006-01-02T15:04:05.000Z")).Scan(&old)
	if old != 0 {
		t.Fatalf("%d rows older than 90 days remain", old)
	}
	// Recent rows are kept up to the 20,000 ceiling.
	insert(25000, time.Hour)
	res, err = PruneSettingHistory(ctx, d, now)
	if err != nil || !res.Ceiling || count() != 20000 {
		t.Fatalf("after ceiling prune: n=%d res=%+v err=%v", count(), res, err)
	}
}

func TestPruneThrottledHourly(t *testing.T) {
	r, d := historyRepo(t)
	ctx := context.Background()
	base := time.Now().UTC()
	cur := base
	orig := settingHistoryNow
	settingHistoryNow = func() time.Time { return cur }
	t.Cleanup(func() { settingHistoryNow = orig })
	resetSettingHistoryThrottle(d)

	oldAt := base.Add(-100 * 24 * time.Hour).Format("2006-01-02T15:04:05.000Z")
	seedOld := func() {
		if _, err := d.Exec(`INSERT INTO setting_change_log (entry_id, at, group_id, scope, kind, key, source)
			VALUES (lower(hex(randomblob(16))), ?, 'g', 'shop', 'setting', 'k', 'user')`, oldAt); err != nil {
			t.Fatal(err)
		}
	}
	countOld := func() int {
		var n int
		d.QueryRow(`SELECT COUNT(*) FROM setting_change_log WHERE at = ?`, oldAt).Scan(&n)
		return n
	}
	seedOld()
	_ = r.Set(ctx, "sale.browsing_mode", "a") // first write prunes
	if countOld() != 0 {
		t.Fatal("first write did not prune")
	}
	seedOld()
	cur = base.Add(30 * time.Minute)
	_ = r.Set(ctx, "sale.browsing_mode", "b") // throttled
	if countOld() != 1 {
		t.Fatal("pruned again within the hour")
	}
	cur = base.Add(61 * time.Minute)
	_ = r.Set(ctx, "sale.browsing_mode", "c")
	if countOld() != 0 {
		t.Fatal("did not prune after an hour")
	}
}
