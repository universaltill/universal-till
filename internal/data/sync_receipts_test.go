package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

// ut-docs#3707: the main till's today-only receipt list for replicas
// (GET /api/sync/receipts) and the replica-side view sales.receipts.main.v1.

// syncReceiptsFixture opens a migrated DB with business_day_start 04:00 and a
// pinned clock at 12:00 local today.
func syncReceiptsFixture(t *testing.T) (*db.DB, time.Time) {
	t.Helper()
	dbo, err := db.Open(testsupport.MigratedDBFile(t, "sync-receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dbo.Close() })
	n := time.Now()
	now := time.Date(n.Year(), n.Month(), n.Day(), 12, 0, 0, 0, time.Local)
	prev := coreViewNow
	coreViewNow = func() time.Time { return now }
	t.Cleanup(func() { coreViewNow = prev })
	if err := NewSettingsRepo(dbo.DB).Set(context.Background(), "reports.business_day_start", "04:00"); err != nil {
		t.Fatal(err)
	}
	return dbo, now
}

func seedReceiptSyncSale(t *testing.T, dbo *db.DB, id, status string, at time.Time, total int64) {
	t.Helper()
	mustExec(t, dbo, `INSERT INTO sales(id, receipt_no, status, sale_type, till_id, currency,
		subtotal, discount_total, tax_total, total, created_at) VALUES(?, ?, ?, 'sale', 'till-a', 'GBP', ?, 0, 0, ?, ?)`,
		id, "R-"+id, status, total, total, at.UTC().Format("2006-01-02 15:04:05"))
}

func TestListTodayReceiptsForSync_TodayOnlyNewestFirst(t *testing.T) {
	dbo, now := syncReceiptsFixture(t)
	seedReceiptSyncSale(t, dbo, "yday", "completed", now.Add(-24*time.Hour), 100)
	seedReceiptSyncSale(t, dbo, "a", "completed", now.Add(-5*time.Hour), 200)
	seedReceiptSyncSale(t, dbo, "b", "completed", now.Add(-1*time.Hour), 300)
	seedReceiptSyncSale(t, dbo, "held", "held", now.Add(-30*time.Minute), 400)

	rows, truncated, err := NewPOSRepo(dbo.DB).ListTodayReceiptsForSync(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if got := strings.Join(ids, ","); got != "b,a" || truncated {
		t.Fatalf("ids = %q truncated=%v, want \"b,a\" (today only, newest first) false; yesterday's sale must never appear", got, truncated)
	}
	wantDate := now.Format("2006-01-02")
	if rows[0].BusinessDate != wantDate {
		t.Fatalf("business_date = %q, want %q", rows[0].BusinessDate, wantDate)
	}
}

func TestListTodayReceiptsForSync_RefusesOtherDates(t *testing.T) {
	dbo, now := syncReceiptsFixture(t)
	repo := NewPOSRepo(dbo.DB)
	for _, d := range []string{
		now.AddDate(0, 0, -1).Format("2006-01-02"),
		now.AddDate(0, 0, 1).Format("2006-01-02"),
		"not-a-date",
	} {
		rows, _, err := repo.ListTodayReceiptsForSync(context.Background(), d)
		if !errors.Is(err, ErrSyncReceiptsDate) || rows != nil {
			t.Errorf("date %q: rows=%v err=%v, want nil + ErrSyncReceiptsDate", d, rows, err)
		}
	}
	if _, _, err := repo.ListTodayReceiptsForSync(context.Background(), now.Format("2006-01-02")); err != nil {
		t.Fatalf("today's own date refused: %v", err)
	}
}

func TestListTodayReceiptsForSync_RowCapTruncatesNewestFirst(t *testing.T) {
	dbo, now := syncReceiptsFixture(t)
	for i := 0; i < 5; i++ {
		seedReceiptSyncSale(t, dbo, fmt.Sprintf("s%d", i), "completed", now.Add(-time.Duration(5-i)*time.Hour+30*time.Minute), int64(100+i))
	}
	rows, truncated, err := NewPOSRepo(dbo.DB).listTodayReceiptsForSync(context.Background(), "", 3, SyncReceiptsMaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || !truncated || rows[0].ID != "s4" || rows[2].ID != "s2" {
		t.Fatalf("rows=%d truncated=%v first=%s: want the 3 newest (s4,s3,s2) and truncated", len(rows), truncated, rows[0].ID)
	}
}

func TestListTodayReceiptsForSync_ByteCapTruncates(t *testing.T) {
	dbo, now := syncReceiptsFixture(t)
	for i := 0; i < 5; i++ {
		seedReceiptSyncSale(t, dbo, fmt.Sprintf("s%d", i), "completed", now.Add(-time.Duration(5-i)*time.Hour+30*time.Minute), 100)
	}
	one, _ := json.Marshal(ReceiptViewRow{Lines: []ReceiptViewLine{}, Payments: []ReceiptViewPayment{}})
	rows, truncated, err := NewPOSRepo(dbo.DB).listTodayReceiptsForSync(context.Background(), "", 500, len(one)*2+50)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) >= 5 || len(rows) == 0 || !truncated {
		t.Fatalf("rows=%d truncated=%v: want a byte-capped partial list and truncated", len(rows), truncated)
	}
	if b, _ := json.Marshal(rows); len(b) > len(one)*2+50 {
		t.Fatalf("returned %d bytes, cap %d", len(b), len(one)*2+50)
	}
}

func TestSyncReceiptsFlag_ShopWideNotPerTill(t *testing.T) {
	if SyncReceiptsToReplicasKey != "sync.receipts_to_replicas" {
		t.Fatalf("key = %q", SyncReceiptsToReplicasKey)
	}
	if got := SettingScope(SyncReceiptsToReplicasKey); got != SettingShopWide {
		t.Fatalf("scope = %v, want shop-wide: the replica must see the main till's switch", got)
	}
	if got := SettingScope("sync.bearer"); got != SettingPerTill {
		t.Fatalf("sync.bearer scope = %v, want per-till (the exception must stay exact)", got)
	}
}

func TestSalesReceiptsMainView(t *testing.T) {
	dbo, now := syncReceiptsFixture(t)
	ctx := context.Background()
	seedReceiptSyncSale(t, dbo, "a", "completed", now.Add(-2*time.Hour), 200)
	st := NewSettingsRepo(dbo.DB)

	v, ok := LookupCoreView("sales.receipts.main.v1")
	if !ok || v.Permission != "view:sales" || v.DataClass != DataClassSales {
		t.Fatalf("view = %+v ok=%v, want registered with view:sales / sales class", v, ok)
	}
	args, err := v.ParseArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := args["days_ago"]; has {
		t.Fatalf("args %v: the main view is today only, no days_ago", args)
	}

	calls := 0
	var fetch MainReceiptsFunc = func(ctx context.Context, _ *sql.DB) (MainReceipts, error) {
		calls++
		return MainReceipts{Receipts: []ReceiptViewRow{{ID: "m1"}}}, nil
	}
	prev := SetCoreViewMainReceipts(fetch)
	t.Cleanup(func() { SetCoreViewMainReceipts(prev) })
	run := func() string {
		out, err := RunCoreView(ctx, dbo.DB, v, args, CoreViewMaxResult)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}

	// Main till: its own receipts, never a request.
	if got := run(); !strings.Contains(got, `"id":"a"`) || strings.Contains(got, `"unavailable":true`) || calls != 0 {
		t.Fatalf("main: %s calls=%d, want own receipt a and no fetch", got, calls)
	}

	// Replica, flag off: unavailable and ZERO requests.
	if err := st.Set(ctx, "sync.primary_url", "https://main.lan:8443"); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != `[{"receipts":[],"truncated":false,"unavailable":true,"reason":"disabled"}]` || calls != 0 {
		t.Fatalf("replica flag off: %s calls=%d, want unavailable and 0 requests", got, calls)
	}

	// Replica, flag on: main's receipts through the source.
	if err := st.Set(ctx, SyncReceiptsToReplicasKey, "1"); err != nil {
		t.Fatal(err)
	}
	if got := run(); !strings.Contains(got, `"id":"m1"`) || strings.Contains(got, `"unavailable":true`) || calls != 1 {
		t.Fatalf("replica flag on: %s calls=%d, want m1 and 1 request", got, calls)
	}

	// Exact bytes of an answered call (the plugin parses exactly this).
	SetCoreViewMainReceipts(MainReceiptsFunc(func(context.Context, *sql.DB) (MainReceipts, error) {
		return MainReceipts{Receipts: []ReceiptViewRow{{ID: "m1", Lines: []ReceiptViewLine{}, Payments: []ReceiptViewPayment{}}}}, nil
	}))
	if got, want := run(), `[{"receipts":[{"id":"m1","receipt_no":"","sale_type":"","business_date":"","created_at":"","till_id":"","cashier_id":"","currency":"","subtotal_minor":0,"discount_minor":0,"tax_minor":0,"total_minor":0,"tip_minor":0,"fiscal_signed":false,"lines":[],"payments":[]}],"truncated":false,"unavailable":false}]`; got != want {
		t.Fatalf("answered bytes:\n got  %s\n want %s", got, want)
	}

	// Source failure: unavailable, no error.
	fetch2 := MainReceiptsFunc(func(context.Context, *sql.DB) (MainReceipts, error) { return MainReceipts{}, errors.New("timeout") })
	SetCoreViewMainReceipts(fetch2)
	if got := run(); got != `[{"receipts":[],"truncated":false,"unavailable":true,"reason":"unreachable"}]` {
		t.Fatalf("source error: %s, want unavailable", got)
	}
}
