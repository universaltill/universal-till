package pages

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7597 (FS-2a): widened journal quarantine + strike rule, behind the
// per-till switch sync.journal_quarantine_widened.enabled (default OFF).

func widenedFlag(t *testing.T, dp *common.Deps, v string) {
	t.Helper()
	if err := dp.Settings.Set(context.Background(), JournalQuarantineWidenedKey, v); err != nil {
		t.Fatal(err)
	}
}

func nowStamp() string { return time.Now().UTC().Format(time.RFC3339) }

func widenedJournal(id string) journalSale {
	j := seedJournalSale(id, "T2-"+id, "sale", "", "itm1", 1, 100)
	j.Sale.CreatedAt = nowStamp()
	return j
}

func failureRows(t *testing.T, dp *common.Deps) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRow(`SELECT COUNT(*) FROM sync_journal_failures`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func quarantineRows(t *testing.T, dp *common.Deps) []data.JournalQuarantineEntry {
	t.Helper()
	rows, err := data.NewPOSRepo(dp.Db).ListJournalQuarantine(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func cleanProblems(t *testing.T) {
	t.Helper()
	logging.ResetRecent()
	t.Cleanup(func() { logging.ResolveProblems(JournalEntryFailingProblemKey); logging.ResetRecent() })
}

func postBatch(t *testing.T, mux *http.ServeMux, bearer string, batch []journalSale) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(batch)
	req := httptest.NewRequest(http.MethodPost, "/api/sync/sales", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func enrolTill(t *testing.T, dp *common.Deps, bearer string) string {
	t.Helper()
	id, err := data.NewTillsRepo(dp.Db).InsertTill(context.Background(), "Till 2", hashBearer(bearer))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestInvalidJournalFieldsErr_Sentinels_7597(t *testing.T) {
	s := widenedJournal("x").Sale
	s.Currency = "EUR"
	err := invalidJournalFieldsErr(s, "GBP")
	if !errors.Is(err, errJournalCurrencyMismatch) || errors.Is(err, errJournalInvalidCreatedAt) {
		t.Fatalf("currency: %v", err)
	}
	want := `invalid journal entry (sale id "x"): invalid ` + invalidJournalFields(s, "GBP")
	if err.Error() != want {
		t.Fatalf("text = %q, want %q", err.Error(), want)
	}
	s = widenedJournal("y").Sale
	s.CreatedAt = "garbage"
	err = invalidJournalFieldsErr(s, "GBP")
	if !errors.Is(err, errJournalInvalidCreatedAt) || errors.Is(err, errJournalCurrencyMismatch) {
		t.Fatalf("created_at: %v", err)
	}
	if invalidJournalFieldsErr(widenedJournal("z").Sale, "GBP") != nil {
		t.Fatal("valid entry must give nil")
	}
	if errors.Is(errors.New("invalid journal entry: missing receipt_no"), errJournalCurrencyMismatch) {
		t.Fatal("missing-fields error must carry no sentinel")
	}
}

func TestCurrencyMismatchGoesThroughStrikeRule_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	enrolTill(t, dp, "b1")
	t0 := time.Now().UTC().Truncate(time.Second)
	at := t0
	stepClock(t, &at)

	bad := widenedJournal("cur-bad")
	bad.Sale.Currency = "EUR" // shop is GBP
	good := widenedJournal("cur-good")
	rec := postBatch(t, mux, "b1", []journalSale{bad, good})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if len(quarantineRows(t, dp)) != 0 || failureRows(t, dp) != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("first sight: want 422, no quarantine, one failure row, Problem open")
	}
	if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "cur-good"); ok {
		t.Fatal("the later sale must wait behind the failing one")
	}
	for n := 2; n <= 10; n++ {
		at = t0.Add(time.Duration(n) * time.Minute)
		if rec := postBatch(t, mux, "b1", []journalSale{bad, good}); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("attempt %d: status = %d", n, rec.Code)
		}
	}
	at = t0.Add(61 * time.Minute)
	rec = postBatch(t, mux, "b1", []journalSale{bad, good})
	if rec.Code != http.StatusOK {
		t.Fatalf("after 10 attempts over 1h: status = %d: %s", rec.Code, rec.Body.String())
	}
	q := quarantineRows(t, dp)
	if len(q) != 1 || q[0].Reason != reasonCurrencyMismatch || q[0].SaleID != "cur-bad" {
		t.Fatalf("quarantine = %+v", q)
	}
	var back journalSale
	if err := json.Unmarshal([]byte(q[0].PayloadJSON), &back); err != nil || back.Sale.Currency != "EUR" {
		t.Fatalf("payload round trip: %v %+v", err, back.Sale.Currency)
	}
	if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "cur-good"); !ok {
		t.Fatal("the next POST must apply the good sale")
	}
}

