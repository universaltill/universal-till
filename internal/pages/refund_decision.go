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
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A card refund the till did not finish is closed only by a manager who checked
// at the provider and says what happened (ADR-0136 D9.8, ut-docs#8587):
//
//   - refunded: the till records the return the refund was for, through
//     POST /api/refund itself (signature, stock, receipt), without asking the
//     provider.
//   - refunded_unrecorded: the same, when that return cannot be recorded any
//     more. The sale stays closed for other refunds on this till, because the
//     till cannot tell what is left to refund.
//   - refunded_same: the refund is a return that is recorded already. Nothing is
//     recorded. The sale is free when that return is among this till's sales.
//   - not_refunded: the sale is free. The next refund tells the plugin
//     (closed_refunds), which asks the provider before it sends anything.
//
// A decision can be changed while no return is recorded. A recorded return is
// signed, printed and synced, so it is never taken back here.
const (
	refundDecisionRefunded    = "refunded"
	refundDecisionUnrecorded  = "refunded_unrecorded"
	refundDecisionSame        = "refunded_same"
	refundDecisionNotRefunded = "not_refunded"
)

func isRefundDecision(s string) bool {
	return s == refundDecisionRefunded || s == refundDecisionUnrecorded || s == refundDecisionSame || s == refundDecisionNotRefunded
}

// refundDecisionOf names what a leg's newest row says a manager decided, for
// the audit and the list; "" when nobody did.
func refundDecisionOf(e data.LegEntry) string {
	switch {
	case e.Reason == data.LegReasonManagerNotRefunded:
		return refundDecisionNotRefunded
	case e.Reason == data.LegReasonManagerSame:
		return refundDecisionSame
	case e.Reason == data.LegReasonManagerRefunded && e.State == data.LegSettled:
		return refundDecisionRefunded
	case e.Reason == data.LegReasonManagerRefunded:
		return refundDecisionUnrecorded
	}
	return ""
}

// managerRefund is the confirmed refund POST /api/refund books: its leg, the
// returns the manager was shown and who approved it. Only bookConfirmedRefund
// puts it in a context, so no request can claim it.
type managerRefund struct {
	leg                  data.LegEntry
	others               otherReturns
	othersChanged        bool // set by the handler: refused, because the returns are not those any more
	managerID, blockedID string
}

type managerRefundKey struct{}

func managerRefundFrom(ctx context.Context) *managerRefund {
	m, _ := ctx.Value(managerRefundKey{}).(*managerRefund)
	return m
}

var errOtherReturnsChanged = errors.New("the returns of this sale changed since the manager saw them")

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

// otherReturns are the recorded returns that may be the refund a manager decides
// (another till booked it), and whether the other tills could not be checked.
type otherReturns struct {
	List       []data.LikeReturn
	NotChecked bool
}

// Key names the returns a manager was shown: "Refunded" is accepted only for
// exactly those.
func (o otherReturns) Key() string {
	ids := make([]string, len(o.List))
	for i, l := range o.List {
		ids[i] = l.SaleID
	}
	return strings.Join(ids, ",")
}

// same picks the return a "same refund" answer is about: one that this till does
// not count, if there is one (until it does, it does not know what is left).
func (o otherReturns) same() data.LikeReturn {
	if i := slices.IndexFunc(o.List, func(l data.LikeReturn) bool { return !l.Counted }); i >= 0 {
		return o.List[i]
	}
	return o.List[max(0, slices.IndexFunc(o.List, func(l data.LikeReturn) bool { return !l.Earlier }))]
}

// onlyEarlier: none of the returns can be the refund, so there is nothing to ask.
func onlyEarlier(l []data.LikeReturn) bool {
	return !slices.ContainsFunc(l, func(l data.LikeReturn) bool { return !l.Earlier })
}

// taken lists the receipts another refund was already closed as.
func (o otherReturns) taken() string {
	var out []string
	for _, l := range o.List {
		if l.Taken {
			out = append(out, l.ReceiptNo)
		}
	}
	return strings.Join(out, ", ")
}

// Label lists the returns for the screen: receipt (till, time).
func (o otherReturns) Label(locale string) string {
	names := make([]string, len(o.List))
	for i, l := range o.List {
		till := l.TillName
		switch {
		case l.Here:
			till = httpx.T(locale, "pay.attention.other_return.this_till")
		case till == "":
			till = httpx.T(locale, "pay.attention.other_return.another_till")
		}
		names[i] = l.ReceiptNo + " (" + till + ", " + httpx.FormatDateTime(l.At.Local(), locale) + ")"
	}
	return strings.Join(names, ", ")
}

func (o otherReturns) receipts() []string {
	out := make([]string, len(o.List))
	for i, l := range o.List {
		out[i] = l.ReceiptNo
	}
	return out
}

