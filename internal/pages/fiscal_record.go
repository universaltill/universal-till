package pages

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Events that are not a sale, told to the active signer after the fact
// (fiscal.record.ask, contract fiscal-sign-ask.md, ut-docs#8927): a closed day
// and cash into or out of the drawer. The answer never undoes what happened at
// the till, and a till without such a signer does nothing here.

const (
	// keyFiscalDayClosePending holds the one closed day the signer has not
	// taken yet (pendingDayClose as JSON); empty when there is none.
	keyFiscalDayClosePending = "fiscal.day_close.pending"

	fiscalRecordDayClose = "day_close"
	fiscalRecordCash     = "cash_movement"

	// What moved the cash. A signer needs it: cash to the safe, a payout for
	// goods and a deposit refund are different records in Germany (DSFinV-K
	// 3.0.1: Geldtransit, Auszahlung, PfandRueckzahlung).
	// "payout", "adjustment" and "float" also come from the request.
	fiscalMoveSkim       = "skim"
	fiscalMoveDeposit    = "deposit_refund"
	fiscalMoveFloat      = "float"      // cash put into the drawer: Geldtransit
	fiscalMoveDifference = "difference" // counted against expected: DifferenzSollIst

	fiscalRecordTaken       = "recorded"
	fiscalRecordKnown       = "already-known"
	fiscalRecordUnreachable = "unreachable"
	fiscalRecordNotNeeded   = "not-supported"

	fiscalRecordBudget     = 10 * time.Second // one signed receipt, like a sale
	fiscalDayCloseBudget   = plugins.FiscalRecordTimeout
	fiscalDayCloseInterval = 15 * time.Minute
)

type fiscalRecordAsk struct {
	ID   string `json:"record_id"`
	Kind string `json:"kind"`
	At   string `json:"at"` // RFC 3339, UTC
	// Movement says what kind of cash movement it is, see fiscalMoveSkim.
	Movement string `json:"movement,omitempty"`
	Amount   int64  `json:"amount_minor,omitempty"`
	// TaxRateBP is sent with a deposit refund only: its VAT follows the goods.
	TaxRateBP int `json:"tax_rate_bp,omitempty"`
	// Sale is the fiscal.sign.ask of the sale to cancel (sale_cancel only).
	Sale json.RawMessage `json:"sale,omitempty"`
}

// pendingDayClose also keeps when to try again.
type pendingDayClose struct {
	fiscalRecordAsk
	Next string `json:"next"`
}

// askFiscalRecord asks the active signer; "" when no signer takes records.
func askFiscalRecord(ctx context.Context, d *common.Deps, rec fiscalRecordAsk) string {
	signer, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent)
	if !ok {
		return ""
	}
	budget := fiscalWait(fiscalRecordBudget)
	if rec.Kind == fiscalRecordDayClose {
		budget = fiscalDayCloseBudget
	}
	askCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	defer cancel()
	asked, _ := signingAccount(ctx, d)
	raw, answered, err := plugins.SharedBus(d.Db).AskPlugin(askCtx, signer, plugins.FiscalRecordAskEvent, rec)
	var in struct {
		Status   string            `json:"status"`
		Receipts []rawOtherReceipt `json:"receipts"`
	}
	if err != nil || !answered || len(raw) > fiscalProviderStatusMaxAnswer || json.Unmarshal(raw, &in) != nil {
		return fiscalRecordUnreachable
	}
	keepOtherReceipts(ctx, d, asked, in.Receipts)
	if in.Status == fiscalRecordKnown { // it took this record before
		return fiscalRecordTaken
	}
	if in.Status != fiscalRecordTaken && in.Status != fiscalRecordNotNeeded && in.Status != fiscalRecordNotFound {
		return fiscalRecordUnreachable
	}
	return in.Status
}

func auditFiscalRecord(ctx context.Context, d *common.Deps, id, action string) {
	if err := data.NewPOSRepo(d.Db).InsertAudit(context.WithoutCancel(ctx), nil, "system", "fiscal_record", id, action,
		map[string]any{}, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
		logging.L().Errorf("fiscal record %s: audit %s: %v", id, action, err)
	}
}

func setPendingDayClose(ctx context.Context, d *common.Deps, v string) {
	if err := d.Settings.SetMany(context.WithoutCancel(ctx), map[string]string{keyFiscalDayClosePending: v}); err != nil {
		logging.L().Errorf("fiscal day close: save the pending closing: %v", err)
	}
}