func TestPaymentsShortGoesThroughStrikeRule_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	j := widenedJournal("short-1")
	j.Sale.Payments[0].Amount = 50 // total is 100
	applied, reason, err := applyJournal(context.Background(), dp, "till-2", j)
	if err == nil || applied || reason != "" || !strings.Contains(err.Error(), "do not cover total") {
		t.Fatalf("applied=%v reason=%q err=%v", applied, reason, err)
	}
	if failureRows(t, dp) != 1 || len(quarantineRows(t, dp)) != 0 {
		t.Fatal("want one failure row and no quarantine")
	}
}

func TestNoPaymentsGoesThroughStrikeRule_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	j := widenedJournal("nopay-1")
	j.Sale.Payments = nil // total re-derives to 100 on this till
	applied, reason, err := applyJournal(context.Background(), dp, "till-2", j)
	if err == nil || applied || reason != "" || !strings.Contains(err.Error(), "at least one payment") {
		t.Fatalf("applied=%v reason=%q err=%v", applied, reason, err)
	}
	if failureRows(t, dp) != 1 || len(quarantineRows(t, dp)) != 0 {
		t.Fatal("want one failure row and no quarantine")
	}
}

func TestFirstSightBreakerRoutesFourthToStrike_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	enrolTill(t, dp, "b1")
	t0 := time.Now().UTC().Truncate(time.Second)
	at := t0
	stepClock(t, &at)
	var batch []journalSale
	for i := 1; i <= 5; i++ {
		j := widenedJournal(fmt.Sprintf("brk-%d", i))
		j.Sale.Payments[0].Amount = 0
		batch = append(batch, j)
	}
	batch = append(batch, widenedJournal("brk-good"))
	if rec := postBatch(t, mux, "b1", batch); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(quarantineRows(t, dp)) != 3 || failureRows(t, dp) != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatalf("want 3 quarantined, 1 failure row, Problem open; got %d/%d", len(quarantineRows(t, dp)), failureRows(t, dp))
	}
	if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "brk-good"); ok {
		t.Fatal("good sale must not be applied")
	}
	at = t0.Add(61 * time.Minute)
	if rec := postBatch(t, mux, "b1", batch); rec.Code != http.StatusOK {
		t.Fatalf("fresh budget: status = %d: %s", rec.Code, rec.Body.String())
	}
	if failureRows(t, dp) != 0 || len(quarantineRows(t, dp)) != 5 {
		t.Fatalf("4th must be quarantined at first sight: failures=%d quarantined=%d", failureRows(t, dp), len(quarantineRows(t, dp)))
	}
}

func plantQuarantineFailure(t *testing.T, dp *common.Deps) {
	t.Helper()
	if _, err := dp.Db.Exec(`CREATE TRIGGER q_fail BEFORE INSERT ON sync_journal_quarantine BEGIN SELECT RAISE(ABORT,'disk full'); END`); err != nil {
		t.Fatal(err)
	}
}

