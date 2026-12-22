package data

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/universaltill/universal-till/internal/money"
)

// StaffSales is one staff member's lines (ut-docs#7947): the person the sale
// line says did the work (sale_lines.staff_id), not the login that rang it up.
// The rules are salesAggregateStaff's (ADR-0249), so the till's own report,
// the cloud rollup and the Z report's BY STAFF agree:
//   - completed sales only; return lines subtract on the refund's own date,
//     under the staff the return line carries;
//   - Net is VAT-inclusive after line discounts only: a whole-basket discount
//     is not split across lines, so staff nets can add up to more than the
//     day's net sales;
//   - Lines counts sale lines (refund lines are not counted);
//   - StaffID "" is Nobody: lines without a staff member.
//
// Name is the roster's current name, else the name on the lines (a removed
// staff member keeps their past lines).
type StaffSales struct {
	Day      string      `json:"day,omitempty"` // local business date; empty for a window total
	StaffID  string      `json:"staff_id"`
	Name     string      `json:"name"`
	Net      money.Money `json:"net"`
	Refunded money.Money `json:"refunded"`
	Qty      float64     `json:"qty"` // quantity sold minus quantity refunded
	Lines    int         `json:"lines"`
}

// staffSales is the one query behind every staff figure: where narrows the
// sales (s), byDay adds the local date to the grouping.
func (r *POSRepo) staffSales(ctx context.Context, byDay bool, where string, args ...any) ([]StaffSales, error) {
	dayCol, dayGroup := "''", ""
	if byDay {
		dayCol, dayGroup = "s.local_date", "s.local_date, "
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT `+dayCol+`, COALESCE(sl.staff_id, ''),
  COALESCE(NULLIF(MAX(st.name), ''), MAX(sl.staff_name), ''),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.total_after_tax ELSE -sl.total_after_tax END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'return' THEN sl.total_after_tax ELSE 0 END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN sl.quantity ELSE -sl.quantity END), 0),
  COALESCE(SUM(CASE WHEN s.sale_type = 'sale' THEN 1 ELSE 0 END), 0)
FROM sale_lines sl
JOIN sales s ON s.id = sl.sale_id
LEFT JOIN staff st ON st.id = sl.staff_id
WHERE s.status = 'completed' AND s.sale_type IN ('sale', 'return') AND `+where+`
GROUP BY `+dayGroup+`COALESCE(sl.staff_id, '')
ORDER BY `+dayGroup+`COALESCE(sl.staff_id, '')`, args...)
	if err != nil {
		return nil, fmt.Errorf("staff sales: %w", err)
	}
	defer rows.Close()
	var out []StaffSales
	for rows.Next() {
		var s StaffSales
		var net, refunded int64
		if err := rows.Scan(&s.Day, &s.StaffID, &s.Name, &net, &refunded, &s.Qty, &s.Lines); err != nil {
			return nil, fmt.Errorf("scan staff sales: %w", err)
		}
		s.Net, s.Refunded = money.FromMinor(net), money.FromMinor(refunded)
		out = append(out, s)
	}
	return out, rows.Err()
}

// StaffSalesByDay is the sales_staff fact source of the till's report library
// (ut-docs#7947): one row per local date (from..to inclusive, YYYY-MM-DD) and
// staff member, Nobody included as StaffID "" (the caller decides whether to
// show it).
func (r *POSRepo) StaffSalesByDay(ctx context.Context, from, to string) ([]StaffSales, error) {
	return r.staffSales(ctx, true, `s.local_date BETWEEN date(?) AND date(?)`, from, to)
}

// StaffSalesForInstantWindow is the Z report's BY STAFF (ut-docs#7947 R7) over
// the close-to-close window (ADR-0066), same rules as StaffSalesByDay. It is
// nil when no line in the window names a staff member, so a till that does
// not use "who did it" prints no section. Staff are sorted by Net (highest
// first), Nobody last.
func (r *POSRepo) StaffSalesForInstantWindow(ctx context.Context, from, to time.Time) ([]StaffSales, error) {
	win, args := instantWindow(saleArrivalCol("s"), from, to)
	rows, err := r.staffSales(ctx, false, win, args...)
	return zStaff(rows), err
}

// StaffSalesForDay is StaffSalesForInstantWindow for one local business date
// (the EndOfDay date path), same omission and order.
func (r *POSRepo) StaffSalesForDay(ctx context.Context, day string) ([]StaffSales, error) {
	rows, err := r.staffSales(ctx, false, `s.local_date = date(?)`, day)
	return zStaff(rows), err
}

func zStaff(rows []StaffSales) []StaffSales {
	named := false
	for _, s := range rows {
		if s.StaffID != "" {
			named = true
		}
	}
	if !named {
		return nil
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if (rows[i].StaffID == "") != (rows[j].StaffID == "") {
			return rows[j].StaffID == ""
		}
		return rows[i].Net > rows[j].Net
	})
	return rows
}

// StaffLine is one sale or refund line of a staff member (the report
// library's drill-down, ut-docs#7947 R6).
type StaffLine struct {
	SaleID  string
	Receipt string
	At      string // the sale's created_at (UTC text)
	Item    string
	Qty     float64
	Total   money.Money // VAT-inclusive line total, positive for a refund too
	Refund  bool
}

// StaffLines lists staffID's completed sale and refund lines between two local
// dates (inclusive), newest first, at most limit. staffID "" lists Nobody's.
func (r *POSRepo) StaffLines(ctx context.Context, staffID, from, to string, limit int) ([]StaffLine, error) {
	if limit < 1 || limit > 1000 {
		limit = 500
	}
	rows, err := r.db.QueryContext(ctx, `
SELECT s.id, COALESCE(s.receipt_no, ''), COALESCE(s.created_at, ''), COALESCE(sl.name_snapshot, ''),
  COALESCE(sl.quantity, 0), COALESCE(sl.total_after_tax, 0), s.sale_type = 'return'
FROM sale_lines sl
JOIN sales s ON s.id = sl.sale_id
WHERE s.status = 'completed' AND s.sale_type IN ('sale', 'return')
  AND s.local_date BETWEEN date(?) AND date(?) AND COALESCE(sl.staff_id, '') = ?
ORDER BY s.created_at DESC, sl.line_no
LIMIT ?`, from, to, staffID, limit)
	if err != nil {
		return nil, fmt.Errorf("staff lines: %w", err)
	}
	defer rows.Close()
	var out []StaffLine
	for rows.Next() {
		var l StaffLine
		var total int64
		if err := rows.Scan(&l.SaleID, &l.Receipt, &l.At, &l.Item, &l.Qty, &total, &l.Refund); err != nil {
			return nil, fmt.Errorf("scan staff line: %w", err)
		}
		l.Total = money.FromMinor(total)
		out = append(out, l)
	}
	return out, rows.Err()
}

// StaffInUse reports whether this till uses the staff ("who did it") list: a
// roster entry exists or any sale line names a staff member (ut-docs#7947).
func (r *POSRepo) StaffInUse(ctx context.Context) (bool, error) {
	var n int
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM staff) OR EXISTS(SELECT 1 FROM sale_lines WHERE COALESCE(staff_id, '') != '')`).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("staff in use: %w", err)
	}
	return n == 1, nil
}
