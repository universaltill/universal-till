package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/plugins"
)

func closeFiscalDay(t *testing.T, e *recordEnv, day string) {
	t.Helper()
	at := "2020-01-" + day + "T20:00:00Z"
	when, err := time.Parse(time.RFC3339, at)
	if err != nil {
		t.Fatal(err)
	}
	p, ok := saveFiscalDayClose(t.Context(), e.dp, at, when)
	if !ok {
		t.Fatal("no signer")
	}
	startDayClose(t.Context(), e.dp, p)
	fiscalRecords.wait()
}

func wantWait(t *testing.T, what string, got, want time.Duration) {
	t.Helper()
	if got > want || got < want-3*time.Second {
		t.Errorf("%s: waits %v, want %v", what, got, want)
	}
}

// ut-docs#9002: the signing service does one thing at a time. A sale or a cash
// movement that arrives while a day closing runs there waits until the closing
// is done (9.4 to 9.8 seconds in the sandbox, once more than 10), so the till
// waits longer for it. Before and after a closing the limits are the usual ones.
func TestFiscalClosing_SaleWaitsLonger(t *testing.T) {
	e := newRecordEnv(t)
	e.sell(t)
	wantWait(t, "sale before", e.signWait, 10*time.Second)

	e.during = func() {
		e.during = nil
		e.sell(t)
		wantWait(t, "sale during", e.signWait, 30*time.Second)
	}
	e.answer = `{"status":"unreachable"}`
	closeFiscalDay(t, e, "01")

	// No answer: the service may still be at it, but not longer than 45 s.
	e.sell(t)
	wantWait(t, "sale after no answer", e.signWait, 30*time.Second)
	recordFiscalCashMovement(t.Context(), e.dp, "m-1", fiscalMoveSkim, money.FromMinor(-100), 0)
	wantWait(t, "cash after no answer", e.waits[len(e.waits)-1], 30*time.Second)
	if left := time.Until(time.Unix(0, fiscalClosingUntil.Load())); left > 45*time.Second {
		t.Errorf("the longer wait lasts %v", left)
	}
	fiscalClosingUntil.Store(time.Now().Add(-time.Second).UnixNano())
	e.sell(t)
	wantWait(t, "sale long after", e.signWait, 10*time.Second)

	e.answer = `{"status":"recorded"}`
	closeFiscalDay(t, e, "02")
	e.sell(t)
	wantWait(t, "sale after the answer", e.signWait, 10*time.Second)
}

// Two sales behind one closing: the second waits for the first as well, and
// both are signed.
func TestFiscalClosing_TwoSalesWaitBehindEachOther(t *testing.T) {
	e := newRecordEnv(t)
	bus := plugins.SharedBus(e.dp.Db)
	var service sync.Mutex // the service does one thing at a time
	e.onSign = func() {
		service.Lock()
		defer service.Unlock()
		time.Sleep(100 * time.Millisecond)
	}
	results := make(chan fiscalSignResult, 2)
	e.during = func() {
		service.Lock()
		defer service.Unlock()
		for _, id := range []string{"s-1", "s-2"} {
			go func() { results <- askFiscalSign(context.Background(), bus, fiscalSignAskPayload{SaleID: id}) }()
		}
		time.Sleep(300 * time.Millisecond)
	}
	closeFiscalDay(t, e, "01")
	for range 2 {
		if res := <-results; res.Outcome != fiscalSignApproved {
			t.Errorf("%+v", res)
		}
	}
}

