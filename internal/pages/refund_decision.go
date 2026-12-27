package pages

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A card refund the till did not finish is closed only by a manager who checked
// at the provider (ADR-0136 D9.8, ut-docs#8587):
//
//   - total: the manager enters the total the provider shows as refunded for the
//     sale, and the till finds out if this refund is missing in its books
//     (refund_total.go). Missing: the return is recorded, through POST /api/refund
//     itself (signature, stock, receipt), without asking the provider. Not
//     missing: the leg is closed as not refunded and the sale is free. The next
//     refund tells the plugin (closed_refunds), which asks the provider before it
//     sends anything.
//   - refunded: only for a refund the provider confirmed to the till.
//   - refunded_unrecorded: it was made, but its return cannot be recorded. The
//     sale stays closed for other refunds on this till, because the till cannot
//     tell what is left to refund.
//
// A decision can be changed while no return is recorded. A recorded return is
// signed, printed and synced, so it is never taken back here.
const (
	refundDecisionRefunded    = "refunded"
	refundDecisionUnrecorded  = "refunded_unrecorded"
	refundDecisionTotal       = "total"
	refundDecisionLater       = "later" // cannot check now: nothing changes
	refundDecisionNotRefunded = "not_refunded"
)

func isRefundDecision(s string) bool {
	return s == refundDecisionRefunded || s == refundDecisionUnrecorded || s == refundDecisionTotal || s == refundDecisionNotRefunded
}

// refundDecisionOf names what a leg's newest row says a manager decided, for
// the audit and the list; "" when nobody did.
func refundDecisionOf(e data.LegEntry) string {
	switch {
	case e.Reason == data.LegReasonManagerNotRefunded:
		return refundDecisionNotRefunded
	case e.Reason == data.LegReasonManagerSame:
		return refundDecisionNotRefunded
	case e.Reason == data.LegReasonManagerRefunded && e.State == data.LegSettled:
		return refundDecisionRefunded
	case e.Reason == data.LegReasonManagerRefunded:
		return refundDecisionUnrecorded
	}
	return ""
}

// managerRefund is the confirmed refund POST /api/refund books: its leg, the
// total the manager entered (nil: the provider confirmed it) and who approved
// it. Only bookConfirmedRefund puts it in a context, so no request can claim it.
type managerRefund struct {
	leg                  data.LegEntry
	total                *typedTotal
	changed              bool // set by the handler: refused, the books are not as the manager saw them
	cannotSign           bool // set by the handler: the signer works and refuses this sale's data
	noSigner             bool // set by the handler: signing was set up, nothing can sign any more
	managerID, blockedID string
}

type managerRefundKey struct{}

func managerRefundFrom(ctx context.Context) *managerRefund {
	m, _ := ctx.Value(managerRefundKey{}).(*managerRefund)
	return m
}

// errHandCannotSign: a refund made by hand whose return the signer refuses.
var errHandCannotSign = errors.New("the signing service cannot sign the return of this refund as presented")

// errHandNoSigner: a refund made by hand on a till whose signer was removed.
var errHandNoSigner = errors.New("signing is set up but no signer answered for this till")

var errRefundTotalChanged = errors.New("the refunds of this sale changed since the manager saw them")

// errConfirmedRefundChanged: the sale is not as it was when the refund was sent.
var errConfirmedRefundChanged = errors.New("the sale changed since this refund was sent: the same return cannot be recorded")

// refundRecordable: the till still knows which return the refund was for. A
// fiscal device's refund needs the device's own receipt, so it cannot be
// recorded from a manager's word.
func refundRecordable(ctx context.Context, d *common.Deps, e data.LegEntry) bool {
	if e.MethodID == fiscal.MethodKeyOKC || !data.RefundDecisionOpen(e) {
		return false
	}
	_, ok, err := data.NewRefundLegChoicesRepo(d.Db).Get(ctx, e.RequestID)
	return err == nil && ok
}

// sameRefund: the return about to be recorded is the refund that was sent,
// although the sale has another return since (so the leg key differs): the same
// amount in the same currency, on a payment nobody has to choose again.
func (m *managerRefund) sameRefund(total int64, currency string, payments int, choice string) bool {
	oneWay := payments < 2 || (choice != "" && choice != "all")
	return total == m.leg.AmountMinor && strings.EqualFold(currency, m.leg.Currency) && oneWay
}

