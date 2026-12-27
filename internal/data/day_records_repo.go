package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// DayRecordTable is one table of a day's records: text cells, NULL as "".
type DayRecordTable struct {
	Name    string
	Columns []string
	Rows    [][]string
}

// DayRecords is everything the till holds about one sales day that its shop
// must be able to show later (ADR-0296, ut-docs#8977).
type DayRecords struct {
	Day    string
	Sales  int
	Tables []DayRecordTable
}

// DayRecordUpload is the last package of a day the cloud accepted.
type DayRecordUpload struct {
	SHA256 string
	Sales  int
}

// DayRecordsRepo reads the records of a sales day and keeps the list of what
// the cloud archive already holds.
type DayRecordsRepo struct{ db *sql.DB }

func NewDayRecordsRepo(db *sql.DB) *DayRecordsRepo { return &DayRecordsRepo{db: db} }

// realSale leaves practice sales out; NULL is a sale from before the stamp.
const realSale = `COALESCE(s.test_mode, 0) = 0`

// saleDay is the sale's own calendar day in the shop.
const saleDay = `COALESCE(NULLIF(s.local_date, ''), substr(s.created_at, 1, 10))`

// daySales picks the sales of a day: made that day, or voided that day. ?1 is
// the day.
const daySales = `SELECT s.id FROM sales s WHERE ` + realSale + ` AND (` + saleDay + ` = ?1 OR s.voided_local_date = ?1)`

// logDay and signDay are the shop's calendar day of a till log entry and of a
// question to the signer.
const (
	logDay  = `date(created_at, 'localtime')`
	signDay = `date(asked_at, 'localtime')`
)

// dayRecordTable names the columns that leave the till. It is a list of what
// goes, never "all columns": customer ids, staff names, card slip text,
// masked card numbers, typed text (notes, reasons, payment references) and
// tracking tokens stay here, and a column added later stays here too until someone lists it.
type dayRecordTable struct {
	name    string
	from    string // the source when it is not the table of that name
	columns string
	where   string // ?1 is the day
	order   string
	json    string // a JSON column cleared of personal parts
	maybe   bool   // the table may not exist in this build
}