func TestQuarantineInsertFailureAnswers422AndKeepsFailureRow_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	t.Run("first sight", func(t *testing.T) {
		mux, dp := newSyncSalesTestDeps(t)
		cleanProblems(t)
		widenedFlag(t, dp, "1")
		enrolTill(t, dp, "b1")
		plantQuarantineFailure(t, dp)
		j := widenedJournal("qf-1")
		j.Sale.Payments[0].Amount = 0
		if rec := postBatch(t, mux, "b1", []journalSale{j}); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d", rec.Code)
		}
		if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "qf-1"); ok || len(quarantineRows(t, dp)) != 0 {
			t.Fatal("no sale and no quarantine row expected")
		}
		if failureRows(t, dp) != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
			t.Fatal("want a failure row and an open Problem so the wedge is visible")
		}
	})
	t.Run("widened allowlist", func(t *testing.T) {
		mux, dp := newSyncSalesTestDeps(t)
		cleanProblems(t)
		widenedFlag(t, dp, "1")
		enrolTill(t, dp, "b1")
		plantQuarantineFailure(t, dp)
		j := widenedJournal("qf-4")
		j.Sale.CashierID = "ghost-user" // allowlisted FK failure
		if rec := postBatch(t, mux, "b1", []journalSale{j}); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d", rec.Code)
		}
		if ok, _ := data.NewPOSRepo(dp.Db).SaleExists(context.Background(), "qf-4"); ok || len(quarantineRows(t, dp)) != 0 {
			t.Fatal("no sale and no quarantine row expected")
		}
		if failureRows(t, dp) != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
			t.Fatal("want a failure row and an open Problem")
		}
	})
	t.Run("strike", func(t *testing.T) {
		_, dp := newSyncSalesTestDeps(t)
		cleanProblems(t)
		widenedFlag(t, dp, "1")
		stubReplay(t, func(context.Context, pos.SaleInput) error { return errors.New("mystery failure") })
		plantQuarantineFailure(t, dp)
		t0 := time.Now().UTC().Truncate(time.Second)
		at := t0
		stepClock(t, &at)
		j := widenedJournal("qf-2")
		var err error
		for n := 0; n < 10; n++ {
			at = t0.Add(time.Duration(n)*7*time.Minute + 0)
			_, _, err = applyJournal(context.Background(), dp, "till-2", j)
		}
		at = t0.Add(2 * time.Hour)
		_, _, err = applyJournal(context.Background(), dp, "till-2", j)
		if err == nil {
			t.Fatal("a failed quarantine insert must return an error")
		}
		var attempts int
		if e := dp.Db.QueryRow(`SELECT attempts FROM sync_journal_failures WHERE sale_id='qf-2'`).Scan(&attempts); e != nil || attempts < 10 {
			t.Fatalf("failure row must stay: attempts=%d err=%v", attempts, e)
		}
		if !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
			t.Fatal("Problem must stay open")
		}
	})
	t.Run("switch off", func(t *testing.T) {
		mux, dp := newSyncSalesTestDeps(t)
		cleanProblems(t)
		widenedFlag(t, dp, "0")
		enrolTill(t, dp, "b1")
		plantQuarantineFailure(t, dp)
		j := widenedJournal("qf-3")
		j.Sale.CashierID = "ghost-user" // allowlisted FK failure
		if rec := postBatch(t, mux, "b1", []journalSale{j}); rec.Code != http.StatusOK {
			t.Fatalf("OFF keeps today's 200, got %d", rec.Code)
		}
	})
}

func TestIsTransientReplayError_Widened_7597(t *testing.T) {
	for _, m := range []string{
		"x (5) (SQLITE_BUSY)", "x (6) (SQLITE_LOCKED)", "x (9) (SQLITE_INTERRUPT)", "x (10) (SQLITE_IOERR)",
		"x (4106) (SQLITE_IOERR_WRITE)", "x (13) (SQLITE_FULL)", "database is locked", "database table is locked",
		"interrupted", "disk I/O error", "database or disk is full", "sql: database is closed",
	} {
		if !isTransientReplayError(errors.New(m)) {
			t.Errorf("%q must be transient", m)
		}
	}
	if !isTransientReplayError(fmt.Errorf("wrapped: %w", sql.ErrConnDone)) {
		t.Error("sql.ErrConnDone must be transient")
	}
	for _, m := range []string{"mystery failure", pos.PaymentsShortError{NetPaid: 1, Total: 2}.Error(),
		invalidJournalFieldsErr(func() data.SaleDetail { s := widenedJournal("c").Sale; s.Currency = "EUR"; return s }(), "GBP").Error()} {
		if isTransientReplayError(errors.New(m)) {
			t.Errorf("%q must not be transient", m)
		}
	}
}

