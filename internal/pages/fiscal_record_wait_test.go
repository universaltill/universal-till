package pages

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// ut-docs#9002: a closing takes the signing service 9 seconds and more. The
// till waits longer for it than for a cash movement, and longer than usual for a
// movement while the closing has no answer.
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
	for i, want := range []time.Duration{45 * time.Second, 45 * time.Second, 30 * time.Second} {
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
// asks any more. One "not there" is not enough: the till believes it after two
// answers 15 minutes apart, and none of the first 10 minutes counts.
func TestFiscalRecord_CashMovementThatNeverArrived(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	e.answer = `{"status":"not-found"}`
	for i, after := range []time.Duration{3 * time.Minute, 20 * time.Minute, 36 * time.Minute, 60 * time.Minute} {
		if n := e.audited(t, "fiscal_cash_movement_missing"); (n == 1) != (i == 3) {
			t.Errorf("before ask %d: %d written down", i+1, n)
		}
		e.askAgain(t, after)
	}
	if len(e.asked) != 4 || e.audited(t, "fiscal_cash_movement_missing") != 1 {
		t.Errorf("asked %d times, %d written down", len(e.asked), e.audited(t, "fiscal_cash_movement_missing"))
	}
}

func (e *recordEnv) askAgain(t *testing.T, after time.Duration) {
	t.Helper()
	askAgainCashMovements(t.Context(), e.dp, time.Now().Add(after))
	fiscalRecords.wait()
}

// A signer that cannot be asked says nothing about the movement: it may well be
// in its records. The asking ends, and the log says "unanswered", not "missing".
func TestFiscalRecord_CashMovementThatCannotBeAskedFor(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	e.answer = `{"status":"not-supported"}`
	e.askAgain(t, 30*time.Minute)
	e.askAgain(t, 60*time.Minute)
	if len(e.asked) != 2 || e.audited(t, "fiscal_cash_movement_unanswered") != 1 || e.audited(t, "fiscal_cash_movement_missing") != 0 {
		t.Errorf("asked %d times, unanswered %d, missing %d", len(e.asked), e.audited(t, "fiscal_cash_movement_unanswered"), e.audited(t, "fiscal_cash_movement_missing"))
	}
}

// One movement that never gets an answer does not keep the later ones waiting,
// and after a week the till stops asking for it.
func TestFiscalRecord_OneStuckCashMovementBlocksNoOther(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalCashMovement(t.Context(), e.dp, "stuck", fiscalMoveSkim, money.FromMinor(-500), 0)
	recordFiscalCashMovement(t.Context(), e.dp, "m-2", fiscalMoveSkim, money.FromMinor(-200), 0)
	e.answerFor = func(id string) string {
		if id == "stuck" {
			return `{"status":"unreachable"}`
		}
		return `{"status":"recorded"}`
	}
	e.askAgain(t, 20*time.Minute)
	e.askAgain(t, 40*time.Minute)
	if e.audited(t, "fiscal_cash_movement_recorded") != 1 {
		t.Fatalf("the later movement still waits: %v", e.asked)
	}
	e.askAgain(t, 8*24*time.Hour)
	n := len(e.asked)
	e.askAgain(t, 9*24*time.Hour)
	if len(e.asked) != n || e.audited(t, "fiscal_cash_movement_unanswered") != 1 {
		t.Errorf("after a week: asked %d more, %d written down", len(e.asked)-n, e.audited(t, "fiscal_cash_movement_unanswered"))
	}
}

// The answer came while the asking waited for its turn: nothing is asked.
func TestFiscalRecord_CashMovementSettledMeanwhile(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	hold := make(chan struct{})
	fiscalRecords.run(func() { <-hold })
	askAgainCashMovements(t.Context(), e.dp, time.Now().Add(20*time.Minute))
	dropOpenCashMovement(t.Context(), e.dp, "m-1")
	close(hold)
	fiscalRecords.wait()
	if len(e.asked) != 1 {
		t.Errorf("asked %v", e.asked)
	}
}

// A till that stopped before the answer came still knows the movement. One that
// was sent is asked for. One that was still waiting for its turn never left the
// till: that is written down, and it is neither asked for nor sent later.
func TestFiscalRecord_CashMovementSurvivesARestart(t *testing.T) {
	for _, sent := range []bool{true, false} {
		e := newRecordEnv(t)
		rec := fiscalRecordAsk{ID: "m-1", Kind: fiscalRecordCash, Movement: fiscalMoveSkim, At: time.Now().UTC().Format(time.RFC3339), Amount: -500}
		changeOpenCashMovements(t.Context(), e.dp, func([]openCashMovement) []openCashMovement {
			return []openCashMovement{{fiscalRecordAsk: rec, Sent: sent}}
		})
		e.askAgain(t, 20*time.Minute)
		if sent && (len(e.asked) != 1 || e.asked[0]["kind"] != "cash_movement_ask" || e.asked[0]["record_id"] != "m-1") {
			t.Errorf("sent before the stop: asked %v", e.asked)
		}
		if !sent && (len(e.asked) != 0 || e.audited(t, "fiscal_cash_movement_not_sent") != 1) {
			t.Errorf("never sent: asked %v, %d written down", e.asked, e.audited(t, "fiscal_cash_movement_not_sent"))
		}
	}
}

// The till could not write down that it sent a movement. It did send it, so the
// log must not say that it was never sent.
func TestFiscalRecord_SentMarkCannotBeSaved(t *testing.T) {
	e := newRecordEnv(t)
	e.answer = `{"status":"unreachable"}`
	if _, err := e.dp.Db.Exec(`CREATE TRIGGER no_mark BEFORE UPDATE ON settings WHEN NEW.key = 'fiscal.cash_movement.open' AND NEW.value LIKE '%"sent":true%' BEGIN SELECT RAISE(ABORT, 'disk'); END`); err != nil {
		t.Fatal(err)
	}
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	if _, err := e.dp.Db.Exec(`DROP TRIGGER no_mark`); err != nil {
		t.Fatal(err)
	}
	e.answer = `{"status":"recorded"}`
	e.askAgain(t, 20*time.Minute)
	if len(e.asked) != 2 || e.asked[1]["kind"] != "cash_movement_ask" || e.audited(t, "fiscal_cash_movement_not_sent") != 0 {
		t.Errorf("asked %v, not sent %d", e.asked, e.audited(t, "fiscal_cash_movement_not_sent"))
	}
}

// A movement that still waits for its turn in this till is no lost one.
func TestFiscalRecord_WaitingCashMovementIsNotLost(t *testing.T) {
	e := newRecordEnv(t)
	hold := make(chan struct{})
	fiscalRecords.run(func() { <-hold })
	told := make(chan struct{})
	go func() {
		defer close(told)
		recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-500), 0)
	}()
	for range 100 {
		if v, _, _ := e.dp.Settings.Get(t.Context(), keyFiscalCashOpen); v != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	askAgainCashMovements(t.Context(), e.dp, time.Now().Add(20*time.Minute))
	close(hold)
	<-told
	fiscalRecords.wait()
	if len(e.asked) != 1 || e.asked[0]["kind"] != "cash_movement" || e.audited(t, "fiscal_cash_movement_recorded") != 1 {
		t.Errorf("asked %v", e.asked)
	}
}