var dayRecordTables = []dayRecordTable{
	{name: "sales", order: "id", where: `id IN (` + daySales + `)`,
		columns: "id, receipt_no, display_no, status, sale_type, tender_type, currency, tax_inclusive, subtotal, discount_total, tax_total, total, rounding, service_charge_amount, service_charge_tax_basis_bp, voucher_issue_total, order_type, register_id, till_id, cashier_id, created_at, completed_at, local_date, voided_at, voided_local_date"},
	{name: "sale_lines", order: "sale_id, line_no, id", where: `sale_id IN (` + daySales + `)`,
		columns: "id, sale_id, line_no, item_id, variant_id, name_snapshot, sku_snapshot, barcode_snapshot, quantity, unit_price, line_discount, tax_rate_bp, tax_amount, total_before_tax, total_after_tax, order_type, refund_of_line_id, staff_id"},
	{name: "payments", order: "sale_id, id", where: `sale_id IN (` + daySales + `)`,
		columns: "id, sale_id, method_id, amount, currency, change_given, tip_amount, auth_code, terminal_id, trace_id, voucher_id, paid_at, local_date"},
	// The options chosen on a line: they can change its price and its tax rate.
	{name: "sale_line_modifiers", order: "sale_line_id, id", where: `sale_line_id IN (SELECT id FROM sale_lines WHERE sale_id IN (` + daySales + `))`,
		columns: "id, sale_line_id, group_id, option_id, group_name_snapshot, option_name_snapshot, price_delta_minor"},
	{name: "sale_links", order: "sale_id, id", where: `sale_id IN (` + daySales + `)`,
		columns: "id, sale_id, original_sale_id"},
	{name: "sale_discounts", order: "sale_id, id", where: `sale_id IN (` + daySales + `)`,
		columns: "id, sale_id, line_id, type, value, amount, reason"},
	{name: "sale_charges", order: "sale_id, seq", where: `sale_id IN (` + daySales + `)`,
		columns: "sale_id, seq, key, label, amount_minor, tax_basis_bp, base"},
	{name: "fiscal_tse_signatures", order: "sale_id", where: `sale_id IN (` + daySales + `)`,
		columns: "sale_id, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, created_at"},
	{name: "fiscal_tse_reconciled_signatures", order: "sale_id", where: `sale_id IN (` + daySales + `)`,
		columns: "sale_id, tx_id, check_tier, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, created_at"},
	{name: "fiscal_receipt_evidence", order: "sale_id", where: `sale_id IN (` + daySales + `)`,
		columns: "sale_id, qr_payload, lines_json, created_at"},
	// The signatures that got no sale: a saved sale deletes its row here. Only
	// the named parts of the evidence go, so nothing an add-on put beside them.
	{name: "fiscal_sign_journal", order: "sale_id", where: signDay + ` = ?1`,
		from: `(SELECT sale_id, sale_type, state, outcome, amount_minor, currency, asked_at, updated_at,
  json_extract(nullif(evidence_json, ''), '$.transaction_number') AS transaction_number,
  json_extract(nullif(evidence_json, ''), '$.signature_counter') AS signature_counter,
  json_extract(nullif(evidence_json, ''), '$.serial_number') AS serial_number,
  json_extract(nullif(evidence_json, ''), '$.start_time') AS start_time,
  json_extract(nullif(evidence_json, ''), '$.log_time') AS log_time,
  json_extract(nullif(evidence_json, ''), '$.signature') AS signature,
  json_extract(nullif(evidence_json, ''), '$.signature_algorithm') AS signature_algorithm,
  json_extract(nullif(receipt_json, ''), '$.qr_payload') AS qr_payload FROM fiscal_sign_journal)`,
		columns: "sale_id, sale_type, state, outcome, amount_minor, currency, transaction_number, signature_counter, serial_number, start_time, log_time, signature, signature_algorithm, qr_payload, asked_at, updated_at"},
	// The sales that completed without a signature. The provider's own export
	// does not have them, so this list is the only place that names them.
	{name: "unsigned_sales", order: "sale_id", where: `sale_id IN (` + daySales + `)`,
		from: `(SELECT s.id AS sale_id, s.receipt_no, s.created_at, s.currency, s.total, min(a.created_at) AS unsigned_at,
  (SELECT min(r.created_at) FROM audit_log r WHERE r.entity_type = 'sale' AND r.entity_id = s.id
    AND r.action IN ('fiscal_signing_resolved', 'fiscal_signing_reconciled')) AS settled_at
  FROM audit_log a JOIN sales s ON s.id = a.entity_id
  WHERE a.entity_type = 'sale' AND a.action = 'unsigned_fiscal_signing' GROUP BY s.id)`,
		columns: "sale_id, receipt_no, created_at, currency, total, unsigned_at, settled_at"},
	{name: "fiscal_signing_outages", order: "started_at, id", where: `date(started_at, 'localtime') <= ?1 AND (ended_at IS NULL OR ended_at = '' OR date(ended_at, 'localtime') >= ?1)`,
		columns: "id, started_at, ended_at, reason, unsigned_count"},
	{name: "fiscal_other_receipts", order: "signed_at, receipt_ref", maybe: true, where: `environment = 'production' AND date(signed_at, 'localtime') = ?1`,
		columns: "receipt_ref, kind, provider, receipt_no, queue_id, signed_at, signatures_json, created_at"},
	{name: "report_archive", order: "period, id", json: "content_json", where: `COALESCE(test_mode, 0) = 0 AND substr(period, 1, 10) = ?1`,
		columns: "id, kind, period, z_number, prev_z_number, prev_closed_at, first_receipt, last_receipt, content_json, created_at"},
	{name: "shifts", order: "opened_at, id", where: `date(opened_at, 'localtime') = ?1 OR date(closed_at, 'localtime') = ?1`,
		columns: "id, register_id, cashier_id, opened_at, closed_at, opening_cash, closing_cash, expected_cash, new_float"},
	{name: "no_sale_events", order: "created_at, id", where: `local_date = ?1`,
		columns: "id, created_at, local_date, register_id, till_id, actor_id, approver_id"},
	// Cash put into or taken out of the drawer; the typed reason stays here.
	{name: "cash_movements", order: "created_at, id", where: logDay + ` = ?1`,
		from: `(SELECT id, entity_id AS shift_id, json_extract(data_json, '$.type') AS type, json_extract(data_json, '$.amount') AS amount, created_at
  FROM audit_log WHERE entity_type = 'shift' AND action = 'cash_adjustment')`,
		columns: "id, shift_id, type, amount, created_at"},
	// The till log without its details: they can hold names.
	{name: "audit_log", order: "created_at, id", where: logDay + ` = ?1`,
		columns: "id, actor_id, entity_type, entity_id, action, created_at"},
}

