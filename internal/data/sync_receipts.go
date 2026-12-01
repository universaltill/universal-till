package data

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

// ut-docs#3707 (ADR-0149 §5): a replica's phone-link picker needs the receipts
// the MAIN till holds. Main answers GET /api/sync/receipts (today only, capped,
// behind SyncReceiptsToReplicasKey); a replica reads it through the read view
// sales.receipts.main.v1.

// SyncReceiptsToReplicasKey is the shop-level switch (default off, absent =
// off): "1" lets the main till answer /api/sync/receipts and a replica ask for
// it. It is shop-wide, not per-till, so the replica sees the main till's value
// through the admin bundle (see perTillSetting's exception).
const SyncReceiptsToReplicasKey = "sync.receipts_to_replicas"

const (
	// SyncReceiptsMaxRows and SyncReceiptsMaxBytes cap one answer; over a cap
	// the newest receipts are kept and truncated is true.
	SyncReceiptsMaxRows  = 500
	SyncReceiptsMaxBytes = 256 << 10
)

// ErrSyncReceiptsDate: the asked business date is not this till's current one.
var ErrSyncReceiptsDate = errors.New("sync receipts: business_date is not today")

// MainReceipts is sales.receipts.main.v1's one result row: the main till's
// receipts for today, newest first. Unavailable is true when the main till
// could not be asked (switch off, offline, timeout, refused); Receipts is then
// empty and the caller shows its own receipts only.
type MainReceipts struct {
	Receipts    []ReceiptViewRow `json:"receipts"`
	Truncated   bool             `json:"truncated"`
	Unavailable bool             `json:"unavailable"`
	// Reason is set only when Unavailable: MainReceiptsDisabled (the shop
	// switch is off: the caller stays silent) or MainReceiptsUnreachable (the
	// main till could not be asked: the caller shows its notice).
	Reason string `json:"reason,omitempty"`
}

// MainReceipts.Reason values.
const (
	MainReceiptsDisabled    = "disabled"
	MainReceiptsUnreachable = "unreachable"
)

// MainReceiptsFunc asks the main till for today's receipts. internal/pages
// installs it (it owns the sync client); data cannot import that.
type MainReceiptsFunc func(ctx context.Context, db *sql.DB) (MainReceipts, error)

var mainReceiptsSource atomic.Pointer[MainReceiptsFunc]

// SetCoreViewMainReceipts installs (nil: removes) the replica's fetch and
// returns the previous one, so a test can put it back.
func SetCoreViewMainReceipts(f MainReceiptsFunc) (prev MainReceiptsFunc) {
	var p *MainReceiptsFunc
	if f != nil {
		p = &f
	}
	if old := mainReceiptsSource.Swap(p); old != nil {
		prev = *old
	}
	return prev
}

// ListTodayReceiptsForSync is the main till's answer: today's completed
// receipts, newest first, capped. businessDate "" means today; any other value
// (earlier, later, malformed) is ErrSyncReceiptsDate.
func (r *POSRepo) ListTodayReceiptsForSync(ctx context.Context, businessDate string) ([]ReceiptViewRow, bool, error) {
	return r.listTodayReceiptsForSync(ctx, businessDate, SyncReceiptsMaxRows, SyncReceiptsMaxBytes)
}

func (r *POSRepo) listTodayReceiptsForSync(ctx context.Context, businessDate string, maxRows, maxBytes int) ([]ReceiptViewRow, bool, error) {
	start, _, err := NewSettingsRepo(r.db).Get(ctx, "reports.business_day_start")
	if err != nil {
		return nil, false, fmt.Errorf("sync receipts: business day start: %w", err)
	}
	hh, mm := ParseBusinessDayStart(start)
	date, from, to := receiptsBusinessDay(coreViewNow().In(time.Local), hh, mm, 0)
	if businessDate != "" && businessDate != date {
		return nil, false, ErrSyncReceiptsDate
	}
	rows, err := r.ListReceiptViewRows(ctx, date, from, to, 0, maxRows+1, true)
	if err != nil {
		return nil, false, err
	}
	truncated := false
	if len(rows) > maxRows {
		rows, truncated = rows[:maxRows], true
	}
	// Byte cap: keep the newest receipts that fit (2 bytes of array brackets,
	// one comma per further row).
	used := 2
	for i, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			return nil, false, fmt.Errorf("sync receipts: encode: %w", err)
		}
		if i > 0 {
			used++
		}
		used += len(b)
		if used > maxBytes {
			rows, truncated = rows[:i], true
			break
		}
	}
	return rows, truncated, nil
}

// runSalesReceiptsMain is sales.receipts.main.v1's Run. Main till: its own
// receipts for today (so a plugin's code path is the same on either till).
// Replica: the main till's, only when the shop switch is on, else
// unavailable (reason disabled) without any request. Any failure is
// unavailable (reason unreachable), never an error. Like every view the result
// is a JSON array; this one always holds exactly one row.
func runSalesReceiptsMain(ctx context.Context, db *sql.DB, args map[string]int) (any, error) {
	unavailable := func(reason string) []MainReceipts {
		return []MainReceipts{{Receipts: []ReceiptViewRow{}, Unavailable: true, Reason: reason}}
	}
	st := NewSettingsRepo(db)
	replica, err := st.IsReplica(ctx)
	if err != nil {
		return nil, err
	}
	var res MainReceipts
	if !replica {
		rows, trunc, err := NewPOSRepo(db).ListTodayReceiptsForSync(ctx, "")
		if err != nil {
			return nil, err
		}
		res = MainReceipts{Receipts: rows, Truncated: trunc}
	} else {
		on, _, err := st.Get(ctx, SyncReceiptsToReplicasKey)
		if err != nil {
			return nil, err
		}
		src := mainReceiptsSource.Load()
		if on != "1" {
			return unavailable(MainReceiptsDisabled), nil
		}
		if src == nil {
			return unavailable(MainReceiptsUnreachable), nil
		}
		if res, err = (*src)(ctx, db); err != nil || res.Unavailable {
			return unavailable(MainReceiptsUnreachable), nil
		}
	}
	if res.Receipts == nil {
		res.Receipts = []ReceiptViewRow{}
	}
	off, lim := args["offset"], args["limit"]
	if off > len(res.Receipts) {
		off = len(res.Receipts)
	}
	end := off + lim
	if end > len(res.Receipts) {
		end = len(res.Receipts)
	}
	res.Receipts = res.Receipts[off:end]
	return []MainReceipts{res}, nil
}
