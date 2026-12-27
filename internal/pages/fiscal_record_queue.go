package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Closings and cash movements reach the signer one after the other, in the
// order they happened (ut-docs#9002). A closing takes 9 seconds and more, and
// an Android till has one plugin call for all of them, so a movement that did
// not wait its turn ran out of time before it was sent.

const (
	// keyFiscalCashOpen holds the cash movements without an answer
	// ([]openCashMovement as JSON), oldest first.
	keyFiscalCashOpen = "fiscal.cash_movement.open"
	// keyFiscalDayCloseConfirmed is the id of the last closing the signer took.
	keyFiscalDayCloseConfirmed = "fiscal.day_close.confirmed"

	// fiscalRecordCashAsk asks for the answer to a movement that was sent. It is
	// a kind of its own, so a plugin that does not know it sends nothing.
	fiscalRecordCashAsk  = "cash_movement_ask"
	fiscalRecordNotFound = "not-found"

	fiscalCashAskFirst = 2 * time.Minute
	// fiscalCashSettled: before this age "not found" can mean "not yet".
	fiscalCashSettled = 10 * time.Minute
)

type fiscalRecordQueue struct {
	mu      sync.Mutex
	last    chan struct{}
	running sync.WaitGroup
}

var fiscalRecords fiscalRecordQueue

// run takes its place now and runs f when everything before it is done. The
// returned channel closes when f is done.
func (q *fiscalRecordQueue) run(f func()) <-chan struct{} {
	mine := make(chan struct{})
	q.mu.Lock()
	before := q.last
	q.last = mine
	q.running.Add(1)
	q.mu.Unlock()
	go func() {
		defer logging.RecoverAndLog("pages.fiscalRecords")
		defer q.running.Done()
		defer close(mine)
		if before != nil {
			<-before
		}
		f()
	}()
	return mine
}

func (q *fiscalRecordQueue) wait() { q.running.Wait() }

type openCashMovement struct {
	fiscalRecordAsk
	Next string `json:"next"`
}

var fiscalCashMu sync.Mutex // guards keyFiscalCashOpen

// changeOpenCashMovements reads the list, lets f change it and saves it.
func changeOpenCashMovements(ctx context.Context, d *common.Deps, f func([]openCashMovement) []openCashMovement) {
	fiscalCashMu.Lock()
	defer fiscalCashMu.Unlock()
	ctx = context.WithoutCancel(ctx)
	v, _, err := d.Settings.Get(ctx, keyFiscalCashOpen)
	var list []openCashMovement
	if err == nil && v != "" {
		err = json.Unmarshal([]byte(v), &list)
	}
	if err != nil {
		logging.L().Errorf("fiscal record: read the open cash movements: %v", err)
		return
	}
	next := ""
	if list = f(list); len(list) > 0 {
		raw, err := json.Marshal(list)
		if err != nil {
			logging.L().Errorf("fiscal record: %v", err)
			return
		}
		next = string(raw)
	}
	if next == v {
		return
	}
	if err := d.Settings.SetMany(ctx, map[string]string{keyFiscalCashOpen: next}); err != nil {
		logging.L().Errorf("fiscal record: save the open cash movements: %v", err)
	}
}

func saveOpenCashMovement(ctx context.Context, d *common.Deps, rec fiscalRecordAsk, now time.Time) {
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) []openCashMovement {
		return append(l, openCashMovement{fiscalRecordAsk: rec, Next: now.Add(fiscalCashAskFirst).UTC().Format(time.RFC3339)})
	})
}

func dropOpenCashMovement(ctx context.Context, d *common.Deps, id string) {
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) (keep []openCashMovement) {
		for _, m := range l {
			if m.ID != id {
				keep = append(keep, m)
			}
		}
		return keep
	})
}

// askAgainCashMovements asks the signer for the answers that never came. It
// asks for a stored answer and sends no movement again: what did not arrive is
// not signed later (ADR-0056, amendment 2 of 2026-12-27).
func askAgainCashMovements(ctx context.Context, d *common.Deps, now time.Time) {
	if v, _, err := d.Settings.Get(ctx, keyFiscalCashOpen); err == nil && v == "" {
		return
	}
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return
	}
	var due []openCashMovement
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) []openCashMovement {
		for i := range l {
			if next, err := time.Parse(time.RFC3339, l[i].Next); err == nil && now.Before(next) {
				continue
			}
			l[i].Next = now.Add(fiscalDayCloseInterval).UTC().Format(time.RFC3339)
			due = append(due, l[i])
		}
		return l
	})
	if len(due) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	fiscalRecords.run(func() {
		for _, m := range due {
			rec := m.fiscalRecordAsk
			rec.Kind = fiscalRecordCashAsk
			switch askFiscalRecord(ctx, d, rec) {
			case fiscalRecordTaken:
				dropOpenCashMovement(ctx, d, m.ID)
				auditFiscalRecord(ctx, d, m.ID, "fiscal_cash_movement_recorded")
			case fiscalRecordNotFound:
				if at, err := time.Parse(time.RFC3339, m.At); err == nil && now.Sub(at) < fiscalCashSettled {
					continue
				}
				cashMovementMissing(ctx, d, m.ID)
			case fiscalRecordNotNeeded:
				cashMovementMissing(ctx, d, m.ID)
			default:
				return // the signer is away: the rest waits too
			}
		}
	})
}

// cashMovementMissing: the signer's records do not have it, and the till's do.
func cashMovementMissing(ctx context.Context, d *common.Deps, id string) {
	dropOpenCashMovement(ctx, d, id)
	auditFiscalRecord(ctx, d, id, "fiscal_cash_movement_missing")
	logging.L().Warnf("fiscal record: cash movement %s is not in the signer's records", id)
}

// fiscalClosingLine says how the closing id stands, "" when it needs no word.
// While it is open the line asks again by itself.
func fiscalClosingLine(ctx context.Context, d *common.Deps, id, locale string) string {
	if p, ok := readPendingDayClose(ctx, d); ok && p.ID == id {
		return fmt.Sprintf(`<span class="muted" data-testid="fiscal-closing" hx-get="/api/reports/eod/closing?id=%s" hx-trigger="every 3s" hx-swap="outerHTML">%s</span>`,
			html.EscapeString(url.QueryEscape(id)), html.EscapeString(httpx.T(locale, "reports.eod.closing_open")))
	}
	if v, _, err := d.Settings.Get(ctx, keyFiscalDayCloseConfirmed); err == nil && v != "" && v == id {
		return fmt.Sprintf(`<span data-testid="fiscal-closing">✓ %s</span>`, html.EscapeString(httpx.T(locale, "reports.eod.closing_confirmed")))
	}
	return ""
}

// openClosingLine is the line for the page itself: only a closing that is open.
func openClosingLine(ctx context.Context, d *common.Deps, locale string) string {
	p, ok := readPendingDayClose(ctx, d)
	if !ok {
		return ""
	}
	return fiscalClosingLine(ctx, d, p.ID, locale)
}

func handleFiscalClosingLine(d *common.Deps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, fiscalClosingLine(r.Context(), d, r.URL.Query().Get("id"), httpx.ResolveLocale(w, r)))
	}
}
