package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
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
	// fiscalAsks counts the sales, returns and cash movements that wait for the
	// signing service now.
	fiscalAsks atomic.Int32
)

func fiscalClosingRuns() bool {
	return time.Now().UnixNano() < fiscalClosingUntil.Load()
}

// fiscalWait is how long to wait for the answer to a sale, a return or a cash
// movement: usual, or longer while a closing may still run.
func fiscalWait(usual time.Duration) time.Duration {
	if fiscalClosingRuns() {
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
// sale, or the close that waited past midnight (eodWaitedClose). Per till like
// every reports.eod_ key; "_state" keeps it out of the setting history.
const keyEODWait = "reports.eod_wait_state"

// eodWaitMax: a forgotten basket must not stop the close of the day.
const eodWaitMax = 30 * time.Minute

const eodClosedLate = "closed "

func eodWaitedClose(at time.Time) string { return eodClosedLate + at.UTC().Format(time.RFC3339) }

// eodDone is eodDoneToday without a close that waited past midnight: that one
// belongs to the evening before.
func eodDone(latest *time.Time, now time.Time, waited string) bool {
	return eodDoneToday(latest, now) && waited != eodWaitedClose(*latest)
}

// eodWaitEnd is the last moment the day end waits: 30 minutes after since, and
// never past the end of the shop's own business day.
func eodWaitEnd(since time.Time, businessDayStart string) time.Time {
	end := since.Add(eodWaitMax)
	hh, mm := data.ParseBusinessDayStart(businessDayStart)
	next := time.Date(since.Year(), since.Month(), since.Day(), hh, mm, 0, 0, since.Location())
	if !next.After(since) {
		next = next.AddDate(0, 0, 1)
	}
	if next.Before(end) {
		return next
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

func eodWaitingSince(state string) (time.Time, bool) {
	since, err := time.Parse(time.RFC3339, strings.TrimSpace(state))
	return since.Local(), err == nil
}