// dayReportKeys are the parts of a day-end report that go: a list of what
// goes, so a field added later stays here until someone lists it. Not in it:
// generated_by, annotation, operators, staff and no_sale_operators, which hold
// names or typed text.
var dayReportKeys = []string{
	"day", "from", "to", "sales_count", "gross", "refund_count", "refund_total", "hand_refund_count", "hand_refund_total",
	"cancel_count", "cancel_total", "cleared_basket_count", "cleared_basket_total", "no_sale_count", "late_entries",
	"net", "tax_net", "tax_bands", "method_tax_bands", "methods", "tips", "departments", "tills", "article_groups", "articles", "order_types",
	"fiscal_device", "vouchers_issued_count", "vouchers_issued", "vouchers_redeemed_count", "vouchers_redeemed",
	"vouchers_imported_count", "vouchers_imported", "vouchers_adjusted_count", "vouchers_adjusted",
	"first_receipt", "last_receipt", "generated_at", "cash_reconciliation", "restored_from_backup",
}

// DayReportKey reports whether that part of a day-end report leaves the till.
func DayReportKey(name string) bool { return slices.Contains(dayReportKeys, name) }

// HasSignedSales reports whether this till ever signed a sale or tried to.
func (r *DayRecordsRepo) HasSignedSales(ctx context.Context) (bool, error) {
	var ok bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM fiscal_tse_signatures)
		OR EXISTS (SELECT 1 FROM fiscal_receipt_evidence) OR EXISTS (SELECT 1 FROM fiscal_sign_journal)
		OR EXISTS (SELECT 1 FROM audit_log WHERE entity_type = 'sale' AND action = 'unsigned_fiscal_signing')`).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("day records: signed sales: %w", err)
	}
	return ok, nil
}

// DueDays lists the finished days to build, oldest first: a day never sent,
// every day since recheckFrom, and an older day that got a sale, a signature
// or a report after it was sent. A day without a sale counts when something
// else happened on it. today itself is never finished.
func (r *DayRecordsRepo) DueDays(ctx context.Context, today, recheckFrom string, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
WITH d AS (
  SELECT `+saleDay+` AS day, max(COALESCE(s.recorded_at, '')) AS recorded, max(COALESCE(q.created_at, '')) AS signed
  FROM sales s LEFT JOIN fiscal_tse_reconciled_signatures q ON q.sale_id = s.id
  WHERE `+realSale+` GROUP BY 1
  UNION ALL
  SELECT s.voided_local_date, '', '' FROM sales s WHERE `+realSale+` AND COALESCE(s.voided_local_date, '') != '' GROUP BY 1
  UNION ALL
  SELECT substr(period, 1, 10), max(created_at), '' FROM report_archive WHERE COALESCE(test_mode, 0) = 0 GROUP BY 1
  UNION ALL
  SELECT date(opened_at, 'localtime'), '', '' FROM shifts
  UNION ALL
  SELECT date(closed_at, 'localtime'), '', '' FROM shifts
  UNION ALL
  SELECT local_date, '', '' FROM no_sale_events
  UNION ALL
  SELECT `+logDay+`, '', '' FROM audit_log WHERE entity_type = 'shift' AND action = 'cash_adjustment'
  UNION ALL
  SELECT `+signDay+`, '', max(updated_at) FROM fiscal_sign_journal GROUP BY 1
)
SELECT DISTINCT d.day FROM d LEFT JOIN day_record_uploads u ON u.day = d.day
WHERE d.day > '' AND d.day < ? AND (u.day IS NULL OR d.day >= ?
  OR (d.recorded != '' AND julianday(d.recorded) > julianday(u.uploaded_at))
  OR (d.signed != '' AND julianday(d.signed) > julianday(u.uploaded_at)))
ORDER BY d.day LIMIT ?`, today, recheckFrom, limit)
	if err != nil {
		return nil, fmt.Errorf("day records: due days: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var day string
		if err := rows.Scan(&day); err != nil {
			return nil, fmt.Errorf("day records: due days: %w", err)
		}
		out = append(out, day)
	}
	return out, rows.Err()
}

