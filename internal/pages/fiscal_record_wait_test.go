package pages

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#9002: a closing takes the signing service 9 seconds and more. The
// till waits longer for it than for a cash movement.
func TestFiscalRecord_DayCloseWaitsLonger(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	if _, created, err := generateEOD(t.Context(), e.dp, "system", "", ""); err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	fiscalRecords.wait()
	retryFiscalDayClose(t.Context(), e.dp, time.Now().Add(time.Hour))
	fiscalRecords.wait()
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	if len(e.waits) != 3 {
		t.Fatalf("asked %d times", len(e.waits))
	}
	for i, want := range []time.Duration{45 * time.Second, 45 * time.Second, 10 * time.Second} {
		if got := e.waits[i]; got > want || got < want-5*time.Second {
			t.Errorf("wait %d: %v, want %v", i, got, want)
		}
	}
}

// The day end does not wait for the signing service, and the page tells how the
// closing stands until it is confirmed.
func TestFiscalRecord_DayCloseGoesOnInTheBackground(t *testing.T) {
	e := newRecordEnv(t)
	mux := http.NewServeMux()
	registerEODAPI(mux, e.dp)
	get := func(id string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/reports/eod/closing?id="+id, nil))
		return rec.Body.String()
	}
	hold := make(chan struct{})
	e.during = func() { <-hold }
	rep, created, err := generateEOD(t.Context(), e.dp, "system", "", "")
	if err != nil || !created {
		t.Fatalf("created %v, %v", created, err)
	}
	id := "day-" + rep.To
	if got := get(id); !strings.Contains(got, "has not confirmed this day closing yet") || !strings.Contains(got, "hx-trigger") {
		t.Errorf("while it is open: %q", got)
	}
	close(hold)
	fiscalRecords.wait()
	if got := get(id); !strings.Contains(got, "has confirmed this day closing") || strings.Contains(got, "hx-trigger") {
		t.Errorf("when it is confirmed: %q", got)
	}
	if got := get("day-2020-01-01T20:00:00Z"); strings.TrimSpace(got) != "" {
		t.Errorf("another closing: %q", got)
	}
}

// A cash movement made while the closing is on its way is sent after it, and
// the wait for the closing does not use up its own time.
func TestFiscalRecord_CashMovementDuringTheClosing(t *testing.T) {
	e := newRecordEnv(t)
	hold := make(chan struct{})
	e.during = func() { <-hold }
	if _, _, err := generateEOD(t.Context(), e.dp, "system", "", ""); err != nil {
		t.Fatal(err)
	}
	told := make(chan struct{})
	go func() {
		defer close(told)
		recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	}()
	time.Sleep(300 * time.Millisecond)
	close(hold)
	<-told
	fiscalRecords.wait()
	if len(e.asked) != 2 || e.asked[0]["kind"] != "day_close" || e.asked[1]["record_id"] != "m-1" {
		t.Fatalf("asked %v", e.asked)
	}
	if e.waits[1] < 9500*time.Millisecond {
		t.Errorf("only %v left for the movement", e.waits[1])
	}
	if e.audited(t, "fiscal_cash_movement_recorded") != 1 {
		t.Error("the movement is not recorded")
	}
}

// ADR-0056, amendment 2 of 2026-12-27: a movement without an answer is asked
// for again, in order, with its first id and time. It is never sent again.
func TestFiscalRecord_CashMovementIsAskedForAgain(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	recordFiscalCashMovement(t.Context(), e.dp, "m-2", "payout", money.FromMinor(-200), 0)
	again := func(after time.Duration) {
		askAgainCashMovements(t.Context(), e.dp, time.Now().Add(after))
		fiscalRecords.wait()
	}
	again(time.Second)
	if len(e.asked) != 2 {
		t.Fatalf("asked again after a second: %v", e.asked)
	}
	e.answer = `{"status":"recorded"}`
	again(20 * time.Minute)
	again(40 * time.Minute)
	if len(e.asked) != 4 {
		t.Fatalf("asked %v", e.asked)
	}
	for i := range 2 {
		first, second := e.asked[i], e.asked[i+2]
		if second["kind"] != "cash_movement_ask" {
			t.Errorf("sent again: %v", second)
		}
		for _, k := range []string{"record_id", "at", "movement", "amount_minor"} {
			if first[k] != second[k] {
				t.Errorf("%s: %v, first %v", k, second[k], first[k])
			}
		}
	}
	if e.audited(t, "fiscal_cash_movement_recorded") != 2 || e.audited(t, "fiscal_cash_movement_missing") != 0 {
		t.Error("the answers are not written down")
	}
}

// When the signing service never got it, that is written down once and nobody
// asks any more. A "not there" within the first minutes is not believed.
func TestFiscalRecord_CashMovementThatNeverArrived(t *testing.T) {
	for _, answer := range []string{`{"status":"not-found"}`, `{"status":"not-supported"}`} {
		e := newRecordEnv(t)
		e.answer = `{"status":"unreachable"}`
		recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
		e.answer = answer
		for _, after := range []time.Duration{3 * time.Minute, 30 * time.Minute, 60 * time.Minute, 90 * time.Minute} {
			askAgainCashMovements(t.Context(), e.dp, time.Now().Add(after))
			fiscalRecords.wait()
		}
		want := 3 // sent, asked too early, asked
		if strings.Contains(answer, "supported") {
			want = 2
		}
		if len(e.asked) != want || e.audited(t, "fiscal_cash_movement_missing") != 1 {
			t.Errorf("%s: asked %d times, %d written down", answer, len(e.asked), e.audited(t, "fiscal_cash_movement_missing"))
		}
	}
}

// A till that stopped before the answer came still knows the movement. It only
// asks for it, also when it stopped before it was sent.
func TestFiscalRecord_CashMovementSurvivesARestart(t *testing.T) {
	e := newRecordEnv(t)
	saveOpenCashMovement(t.Context(), e.dp, fiscalRecordAsk{ID: "m-1", Kind: fiscalRecordCash, Movement: fiscalMoveSkim, At: time.Now().UTC().Format(time.RFC3339), Amount: -500}, time.Now())
	askAgainCashMovements(t.Context(), e.dp, time.Now().Add(20*time.Minute))
	fiscalRecords.wait()
	if len(e.asked) != 1 || e.asked[0]["kind"] != "cash_movement_ask" || e.asked[0]["record_id"] != "m-1" {
		t.Errorf("asked %v", e.asked)
	}
}
