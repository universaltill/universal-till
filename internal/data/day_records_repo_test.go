package data_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/db"
	"github.com/universaltill/universal-till/internal/testsupport"
)

func dayDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(testsupport.MigratedDBFile(t, "days.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d.DB
}

func dayExec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := d.Exec(q, args...); err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
}

func daySale(t *testing.T, d *sql.DB, id, day string, test any) {
	t.Helper()
	dayExec(t, d, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, note, created_at, completed_at, local_date, test_mode)
		VALUES (?, 'R-'||?, 'completed', 'sale', 'EUR', 1000, 0, 160, 1000, 'call Petra Muster', ?||'T10:00:00Z', ?||'T10:00:00Z', ?, ?)`, id, id, day, day, day, test)
	dayExec(t, d, `INSERT OR IGNORE INTO items (id, name, base_price) VALUES ('coffee','Coffee',1000)`)
	dayExec(t, d, `INSERT INTO sale_lines (id, sale_id, item_id, line_no, name_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, staff_id, staff_name)
		VALUES ('l-'||?, ?, 'coffee', 1, 'Coffee', 1, 1000, 0, 1900, 160, 840, 1000, 'staff-7', 'Petra Muster')`, id, id)
	dayExec(t, d, `INSERT INTO fiscal_tse_signatures (sale_id, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm)
		VALUES (?, 1, 2, 'SER', 'a', 'b', 'SIG-'||?, 'ecdsa')`, id, id)
}

func dayTable(t *testing.T, r data.DayRecords, name string) data.DayRecordTable {
	t.Helper()
	for _, x := range r.Tables {
		if x.Name == name {
			return x
		}
	}
	t.Fatalf("no table %q in %v", name, r.Tables)
	return data.DayRecordTable{}
}

func TestDayRecords_ReadHoldsTheDayAndNoNames(t *testing.T) {
	d := dayDB(t)
	repo := data.NewDayRecordsRepo(d)
	ctx := context.Background()
	daySale(t, d, "s1", "2026-01-15", nil)
	daySale(t, d, "s2", "2026-01-16", nil)
	daySale(t, d, "practice", "2026-01-15", 1)
	dayExec(t, d, `UPDATE sales SET status='voided', voided_at='2026-01-15T18:00:00Z', voided_local_date='2026-01-15' WHERE id='s2'`)
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES
		('z1','eod','2026-01-15T22:00:00+01:00','{"gross":1000,"operators":[{"name":"Petra Muster"}],"staff":[{"staff_name":"Petra Muster"}]}','2026-01-15T21:00:00Z')`)

	got, err := repo.Read(ctx, "2026-01-15")
	if err != nil {
		t.Fatal(err)
	}
	if got.Sales != 2 || got.Day != "2026-01-15" {
		t.Fatalf("sales = %d day = %q; want the day's sale and the one voided that day", got.Sales, got.Day)
	}
	for _, name := range []string{"sales", "sale_lines", "fiscal_tse_signatures"} {
		if n := len(dayTable(t, got, name).Rows); n != 2 {
			t.Errorf("%s rows = %d, want 2", name, n)
		}
	}
	z := dayTable(t, got, "report_archive")
	if len(z.Rows) != 1 || !strings.Contains(strings.Join(z.Rows[0], "|"), `"gross":1000`) {
		t.Errorf("day-end report missing: %v", z.Rows)
	}
	for _, x := range got.Tables {
		all := strings.Join(x.Columns, "|")
		for _, row := range x.Rows {
			if len(row) != len(x.Columns) {
				t.Errorf("%s: %d cells for %d columns", x.Name, len(row), len(x.Columns))
			}
			all += "|" + strings.Join(row, "|")
		}
		for _, bad := range []string{"Petra", "staff_name", "masked_pan", "receipt_text", "customer_id", "practice", "tracking_token"} {
			if strings.Contains(all, bad) {
				t.Errorf("%s contains %q", x.Name, bad)
			}
		}
	}
	again, err := repo.Read(ctx, "2026-01-15")
	if err != nil || !reflect.DeepEqual(got, again) {
		t.Errorf("two reads differ (%v)", err)
	}
}

