package data

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/db"
)

// ADR-0259.

func TestOrderNoLetter_Alphabet(t *testing.T) {
	for n, want := range map[int]string{0: "", 1: "A", 2: "B", 3: "C", 9: "J", 21: "Z", 22: "AA", 23: "AB", 42: "AZ", 43: "BA"} {
		if got := OrderNoLetter(n); got != want {
			t.Errorf("OrderNoLetter(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestIssueLocationDisplayNo_OneSortedSequenceAndIdempotent(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	issue := func(sale string) string {
		n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, sale, "reg-none")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Two tills (A and B) interleaving: one running number for both.
	got := []string{issue("sA1"), issue("sB1"), issue("sA2")}
	if got[0] != "1" || got[1] != "2" || got[2] != "3" {
		t.Fatalf("sequence = %v, want 1 2 3", got)
	}
	// A retry for the same sale id returns the same number, no new one.
	if n := issue("sB1"); n != "2" {
		t.Fatalf("retry gave %q, want the same 2", n)
	}
	if n := issue("sA3"); n != "4" {
		t.Fatalf("after a retry the next is %q, want 4 (no number lost to the retry)", n)
	}
}

func TestIssueLocationDisplayNo_WrapsAt999AndSkipsHeld(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "loc:", 998, ""); err != nil {
		t.Fatal(err)
	}
	openOrder(t, dbx, "held1", "1", time.Now())
	var got []string
	for i := 0; i < 3; i++ {
		n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s"+strconv.Itoa(i), "")
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, n)
	}
	if got[0] != "999" || got[1] != "2" || got[2] != "3" {
		t.Fatalf("got %v, want 999 then wrap to 2 (1 is held) then 3", got)
	}
}

func TestNextOfflineDisplayNo_LetterAndOwnCount(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	setRestoreSetting(t, dbx, "sync.receipt_prefix", "2-")
	ctx := context.Background()
	for i := 1; i <= 99; i++ {
		n, err := dbx.repo.NextOfflineDisplayNo(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if n != "B"+strconv.Itoa(i) {
			t.Fatalf("offline number %d = %q", i, n)
		}
	}
	if n, _ := dbx.repo.NextOfflineDisplayNo(ctx, nil); n != "B1" {
		t.Fatalf("after 99 got %q, want B1", n)
	}
}

func TestOrderNoLocationEligible_OnlyWhenEveryTillReports(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	if orderNoLocationEligible(ctx, dbx.d.DB) {
		t.Fatal("no additional till: the shared sequence must not start")
	}
	a, err := tills.InsertTill(ctx, "A", "h1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := tills.InsertTill(ctx, "B", "h2")
	if err != nil {
		t.Fatal(err)
	}
	_ = tills.RecordTillCapabilities(ctx, a, []string{OrderNoLocationCap}, time.Now())
	if orderNoLocationEligible(ctx, dbx.d.DB) {
		t.Fatal("till B has not reported: must stay off")
	}
	_ = tills.RecordTillCapabilities(ctx, b, []string{"x", OrderNoLocationCap}, time.Now())
	if !orderNoLocationEligible(ctx, dbx.d.DB) {
		t.Fatal("every till reports: must be on")
	}
}

// Review 2026-12-13: the main till's issuer is called from the LAN route with
// no transaction of the caller. Requests from several tills at once must still
// get distinct numbers, and one sale id asked twice at once the same number.
func TestIssueLocationDisplayNo_ConcurrentAsksNeverShareANumber(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	const n = 24
	got := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// every sale id is asked for twice (a retry racing its first ask)
			got[i], errs[i] = dbx.repo.IssueLocationDisplayNo(ctx, nil, "sale-"+strconv.Itoa(i/2), "reg1")
		}(i)
	}
	wg.Wait()
	bySale := map[string]string{}
	seen := map[string]string{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("issue %d: %v", i, errs[i])
		}
		sale := "sale-" + strconv.Itoa(i/2)
		if prev, ok := bySale[sale]; ok && prev != got[i] {
			t.Fatalf("%s got two numbers: %s and %s", sale, prev, got[i])
		}
		bySale[sale] = got[i]
		if other, ok := seen[got[i]]; ok && other != sale {
			t.Fatalf("number %s was given to both %s and %s", got[i], other, sale)
		}
		seen[got[i]] = sale
	}
	if len(seen) != n/2 {
		t.Fatalf("%d distinct numbers for %d sales", len(seen), n/2)
	}
}

