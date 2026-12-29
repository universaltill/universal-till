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
	// fiscalCashSure lies between the two "not found" that make it certain.
	fiscalCashSure = 15 * time.Minute
	// fiscalCashGiveUp: after this the till stops asking.
	fiscalCashGiveUp = 7 * 24 * time.Hour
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

type openCashMovement struct {
	fiscalRecordAsk
	Next string `json:"next"`
	// Sent is set just before the movement goes to the signer.
	Sent bool `json:"sent,omitempty"`
	// NotFound is when the signer first said that it does not have it.
	NotFound string `json:"not_found,omitempty"`
}

var (
	fiscalCashMu sync.Mutex // guards keyFiscalCashOpen and the two maps
	// fiscalCashQueued holds the movements that wait for their turn in this
	// process, fiscalCashSent the ones it sent, also when the mark could not be
	// saved. One that is in neither and not marked was lost with a stop.
	fiscalCashQueued = map[string]bool{}
	fiscalCashSent   = map[string]bool{}
)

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
		fiscalCashQueued[rec.ID] = true
		return append(l, openCashMovement{fiscalRecordAsk: rec, Next: now.Add(fiscalCashAskFirst).UTC().Format(time.RFC3339)})
	})
}

func markCashMovementSent(ctx context.Context, d *common.Deps, id string) {
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) []openCashMovement {
		delete(fiscalCashQueued, id)
		fiscalCashSent[id] = true
		for i := range l {
			l[i].Sent = l[i].Sent || l[i].ID == id
		}
		return l
	})
}

func dropOpenCashMovement(ctx context.Context, d *common.Deps, id string) {
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) (keep []openCashMovement) {
		delete(fiscalCashSent, id)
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
	ended := map[string]string{} // id: how the asking ends
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) (keep []openCashMovement) {
		for _, m := range l {
			next, err := time.Parse(time.RFC3339, m.Next)
			switch at, aerr := time.Parse(time.RFC3339, m.At); {
			case fiscalCashQueued[m.ID]: // its turn comes
			case !m.Sent && !fiscalCashSent[m.ID]:
				ended[m.ID] = "fiscal_cash_movement_not_sent"
				continue
			case aerr != nil || now.Sub(at) > fiscalCashGiveUp:
				ended[m.ID] = "fiscal_cash_movement_unanswered"
				continue
			case err == nil && now.Before(next):
			default:
				m.Next = now.Add(fiscalDayCloseInterval).UTC().Format(time.RFC3339)
				due = append(due, m)
			}
			keep = append(keep, m)
		}
		return keep
	})
	for id, how := range ended {
		noteCashMovementEnd(ctx, d, id, how)
	}
	if len(due) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	fiscalRecords.run(func() {
		for _, m := range due {
			if !askCashMovementAgain(ctx, d, m.ID, now) {
				return // the signer is away: the rest waits too
			}
		}
	})
}

// askCashMovementAgain asks for one movement, unless its answer came meanwhile.
// It reports whether the signer answered. One without an answer goes to the end
// of the list, so that the next round starts with another one.
func askCashMovementAgain(ctx context.Context, d *common.Deps, id string, now time.Time) bool {
	var m *openCashMovement
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) []openCashMovement {
		for i := range l {
			if l[i].ID == id {
				one := l[i]
				m = &one
			}
		}
		return l
	})
	if m == nil {
		return true
	}
	rec := m.fiscalRecordAsk
	rec.Kind = fiscalRecordCashAsk
	res := askFiscalRecord(ctx, d, rec)
	switch res {
	case fiscalRecordTaken:
		dropOpenCashMovement(ctx, d, id)
		auditFiscalRecord(ctx, d, id, "fiscal_cash_movement_recorded")
		return true
	case fiscalRecordNotNeeded:
		// It cannot be asked for. That says nothing about the signer's records.
		dropOpenCashMovement(ctx, d, id)
		noteCashMovementEnd(ctx, d, id, "fiscal_cash_movement_unanswered")
		return true
	case fiscalRecordNotFound:
		if at, err := time.Parse(time.RFC3339, m.At); err == nil && now.Sub(at) < fiscalCashSettled {
			return true
		}
		if first, err := time.Parse(time.RFC3339, m.NotFound); err == nil && now.Sub(first) >= fiscalCashSure {
			dropOpenCashMovement(ctx, d, id)
			noteCashMovementEnd(ctx, d, id, "fiscal_cash_movement_missing")
			return true
		}
	}
	changeOpenCashMovements(ctx, d, func(l []openCashMovement) []openCashMovement {
		for i, o := range l {
			if o.ID != id {
				continue
			}
			if res == fiscalRecordNotFound {
				if o.NotFound == "" {
					l[i].NotFound = now.UTC().Format(time.RFC3339)
				}
				return l
			}
			return append(append(l[:i:i], l[i+1:]...), o)
		}
		return l
	})
	return res == fiscalRecordNotFound
}

// noteCashMovementEnd writes down why nobody asks for a movement any more.
func noteCashMovementEnd(ctx context.Context, d *common.Deps, id, action string) {
	auditFiscalRecord(ctx, d, id, action)
	what := map[string]string{
		"fiscal_cash_movement_missing":    "the signer says that it does not have it",
		"fiscal_cash_movement_unanswered": "no answer; the signer may have it or not",
		"fiscal_cash_movement_not_sent":   "the till stopped before it was sent",
	}[action]
	logging.L().Warnf("fiscal record: cash movement %s: %s", id, what)
}

// fiscalClosingLine says how the closing id stands, "" when it needs no word.
// While it is open the line asks again by itself, after a minute less often.
func fiscalClosingLine(ctx context.Context, d *common.Deps, id, locale string) string {
	if p, ok := readPendingDayClose(ctx, d); ok && p.ID == id {
		slow, every := closingLinePace(p, time.Now())
		return fmt.Sprintf(`<span class="muted" data-testid="fiscal-closing" hx-get="/api/reports/eod/closing?id=%s&amp;slow=%s" hx-trigger="every %s" hx-swap="outerHTML">%s</span>`,
			html.EscapeString(url.QueryEscape(id)), slow, every, html.EscapeString(httpx.T(locale, "reports.eod.closing_open")))
	}
	if v, _, err := d.Settings.Get(ctx, keyFiscalDayCloseConfirmed); err == nil && v != "" && v == id {
		return fmt.Sprintf(`<span data-testid="fiscal-closing">✓ %s</span>`, html.EscapeString(httpx.T(locale, "reports.eod.closing_confirmed")))
	}
	return ""
}

func closingLinePace(p pendingDayClose, now time.Time) (slow, every string) {
	if at, err := time.Parse(time.RFC3339, p.At); err == nil && now.Sub(at) < time.Minute {
		return "0", "3s"
	}
	return "1", "30s"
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
		q := r.URL.Query()
		if p, ok := readPendingDayClose(r.Context(), d); ok && p.ID == q.Get("id") {
			if slow, _ := closingLinePace(p, time.Now()); slow == q.Get("slow") {
				w.WriteHeader(http.StatusNoContent) // nothing new: a screen reader stays quiet
				return
			}
		}
		fmt.Fprint(w, fiscalClosingLine(r.Context(), d, q.Get("id"), httpx.ResolveLocale(w, r)))
	}
}
