package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

type recordEnv struct {
	*pfEnv
	answer string
	asked  []map[string]any
}

func newRecordEnv(t *testing.T) *recordEnv {
	t.Helper()
	e := &recordEnv{pfEnv: newPFEnv(t), answer: `{"status":"recorded"}`}
	e.listen(t, e.dp)
	return e
}

// listen makes the shop's signer take records.
func (e *recordEnv) listen(t *testing.T, dp *common.Deps) {
	t.Helper()
	const id = "com.test.signer"
	if _, err := dp.Db.Exec(`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hook-record', ?, ?, 'record', 1)`, id, plugins.FiscalRecordAskEvent); err != nil {
		t.Fatal(err)
	}
	h := func(_ context.Context, ev plugins.Event) (json.RawMessage, error) {
		m := map[string]any{}
		if err := json.Unmarshal(ev.Payload, &m); err != nil {
			t.Error(err)
		}
		e.asked = append(e.asked, m)
		return json.RawMessage(e.answer), nil
	}
	if _, err := plugins.SharedBus(dp.Db).SubscribeWithHandler(context.Background(), id, []string{plugins.FiscalRecordAskEvent}, h); err != nil {
		t.Fatal(err)
	}
}

func (e *recordEnv) audited(t *testing.T, action string) int {
	t.Helper()
	var n int
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ut-docs#8927: the signer hears of a closed day once; a repeated close is no
// second closing.
func TestFiscalRecord_DayClose(t *testing.T) {
	e := newRecordEnv(t)
	rep, created, err := generateEOD(t.Context(), e.dp, "system", "", "")
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	if len(e.asked) != 1 || e.asked[0]["kind"] != "day_close" || e.asked[0]["record_id"] != "day-"+rep.To {
		t.Fatalf("asked %v", e.asked)
	}
	if at, err := time.Parse(time.RFC3339, e.asked[0]["at"].(string)); err != nil || at.Location() != time.UTC {
		t.Errorf("at = %v, %v", e.asked[0]["at"], err)
	}
	if _, created, err := generateEOD(t.Context(), e.dp, "system", "", ""); err != nil || created {
		t.Fatalf("second close: %v, %v", created, err)
	}
	retryFiscalDayClose(t.Context(), e.dp, time.Now().Add(time.Hour))
	if len(e.asked) != 1 || e.audited(t, "fiscal_day_close_recorded") != 1 {
		t.Errorf("asked %d times, %d recorded", len(e.asked), e.audited(t, "fiscal_day_close_recorded"))
	}
}

// An outage never fails the close. The same closing is sent again later, under
// the same id and time, until it is taken.
func TestFiscalRecord_DayCloseIsRepeatedAfterAnOutage(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	if _, created, err := generateEOD(t.Context(), e.dp, "system", "", ""); err != nil || !created {
		t.Fatalf("the close failed: %v, %v", created, err)
	}
	now := time.Now()
	retryFiscalDayClose(t.Context(), e.dp, now.Add(time.Minute))
	if len(e.asked) != 1 {
		t.Fatalf("asked %d times within a minute", len(e.asked))
	}
	retryFiscalDayClose(t.Context(), e.dp, now.Add(20*time.Minute))
	e.answer = `{"status":"recorded"}`
	retryFiscalDayClose(t.Context(), e.dp, now.Add(40*time.Minute))
	retryFiscalDayClose(t.Context(), e.dp, now.Add(60*time.Minute))
	if len(e.asked) != 3 {
		t.Fatalf("asked %d times, want 3", len(e.asked))
	}
	for _, a := range e.asked[1:] {
		if a["record_id"] != e.asked[0]["record_id"] || a["at"] != e.asked[0]["at"] {
			t.Errorf("another closing was sent: %v, first %v", a, e.asked[0])
		}
	}
}

// A closing that was never taken is replaced by the next one, and that is
// written down.
func TestFiscalRecord_NextDayCloseReplacesAMissedOne(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalDayClose(t.Context(), e.dp, "2020-01-01T20:00:00Z", time.Date(2020, 1, 1, 20, 0, 0, 0, time.UTC))
	recordFiscalDayClose(t.Context(), e.dp, "2020-01-02T20:00:00Z", time.Date(2020, 1, 2, 20, 0, 0, 0, time.UTC))
	if e.audited(t, "fiscal_day_close_missed") != 1 {
		t.Error("the missed closing left no trace")
	}
	e.answer = `{"status":"recorded"}`
	retryFiscalDayClose(t.Context(), e.dp, time.Now().Add(time.Hour))
	if last := e.asked[len(e.asked)-1]; last["record_id"] != "day-2020-01-02T20:00:00Z" {
		t.Errorf("sent %v", last)
	}
}

// Without a signer that takes records, or one that does not need them, nothing
// waits and nothing is repeated.
func TestFiscalRecord_NobodyToTell(t *testing.T) {
	plain := newPFEnv(t)
	if _, created, err := generateEOD(t.Context(), plain.dp, "system", "", ""); err != nil || !created {
		t.Fatalf("%v, %v", created, err)
	}
	if v := plain.get(t, keyFiscalDayClosePending); v != "" {
		t.Errorf("pending %q without a signer", v)
	}
	e := newRecordEnv(t)
	e.answer = `{"status":"not-supported"}`
	recordFiscalDayClose(t.Context(), e.dp, "2020-01-01T20:00:00Z", time.Date(2020, 1, 1, 20, 0, 0, 0, time.UTC))
	retryFiscalDayClose(t.Context(), e.dp, time.Now().Add(time.Hour))
	if len(e.asked) != 1 {
		t.Errorf("asked %d times", len(e.asked))
	}
}

// Cash put in or taken out is told once, with its sign and no free text. What
// the signer did not take is marked; the money has moved all the same.
func TestFiscalRecord_CashMovement(t *testing.T) {
	e := newRecordEnv(t)
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", "skim", money.FromMinor(-1250), 0)
	if len(e.asked) != 1 || e.asked[0]["kind"] != "cash_movement" || e.asked[0]["record_id"] != "m-1" || e.asked[0]["movement"] != "skim" || e.asked[0]["amount_minor"] != float64(-1250) {
		t.Fatalf("asked %v", e.asked)
	}
	if e.audited(t, "fiscal_cash_movement_recorded") != 1 {
		t.Error("no record of the answer")
	}
	for _, bad := range []string{`{"status":"unreachable"}`, `nonsense`, `{"status":"ok"}`} {
		e.answer = bad
		recordFiscalCashMovement(t.Context(), e.dp, "m-2", "skim", money.FromMinor(100), 0)
	}
	if e.audited(t, "fiscal_cash_movement_not_recorded") != 3 {
		t.Errorf("%d marked", e.audited(t, "fiscal_cash_movement_not_recorded"))
	}
}

// Every way to move cash tells the signer: payout, cash in, deposit refund and
// the cash taken out when a shift closes.
func TestFiscalRecord_EveryCashMovementIsTold(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newShiftsAPITestDeps(t)
	dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	seedFiscalSignPluginRows(t, dp, "com.test.signer", true)
	e := &recordEnv{answer: `{"status":"unreachable"}`}
	e.listen(t, dp)
	if _, err := dp.Db.Exec(`INSERT INTO registers(id,name,is_active) VALUES('reg1','Front Till',1)`); err != nil {
		t.Fatal(err)
	}
	post := func(path, body string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, auth.WithUser(req, auth.User{ID: "user1"}))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	post("/api/shifts/open", `{"register_id":"reg1","cashier_id":"user1","opening_cash":5000}`)
	var shift string
	if err := dp.Db.QueryRow(`SELECT id FROM shifts LIMIT 1`).Scan(&shift); err != nil {
		t.Fatal(err)
	}
	post("/api/shifts/adjustment", `{"shift_id":"`+shift+`","type":"payout","amount":-500,"reason":"secret words"}`)
	post("/api/shifts/adjustment", `{"shift_id":"`+shift+`","type":"adjustment","amount":700,"reason":"x"}`)
	dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 1900 })
	if _, err := dp.Db.Exec(`UPDATE tax_codes SET is_active = 0; INSERT INTO tax_codes(id,name,rate_basis_points,is_active) VALUES('t19','Deposit 19',1900,1),('t7','Deposit 7',700,1)`); err != nil {
		t.Fatal(err)
	}
	// ut-docs#8927: the VAT of a deposit follows the goods; the shop's own rate
	// unless staff chose another one of the shop's rates.
	post("/api/shifts/pfandrueckgabe", `{"amount":25}`)
	post("/api/shifts/pfandrueckgabe", `{"amount":15,"tax_rate_bp":700}`)
	bad := httptest.NewRequest(http.MethodPost, "/api/shifts/pfandrueckgabe", strings.NewReader(`{"amount":15,"tax_rate_bp":1234}`))
	bad.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	mux.ServeHTTP(badRec, auth.WithUser(bad, auth.User{ID: "user1"}))
	if badRec.Code != http.StatusBadRequest {
		t.Errorf("a rate the shop does not have: %d", badRec.Code)
	}
	// While the till sells for real, a deposit refund is refused before anything
	// is paid out: the signing service cannot record one yet (ut-docs#8927).
	setReal := func(v string) {
		if _, err := dp.Db.Exec(`INSERT INTO settings(key, value) VALUES('fiscal.system_of_record', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, v); err != nil {
			t.Fatal(err)
		}
	}
	setReal("true")
	asked, moved := len(e.asked), 0
	count := func() (n int) {
		if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'cash_adjustment'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	moved = count()
	real := httptest.NewRequest(http.MethodPost, "/api/shifts/pfandrueckgabe", strings.NewReader(`{"amount":25,"tax_rate_bp":1900}`))
	real.Header.Set("Content-Type", "application/json")
	realRec := httptest.NewRecorder()
	mux.ServeHTTP(realRec, auth.WithUser(real, auth.User{ID: "user1"}))
	if realRec.Code != http.StatusConflict || !strings.Contains(realRec.Body.String(), "Nothing was paid out") || len(e.asked) != asked || count() != moved {
		t.Errorf("deposit refund on a till that sells for real: %d %s", realRec.Code, realRec.Body.String())
	}
	setReal("false")
	post("/api/shifts/close", `{"shift_id":"`+shift+`","closing_cash":5160,"skim":3000}`)
	want := []float64{-500, 700, -25, -15, -3000}
	rates := []any{nil, nil, float64(1900), float64(700), nil}
	moves := []string{"payout", "adjustment", "deposit_refund", "deposit_refund", "skim"}
	if len(e.asked) != len(want) {
		t.Fatalf("asked %v", e.asked)
	}
	ids := map[any]bool{}
	for i, a := range e.asked {
		ids[a["record_id"]] = true
		if a["amount_minor"] != want[i] || a["movement"] != moves[i] || a["tax_rate_bp"] != rates[i] || a["kind"] != "cash_movement" || strings.Contains(fmt.Sprint(a), "secret") {
			t.Errorf("%d: %v, want %v", i, a, want[i])
		}
	}
	if len(ids) != len(want) || ids[""] {
		t.Errorf("ids %v", ids)
	}
}

// The deposit window asks for the VAT rate only when a signer needs it and the
// shop has more than one rate.
func TestFiscalRecord_DepositRateChoice(t *testing.T) {
	plain := newPFEnv(t)
	if _, err := plain.dp.Db.Exec(`UPDATE tax_codes SET is_active = 0; INSERT INTO tax_codes(id,name,rate_basis_points,is_active) VALUES('t19','Deposit 19',1900,1),('t19b','Deposit 19 drinks',1900,1),('t7','Deposit 7',700,1)`); err != nil {
		t.Fatal(err)
	}
	if got := depositRates(t.Context(), plain.dp); len(got) != 0 {
		t.Errorf("asked without a signer: %v", got)
	}
	e := newRecordEnv(t)
	if _, err := e.dp.Db.Exec(`UPDATE tax_codes SET is_active = 0; INSERT INTO tax_codes(id,name,rate_basis_points,is_active) VALUES('t19','Deposit 19',1900,1),('t19b','Deposit 19 drinks',1900,1),('t7','Deposit 7',700,1)`); err != nil {
		t.Fatal(err)
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.TaxRateBP = 700 })
	got := depositRates(t.Context(), e.dp)
	if len(got) != 2 || got[0] != (depositRate{BP: 1900, Label: "19%"}) || got[1] != (depositRate{BP: 700, Label: "7%", Default: true}) {
		t.Errorf("rates %+v", got)
	}
}