// A sale with no register, or a register with no location, in a shop that has
// one location shares that location's sequence (never a second one from 1).
func TestIssueLocationDisplayNo_UnknownRegisterUsesTheOnlyLocation(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	if _, err := dbx.d.DB.ExecContext(ctx, `UPDATE registers SET location_id = 'loc1' WHERE id = 'reg1'`); err != nil {
		t.Fatal(err)
	}
	a, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s1", "reg1")
	if err != nil {
		t.Fatal(err)
	}
	b, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s2", "")
	if err != nil {
		t.Fatal(err)
	}
	c, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s3", "reg-unknown")
	if err != nil {
		t.Fatal(err)
	}
	if a != "1" || b != "2" || c != "3" {
		t.Fatalf("got %s %s %s, want one sequence 1 2 3", a, b, c)
	}
}

// The idempotency rows are bounded: a row older than a week is dropped.
func TestIssueLocationDisplayNo_OldIdempotencyRowsArePruned(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-8 * 24 * time.Hour).Format(time.RFC3339)
	if _, err := dbx.d.DB.ExecContext(ctx, `INSERT INTO order_no_issued (sale_id, location_id, display_no, issued_at) VALUES ('ancient', '', '7', ?)`, old); err != nil {
		t.Fatal(err)
	}
	if _, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "fresh", ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := dbx.d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM order_no_issued`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d (%v), want only the fresh one", n, err)
	}
}

// closeDay archives an end-of-day close n days before today (distinct local
// days: the double-close guard allows one close per day). A larger n is an
// earlier close, so call it with decreasing n.
func closeDay(t *testing.T, dbx *posTestDB, n int) {
	t.Helper()
	at := time.Now().AddDate(0, 0, -n)
	ok, err := dbx.repo.ArchiveReport(context.Background(), "eod", "close-"+strconv.Itoa(n), []byte(`{}`), "", "", at)
	if err != nil || !ok {
		t.Fatalf("archive close %d: ok=%v err=%v", n, ok, err)
	}
}

func inForce(dbx *posTestDB) bool {
	return dbx.repo.OrderNoLocationActiveIn(context.Background(), nil)
}

// ADR-0259 D7 + Q4: the shared sequence switches only at a day close.
func TestOrderNoInForce_CapMidPeriodWaitsForClose(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	id, err := tills.InsertTill(ctx, "A", "h1")
	if err != nil {
		t.Fatal(err)
	}
	if inForce(dbx) {
		t.Fatal("till without the capability: must be off")
	}
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	if inForce(dbx) {
		t.Fatal("capability arrived mid-period: must stay off until the close")
	}
	if no, on, err := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "route-0", "reg1"); err != nil || on || no != "" {
		t.Fatalf("route mid-period = %q %v %v, want not in force", no, on, err)
	}
	closeDay(t, dbx, 3)
	if !inForce(dbx) {
		t.Fatal("after the close: must be on")
	}
	no, err := dbx.repo.AllocateOrderNo(ctx, nil, "main-1", "reg1", OrderNoLegacy, "")
	if err != nil || no != "1" {
		t.Fatalf("main till first number = %q %v, want 1", no, err)
	}
	if no, on, err := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "route-1", "reg1"); err != nil || !on || no != "2" {
		t.Fatalf("route number = %q %v %v, want 2", no, on, err)
	}
}

func TestOrderNoInForce_StaysOnUntilNextClose(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	id, _ := tills.InsertTill(ctx, "A", "h1")
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	closeDay(t, dbx, 5)
	if !inForce(dbx) {
		t.Fatal("capable till after a close: must be on")
	}
	_ = tills.RecordTillCapabilities(ctx, id, nil, time.Now())
	if !inForce(dbx) {
		t.Fatal("caps cleared mid-period: must stay on")
	}
	if _, err := tills.InsertTill(ctx, "B", "h2"); err != nil {
		t.Fatal(err)
	}
	if !inForce(dbx) {
		t.Fatal("non-capable till enrolled mid-period: must stay on")
	}
	if _, on, _ := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "r1", "reg1"); !on {
		t.Fatal("route must still issue until the close")
	}
	closeDay(t, dbx, 2)
	if inForce(dbx) {
		t.Fatal("after the next close with a non-capable till: must be off")
	}
	if _, on, _ := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "r2", "reg1"); on {
		t.Fatal("route must answer not active after the switch-off")
	}
}

func TestOrderNoInForce_SwitchOnRestartsAtOneUnderLifetime(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	id, _ := tills.InsertTill(ctx, "A", "h1")
	if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "loc:", 412, ""); err != nil {
		t.Fatal(err)
	}
	if inForce(dbx) {
		t.Fatal("no capability yet: off")
	}
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	closeDay(t, dbx, 4)
	no, on, err := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "s1", "")
	if err != nil || !on || no != "1" {
		t.Fatalf("switch-on number = %q %v %v, want 1 (not 413)", no, on, err)
	}
	closeDay(t, dbx, 1)
	no, on, err = dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "s2", "")
	if err != nil || !on || no != "2" {
		t.Fatalf("later close without a switch = %q %v %v, want 2", no, on, err)
	}
}

func TestOrderNoInForce_DecisionSurvivesRestart(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	id, _ := tills.InsertTill(ctx, "A", "h1")
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	closeDay(t, dbx, 2)
	if !inForce(dbx) {
		t.Fatal("on after the close")
	}
	_ = tills.RecordTillCapabilities(ctx, id, nil, time.Now())
	restarted := NewPOSRepo(dbx.d.DB)
	if !restarted.OrderNoLocationActiveIn(ctx, nil) {
		t.Fatal("a restarted till must keep the stored decision after a mid-period cap change")
	}
}

func TestOrderNoInForce_FirstReadAdoptsLiveState(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	id, _ := tills.InsertTill(ctx, "A", "h1")
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "loc:", 5, ""); err != nil {
		t.Fatal(err)
	}
	if !inForce(dbx) {
		t.Fatal("first read on an upgraded till must adopt the live state (on)")
	}
	no, on, err := dbx.repo.IssueLocationDisplayNoIfInForce(ctx, "s1", "")
	if err != nil || !on || no != "6" {
		t.Fatalf("upgrade continuity: %q %v %v, want 6 (no reset)", no, on, err)
	}
}

func TestOrderNoInForce_AdditionalTillNeverLatches(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	setRestoreSetting(t, dbx, "sync.primary_url", "http://main.local:8080")
	tills := NewTillsRepo(dbx.d.DB)
	id, _ := tills.InsertTill(ctx, "A", "h1")
	_ = tills.RecordTillCapabilities(ctx, id, []string{OrderNoLocationCap}, time.Now())
	closeDay(t, dbx, 2)
	if inForce(dbx) {
		t.Fatal("an additional till is never the issuer")
	}
	var n int
	if err := dbx.d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM number_series WHERE kind = 'order_no_gate'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("gate rows = %d (%v), want none", n, err)
	}
}

// ADR-0259 D3: the counter and the idempotency token live in the database, so
// a restart neither reuses a number nor spends a second one on a retry.
func TestIssueLocationDisplayNo_RestartKeepsCounterAndToken(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
	ctx := context.Background()
	for i, sale := range []string{"s1", "s2"} {
		n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, sale, "")
		if err != nil || n != strconv.Itoa(i+1) {
			t.Fatalf("%s = %q, %v, want %d", sale, n, err, i+1)
		}
	}
	// A restart: close the database and reopen the same file; nothing but the
	// file carries over.
	var path string
	if err := dbx.d.DB.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name = 'main'`).Scan(&path); err != nil || path == "" {
		t.Fatalf("database file path = %q, %v", path, err)
	}
	if err := dbx.d.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	fresh := NewPOSRepo(reopened.DB)
	if n, err := fresh.IssueLocationDisplayNo(ctx, nil, "s2", ""); err != nil || n != "2" {
		t.Fatalf("retry of s2 after restart = %q, %v, want the same 2", n, err)
	}
	if n, err := fresh.IssueLocationDisplayNo(ctx, nil, "s3", ""); err != nil || n != "3" {
		t.Fatalf("s3 after restart = %q, %v, want 3 (counter kept, retry spent no number)", n, err)
	}
}