// The longer wait can end too, and the service may sign the sale after that.
// The sale is complete, once, and declared as not signed. The reason says that
// the service may have it, so that nobody rings it up again.
func TestFiscalClosing_WaitEndsAndTheServiceSignsLater(t *testing.T) {
	e := newRecordEnv(t)
	old := fiscalClosingWait
	fiscalClosingWait = 50 * time.Millisecond
	t.Cleanup(func() { fiscalClosingWait = old })
	signed := 0
	e.onSign = func() { signed++; time.Sleep(150 * time.Millisecond) }
	e.during = func() {
		e.during = nil
		if !e.sell(t) {
			t.Error("the sale is not complete")
		}
	}
	closeFiscalDay(t, e, "01")
	if n := countUnsigned(t, e.pfEnv); n != 1 || signed != 1 {
		t.Fatalf("%d declared, the service signed %d", n, signed)
	}
	var note string
	if err := e.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = ?`, fiscalSignGapActionSigning).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(note, "may have signed this sale after") {
		t.Errorf("the reason does not say it: %s", note)
	}
}

// While a sale waits for the closing the cashier reads why.
func TestFiscalClosing_CashierSeesWhyItTakesLonger(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	e := newRecordEnv(t)
	mux := http.NewServeMux()
	registerEODAPI(mux, e.dp)
	page := func() string {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ui/fiscal/closing-wait", nil))
		if rec.Code != http.StatusOK {
			t.Errorf("status %d", rec.Code)
		}
		return rec.Body.String()
	}
	const text = "up to 30 seconds"
	if got := page(); strings.Contains(got, text) || !strings.Contains(got, `id="fiscal-closing-wait"`) {
		t.Errorf("nothing waits: %s", got)
	}
	e.onSign = func() {
		if got := page(); !strings.Contains(got, text) || !strings.Contains(got, "every 1s") {
			t.Errorf("a sale waits: %s", got)
		}
	}
	e.during = func() {
		e.during = nil
		if got := page(); strings.Contains(got, text) {
			t.Errorf("no sale waits: %s", got)
		}
		e.sell(t)
	}
	closeFiscalDay(t, e, "01")
	e.onSign = func() {
		if got := page(); strings.Contains(got, text) {
			t.Errorf("a sale without a closing: %s", got)
		}
	}
	e.sell(t)
}

// htmx gives the quiet starter the class of the line it replaces for a moment,
// so app.js would remove it as an old notice and the next wait on the page
// would show nothing: both starters are marked as page state.
func TestFiscalClosing_StarterIsNoToast(t *testing.T) {
	for _, f := range []string{"web/ui/partials/fiscal_closing_wait.html", "web/ui/layouts/base.html"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		tags := regexp.MustCompile(`<div id="fiscal-closing-wait"[^>]*`).FindAllString(string(b), -1)
		if len(tags) == 0 {
			t.Errorf("%s: no starter", f)
		}
		for _, tag := range tags {
			if !strings.Contains(tag, " data-persist") {
				t.Errorf("%s lacks data-persist: %.90s", f, tag)
			}
		}
	}
}

// The automatic day end waits for an open sale, so that no customer stands
// behind the closing. It waits 30 minutes at most and never past the end of
// the shop's own business day.
func TestEODSchedulerTick_WaitsForAnOpenSale(t *testing.T) {
	day := func(h, m int) time.Time { return time.Date(2026, 3, 10, h, m, 0, 0, time.Local) }
	for _, tc := range []struct {
		name, eod, start string
		from             time.Time
		waits            time.Duration
	}{
		{"evening", "20:00", "", day(20, 1), 30 * time.Minute},
		{"the calendar day ends first", "23:50", "", day(23, 50), 9 * time.Minute},
		{"also in a bar", "23:50", "04:00", day(23, 50), 9 * time.Minute},
		{"a bar that closes at two", "02:00", "04:00", day(2, 0), 30 * time.Minute},
		{"its business day ends first", "02:00", "02:10", day(2, 0), 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRecordEnv(t)
			repo := data.NewPOSRepo(e.dp.Db)
			if err := e.dp.Settings.SetMany(t.Context(), map[string]string{keyEODEnabled: "true", keyEODTime: tc.eod, "reports.business_day_start": tc.start}); err != nil {
				t.Fatal(err)
			}
			closed := func() bool {
				t.Helper()
				at, err := repo.LatestArchivedAt(t.Context(), "eod")
				if err != nil {
					t.Fatal(err)
				}
				return at != nil
			}
			if _, err := e.dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			eodSchedulerTickAt(t.Context(), e.dp, repo, tc.from)
			eodSchedulerTickAt(t.Context(), e.dp, repo, tc.from.Add(tc.waits-time.Minute))
			if closed() {
				t.Fatal("closed over an open sale")
			}
			eodSchedulerTickAt(t.Context(), e.dp, repo, tc.from.Add(tc.waits))
			if !closed() {
				t.Error("a forgotten basket stopped the day end")
			}
		})
	}
}

func TestEODSchedulerTick_ClosesWhenTheSaleIsDone(t *testing.T) {
	e := newRecordEnv(t)
	repo := data.NewPOSRepo(e.dp.Db)
	if err := e.dp.Settings.SetMany(t.Context(), map[string]string{keyEODEnabled: "true", keyEODTime: "23:50", "reports.business_day_start": "04:00"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 10, 23, 50, 0, 0, time.Local)
	eodSchedulerTickAt(t.Context(), e.dp, repo, from)
	e.sell(t)
	eodSchedulerTickAt(t.Context(), e.dp, repo, from.Add(5*time.Minute))
	fiscalRecords.wait()
	if len(e.asked) != 1 || e.asked[0]["kind"] != "day_close" {
		t.Fatalf("asked %v", e.asked)
	}
	// The next tick closes nothing again.
	eodSchedulerTickAt(t.Context(), e.dp, repo, from.Add(6*time.Minute))
	fiscalRecords.wait()
	if len(e.asked) != 1 {
		t.Errorf("closed twice: %v", e.asked)
	}
}

// The till keeps one close for each calendar day (ADR-0066). So the waiting
// ends before midnight: a close at 00:20 would take the place of the new day's
// own, and the evening after would not be closed.
func TestEODSchedulerTick_EveryEveningIsClosed(t *testing.T) {
	e := newRecordEnv(t)
	repo := data.NewPOSRepo(e.dp.Db)
	if err := e.dp.Settings.SetMany(t.Context(), map[string]string{keyEODEnabled: "true", keyEODTime: "23:50", keyReportsBusinessDayStart: "04:00"}); err != nil {
		t.Fatal(err)
	}
	old := eodClock
	t.Cleanup(func() { eodClock = old })
	eodClock.waitUntil = func(context.Context, time.Time) error { return nil }
	if _, err := e.dp.Engine.Scan("ABC"); err != nil { // forgotten, on both evenings
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 10, 23, 45, 0, 0, time.Local)
	for now := from; now.Before(from.Add(25 * time.Hour)); now = now.Add(30 * time.Second) {
		eodClock.now = func() time.Time { return now }
		eodSchedulerTickAt(t.Context(), e.dp, repo, now)
	}
	fiscalRecords.wait()
	var days []string
	rows, err := e.dp.Db.Query(`SELECT created_at FROM report_archive WHERE kind = 'eod' ORDER BY created_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var at string
		if err := rows.Scan(&at); err != nil {
			t.Fatal(err)
		}
		when, err := time.Parse(time.DateTime, at)
		if err != nil {
			t.Fatal(err)
		}
		days = append(days, when.Local().Format("02 15:04"))
	}
	if len(days) != 2 || days[0] != "10 23:59" || days[1] != "11 23:59" {
		t.Errorf("closed at %v, want once on each evening", days)
	}
}

