package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// The signing service does one thing at a time: what arrives while a day
// closing runs there waits until the closing is done. In the sandbox that took
// 9.4 to 9.8 seconds, and once it took longer than the till waits. The till
// said "not signed", and the service signed the sale 5 seconds later
// (ut-docs#9002). So the till waits longer while a closing has no answer, and
// the automatic day end does not start while something is being sold.

var (
	// fiscalClosingUntil is the end (Unix ns) of the time in which a closing may
	// still run at the signing service; 0 when none does.
	fiscalClosingUntil atomic.Int64
	// fiscalClosingWait is how long a sale, a return or a cash movement waits
	// for its answer in that time. A var for the tests only.
	fiscalClosingWait = plugins.FiscalSignTimeout
	// fiscalExportUntil is the same for the download of an export file
	// (fiscal_export.go).
	fiscalExportUntil atomic.Int64
	// fiscalAsks counts the sales, returns and cash movements that wait for the
	// signing service now.
	fiscalAsks atomic.Int32
)

func fiscalClosingRuns() bool {
	return time.Now().UnixNano() < fiscalClosingUntil.Load()
}

// fiscalWait is how long to wait for the answer to a sale, a return or a cash
// movement: usual, or longer while a closing or an export may still run.
func fiscalWait(usual time.Duration) time.Duration {
	if fiscalClosingRuns() || time.Now().UnixNano() < fiscalExportUntil.Load() {
		return fiscalClosingWait
	}
	return usual
}

// fiscalNoAnswerReason is the reason kept with a sale that got no answer in
// time. A sale that found no free call never left the till; every other one may
// be signed at the service all the same.
func fiscalNoAnswerReason(err error, closing bool) string {
	reason := fmt.Sprintf("signing dispatch failed: %v", err)
	if closing && !errors.Is(err, plugins.ErrNoCallSlot) {
		reason += "; a day closing was running, and the signing service may have signed this sale after the till stopped waiting"
	}
	return reason
}

// handleFiscalClosingWait is the cashier's line while a payment, a return or a
// cash movement waits behind a day closing. Idle, it only waits for the next
// one to start (base.html carries the same element).
func handleFiscalClosingWait() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !tapSignedIn(w, r) {
			return
		}
		waits := fiscalAsks.Load() > 0 && fiscalClosingRuns()
		w.Header().Set("Cache-Control", "no-store")
		if waits && r.URL.Query().Get("shown") != "" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		view := map[string]any{"Waits": waits}
		httpx.RenderPartial("ui/partials/fiscal_closing_wait.html", view)(w, r)
	}
}

// keyEODWait: since when (RFC 3339) the automatic day end waits for an open
// sale, "" when it does not. Per till like every reports.eod_ key; "_state"
// keeps it out of the setting history.
const keyEODWait = "reports.eod_wait_state"

// eodWaitMax: a forgotten basket must not stop the close of the day.
const eodWaitMax = 30 * time.Minute

// eodWaitEnd is the last moment the day end waits: 30 minutes after since, and
// never past the end of the shop's own business day. The till keeps one close
// for each calendar day (ADR-0066), so it also ends a minute before midnight:
// a close after that would take the place of the new day's own.
func eodWaitEnd(since time.Time, businessDayStart string) time.Time {
	at := func(day, hh, mm int) time.Time {
		return time.Date(since.Year(), since.Month(), since.Day()+day, hh, mm, 0, 0, since.Location())
	}
	hh, mm := data.ParseBusinessDayStart(businessDayStart)
	next := at(0, hh, mm)
	if !next.After(since) {
		next = at(1, hh, mm)
	}
	end := since.Add(eodWaitMax)
	for _, t := range []time.Time{next, at(0, 23, 59)} {
		if t.Before(end) {
			end = t
		}
	}
	return end
}

// eodHeldBySale: something is being sold on a till that signs its sales. The
// closing would hold that sale up, so the automatic day end lets it go first.
func eodHeldBySale(ctx context.Context, d *common.Deps) bool {
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok || d.Engine == nil {
		return false
	}
	return fiscalAsks.Load() > 0 || tillSaleBlocker(d) != "" || d.Engine.HasPendingTender()
}

func saveEODWait(ctx context.Context, d *common.Deps, old, v string) {
	if old == v {
		return
	}
	if err := d.Settings.SetMany(ctx, map[string]string{keyEODWait: v}); err != nil {
		logging.L().Errorf("eod scheduled run: %v", err)
	}
}

// eodWaitingSince reads keyEODWait. Waiting of an earlier day is over: a till
// that was off then goes on with today's own time.
func eodWaitingSince(state string, now time.Time) (time.Time, bool) {
	since, err := time.Parse(time.RFC3339, state)
	since = since.In(now.Location())
	return since, err == nil && since.Format(time.DateOnly) == now.Format(time.DateOnly)
}
