package pages

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#7309 (T22): a payee or a deactivated user never acts at a till
// (shift-open cashier, claimed order-status actor), and a payout names only
// a payout target (ADR-0063 amendment 1).

const shiftCashierRefusal = "This person can&#39;t open a shift."

func TestShiftOpenAndOrderStatusRefusePayeeActor_T22(t *testing.T) {
	t.Run("shift open", func(t *testing.T) {
		t.Setenv("UT_AUTH", "off")
		mux, dp := newShiftsAPITestDeps(t)
		seedShiftRegister(t, dp, "reg1")
		pid, _, err := data.NewAuthRepo(dp.Db).EnsurePayee(t.Context(), "Sam Jones")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone','gone','Gone','cashier',0)`); err != nil {
			t.Fatal(err)
		}
		ch := subscribeShiftEvents(t, dp, true)

		for _, id := range []string{pid, "gone", "nope"} {
			rec := postShiftJSON(t, mux, "/api/shifts/open", `{"register_id":"reg1","cashier_id":"`+id+`","opening_cash":0}`)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "This person can't open a shift.") {
				t.Fatalf("json open for %q: %d %s", id, rec.Code, rec.Body.String())
			}
			rec = postShiftForm(t, mux, "/api/shifts/open", "register_id=reg1&opening_cash=0&cashier_id="+url.QueryEscape(id))
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), shiftCashierRefusal) {
				t.Fatalf("form open for %q: %d %s", id, rec.Code, rec.Body.String())
			}
		}
		var n int
		if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM shifts`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("shifts rows = %d (err %v), want 0", n, err)
		}
		assertNoShiftEvent(t, ch)

		// Positive: an active user, and the session default (system, auth off).
		rec := postShiftJSON(t, mux, "/api/shifts/open", `{"register_id":"reg1","cashier_id":"cashier1","opening_cash":0}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("active cashier: %d %s", rec.Code, rec.Body.String())
		}
		if _, err := dp.Db.Exec(`DELETE FROM shifts`); err != nil {
			t.Fatal(err)
		}
		rec = postShiftJSON(t, mux, "/api/shifts/open", `{"register_id":"reg1","opening_cash":0}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("session default (system): %d %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("order status actor", func(t *testing.T) {
		mux, dp, dbase := newSyncOrdersTestDeps(t)
		seedSyncOrdersTill(t, dp, "Till 2", "bearer-t2")
		seedOrderStatusTestSale(t, dbase, "sale-t22", "R-T22")
		pid, _, err := data.NewAuthRepo(dp.Db).EnsurePayee(t.Context(), "Sam Jones")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dbase.DB.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone','gone','Gone','cashier',0)`); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{pid, "gone"} {
			form := url.Values{"status": {"preparing"}, "actor_id": {id}}
			req := httptest.NewRequest(http.MethodPost, "/api/sync/orders/R-T22/status", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Authorization", "Bearer bearer-t2")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid actor") {
				t.Fatalf("actor %q: %d %s", id, rec.Code, rec.Body.String())
			}
		}
		var n int
		if err := dbase.DB.QueryRow(`SELECT COUNT(*) FROM order_status_events WHERE receipt_no='R-T22'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("journal rows = %d (err %v), want 0", n, err)
		}
		if err := dbase.DB.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_id='R-T22' AND action='order_status_changed'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("audit rows = %d (err %v), want 0", n, err)
		}
	})
}

func TestPayoutTargetRefusesSystemKioskInactive_T22(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	setReportsCountry(t, dp, "TR")
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone','gone','Gone Worker','cashier',0),('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO yuzde_usulu_pool_collections(id,amount_minor,collected_at,basis_note,recorded_by,local_date) VALUES('pc1',100000,datetime('now'),'x','mgr1',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	today := nowDate()
	for _, st := range []string{"tip", "yuzde_usulu_pool"} {
		for _, id := range []string{"system", "kiosk", "gone"} {
			form := url.Values{"date": {today}, "cashier_id": {id}, "source_type": {st}, "amount": {"500"}}
			if st == "yuzde_usulu_pool" {
				form.Set("pool_id", "pc1")
			}
			rec := postForm(mux, "/api/reports/worker-allocations", form, mgr)
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "can't receive payouts") {
				t.Fatalf("%s -> %s: %d %s", st, id, rec.Code, rec.Body.String())
			}
		}
	}
	if n := workerAllocationCount(t, dp); n != 0 {
		t.Fatalf("allocations = %d, want 0", n)
	}
	var audits int
	if err := dp.Db.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE action = 'worker_allocation_recorded'`).Scan(&audits); err != nil || audits != 0 {
		t.Fatalf("audit rows = %d (err %v), want 0", audits, err)
	}

	// Payout forms offer only targets.
	for _, tab := range []string{"/ui/reports/tab/tips", "/ui/reports/tab/yuzde-usulu"} {
		body := getWithUser(mux, tab, mgr).Body.String()
		i := strings.Index(body, `name="cashier_id"`)
		if i < 0 {
			t.Fatalf("%s: no payout select", tab)
		}
		sel := body[i:]
		if j := strings.Index(sel, "</select>"); j >= 0 {
			sel = sel[:j]
		}
		for _, bad := range []string{`value="system"`, `value="kiosk"`, `value="gone"`} {
			if strings.Contains(sel, bad) {
				t.Fatalf("%s: payout select offers %s: %s", tab, bad, sel)
			}
		}
		if !strings.Contains(sel, `value="worker1"`) {
			t.Fatalf("%s: payout select lacks worker1: %s", tab, sel)
		}
	}

	// The Worker filter still lists a worker an allocation names after deactivation.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO worker_allocations(id,source_type,source_id,cashier_id,amount_minor,allocated_at,note,local_date) VALUES('wa1','yuzde_usulu_pool','pc1','gone',300,datetime('now'),'',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}
	body := getWithUser(mux, "/ui/reports/tab/yuzde-usulu", mgr).Body.String()
	i := strings.Index(body, `name="cashier"`)
	if i < 0 || !strings.Contains(body[i:], `value="gone"`) {
		t.Fatalf("yuzde Worker filter lost the deactivated worker: %s", body)
	}
}