func readPendingDayClose(ctx context.Context, d *common.Deps) (p pendingDayClose, ok bool) {
	v, _, err := d.Settings.Get(ctx, keyFiscalDayClosePending)
	if err != nil || v == "" {
		return p, false
	}
	return p, json.Unmarshal([]byte(v), &p) == nil && p.ID != ""
}

// fiscalDayCloseMu guards the pending closing: a repeat that is answered late
// must neither overwrite nor clear a newer one.
var fiscalDayCloseMu sync.Mutex

// saveFiscalDayClose notes the closing before it is sent, so a stop in between
// loses nothing. An older closing that was never taken is replaced: one
// closing receipt covers everything before it.
func saveFiscalDayClose(ctx context.Context, d *common.Deps, period string, at time.Time) (pendingDayClose, bool) {
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return pendingDayClose{}, false
	}
	fiscalDayCloseMu.Lock()
	defer fiscalDayCloseMu.Unlock()
	if old, ok := readPendingDayClose(ctx, d); ok {
		auditFiscalRecord(ctx, d, old.ID, "fiscal_day_close_missed")
	}
	p := pendingDayClose{fiscalRecordAsk: fiscalRecordAsk{
		ID: "day-" + period, Kind: fiscalRecordDayClose, At: at.UTC().Format(time.RFC3339)}}
	notePendingDayClose(ctx, d, &p, time.Now())
	return p, true
}

// retryFiscalDayClose sends the pending closing again, with the same id and
// time, so the signer can never record it twice.
func retryFiscalDayClose(ctx context.Context, d *common.Deps, now time.Time) {
	fiscalDayCloseMu.Lock()
	p, ok := readPendingDayClose(ctx, d)
	if next, err := time.Parse(time.RFC3339, p.Next); ok && err == nil && now.Before(next) {
		ok = false
	}
	if ok {
		notePendingDayClose(ctx, d, &p, now)
	}
	fiscalDayCloseMu.Unlock()
	if ok {
		startDayClose(ctx, d, p)
	}
}

// startDayClose sends the closing in the background: it takes the signer 9
// seconds and more, and the day end does not wait for that.
func startDayClose(ctx context.Context, d *common.Deps, p pendingDayClose) {
	ctx = context.WithoutCancel(ctx)
	fiscalRecords.run(func() { askDayClose(ctx, d, p) })
}

// notePendingDayClose saves p with the time of its next try. The caller holds
// fiscalDayCloseMu.
func notePendingDayClose(ctx context.Context, d *common.Deps, p *pendingDayClose, now time.Time) {
	p.Next = now.Add(fiscalDayCloseInterval).UTC().Format(time.RFC3339)
	raw, err := json.Marshal(p)
	if err != nil {
		logging.L().Errorf("fiscal day close: %v", err)
		return
	}
	setPendingDayClose(ctx, d, string(raw))
}

func askDayClose(ctx context.Context, d *common.Deps, p pendingDayClose) {
	// Until it answers, but not longer than the till waits for it, the signer
	// holds everything else back (fiscal_closing_wait.go).
	fiscalClosingUntil.Store(time.Now().Add(fiscalDayCloseBudget).UnixNano())
	res := askFiscalRecord(ctx, d, p.fiscalRecordAsk)
	if res != fiscalRecordTaken && res != fiscalRecordNotNeeded {
		logging.L().Warnf("fiscal day close: the signer did not take %s; the till tries again", p.ID)
		return
	}
	fiscalClosingUntil.Store(0)
	fiscalDayCloseMu.Lock()
	if res == fiscalRecordTaken {
		if err := d.Settings.SetMany(context.WithoutCancel(ctx), map[string]string{keyFiscalDayCloseConfirmed: p.ID}); err != nil {
			logging.L().Errorf("fiscal day close: %v", err)
		}
	}
	if now, ok := readPendingDayClose(ctx, d); ok && now.ID == p.ID {
		setPendingDayClose(ctx, d, "")
	}
	fiscalDayCloseMu.Unlock()
	if res == fiscalRecordTaken {
		auditFiscalRecord(ctx, d, p.ID, "fiscal_day_close_recorded")
	}
}

