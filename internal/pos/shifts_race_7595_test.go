package pos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

// raceShiftDB is testShiftDB on a file with the production DSN's immediate
// write transactions, so concurrent closers really contend (":memory:" is one
// database per connection).
func raceShiftDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "race.db") + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	execSQL(t, db, shiftSchema())
	seedShiftData(t, db)
	return db
}

func seedOpenShifts(t *testing.T, db *sql.DB, n int) []string {
	t.Helper()
	var ids []string
	for i := 0; i < n; i++ {
		reg := fmt.Sprintf("race-reg-%d", i)
		id := fmt.Sprintf("race-shift-%d", i)
		execSQL(t, db, fmt.Sprintf(`INSERT INTO registers (id, name, is_active) VALUES ('%s', 'R', 1)`, reg))
		execSQL(t, db, fmt.Sprintf(`INSERT INTO shifts (id, register_id, cashier_id, opened_at, opening_cash) VALUES ('%s', '%s', 'user1', '2026-01-01T08:00:00Z', 10000)`, id, reg))
		ids = append(ids, id)
	}
	return ids
}

func countAudit(t *testing.T, db *sql.DB, shiftID, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type='shift' AND entity_id=? AND action=?`, shiftID, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ut-docs#7595: two closers of one shift must produce exactly one close and one
// skim row, and the loser must learn the shift was already closed.
func TestCloseShift_ConcurrentClosesOneCloseOneSkim(t *testing.T) {
	ctx := context.Background()
	db := raceShiftDB(t)
	ids := seedOpenShifts(t, db, 10)
	const closers = 8
	for _, id := range ids {
		var wg sync.WaitGroup
		errs := make([]error, closers)
		for g := 0; g < closers; g++ {
			wg.Add(1)
			go func(g int) {
				defer wg.Done()
				_, errs[g] = CloseShift(ctx, db, ShiftCloseInput{
					ShiftID: id, ClosingCash: money.FromMinor(10000), Skim: money.FromMinor(4000), SkimApproverID: "user1",
				})
			}(g)
		}
		wg.Wait()
		ok := 0
		for _, err := range errs {
			if err == nil {
				ok++
			} else if !errors.Is(err, data.ErrShiftNotOpen) {
				t.Fatalf("shift %s: loser error = %v, want ErrShiftNotOpen", id, err)
			}
		}
		if ok != 1 {
			t.Fatalf("shift %s: %d closes succeeded, want exactly 1", id, ok)
		}
		if n := countAudit(t, db, id, "close"); n != 1 {
			t.Fatalf("shift %s: close audit rows = %d, want 1", id, n)
		}
		if n := countAudit(t, db, id, "cash_adjustment"); n != 1 {
			t.Fatalf("shift %s: skim rows = %d, want 1", id, n)
		}
		sum, err := data.NewPOSRepo(db).SumShiftAdjustments(ctx, id)
		if err != nil || sum != -4000 {
			t.Fatalf("shift %s: SumShiftAdjustments = %d err=%v, want -4000", id, sum, err)
		}
	}
}

// A payout racing the close either lands before it (counted) or is refused; it
// never lands on a closed shift.
func TestRecordCashAdjustment_RacingCloseNeverLandsOnClosedShift(t *testing.T) {
	ctx := context.Background()
	db := raceShiftDB(t)
	ids := seedOpenShifts(t, db, 10)
	for _, id := range ids {
		var wg sync.WaitGroup
		wg.Add(2)
		var adjErr error
		go func() {
			defer wg.Done()
			_, adjErr = RecordCashAdjustment(ctx, db, CashAdjustmentInput{ShiftID: id, Type: "payout", Amount: money.FromMinor(-500), Reason: "x", ActorID: "user1"})
		}()
		go func() {
			defer wg.Done()
			if _, err := CloseShift(ctx, db, ShiftCloseInput{ShiftID: id, ClosingCash: money.FromMinor(10000)}); err != nil {
				t.Errorf("close: %v", err)
			}
		}()
		wg.Wait()
		if adjErr != nil && !errors.Is(adjErr, data.ErrShiftNotOpen) {
			t.Fatalf("adjustment error = %v, want nil or ErrShiftNotOpen", adjErr)
		}
		var late int
		if err := db.QueryRow(`SELECT COUNT(*) FROM audit_log a WHERE a.entity_id=? AND a.action='cash_adjustment' AND a.rowid > (SELECT c.rowid FROM audit_log c WHERE c.entity_id=? AND c.action='close')`, id, id).Scan(&late); err != nil {
			t.Fatal(err)
		}
		if late != 0 {
			t.Fatalf("shift %s: %d adjustment(s) recorded after the close", id, late)
		}
		// The close's expected cash must include exactly the adjustments that landed first.
		var expected int64
		if err := db.QueryRow(`SELECT expected_cash FROM shifts WHERE id=?`, id).Scan(&expected); err != nil {
			t.Fatal(err)
		}
		sum, _ := data.NewPOSRepo(db).SumShiftAdjustments(ctx, id)
		if expected != 10000+sum {
			t.Fatalf("shift %s: expected_cash %d != opening+adjustments %d", id, expected, 10000+sum)
		}
	}
}