// otherTillSeenWithin: a till sends its new sales at least every 30 seconds.
const otherTillSeenWithin = 2 * time.Minute

// otherTillsSeen: every till that keeps its own sales was in contact just now.
func otherTillsSeen(ctx context.Context, d *common.Deps, now time.Time) bool {
	tills, err := data.NewTillsRepo(d.Db).ListTills(ctx)
	if err != nil {
		logging.L().Errorf("other tills not read: %v", err)
		return false
	}
	return !slices.ContainsFunc(tills, func(t data.TillRow) bool {
		return t.Role != data.TillRoleSatellite && !t.SeenWithin(now, otherTillSeenWithin)
	})
}

// salesCopyCurrent: the copy of the other tills' sales had nothing left to fetch
// at its last pull (every 5 minutes, or at once when the main till says so).
func salesCopyCurrent(s SalesMirrorStatus, now time.Time) bool {
	pulled, err := time.Parse(time.RFC3339, s.LastPullAt)
	return err == nil && s.State == "on" && s.LastError == "" && s.Lag == 0 && now.Sub(pulled) <= salesMirrorPullEveryLinked+time.Minute
}

// closedRefunds is closed_refunds of a refund call: what a manager decided about
// earlier refunds of this sale and method, so the plugin can check and clear its
// records. On an error the refund is not sent: the plugin would not know that it
// has to ask the provider first.
func closedRefunds(ctx context.Context, repo *data.PaymentLegJournalRepo, saleID, method string) ([]map[string]any, error) {
	legs, err := repo.DecidedRefundLegs(ctx, saleID, method)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(legs))
	for _, e := range legs {
		decision := refundDecisionNotRefunded
		if e.Reason != data.LegReasonManagerNotRefunded {
			decision = refundDecisionRefunded
		}
		out = append(out, map[string]any{"refund_id": strings.TrimPrefix(e.RequestID, data.RefundLegKey(saleID, method, "")), "decision": decision})
	}
	return out, nil
}

// answerRecorder keeps what the refund handler answered.
type answerRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *answerRecorder) Header() http.Header         { return a.header }
func (a *answerRecorder) WriteHeader(status int)      { a.status = status }
func (a *answerRecorder) Write(b []byte) (int, error) { return a.body.Write(b) }