func TestStrikeAgeWithoutAttemptsDoesNotQuarantine_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	stubReplay(t, func(context.Context, pos.SaleInput) error { return errors.New("mystery failure") })
	t0 := time.Now().UTC().Truncate(time.Second)
	at := t0
	stepClock(t, &at)
	j := widenedJournal("age-1")
	for n := 1; n <= 9; n++ {
		switch {
		case n == 1:
			at = t0
		case n == 2:
			at = t0.Add(2 * time.Hour)
		default:
			at = t0.Add(3 * time.Hour)
		}
		if _, _, err := applyJournal(context.Background(), dp, "till-2", j); err == nil {
			t.Fatalf("attempt %d: want an error", n)
		}
		var got int
		if err := dp.Db.QueryRow(`SELECT attempts FROM sync_journal_failures WHERE sale_id='age-1'`).Scan(&got); err != nil || got != n {
			t.Fatalf("attempt %d: attempts=%d err=%v", n, got, err)
		}
		if len(quarantineRows(t, dp)) != 0 {
			t.Fatalf("attempt %d: quarantined too early", n)
		}
	}
}

func TestOrphanFailureProblemResolvesOnNextRequest_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	enrolTill(t, dp, "b1")
	stubReplay(t, func(context.Context, pos.SaleInput) error { return errors.New("mystery failure") })
	_, _, _ = applyJournal(context.Background(), dp, "till-2", widenedJournal("orph-1"))
	if !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("setup: Problem should be open")
	}
	if _, err := dp.Db.Exec(`DELETE FROM sync_journal_failures`); err != nil {
		t.Fatal(err)
	}
	postBatch(t, mux, "b1", nil)
	if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("an orphan Problem must resolve on the next request")
	}
}

func TestInvalidSaleInputQuarantines_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	ctx := context.Background()

	j := widenedJournal("inv-1")
	j.Sale.Payments[0].Amount = 0
	applied, reason, err := applyJournal(ctx, dp, "till-2", j)
	if err != nil || applied || reason != reasonInvalidSaleInput {
		t.Fatalf("invalid input: applied=%v reason=%q err=%v", applied, reason, err)
	}
	j2 := widenedJournal("inv-2")
	j2.Sale.CreatedAt = "not a time"
	applied, reason, err = applyJournal(ctx, dp, "till-2", j2)
	if err != nil || applied || reason != reasonInvalidCreatedAt {
		t.Fatalf("bad created_at: applied=%v reason=%q err=%v", applied, reason, err)
	}
	if got := len(quarantineRows(t, dp)); got != 2 {
		t.Fatalf("quarantine rows = %d, want 2", got)
	}
	applied, _, err = applyJournal(ctx, dp, "till-2", widenedJournal("inv-3"))
	if err != nil || !applied {
		t.Fatalf("batch must continue: applied=%v err=%v", applied, err)
	}
}

func TestFlagOffKeepsWholeBatchReject_7597(t *testing.T) {
	for _, flag := range []string{"", "0"} {
		t.Run("flag="+flag, func(t *testing.T) {
			t.Setenv("UT_AUTH", "off")
			mux, dp := newSyncSalesTestDeps(t)
			cleanProblems(t)
			if flag != "" {
				widenedFlag(t, dp, flag)
			}
			enrolTill(t, dp, "b1")
			cur := widenedJournal("off-cur")
			cur.Sale.Currency = "EUR"
			inv := widenedJournal("off-inv")
			inv.Sale.Payments[0].Amount = 0
			for _, j := range []journalSale{cur, inv} {
				rec := postBatch(t, mux, "b1", []journalSale{j, widenedJournal("off-ok-" + j.Sale.ID)})
				if rec.Code != http.StatusUnprocessableEntity {
					t.Fatalf("%s: status = %d, want 422", j.Sale.ID, rec.Code)
				}
			}
			if len(quarantineRows(t, dp)) != 0 || failureRows(t, dp) != 0 || logging.HasOpenProblem(JournalEntryFailingProblemKey) {
				t.Fatal("flag OFF must write no quarantine or failure row and open no Problem")
			}
		})
	}
}

func TestMissingFieldsStillRejectBatch_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	enrolTill(t, dp, "b1")
	for _, mutate := range []func(*journalSale){
		func(j *journalSale) { j.Sale.ReceiptNo = "" },
		func(j *journalSale) { j.Sale.SaleType = "" },
		func(j *journalSale) { j.Sale.ID = "" },
	} {
		j := widenedJournal("miss")
		mutate(&j)
		if rec := postBatch(t, mux, "b1", []journalSale{j}); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status = %d, want 422", rec.Code)
		}
	}
	if len(quarantineRows(t, dp)) != 0 || failureRows(t, dp) != 0 {
		t.Fatal("nothing may be written for a version-skewed entry")
	}
}