func TestTipsSuggestDropsNonTargets_T22(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	if _, err := dp.Db.Exec(`INSERT INTO users(id,username,display_name,role,is_active) VALUES('gone','gone','Gone Worker','cashier',0),('worker1','worker1','Worker One','cashier',1)`); err != nil {
		t.Fatal(err)
	}
	installTipsSuggester(t, dp.Db, "tips-t22", true,
		`{"suggestions":[{"user_id":"system","amount_minor":100,"currency":"GBP"},{"user_id":"kiosk","amount_minor":200,"currency":"GBP"},{"user_id":"gone","amount_minor":300,"currency":"GBP"},{"user_id":"worker1","amount_minor":400,"currency":"GBP"}]}`, nil)
	today := nowDate()
	rec := getWithUser(mux, "/api/reports/tips-suggestions?from="+today+"&to="+today, &auth.User{ID: "mgr1", Role: "manager"})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `data-minor="400"`) {
		t.Fatalf("worker1 row missing: %d %s", rec.Code, body)
	}
	for _, bad := range []string{`data-minor="100"`, `data-minor="200"`, `data-minor="300"`} {
		if strings.Contains(body, bad) {
			t.Fatalf("non-target suggestion kept (%s): %s", bad, body)
		}
	}
}

func TestPayoutTargetAcceptsPayee_T22(t *testing.T) {
	t.Setenv("UT_AUTH", "on")
	mux, dp := newReportsPageTestDeps(t)
	ctx := t.Context()
	setReportsCountry(t, dp, "TR")
	authRepo := data.NewAuthRepo(dp.Db)
	pid, _, err := authRepo.EnsurePayee(ctx, "Sam Jones")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO yuzde_usulu_pool_collections(id,amount_minor,collected_at,basis_note,recorded_by,local_date) VALUES('pc1',100000,datetime('now'),'x','mgr1',date('now','localtime'))`); err != nil {
		t.Fatal(err)
	}
	mgr := &auth.User{ID: "mgr1", Role: "manager"}
	today := nowDate()
	for _, st := range []string{"tip", "yuzde_usulu_pool"} {
		form := url.Values{"date": {today}, "cashier_id": {pid}, "source_type": {st}, "amount": {"500"}}
		if st == "yuzde_usulu_pool" {
			form.Set("pool_id", "pc1")
		}
		if rec := postForm(mux, "/api/reports/worker-allocations", form, mgr); rec.Code != http.StatusOK {
			t.Fatalf("%s payout to payee: %d %s", st, rec.Code, rec.Body.String())
		}
	}
	if n := workerAllocationCount(t, dp); n != 2 {
		t.Fatalf("allocations = %d, want 2", n)
	}
	// A retired payee is still refused with the existing worker_retired 409.
	rid, _, err := authRepo.EnsurePayee(ctx, "Old Hand")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `UPDATE users SET username = 'payee:~' || id WHERE id = ?`, rid); err != nil {
		t.Fatal(err)
	}
	rec := postForm(mux, "/api/reports/worker-allocations", url.Values{"date": {today}, "cashier_id": {rid}, "source_type": {"tip"}, "amount": {"500"}}, mgr)
	if rec.Code != http.StatusConflict || strings.Contains(rec.Body.String(), "can't receive payouts") || !strings.Contains(rec.Body.String(), "This worker was removed") {
		t.Fatalf("retired payee: %d %s", rec.Code, rec.Body.String())
	}
}