// ADR-0259 D3/D4: the location sequence restarts at a day close under
// trading_period_reset and keeps going under lifetime_no_reset.
func TestIssueLocationDisplayNo_DayClose(t *testing.T) {
	cases := []struct {
		name     string
		lifetime bool
		heldOld  bool
		want     string
	}{
		{"reset", false, true, "1"},
		{"lifetime", true, false, "4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			if tc.lifetime {
				setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
			}
			ctx := context.Background()
			for i, sale := range []string{"s1", "s2", "s3"} {
				if n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, sale, ""); err != nil || n != strconv.Itoa(i+1) {
					t.Fatalf("%s = %q, %v, want %d", sale, n, err, i+1)
				}
			}
			if tc.heldOld {
				// Still open, but from before the close: it must not block 1.
				openOrder(t, dbx, "old", "1", time.Now().AddDate(0, 0, -2))
			}
			closeDay(t, dbx, 1)
			n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s4", "")
			if err != nil || n != tc.want {
				t.Fatalf("after the close s4 = %q, %v, want %q", n, err, tc.want)
			}
			next := "2"
			if tc.lifetime {
				next = "5"
			}
			if n, err := dbx.repo.IssueLocationDisplayNo(ctx, nil, "s5", ""); err != nil || n != next {
				t.Fatalf("s5 = %q, %v, want %q", n, err, next)
			}
		})
	}
}