// otherReturnsOf looks for returns that may be refund e. A main till has the
// other tills' sales as its own; an additional till has its sales copy.
func otherReturnsOf(ctx context.Context, d *common.Deps, e data.LegEntry) (otherReturns, error) {
	repo := data.NewPaymentLegJournalRepo(d.Db)
	list, err := repo.LikeReturns(ctx, e)
	if err != nil {
		return otherReturns{}, err
	}
	if d.SyncPrimaryURL(ctx) == "" {
		if onlyEarlier(list) {
			list = nil
		}
		return otherReturns{List: list, NotChecked: !otherTillsSeen(ctx, d, time.Now())}, nil
	}
	copied, err := data.NewSalesMirrorRepo(d.Db).LikeReturns(ctx, e)
	if err != nil {
		return otherReturns{}, err
	}
	for _, l := range copied {
		if !slices.ContainsFunc(list, func(o data.LikeReturn) bool { return o.SaleID == l.SaleID }) {
			list = append(list, l)
		}
	}
	if onlyEarlier(list) {
		list = nil
	}
	salesMirrorPullerRef.Lock()
	p := salesMirrorPullerRef.p
	salesMirrorPullerRef.Unlock()
	return otherReturns{List: list, NotChecked: p == nil || !salesCopyCurrent(p.Status(ctx), time.Now())}, nil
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
func bookConfirmedRefund(r *http.Request, mux http.Handler, d *common.Deps, cur data.LegEntry, others otherReturns, elev elevationCheck) (receipt, refusal string, err error) {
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
	form := url.Values{"receipt": {detail.ReceiptNo}, "method": {cur.MethodID}, "refund_leg": {choices.RefundLeg}, "refund_attempt_id": {attemptID}}
	for i, l := range detail.Lines {
		form.Set("qty_"+strconv.Itoa(i), strconv.FormatFloat(choices.QtyByLine[l.ID], 'f', -1, 64))
	}
	m := &managerRefund{leg: cur, others: others, managerID: elev.ApproverID}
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
	if m.othersChanged {
		return "", "", errOtherReturnsChanged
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
	prior := refundDecisionOf(cur)
	switch {
	case !isRefundDecision(decision):
		fail(http.StatusConflict, "pay.attention.refund_decision.choose")
		return
	case prior == refundDecisionRefunded && decision != refundDecisionRefunded:
		fail(http.StatusConflict, "pay.attention.refund_decision.booked_stays")
		return
	case !data.RefundDecisionOpen(cur), prior == decision:
		fail(http.StatusConflict, "pay.attention.not_resolvable")
		return
	}
	facts, err := repo.RefundFacts(ctx, cur.RequestID)
	if err != nil {
		logging.L().Errorf("payment legs resolve: %v", err)
		fail(http.StatusInternalServerError, "common.error.server")
		return
	}
	if decision == refundDecisionNotRefunded && (facts.Confirmed || facts.Partial) {
		key := "pay.attention.refund_decision.provider_confirmed"
		if facts.Partial {
			key = "pay.attention.refund_decision.partly_sent"
		}
		fail(http.StatusConflict, key)
		return
	}
	if decision != refundDecisionRefunded {
		// The lock POST /api/refund holds: a refund of this sale that is at the
		// provider right now keeps the leg as it is. Refunded takes it there.
		saleID, _ := data.RefundLegOriginalSale(cur.RequestID)
		lctx, cancel := context.WithTimeout(ctx, refundResolveLockWait)
		defer cancel()
		unlock, err := refundSaleLocks.lock(lctx, saleID)
		if err != nil {
			fail(http.StatusConflict, "pay.attention.in_progress")
			return
		}
		defer unlock()
	}
	others := otherReturns{}
	if decision != refundDecisionNotRefunded {
		if others, err = otherReturnsOf(ctx, d, cur); err != nil {
			logging.L().Errorf("payment legs resolve: %v", err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		}
		// This very refund may be recorded already: the manager must have seen it.
		if others.Key() != r.PostFormValue("other_returns") || (decision == refundDecisionSame && len(others.List) == 0) {
			fail(http.StatusConflict, "pay.attention.other_return.appeared")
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
	if len(others.List) > 0 {
		p["other_returns"] = others.receipts()
	}
	if facts.Partial {
		p["partly_sent"] = true
	}
	if others.NotChecked {
		p["other_tills_checked"] = false
	}

	if decision == refundDecisionRefunded {
		receipt, refusal, err := bookConfirmedRefund(r, mux, d, cur, others, elev)
		if errors.Is(err, errOtherReturnsChanged) {
			fail(http.StatusConflict, "pay.attention.other_return.appeared")
			return
		}
		if err != nil || receipt == "" {
			// The refund screen's text speaks of refunding another way, so it is
			// logged, not shown: the money already went back.
			logging.L().Errorf("payment legs resolve: return of confirmed refund %s not recorded: %v %s", cur.RequestID, err, refusal)
			renderLegCard(w, r, d, http.StatusConflict, legCardView{ShowList: true, FlashWarn: true, Unbookable: cur.RequestID,
				Flash: httpx.T(locale, "pay.attention.refund_decision.not_recorded")})
			return
		}
		p["return_receipt"] = receipt
		settingsAudit(r.WithContext(ctx), posRepo, elev, "payment_leg", cur.RequestID, action, p)
		writeLegCard(w, r, d, http.StatusOK, fmt.Sprintf(httpx.T(locale, "pay.attention.refund_decision.done_refunded"), receipt), false, true)
		return
	}

	reason, returnID, done := data.LegReasonManagerNotRefunded, "", "pay.attention.refund_decision.done_not_refunded"
	switch decision {
	case refundDecisionUnrecorded:
		reason, done = data.LegReasonManagerRefunded, "pay.attention.refund_decision.done_unrecorded"
	case refundDecisionSame:
		same := others.same()
		reason, returnID, done = data.LegReasonManagerSame, same.SaleID, "pay.attention.other_return.done_same"
		if !same.Counted {
			done = "pay.attention.other_return.done_same_elsewhere"
		}
		p["return_receipt"] = same.ReceiptNo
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
		writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, done), false, true)
	}
}