func stubReplay(t *testing.T, f func(context.Context, pos.SaleInput) error) {
	t.Helper()
	prev := completeSaleForReplay
	completeSaleForReplay = func(ctx context.Context, sqlDB *sql.DB, in pos.SaleInput) (string, error) {
		if err := f(ctx, in); err != nil {
			return "", err
		}
		return prev(ctx, sqlDB, in)
	}
	t.Cleanup(func() { completeSaleForReplay = prev })
}

func stepClock(t *testing.T, at *time.Time) {
	t.Helper()
	prev := journalNow
	journalNow = func() time.Time { return *at }
	t.Cleanup(func() { journalNow = prev })
}

func TestUnknownErrorQuarantinedAfterStrikes_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	ctx := context.Background()
	stubReplay(t, func(context.Context, pos.SaleInput) error { return errors.New("mystery failure") })
	t0 := time.Now().UTC().Truncate(time.Second)
	at := t0
	stepClock(t, &at)
	j := widenedJournal("strike-1")

	for n := 1; n <= 9; n++ {
		at = t0.Add(time.Duration(n) * time.Minute)
		if _, _, err := applyJournal(ctx, dp, "till-2", j); err == nil {
			t.Fatalf("attempt %d: want an error", n)
		}
		var got int
		if err := dp.Db.QueryRow(`SELECT attempts FROM sync_journal_failures WHERE sale_id='strike-1'`).Scan(&got); err != nil || got != n {
			t.Fatalf("attempt %d: attempts=%d err=%v", n, got, err)
		}
	}
	at = t0.Add(30 * time.Minute)
	if _, _, err := applyJournal(ctx, dp, "till-2", j); err == nil {
		t.Fatal("attempt 10 at +30m must still fail")
	}
	at = t0.Add(61 * time.Minute)
	applied, reason, err := applyJournal(ctx, dp, "till-2", j)
	if err != nil || applied || reason != reasonRepeatedFailure {
		t.Fatalf("attempt 11 at +61m: applied=%v reason=%q err=%v", applied, reason, err)
	}
	if failureRows(t, dp) != 0 {
		t.Fatal("failure row must be deleted on quarantine")
	}
	if q := quarantineRows(t, dp); len(q) != 1 || q[0].Reason != reasonRepeatedFailure {
		t.Fatalf("quarantine = %+v", q)
	}
	if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("Problem must resolve once no failure row is left")
	}
}

func TestTransientErrorIsNotCounted_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	stubReplay(t, func(context.Context, pos.SaleInput) error {
		return errors.New("insert sale: database is locked (5) (SQLITE_BUSY)")
	})
	if _, _, err := applyJournal(context.Background(), dp, "till-2", widenedJournal("tr-1")); err == nil {
		t.Fatal("want the error back")
	}
	if failureRows(t, dp) != 0 || logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("a transient error must not be counted")
	}
}

func TestFailureRowClearedWhenEntryApplies_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	ctx := context.Background()
	left := 3
	stubReplay(t, func(context.Context, pos.SaleInput) error {
		if left > 0 {
			left--
			return errors.New("flaky")
		}
		return nil
	})
	j := widenedJournal("flaky-1")
	for i := 0; i < 3; i++ {
		_, _, _ = applyJournal(ctx, dp, "till-2", j)
	}
	if failureRows(t, dp) != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("expected one failure row and an open Problem")
	}
	applied, _, err := applyJournal(ctx, dp, "till-2", j)
	if err != nil || !applied {
		t.Fatalf("applied=%v err=%v", applied, err)
	}
	if failureRows(t, dp) != 0 || len(quarantineRows(t, dp)) != 0 || logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("row, quarantine and Problem must be clear after a successful apply")
	}
}