// Read loads one day, all tables from the same moment.
func (r *DayRecordsRepo) Read(ctx context.Context, day string) (DayRecords, error) {
	tx, err := r.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return DayRecords{}, fmt.Errorf("day records: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	out := DayRecords{Day: day}
	for _, t := range dayRecordTables {
		if t.maybe {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, t.name).Scan(&n); err != nil {
				return DayRecords{}, fmt.Errorf("day records: %s: %w", t.name, err)
			}
			if n == 0 {
				continue
			}
		}
		table, err := readDayTable(ctx, tx, t, day)
		if err != nil {
			return DayRecords{}, fmt.Errorf("day records: %s: %w", t.name, err)
		}
		if t.name == "sales" {
			out.Sales = len(table.Rows)
		}
		out.Tables = append(out.Tables, table)
	}
	return out, nil
}

func readDayTable(ctx context.Context, tx *sql.Tx, t dayRecordTable, day string) (DayRecordTable, error) {
	out := DayRecordTable{Name: t.name, Columns: strings.Split(t.columns, ", ")}
	// Names and conditions come from dayRecordTables only, never from outside.
	from := t.name
	if t.from != "" {
		from = t.from
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+t.columns+` FROM `+from+` WHERE `+t.where+` ORDER BY `+t.order, day)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		cells := make([]sql.NullString, len(out.Columns))
		dest := make([]any, len(cells))
		for i := range cells {
			dest[i] = &cells[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return out, err
		}
		row := make([]string, len(cells))
		for i, c := range cells {
			row[i] = c.String
			if out.Columns[i] == t.json && row[i] != "" {
				if row[i], err = withoutPersonalParts(row[i]); err != nil {
					return out, err
				}
			}
		}
		out.Rows = append(out.Rows, row)
	}
	return out, rows.Err()
}

// withoutPersonalParts keeps only the listed parts of a day-end report. Content
// that is not a JSON object is refused, not passed on unread.
func withoutPersonalParts(raw string) (string, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return "", fmt.Errorf("report content: %w", err)
	}
	for k := range m {
		if !DayReportKey(k) {
			delete(m, k)
		}
	}
	b, err := json.Marshal(m)
	return string(b), err
}

// Upload is the accepted package of day; ok=false when there is none.
func (r *DayRecordsRepo) Upload(ctx context.Context, day string) (DayRecordUpload, bool, error) {
	var u DayRecordUpload
	err := r.db.QueryRowContext(ctx, `SELECT content_sha256, sales_count FROM day_record_uploads WHERE day = ?`, day).Scan(&u.SHA256, &u.Sales)
	if errors.Is(err, sql.ErrNoRows) {
		return DayRecordUpload{}, false, nil
	}
	if err != nil {
		return DayRecordUpload{}, false, fmt.Errorf("day records: upload of %s: %w", day, err)
	}
	return u, true, nil
}

// RecordUpload notes that the cloud holds this package of day as of at (the
// moment the day was read, so a change made while it was sent is seen later).
func (r *DayRecordsRepo) RecordUpload(ctx context.Context, day string, u DayRecordUpload, at time.Time) error {
	_, err := r.db.ExecContext(ctx, `
INSERT INTO day_record_uploads (day, content_sha256, sales_count, uploaded_at) VALUES (?, ?, ?, ?)
ON CONFLICT (day) DO UPDATE SET content_sha256 = excluded.content_sha256,
  sales_count = excluded.sales_count, uploaded_at = excluded.uploaded_at`,
		day, u.SHA256, u.Sales, at.UTC().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("day records: record upload of %s: %w", day, err)
	}
	return nil
}