// ADR-0259 D3/D4: the lane (letter) and the location counter wrap past the
// numbers that still hold an open order, never past a different range.
func TestOrderNoHeldSkips_LaneAndCounter(t *testing.T) {
	ctx := context.Background()
	next := func(t *testing.T, dbx *posTestDB, f func() (string, error), want ...string) {
		t.Helper()
		for i, w := range want {
			got, err := f()
			if err != nil || got != w {
				t.Fatalf("number %d = %q, %v, want %q", i+1, got, err, w)
			}
		}
	}
	lane := func(dbx *posTestDB) func() (string, error) {
		return func() (string, error) { return dbx.repo.NextOfflineDisplayNo(ctx, nil) }
	}
	loc := func(dbx *posTestDB) func() (string, error) {
		return func() (string, error) { return dbx.repo.IssueLocationDisplayNo(ctx, nil, "", "") }
	}
	laneDB := func(t *testing.T, lifetime bool) *posTestDB {
		dbx := newPOSLifecycleTestDB(t)
		setRestoreSetting(t, dbx, "sync.receipt_prefix", "2-")
		if lifetime {
			setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
		}
		return dbx
	}

	t.Run("lane day close", func(t *testing.T) {
		dbx := laneDB(t, false)
		next(t, dbx, lane(dbx), "B1", "B2", "B3", "B4", "B5")
		closeDay(t, dbx, 1)
		next(t, dbx, lane(dbx), "B1")
	})
	t.Run("lane wrap skips own held", func(t *testing.T) {
		dbx := laneDB(t, true)
		if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "lane", 98, ""); err != nil {
			t.Fatal(err)
		}
		openOrder(t, dbx, "h", "B1", time.Now())
		next(t, dbx, lane(dbx), "B99", "B2")
	})
	t.Run("plain held does not block lane", func(t *testing.T) {
		dbx := laneDB(t, true)
		if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "lane", 98, ""); err != nil {
			t.Fatal(err)
		}
		openOrder(t, dbx, "h", "1", time.Now())
		next(t, dbx, lane(dbx), "B99", "B1")
	})
	t.Run("location wrap skips held counter order", func(t *testing.T) {
		dbx := newPOSLifecycleTestDB(t)
		setRestoreSetting(t, dbx, SaleDisplayNoSchemeKey, DisplayNoSchemeLifetimeNoReset)
		setRestoreSetting(t, dbx, "sync.receipt_prefix", "1-")
		if err := storeSeries(ctx, dbx.d.DB, numberKindOrder, "loc:", 998, ""); err != nil {
			t.Fatal(err)
		}
		o, err := NewKioskCounterOrdersRepo(dbx.d.DB).Create(ctx, KioskCounterOrder{
			Status: KioskCounterOrderStatusHeld,
			Lines:  []KioskCounterOrderLine{{Name: "Tea", Qty: 1}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if o.DisplayNo != "C-1" {
			t.Fatalf("counter order = %q, want C-1", o.DisplayNo)
		}
		next(t, dbx, loc(dbx), "999", "2")
	})
}
