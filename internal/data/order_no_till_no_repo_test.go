package data

import (
	"context"
	"fmt"
	"sync"
	"testing"
)

// ut-docs#8210, ADR-0259 D4: an additional till with no till number of its
// own is given the next free one by the main till, for its offline letter.

func offlineNo(t *testing.T, dbx *posTestDB) string {
	t.Helper()
	n, err := dbx.repo.NextOfflineDisplayNo(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestNextOfflineDisplayNo_NoLearnedNumber_NeverA(t *testing.T) {
	for _, prefix := range []string{"M1a2b3c4d-", "", "1-", "R1a2b-", "KB-"} {
		t.Run("prefix_"+prefix, func(t *testing.T) {
			dbx := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, dbx, "sync.receipt_prefix", prefix)
			got := offlineNo(t, dbx)
			// A twin till with the same prefix: what the legacy block gives.
			twin := newPOSLifecycleTestDB(t)
			setRestoreSetting(t, twin, "sync.receipt_prefix", prefix)
			want, err := twin.repo.NextDisplayNo(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if got == "A1" || got != want {
				t.Fatalf("offline number %q: want the legacy block %q, never A1", got, want)
			}
		})
	}
}

func TestNextOfflineDisplayNo_LearnedNumberGivesLetter(t *testing.T) {
	dbx := newPOSLifecycleTestDB(t)
	setRestoreSetting(t, dbx, "sync.receipt_prefix", "M1a2b3c4d-")
	setRestoreSetting(t, dbx, OrderNoTillNoKey, "5")
	if got := offlineNo(t, dbx); got != "E1" {
		t.Fatalf("got %q, want E1", got)
	}
}

func TestNextOfflineDisplayNo_NumberedPrefixUnaffected(t *testing.T) {
	for _, prefix := range []string{"T3-", "3-"} {
		dbx := newPOSLifecycleTestDB(t)
		setRestoreSetting(t, dbx, "sync.receipt_prefix", prefix)
		setRestoreSetting(t, dbx, OrderNoTillNoKey, "5")
		if got := offlineNo(t, dbx); got != "C1" {
			t.Fatalf("prefix %q: got %q, want C1 (stored number ignored)", prefix, got)
		}
	}
}

func TestNextOfflineDisplayNo_TwoMPrefixTills_DifferentLetters(t *testing.T) {
	main := openMigratedDB(t, "main-grants.db")
	tills := NewTillsRepo(main.DB)
	mustExec(t, main, `INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('a', 'A', 'x', 'additional', 'M1a2b3c4d-'), ('b', 'B', 'y', 'additional', 'Maabbccdd-')`)
	ctx := context.Background()
	na, err := tills.GrantOrderNoTillNo(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	nb, err := tills.GrantOrderNoTillNo(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	letters := map[string]bool{}
	for _, n := range []int{na, nb} {
		dbx := newPOSLifecycleTestDB(t)
		setRestoreSetting(t, dbx, "sync.receipt_prefix", "M1a2b3c4d-")
		setRestoreSetting(t, dbx, OrderNoTillNoKey, fmt.Sprint(n))
		l := OrderNoLetter(n)
		if got := offlineNo(t, dbx); got != l+"1" {
			t.Fatalf("n=%d got %q", n, got)
		}
		letters[l] = true
	}
	if len(letters) != 2 || letters["A"] {
		t.Fatalf("letters %v: want two distinct, neither A", letters)
	}
}

func grantDB(t *testing.T, name string) (*TillsRepo, func(q string, a ...any)) {
	t.Helper()
	d := openMigratedDB(t, name)
	return NewTillsRepo(d.DB), func(q string, a ...any) {
		t.Helper()
		if _, err := d.DB.Exec(q, a...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func hwOf(t *testing.T, r *TillsRepo) string {
	t.Helper()
	var v string
	_ = r.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, TillNoHighWaterSettingsKey).Scan(&v)
	return v
}

func TestGrantOrderNoTillNo_NextFreeAboveEverUsed(t *testing.T) {
	r, exec := grantDB(t, "grant-free.db")
	exec(`INSERT INTO settings (key, value) VALUES (?, '5')`, TillNoHighWaterSettingsKey)
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('t2','2','h2','additional','2-'), ('t4','4','h4','additional','T4-'), ('m','M','hm','additional','M1a2b3c4d-')`)
	exec(`INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, total, created_at) VALUES ('s7', '7-000000001', 'completed', 'sale', 'GBP', 1, 1, datetime('now'))`)
	n, err := r.GrantOrderNoTillNo(context.Background(), "m")
	if err != nil || n != 8 {
		t.Fatalf("got %d, %v; want 8", n, err)
	}
	if hw := hwOf(t, r); hw != "8" {
		t.Fatalf("high-water %q, want 8", hw)
	}
}

func TestGrantOrderNoTillNo_Idempotent(t *testing.T) {
	r, exec := grantDB(t, "grant-idem.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m','M','x','additional','M1a2b3c4d-')`)
	ctx := context.Background()
	a, err := r.GrantOrderNoTillNo(ctx, "m")
	if err != nil || a < 2 {
		t.Fatal(a, err)
	}
	hw := hwOf(t, r)
	b, err := r.GrantOrderNoTillNo(ctx, "m")
	if err != nil || b != a || hwOf(t, r) != hw {
		t.Fatalf("second grant %d (first %d), hw %q -> %q", b, a, hw, hwOf(t, r))
	}
}

func TestGrantOrderNoTillNo_NeverReused(t *testing.T) {
	r, exec := grantDB(t, "grant-reuse.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m1','M','h1','additional','M1a2b3c4d-'), ('m2','N','h2','additional','Maabbccdd-')`)
	ctx := context.Background()
	a, err := r.GrantOrderNoTillNo(ctx, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.DeleteTill(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	b, err := r.GrantOrderNoTillNo(ctx, "m2")
	if err != nil || b <= a {
		t.Fatalf("after revoke got %d (first %d), %v; want higher", b, a, err)
	}
}

func TestGrantOrderNoTillNo_NumberedTillGetsNone(t *testing.T) {
	r, exec := grantDB(t, "grant-numbered.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('t3','3','x','additional','3-')`)
	n, err := r.GrantOrderNoTillNo(context.Background(), "t3")
	if err != nil || n != 0 {
		t.Fatalf("got %d, %v; want 0", n, err)
	}
	var c int
	_ = r.db.QueryRow(`SELECT COUNT(*) FROM number_series WHERE kind = 'order_till_no'`).Scan(&c)
	if c != 0 {
		t.Fatalf("%d number_series rows written for a numbered till", c)
	}
}

func TestGrantOrderNoTillNo_EnrolAfterGrantSkipsIt(t *testing.T) {
	r, exec := grantDB(t, "grant-enrol.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m','M','x','additional','M1a2b3c4d-')`)
	ctx := context.Background()
	n, err := r.GrantOrderNoTillNo(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	_, got, _, err := r.EnrolTillPrefix(ctx, "New", "h", TillRoleAdditional, "")
	if err != nil || got <= n {
		t.Fatalf("enrol got %d after grant %d, %v", got, n, err)
	}
}

func TestGrantOrderNoTillNo_ConcurrentGrantsDistinct(t *testing.T) {
	r, exec := grantDB(t, "grant-conc.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('a','A','x','additional','M1a2b3c4d-'), ('b','B','y','additional','Maabbccdd-')`)
	var wg sync.WaitGroup
	got := make([]int, 2)
	errs := make([]error, 2)
	for i, id := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], errs[i] = r.GrantOrderNoTillNo(context.Background(), id)
		}()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || got[0] == got[1] || got[0] < 2 || got[1] < 2 {
		t.Fatalf("got %v, errs %v", got, errs)
	}
}

func TestGrantOrderNoTillNo_ReceiptPrefixUnchanged(t *testing.T) {
	r, exec := grantDB(t, "grant-prefix.db")
	exec(`INSERT INTO tills (id, name, bearer_hash, role, receipt_prefix) VALUES ('m','M','x','additional','M1a2b3c4d-')`)
	if _, err := r.GrantOrderNoTillNo(context.Background(), "m"); err != nil {
		t.Fatal(err)
	}
	var p string
	_ = r.db.QueryRow(`SELECT receipt_prefix FROM tills WHERE id = 'm'`).Scan(&p)
	if p != "M1a2b3c4d-" {
		t.Fatalf("receipt prefix changed to %q", p)
	}
}