// The line asks often in the first minute only, and an answer that changes
// nothing is not read out again.
func TestFiscalRecord_ClosingLineAsksLessOften(t *testing.T) {
	e := newRecordEnv(t)
	mux := http.NewServeMux()
	registerEODAPI(mux, e.dp)
	get := func(q string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/reports/eod/closing?"+q, nil))
		return rec
	}
	for _, tc := range []struct {
		age   time.Duration
		every string
	}{{0, "every 3s"}, {2 * time.Minute, "every 30s"}} {
		age, every := tc.age, tc.every
		at := time.Now().Add(-age).UTC().Format(time.RFC3339)
		raw, _ := json.Marshal(pendingDayClose{fiscalRecordAsk: fiscalRecordAsk{ID: "day-1", Kind: fiscalRecordDayClose, At: at}})
		setPendingDayClose(t.Context(), e.dp, string(raw))
		line := fiscalClosingLine(t.Context(), e.dp, "day-1", "en")
		if !strings.Contains(line, every+`"`) {
			t.Errorf("age %v: %s", age, line)
		}
		_, q, _ := strings.Cut(line, "/api/reports/eod/closing?")
		q, _, _ = strings.Cut(q, `"`)
		if rec := get(html.UnescapeString(q)); rec.Code != http.StatusNoContent {
			t.Errorf("age %v, nothing new: %d %s", age, rec.Code, rec.Body.String())
		}
	}
	if rec := get("id=day-1&slow=0"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "every 30s") {
		t.Errorf("after the first minute: %d %s", rec.Code, rec.Body.String())
	}
}