// bookConfirmedRefund records the return of cur by repeating its form against
// the refund handler. It returns the return's receipt number, or the text the
// refund screen would have shown.
func bookConfirmedRefund(r *http.Request, mux http.Handler, d *common.Deps, cur data.LegEntry, total *typedTotal, elev elevationCheck) (receipt, refusal string, err error) {
	ctx := context.WithoutCancel(r.Context())
	saleID, _ := data.RefundLegOriginalSale(cur.RequestID)
	attemptID, _ := data.RefundLegAttemptID(cur.RequestID, saleID, cur.MethodID) // "" for a refund sent without one
	if !refundRecordable(ctx, d, cur) {
		return "", "", fmt.Errorf("refund %s: its return is not known", cur.RequestID)
	}
	choices, ok, err := data.NewRefundLegChoicesRepo(d.Db).Get(ctx, cur.RequestID)
	if err != nil || !ok {
		return "", "", fmt.Errorf("refund %s: its form is not known: %w", cur.RequestID, err)
	}
	detail, found, err := data.NewPOSRepo(d.Db).GetSaleDetailByID(ctx, saleID)
	if err != nil || !found {
		return "", "", fmt.Errorf("refund %s: original sale not read: %w", cur.RequestID, err)
	}
	refundLeg := choices.RefundLeg
	if total != nil { // on the payment where the money is missing
		pic, err := refundPictureOf(ctx, d, cur)
		if err != nil {
			return "", "", err
		}
		if _, place := pic.Judge(total.Minor); place >= 0 && len(pic.Payments) > 1 {
			refundLeg = pic.Payments[place].ID
		}
	}
	form := url.Values{"receipt": {detail.ReceiptNo}, "method": {cur.MethodID}, "refund_leg": {refundLeg}, "refund_attempt_id": {attemptID}}
	for i, l := range detail.Lines {
		form.Set("qty_"+strconv.Itoa(i), strconv.FormatFloat(choices.QtyByLine[l.ID], 'f', -1, 64))
	}
	m := &managerRefund{leg: cur, total: total, managerID: elev.ApproverID}
	if elev.ActorID != elev.ApproverID {
		m.blockedID = elev.ActorID
	}
	req, err := http.NewRequestWithContext(context.WithValue(ctx, managerRefundKey{}, m), http.MethodPost, "/api/refund", strings.NewReader(form.Encode()))
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, h := range []string{"Accept-Language", "Cookie"} { // the operator's language
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	rec := &answerRecorder{header: http.Header{}, status: http.StatusOK}
	mux.ServeHTTP(rec, req)
	if to := rec.header.Get("HX-Redirect"); rec.status == http.StatusOK && to != "" {
		return path.Base(to), "", nil
	}
	if m.changed {
		return "", "", errRefundTotalChanged
	}
	if m.cannotSign {
		return "", "", errHandCannotSign
	}
	if m.noSigner {
		return "", "", errHandNoSigner
	}
	return "", strings.TrimSpace(rec.body.String()), nil
}

// resolveRefundLeg closes a refund with the manager's decision, or changes an
// earlier one. The caller checked the PIN and holds tapLegInFlight for the leg.
func resolveRefundLeg(w http.ResponseWriter, r *http.Request, mux http.Handler, d *common.Deps, elev elevationCheck, cur data.LegEntry, decision, note string) {
	locale := httpx.ResolveLocale(w, r)
	ctx := context.WithoutCancel(r.Context())
	fail := func(status int, key string) {
		writeLegCard(w, r, d, status, httpx.T(locale, key), true, true)
	}
	repo, posRepo := data.NewPaymentLegJournalRepo(d.Db), data.NewPOSRepo(d.Db)
	facts, err := repo.RefundFacts(ctx, cur.RequestID)
	if err != nil {
		logging.L().Errorf("payment legs resolve: %v", err)
		fail(http.StatusInternalServerError, "common.error.server")
		return
	}
	prior := refundDecisionOf(cur)
	switch {
	case prior == refundDecisionRefunded && decision != refundDecisionRefunded:
		fail(http.StatusConflict, "pay.attention.refund_decision.booked_stays")
		return
	case !data.RefundDecisionOpen(cur), prior == decision:
		fail(http.StatusConflict, "pay.attention.not_resolvable")
		return
	case facts.Confirmed && decision != refundDecisionRefunded && decision != refundDecisionUnrecorded:
		fail(http.StatusConflict, "pay.attention.refund_decision.provider_confirmed")
		return
	case decision != refundDecisionTotal && decision != refundDecisionUnrecorded && !(decision == refundDecisionRefunded && facts.Confirmed):
		fail(http.StatusConflict, "pay.attention.refund_decision.choose") // never on a bare word
		return
	}
	// The lock POST /api/refund holds: a refund of this sale that is at the
	// provider right now keeps the leg as it is.
	saleID, _ := data.RefundLegOriginalSale(cur.RequestID)
	lctx, cancel := context.WithTimeout(ctx, refundResolveLockWait)
	defer cancel()
	unlock, err := refundSaleLocks.lock(lctx, saleID)
	if err != nil {
		fail(http.StatusConflict, "pay.attention.in_progress")
		return
	}
	unlock = sync.OnceFunc(unlock)
	defer unlock()
	pic, err := refundPictureOf(ctx, d, cur)
	if err != nil {
		logging.L().Errorf("payment legs resolve: %v", err)
		fail(http.StatusInternalServerError, "common.error.server")
		return
	}
	var total *typedTotal
	if decision == refundDecisionTotal {
		totals, perr := pic.readTotals(r, cur, locale)
		total = &typedTotal{Minor: totals, Seen: r.PostFormValue("total_seen")}
		if perr != nil || pic.seen(totals) != total.Seen {
			fail(http.StatusConflict, "pay.attention.total.changed")
			return
		}
		if pic.mustLook(totals) && r.PostFormValue("other_tills_looked") == "" {
			fail(http.StatusConflict, "pay.attention.total.look_first")
			return
		}
		decision = refundDecisionNotRefunded
		switch res, _ := pic.Judge(totals); res {
		case refundUnclear, refundBelow: // the dialog is not offered for it
			fail(http.StatusConflict, "pay.attention.total.changed")
			return
		case refundMissing:
			decision = refundDecisionRefunded
		}
		if prior == decision {
			writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.total.stays"), false, true)
			return
		}
	}
	action := "payment_leg_resolve"
	p := map[string]any{
		"prior_state": cur.State, "method": cur.MethodID, "amount_minor": cur.AmountMinor, "currency": cur.Currency,
		"manager_id": elev.ApproverID, "transaction_ref": maskedLegRef(cur.TransactionRef), "decision": decision,
		"reason_text": httpx.T("en", "pay.attention.audit_refund_decided"),
	}
	if prior != "" {
		action, p["from"] = "payment_leg_decision_changed", prior
	}
	if note != "" {
		p["note"] = note
	}
	if total != nil {
		p["provider_total_minor"], p["recorded_minor"] = sum(total.Minor), pic.Recorded()
		if len(total.Minor) > 1 {
			p["provider_totals_minor"] = total.Minor
		}
	}
	if len(pic.Returns) > 0 {
		p["returns_known"] = returnReceipts(pic.Returns)
	}
	if facts.Partial {
		p["partly_sent"] = true
	}
	if pic.NotChecked {
		p["other_tills_checked"] = false
	}

	if decision == refundDecisionRefunded {
		unlock() // the refund handler takes it, and weighs the total again under it
		receipt, refusal, err := bookConfirmedRefund(r, mux, d, cur, total, elev)
		if errors.Is(err, errRefundTotalChanged) {
			fail(http.StatusConflict, "pay.attention.total.changed")
			return
		}
		if err != nil || receipt == "" {
			// The refund screen's text speaks of refunding another way, so it is
			// logged, not shown: the money already went back.
			logging.L().Errorf("payment legs resolve: return of confirmed refund %s not recorded: %v %s", cur.RequestID, err, refusal)
			text := "pay.attention.refund_decision.not_recorded"
			if errors.Is(err, errHandCannotSign) {
				text = "refund.by_hand.error.cannot_sign"
			}
			if errors.Is(err, errHandNoSigner) {
				text = "refund.by_hand.error.no_signing"
			}
			renderLegCard(w, r, d, http.StatusConflict, legCardView{ShowList: true, FlashWarn: true, Unbookable: cur.RequestID,
				Flash: httpx.T(locale, text)})
			return
		}
		p["return_receipt"] = receipt
		settingsAudit(r.WithContext(ctx), posRepo, elev, "payment_leg", cur.RequestID, action, p)
		writeLegCard(w, r, d, http.StatusOK, fmt.Sprintf(httpx.T(locale, "pay.attention.refund_decision.done_refunded"), receipt), false, true)
		return
	}

	reason, returnID, done := data.LegReasonManagerNotRefunded, pic.Uncounted(), httpx.T(locale, "pay.attention.total.done_none")
	switch {
	case decision == refundDecisionUnrecorded:
		reason, returnID, done = data.LegReasonManagerRefunded, "", httpx.T(locale, "pay.attention.refund_decision.done_unrecorded")
	case returnID != "":
		done = httpx.T(locale, "pay.attention.total.done_held")
	case sum(total.Minor) > pic.Recorded():
		done = fmt.Sprintf(httpx.T(locale, "pay.attention.total.done_other"), httpx.FormatMoneyInDisplay(sum(total.Minor)-pic.Recorded(), strings.ToUpper(cur.Currency), locale))
	}
	err = repo.DecideRefund(ctx, cur, reason, returnID, func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339)
		if elev.Outcome == elevated {
			return posRepo.InsertAuditElevated(ctx, tx, elev.ApproverID, elev.ActorID, "payment_leg", cur.RequestID, action, p, now, "")
		}
		return posRepo.InsertAudit(ctx, tx, elev.ActorID, "payment_leg", cur.RequestID, action, p, now, "")
	})
	switch {
	case errors.Is(err, data.ErrLegJournalTransition):
		fail(http.StatusConflict, "pay.attention.not_resolvable")
	case err != nil:
		logging.L().Errorf("payment legs resolve: %v", err)
		fail(http.StatusInternalServerError, "common.error.server")
	default:
		writeLegCard(w, r, d, http.StatusOK, done, false, true)
	}
}