// fiscal_other_receipts comes with another change (till 0.47.0): absent is
// fine, and sandbox rows are never real records.
func TestDayRecords_OtherReceiptsWhenTheTableExists(t *testing.T) {
	d := dayDB(t)
	repo := data.NewDayRecordsRepo(d)
	daySale(t, d, "s1", "2026-01-15", nil)
	if _, err := repo.Read(context.Background(), "2026-01-15"); err != nil {
		t.Fatalf("without the table: %v", err)
	}
	dayExec(t, d, `CREATE TABLE IF NOT EXISTS fiscal_other_receipts (receipt_ref TEXT PRIMARY KEY, kind TEXT, provider TEXT, environment TEXT, receipt_no TEXT, queue_id TEXT, signed_at TEXT, signatures_json TEXT, created_at TEXT)`)
	dayExec(t, d, `INSERT INTO fiscal_other_receipts (receipt_ref, kind, provider, environment, receipt_no, queue_id, signed_at, signatures_json, created_at) VALUES
		('a','day_close','p','production','1','q','2026-01-15T21:00:00Z','[]','2026-01-15T21:00:00Z'),
		('b','day_close','p','sandbox','2','q','2026-01-15T21:00:00Z','[]','2026-01-15T21:00:00Z'),
		('c','day_close','p','production','3','q','2026-01-16T21:00:00Z','[]','2026-01-16T21:00:00Z')`)
	got, err := repo.Read(context.Background(), "2026-01-15")
	if err != nil {
		t.Fatal(err)
	}
	if rows := dayTable(t, got, "fiscal_other_receipts").Rows; len(rows) != 1 || rows[0][0] != "a" {
		t.Fatalf("rows = %v, want only a", rows)
	}
}

func TestDayRecords_DueDays(t *testing.T) {
	d := dayDB(t)
	repo := data.NewDayRecordsRepo(d)
	ctx := context.Background()
	if ok, err := repo.HasSignedSales(ctx); err != nil || ok {
		t.Fatalf("empty till: signed = %v, %v", ok, err)
	}
	for _, day := range []string{"2025-11-01", "2025-11-02", "2026-01-10", "2026-01-16"} {
		daySale(t, d, "s"+day, day, nil)
	}
	daySale(t, d, "p", "2025-10-01", 1) // practice only: no day
	if ok, err := repo.HasSignedSales(ctx); err != nil || !ok {
		t.Fatalf("signed = %v, %v; want true", ok, err)
	}
	due := func(want ...string) {
		t.Helper()
		got, err := repo.DueDays(ctx, "2026-01-16", "2026-01-02", 10)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("due = %v (%v), want %v", got, err, want)
		}
	}
	due("2025-11-01", "2025-11-02", "2026-01-10") // never today
	at := time.Date(2026, 1, 12, 0, 0, 0, 0, time.UTC)
	for _, day := range []string{"2025-11-01", "2025-11-02", "2026-01-10"} {
		if err := repo.RecordUpload(ctx, day, data.DayRecordUpload{SHA256: "x", Sales: 1}, at); err != nil {
			t.Fatal(err)
		}
	}
	due("2026-01-10") // recent days are always looked at again
	// A signature that arrives months later makes its old day due again.
	dayExec(t, d, `INSERT INTO fiscal_tse_reconciled_signatures (sale_id, tx_id, check_tier, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, created_at)
		VALUES ('s2025-11-02','tx','full',1,2,'S','a','b','c','d','2026-01-13T00:00:00Z')`)
	due("2025-11-02", "2026-01-10")
	if got, err := repo.DueDays(ctx, "2026-01-16", "2026-01-02", 1); err != nil || len(got) != 1 {
		t.Fatalf("limit ignored: %v %v", got, err)
	}
	u, ok, err := repo.Upload(ctx, "2026-01-10")
	if err != nil || !ok || u.SHA256 != "x" || u.Sales != 1 {
		t.Fatalf("Upload = %+v %v %v", u, ok, err)
	}
	if _, ok, _ := repo.Upload(ctx, "2026-01-11"); ok {
		t.Fatal("a day never sent has an upload")
	}
}

