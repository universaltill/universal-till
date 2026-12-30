package pos

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
)

func checkedSale() SaleInput {
	return SaleInput{SaleType: "sale", Currency: "EUR", TaxInclusive: true, RegisterID: "", Lines: []SaleLineInput{articleLine()},
		VoucherIssues: []VoucherIssueInput{{Amount: money.FromMinor(1000)}},
		Payments:      []PaymentInput{{MethodID: "cash", Amount: money.FromMinor(2000)}}}
}

// everyRow is the whole database: each table with its rows in a fixed order.
func everyRow(t *testing.T, db *sql.DB) map[string][]string {
	t.Helper()
	read := func(q string) (out []string) {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		defer rows.Close()
		cols, _ := rows.Columns()
		for rows.Next() {
			v, p := make([]any, len(cols)), make([]any, len(cols))
			for i := range v {
				p[i] = &v[i]
			}
			if err := rows.Scan(p...); err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprint(v...))
		}
		slices.Sort(out)
		return out
	}
	all := map[string][]string{}
	for _, tb := range read(`SELECT name FROM sqlite_master WHERE type = 'table'`) {
		all[tb] = read(`SELECT * FROM "` + tb + `"`)
	}
	return all
}

// The trial leaves no trace: no row in any table (receipt and order numbers are
// rows too), no question to another till, and its input as it was. This package
// imports no plugin bus, printer or drawer, so it cannot reach them.
func TestCheckSale_LeavesNoTrace(t *testing.T) {
	db, in := setupVoucherDB(t), checkedSale()
	if _, err := CompleteSale(t.Context(), db, checkedSale()); err != nil { // the counters exist
		t.Fatal(err)
	}
	old, asked := RemoteOrderNo, 0
	RemoteOrderNo = func(context.Context, string, string) (data.OrderNoMode, string) {
		asked++
		return data.OrderNoLegacy, ""
	}
	t.Cleanup(func() { RemoteOrderNo = old })

	before := everyRow(t, db)
	if err := CheckSale(t.Context(), db, in); err != nil {
		t.Fatal(err)
	}
	for tb, rows := range everyRow(t, db) {
		if !reflect.DeepEqual(rows, before[tb]) {
			t.Errorf("table %s changed", tb)
		}
	}
	if asked != 0 {
		t.Error("the trial asked the main till for an order number")
	}
	if !reflect.DeepEqual(in, checkedSale()) {
		t.Errorf("the trial changed the sale: %+v", in)
	}
	if _, err := CompleteSale(t.Context(), db, in); err != nil {
		t.Fatalf("the checked sale is not stored: %v", err)
	}
	if asked != 1 {
		t.Errorf("the sale asked for an order number %d times", asked)
	}
}

func TestCheckSale_SaysWhatCompleteSaleWouldSay(t *testing.T) {
	db := setupVoucherDB(t)
	for name, spoil := range map[string]func(*SaleInput){
		"not enough paid": func(in *SaleInput) { in.Payments[0].Amount = 1 },
		"no such voucher": func(in *SaleInput) { in.Payments[0].VoucherID = "GS-NONE" },
		"not enough in stock": func(in *SaleInput) {
			in.Lines[0].Qty, in.Payments[0].Amount = 51, 52000
		},
	} {
		in := checkedSale()
		spoil(&in)
		check := CheckSale(t.Context(), db, in)
		_, stored := CompleteSale(t.Context(), db, in)
		if check == nil || stored == nil || check.Error() != stored.Error() {
			t.Errorf("%s: check %v, sale %v", name, check, stored)
		}
	}
}

// BenchmarkCheckSale is the extra time of a sale with a signer, next to the
// store step itself, in a real schema. UT_BENCH_SALES is the number of sales the
// shop has already (default 2000).
func BenchmarkCheckSale(b *testing.B) {
	db := setupVoucherDB(b)
	past, _ := strconv.Atoi(os.Getenv("UT_BENCH_SALES"))
	if past == 0 {
		past = 2000
	}
	if _, err := CompleteSale(b.Context(), db, checkedSale()); err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE inventory SET quantity = 1e9`); err != nil {
		b.Fatal(err)
	}
	copyRows(b, db, "sales", "receipt_no", past)
	copyRows(b, db, "sale_lines", "", past)
	copyRows(b, db, "payments", "", past)
	copyRows(b, db, "stock_movements", "", past)
	copyRows(b, db, "audit_log", "", past)
	// The day was closed last night, so the order numbers start again. Without
	// any day end the store step itself looks through every past sale.
	if os.Getenv("UT_BENCH_NO_DAY_END") == "" {
		if _, err := db.Exec(`INSERT INTO report_archive (id, kind, period, created_at, content_json) VALUES ('z', 'eod', 'x', datetime('now', '-6 hours'), '{}')`); err != nil {
			b.Fatal(err)
		}
	}
	in := checkedSale()
	for len(in.Lines) < 10 {
		in.Lines = append(in.Lines, articleLine())
	}
	in.Payments[0].Amount = money.FromMinor(11000)
	run := func(name string, f func() error) {
		b.Run(name, func(b *testing.B) {
			var all []time.Duration
			for b.Loop() {
				at := time.Now()
				if err := f(); err != nil {
					b.Fatal(err)
				}
				all = append(all, time.Since(at))
			}
			slices.Sort(all)
			b.ReportMetric(float64(all[len(all)*95/100].Microseconds())/1000, "p95-ms")
		})
	}
	run("check", func() error { return CheckSale(b.Context(), db, in) })
	run("store", func() error {
		in.VoucherIssues = []VoucherIssueInput{{Amount: money.FromMinor(1000)}} // a new number each time
		_, err := CompleteSale(b.Context(), db, in)
		return err
	})
}

// copyRows repeats the first row of table n times under new ids, 200 a day back
// from yesterday.
func copyRows(b *testing.B, db *sql.DB, table, unique string, n int) {
	b.Helper()
	rows, err := db.Query(`SELECT * FROM ` + table + ` LIMIT 0`)
	if err != nil {
		b.Fatal(err)
	}
	cols, _ := rows.Columns()
	rows.Close()
	into, from := "", ""
	for i, c := range cols {
		if i > 0 {
			into, from = into+", ", from+", "
		}
		into += c
		switch c {
		case "id", unique:
			from += "'c' || n.i"
		case "sale_id":
			from += "'c' || n.i"
		case "created_at", "completed_at", "paid_at":
			from += "strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-' || (1 + n.i / 200) || ' days')"
		case "local_date":
			from += "date('now', '-' || (1 + n.i / 200) || ' days')"
		default:
			from += "t." + c
		}
	}
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO `+table+` (`+into+`) SELECT `+from+` FROM n, (SELECT * FROM `+table+` LIMIT 1) t`, n); err != nil {
		b.Fatalf("copy %s: %v", table, err)
	}
}