// A till that was switched off while the day end waited does not close the new
// day in the morning for it.
func TestEODSchedulerTick_YesterdaysWaitingIsOver(t *testing.T) {
	e := newRecordEnv(t)
	repo := data.NewPOSRepo(e.dp.Db)
	if err := e.dp.Settings.SetMany(t.Context(), map[string]string{keyEODEnabled: "true", keyEODTime: "20:00"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 10, 20, 0, 0, 0, time.Local)
	eodSchedulerTickAt(t.Context(), e.dp, repo, from)
	eodSchedulerTickAt(t.Context(), e.dp, repo, from.Add(12*time.Hour))
	if at, err := repo.LatestArchivedAt(t.Context(), "eod"); err != nil || at != nil {
		t.Errorf("closed at %v, %v", at, err)
	}
}

// The cashier's line starts for everything that waits for the signing service.
func TestFiscalClosing_LineStartsForEveryWaitingRequest(t *testing.T) {
	chdirRoot(t)
	for _, f := range []string{"web/ui/layouts/base.html", "web/ui/partials/fiscal_closing_wait.html"} {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"ut:tender-begin", "'/api/refund'", "'/api/refund/by-hand'", "'/api/shifts/'"} {
			if !strings.Contains(string(raw), want) {
				t.Errorf("%s: no %s", f, want)
			}
		}
	}
}

// A till without a signing service closes as before.
func TestEODSchedulerTick_NoSigningServiceNoWait(t *testing.T) {
	dp := newEODTestDeps(t)
	repo := data.NewPOSRepo(dp.Db)
	if err := dp.Settings.SetMany(t.Context(), map[string]string{keyEODEnabled: "true", keyEODTime: "20:00"}); err != nil {
		t.Fatal(err)
	}
	if dp.Engine == nil {
		t.Skip("no engine in this setup")
	}
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	eodSchedulerTickAt(t.Context(), dp, repo, time.Date(2026, 3, 10, 20, 1, 0, 0, time.Local))
	if at, err := repo.LatestArchivedAt(t.Context(), "eod"); err != nil || at == nil {
		t.Errorf("not closed: %v", err)
	}
}