// recordFiscalCashMovement tells the signer about cash put into (positive) or
// taken out of the drawer. It is sent once. Without an answer the till asks for
// one later (askAgainCashMovements). The caller waits for the usual answer
// time, so that a till that is switched off next has sent it.
func recordFiscalCashMovement(ctx context.Context, d *common.Deps, id, movement string, amount money.Money, rateBP int) {
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return
	}
	now := time.Now()
	rec := fiscalRecordAsk{ID: id, Kind: fiscalRecordCash, Movement: movement, At: now.UTC().Format(time.RFC3339), Amount: amount.Minor(), TaxRateBP: rateBP}
	saveOpenCashMovement(ctx, d, rec, now)
	ctx = context.WithoutCancel(ctx)
	fiscalAsks.Add(1)
	defer fiscalAsks.Add(-1)
	sent := fiscalRecords.run(func() {
		markCashMovementSent(ctx, d, id)
		switch askFiscalRecord(ctx, d, rec) {
		case fiscalRecordTaken:
			dropOpenCashMovement(ctx, d, id)
			auditFiscalRecord(ctx, d, id, "fiscal_cash_movement_recorded")
		case fiscalRecordUnreachable, fiscalRecordNotFound:
			auditFiscalRecord(ctx, d, id, "fiscal_cash_movement_not_recorded")
			logging.L().Warnf("fiscal record: no answer for cash movement %s; the till asks for it later", id)
		default: // nobody takes records
			dropOpenCashMovement(ctx, d, id)
		}
	})
	select {
	case <-sent:
	case <-time.After(fiscalWait(fiscalRecordBudget)):
	}
}

// recordFiscalOpening tells the signer what changed in the drawer since the last
// close: more cash was put in, less is missing. Taking cash out has its own
// forms, so nobody told the till why it is less.
func recordFiscalOpening(ctx context.Context, d *common.Deps, shiftID string, opening, carried money.Money) {
	switch diff := opening - carried; {
	case diff > 0:
		recordFiscalCashMovement(ctx, d, "open-"+shiftID, fiscalMoveFloat, diff, 0)
	case diff < 0:
		recordFiscalCashMovement(ctx, d, "open-"+shiftID, fiscalMoveDifference, diff, 0)
	}
}

// depositRefundRefused: a till that sells for real and whose signer takes
// records pays out no deposit, because the signing service cannot record one
// yet (ut-docs#8927). In test mode the refund goes through, so that it can be
// tried.
func depositRefundRefused(ctx context.Context, d *common.Deps) (bool, error) {
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return false, nil
	}
	return fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
}

// depositRate is one choice in the deposit window.
type depositRate struct {
	BP      int
	Label   string
	Default bool
}

// depositRates are the shop's VAT rates for the deposit window. The VAT of a
// deposit follows the goods it was paid for, and only staff see which goods
// come back. Empty when nobody needs the answer: no signer that takes records,
// or a shop with one rate.
func depositRates(ctx context.Context, d *common.Deps) []depositRate {
	if _, ok := signerFor(ctx, d, plugins.FiscalRecordAskEvent); !ok {
		return nil
	}
	codes, err := data.NewCatalogRepo(d.Db).ListTaxCodes(ctx)
	if err != nil {
		logging.L().Warnf("deposit refund: read the tax rates: %v", err)
		return nil
	}
	standard := d.CurrentState().TaxRateBP
	var out []depositRate
	seen := map[int]bool{}
	own := false
	for _, c := range codes {
		if bp := int(c.RateBP); !seen[bp] {
			seen[bp] = true
			own = own || bp == standard
			out = append(out, depositRate{BP: bp, Label: fmtRateBP(bp), Default: bp == standard})
		}
	}
	// Without a chosen rate the browser would take the first one silently.
	if !own && len(out) > 0 {
		out = append([]depositRate{{BP: standard, Label: fmtRateBP(standard), Default: true}}, out...)
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// depositRateOf checks the chosen rate; 0 stands for the shop's own rate.
func depositRateOf(ctx context.Context, d *common.Deps, chosen int) (int, error) {
	standard := d.CurrentState().TaxRateBP
	if chosen == 0 || chosen == standard {
		return standard, nil
	}
	codes, err := data.NewCatalogRepo(d.Db).ListTaxCodes(ctx)
	if err != nil {
		return 0, err
	}
	for _, c := range codes {
		if int(c.RateBP) == chosen {
			return chosen, nil
		}
	}
	return 0, errUnknownDepositRate
}

var errUnknownDepositRate = errors.New("this shop has no such VAT rate")