func TestLastErrorIsTruncated_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	long := strings.Repeat("é", 2048) // 4 KB, multi-byte
	stubReplay(t, func(context.Context, pos.SaleInput) error { return errors.New(long) })
	_, _, _ = applyJournal(context.Background(), dp, "till-2", widenedJournal("trunc-1"))
	var got string
	if err := dp.Db.QueryRow(`SELECT last_error FROM sync_journal_failures WHERE sale_id='trunc-1'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) > 512 || !utf8.ValidString(got) || got == "" {
		t.Fatalf("last_error len=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

func TestRequarantinedSaleIsSkipped_7597(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	ctx := context.Background()
	j := widenedJournal("rq-1")
	j.Sale.Payments[0].Amount = 0
	if _, reason, err := applyJournal(ctx, dp, "till-2", j); err != nil || reason == "" {
		t.Fatalf("first: reason=%q err=%v", reason, err)
	}
	applied, reason, err := applyJournal(ctx, dp, "till-2", j)
	if err != nil || applied || reason != "" {
		t.Fatalf("resend must be a plain skip: applied=%v reason=%q err=%v", applied, reason, err)
	}
	if len(quarantineRows(t, dp)) != 1 || failureRows(t, dp) != 0 {
		t.Fatal("resend must add no row")
	}
}

func TestAllowlistUnchangedInBothModes_7597(t *testing.T) {
	var reasons []string
	for _, flag := range []string{"0", "1"} {
		_, dp := newSyncSalesTestDeps(t)
		cleanProblems(t)
		widenedFlag(t, dp, flag)
		j := widenedJournal("fk-" + flag)
		j.Sale.CashierID = "ghost-user"
		applied, reason, err := applyJournal(context.Background(), dp, "till-2", j)
		if err != nil || applied || reason == "" {
			t.Fatalf("flag %s: applied=%v reason=%q err=%v", flag, applied, reason, err)
		}
		reasons = append(reasons, reason)
	}
	if reasons[0] != reasons[1] {
		t.Fatalf("reasons differ: %v", reasons)
	}
}

func openFailingProblems() int {
	n := 0
	for _, p := range logging.Recent() {
		if p.Key == JournalEntryFailingProblemKey {
			n++
		}
	}
	return n
}

func TestJournalEntryFailingProblemOpensAndResolves_7597(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newSyncSalesTestDeps(t)
	cleanProblems(t)
	widenedFlag(t, dp, "1")
	enrolTill(t, dp, "b1")
	ctx := context.Background()
	fail := true
	stubReplay(t, func(context.Context, pos.SaleInput) error {
		if fail {
			return errors.New("flaky")
		}
		return nil
	})
	j := widenedJournal("prob-1")
	_, _, _ = applyJournal(ctx, dp, "till-2", j)
	_, _, _ = applyJournal(ctx, dp, "till-2", j)
	if openFailingProblems() != 1 || !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatalf("want exactly one open Problem, got %d", openFailingProblems())
	}
	fail = false
	if _, _, err := applyJournal(ctx, dp, "till-2", j); err != nil {
		t.Fatal(err)
	}
	if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("Problem must resolve after the apply")
	}

	// Flag OFF never opens it, and a request with the flag OFF resolves an open one.
	fail = true
	widenedFlag(t, dp, "1")
	_, _, _ = applyJournal(ctx, dp, "till-2", widenedJournal("prob-2"))
	if !logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("setup: Problem should be open")
	}
	widenedFlag(t, dp, "0")
	postBatch(t, mux, "b1", nil)
	if logging.HasOpenProblem(JournalEntryFailingProblemKey) {
		t.Fatal("a flag-OFF request must resolve an open Problem")
	}
	before := openFailingProblems()
	_, _, _ = applyJournal(ctx, dp, "till-2", widenedJournal("prob-3"))
	if openFailingProblems() != before {
		t.Fatal("flag OFF must never open the Problem")
	}
}

func TestWidenedReasonsHaveALocaleKey_7597(t *testing.T) {
	chdirRoot(t)
	raw, err := os.ReadFile("web/locales/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var en map[string]any
	if err := json.Unmarshal(raw, &en); err != nil {
		t.Fatal(err)
	}
	for _, r := range []string{reasonInvalidSaleInput, reasonCurrencyMismatch, reasonInvalidCreatedAt, reasonRepeatedFailure} {
		key, ok := quarantineReasonKeys[r]
		if !ok {
			t.Errorf("reason %q has no entry in quarantineReasonKeys", r)
			continue
		}
		if _, ok := en[key]; !ok {
			t.Errorf("reason %q maps to %q, which is missing from en.json", r, key)
		}
	}
}