// The provider's export has no sale that was made while the signer was
// unreachable, so the package names those sales itself.
func TestDayRecords_ListsSalesMadeWithoutASignature(t *testing.T) {
	d := dayDB(t)
	repo := data.NewDayRecordsRepo(d)
	ctx := context.Background()
	for _, id := range []string{"signed", "open", "later"} {
		daySale(t, d, id, "2026-01-15", nil)
	}
	daySale(t, d, "practice", "2026-01-15", 1)
	daySale(t, d, "nextday", "2026-01-16", nil)
	dayExec(t, d, `DELETE FROM fiscal_tse_signatures`)
	if ok, err := repo.HasSignedSales(ctx); err != nil || ok {
		t.Fatalf("no signature and no try: %v, %v", ok, err)
	}
	for i, id := range []string{"open", "later", "practice", "nextday"} {
		dayExec(t, d, `INSERT INTO audit_log (id, entity_type, entity_id, action, created_at) VALUES (?, 'sale', ?, 'unsigned_fiscal_signing', '2026-01-15T10:00:05Z')`, "u"+strconv.Itoa(i), id)
	}
	dayExec(t, d, `INSERT INTO audit_log (id, entity_type, entity_id, action, created_at) VALUES ('r', 'sale', 'later', 'fiscal_signing_reconciled', '2026-01-15T12:00:00Z')`)
	if ok, err := repo.HasSignedSales(ctx); err != nil || !ok {
		t.Fatalf("a till whose signer never answered must still be archived: %v, %v", ok, err)
	}
	got, err := repo.Read(ctx, "2026-01-15")
	if err != nil {
		t.Fatal(err)
	}
	u := dayTable(t, got, "unsigned_sales")
	if want := []string{"sale_id", "receipt_no", "created_at", "currency", "total", "unsigned_at", "settled_at"}; !reflect.DeepEqual(u.Columns, want) {
		t.Fatalf("columns = %v", u.Columns)
	}
	want := [][]string{
		{"later", "R-later", "2026-01-15T10:00:00Z", "EUR", "1000", "2026-01-15T10:00:05Z", "2026-01-15T12:00:00Z"},
		{"open", "R-open", "2026-01-15T10:00:00Z", "EUR", "1000", "2026-01-15T10:00:05Z", ""},
	}
	if !reflect.DeepEqual(u.Rows, want) {
		t.Errorf("rows = %v\nwant %v", u.Rows, want)
	}
}

