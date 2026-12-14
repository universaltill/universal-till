package data

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"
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

func TestOrderNoLocationActive_OnlyWhenEveryTillReports(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	ctx := context.Background()
	tills := NewTillsRepo(dbx.d.DB)
	if dbx.repo.OrderNoLocationActive(ctx) {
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
	if dbx.repo.OrderNoLocationActive(ctx) {
		t.Fatal("till B has not reported: must stay off")
	}
	_ = tills.RecordTillCapabilities(ctx, b, []string{"x", OrderNoLocationCap}, time.Now())
	if !dbx.repo.OrderNoLocationActive(ctx) {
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