func dayRead(t *testing.T, d *sql.DB, day string) data.DayRecords {
	t.Helper()
	got, err := data.NewDayRecordsRepo(d).Read(context.Background(), day)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// Names and typed notes stay on the till, wherever they were typed.
func TestDayRecords_NamesAndTypedTextStayOnTheTill(t *testing.T) {
	d := dayDB(t)
	daySale(t, d, "s1", "2026-01-15", nil)
	rep, err := json.Marshal(data.EODReport{Day: "2026-01-15", Gross: 4711, GeneratedBy: "Petra Muster", Annotation: "Anna called in sick",
		Operators: []data.OperatorSales{{DisplayName: "Petra Muster"}}})
	if err != nil {
		t.Fatal(err)
	}
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('z1','eod','2026-01-15T22:00:00+01:00',?,'2026-01-15T21:00:00Z')`, string(rep))
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('z2','eod','2026-01-15T23:00:00+01:00','{"gross":1,"a_new_field":"Petra Muster"}','2026-01-15T22:00:00Z')`)
	dayExec(t, d, `INSERT INTO no_sale_events (id, created_at, local_date, reason) VALUES ('n1','2026-01-15T11:00:00Z','2026-01-15','change for Max Beispiel')`)
	dayExec(t, d, `INSERT OR IGNORE INTO payment_methods (id, name) VALUES ('card','Card')`)
	dayExec(t, d, `INSERT INTO payments (id, sale_id, method_id, amount, currency, reference, auth_code) VALUES ('p1','s1','card',1000,'EUR','table of Max Beispiel','A-1')`)
	dayExec(t, d, `INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at) VALUES ('c1','shift','sh1','cash_adjustment','{"type":"payout","amount":-7654,"reason":"wages Petra Muster"}','2026-01-15T12:00:00Z')`)
	b, err := json.Marshal(dayRead(t, d, "2026-01-15"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"Muster", "called in sick", "Beispiel"} {
		if strings.Contains(string(b), bad) {
			t.Errorf("leaves the till: %q", bad)
		}
	}
	for _, good := range []string{`\"gross\":4711`, "A-1", "-7654", "payout"} {
		if !strings.Contains(string(b), good) {
			t.Errorf("missing: %s", good)
		}
	}
}

// Every part of a day-end report is decided on: it goes, or it names people
// and stays. A new field fails here until somebody decides.
func TestDayRecords_EveryReportFieldIsDecided(t *testing.T) {
	stays := map[string]bool{"generated_by": true, "annotation": true, "operators": true, "staff": true, "no_sale_operators": true}
	rt := reflect.TypeOf(data.EODReport{})
	for i := range rt.NumField() {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		if goes := data.DayReportKey(name); goes == stays[name] {
			t.Errorf("report field %q: goes = %v, stays = %v", name, goes, stays[name])
		}
	}
}

// A signature whose sale was never saved belongs into the package: it is the
// only trace of it on the till.
func TestDayRecords_ASignatureWithoutASale(t *testing.T) {
	d := dayDB(t)
	daySale(t, d, "s1", "2026-01-15", nil)
	add := func(id, at string) {
		dayExec(t, d, `INSERT INTO fiscal_sign_journal (sale_id, sale_type, state, outcome, amount_minor, currency, evidence_json, receipt_json, reason, asked_at, updated_at)
			VALUES (?,'sale','signed_no_sale','approved',4321,'EUR','{"transaction_number":77,"signature_counter":9,"serial_number":"SER","signature":"SIG-77","note":"Petra Muster"}','{"qr_payload":"QR-77","lines":["Petra Muster"]}','error.db',?,?)`, id, at, at)
	}
	add("never-saved", "2026-01-15T12:00:00Z")
	add("other-day", "2026-01-16T12:00:00Z")
	tab := dayTable(t, dayRead(t, d, "2026-01-15"), "fiscal_sign_journal")
	if len(tab.Rows) != 1 {
		t.Fatalf("rows = %v", tab.Rows)
	}
	row := strings.Join(tab.Rows[0], "|")
	for _, want := range []string{"never-saved", "|77|9|SER|", "SIG-77", "QR-77", "4321"} {
		if !strings.Contains(row, want) {
			t.Errorf("no %s in %s", want, row)
		}
	}
	if strings.Contains(row, "Petra") {
		t.Errorf("a name leaves the till: %s", row)
	}
}

func TestDayRecords_CashMovementsOptionsAndReturns(t *testing.T) {
	d := dayDB(t)
	daySale(t, d, "s1", "2026-01-14", nil)
	daySale(t, d, "s2", "2026-01-15", nil)
	dayExec(t, d, `INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at) VALUES
		('c1','shift','sh1','cash_adjustment','{"type":"payout","amount":-7654,"currency":"EUR"}','2026-01-15T12:00:00Z'),
		('c2','shift','sh1','cash_adjustment','{"type":"skim","amount":-5000}','2026-01-16T12:00:00Z')`)
	dayExec(t, d, `INSERT INTO sale_line_modifiers (id, sale_line_id, group_name_snapshot, option_name_snapshot, price_delta_minor) VALUES ('m1','l-s2','Milk','Oat',50), ('m2','l-s1','Milk','Oat',50)`)
	dayExec(t, d, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('k1','s2','s1','return')`)
	got := dayRead(t, d, "2026-01-15")
	for name, want := range map[string][]string{
		"cash_movements":      {"c1", "sh1", "payout", "-7654", "2026-01-15T12:00:00Z"},
		"sale_line_modifiers": {"m1", "l-s2", "", "", "Milk", "Oat", "50"},
		"sale_links":          {"k1", "s2", "s1"},
	} {
		if rows := dayTable(t, got, name).Rows; len(rows) != 1 || !reflect.DeepEqual(rows[0], want) {
			t.Errorf("%s = %v, want %v", name, rows, want)
		}
	}
}

// A day without a sale is still a day: the shop was open, or money moved.
func TestDayRecords_ADayWithoutASaleIsDue(t *testing.T) {
	d := dayDB(t)
	repo := data.NewDayRecordsRepo(d)
	ctx := context.Background()
	daySale(t, d, "s1", "2026-01-10", nil)
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('z1','eod','2026-01-11T22:00:00+01:00','{"gross":0}','2026-01-11T21:00:00Z')`)
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at, test_mode) VALUES ('z2','eod','2026-01-12T22:00:00+01:00','{"gross":0}','2026-01-12T21:00:00Z',1)`)
	dayExec(t, d, `INSERT INTO no_sale_events (id, created_at, local_date) VALUES ('n1','2026-01-13T11:00:00Z','2026-01-13')`)
	dayExec(t, d, `INSERT INTO audit_log (id, entity_type, entity_id, action, data_json, created_at) VALUES ('c1','shift','sh1','cash_adjustment','{"type":"payout","amount":-1}','2026-01-14T12:00:00Z')`)
	dayExec(t, d, `INSERT INTO fiscal_sign_journal (sale_id, sale_type, state, outcome, amount_minor, currency, asked_at, updated_at) VALUES ('x','sale','signed_no_sale','approved',1,'EUR','2026-01-15T12:00:00Z','2026-01-15T12:00:00Z')`)
	due := func() string {
		t.Helper()
		days, err := repo.DueDays(ctx, "2026-02-20", "2026-02-06", 20)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(days, " ")
	}
	if got := due(); got != "2026-01-10 2026-01-11 2026-01-13 2026-01-14 2026-01-15" {
		t.Fatalf("due = %s", got)
	}
	for _, day := range strings.Fields(due()) {
		if err := repo.RecordUpload(ctx, day, data.DayRecordUpload{SHA256: "x"}, time.Date(2026, 1, 20, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	if got := due(); got != "" {
		t.Fatalf("still due: %s", got)
	}
	// A report made later for an old day.
	dayExec(t, d, `INSERT INTO report_archive (id, kind, period, content_json, created_at) VALUES ('z3','eod','2026-01-10T23:00:00+01:00','{"gross":0}','2026-01-25T21:00:00Z')`)
	if got := due(); got != "2026-01-10" {
		t.Fatalf("due after a late report: %q", got)
	}
}
