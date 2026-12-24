package pages

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// A refund the provider did not confirm, decided by a manager who checked there
// (ADR-0136 D9.8). "refunded" records the return the refund was for, through
// POST /api/refund itself (signature, stock, receipt) but without asking the
// provider; "not_refunded" frees the sale. "handled" closes a refund whose
// return the till can no longer record.
const (
	refundDecisionRefunded    = "refunded"
	refundDecisionNotRefunded = "not_refunded"
	refundDecisionHandled     = "handled"
)

func isRefundDecision(s string) bool {
	return s == refundDecisionRefunded || s == refundDecisionNotRefunded || s == refundDecisionHandled
}

// managerRefund is the confirmed refund POST /api/refund books: the open leg's
// key and who approved it. Only bookConfirmedRefund puts it in a context, so no
// request can claim it.
type managerRefund struct {
	legKey, managerID, blockedID string
}

type managerRefundKey struct{}

func managerRefundFrom(ctx context.Context) *managerRefund {
	m, _ := ctx.Value(managerRefundKey{}).(*managerRefund)
	return m
}

// errConfirmedRefundChanged: the sale is not as it was when the refund was sent.
var errConfirmedRefundChanged = errors.New("the sale changed since this refund was sent: the same return cannot be recorded")

// refundDecidable: the outcome is unknown and the till still knows which return
// the refund was for. A fiscal device's refund needs the device's own receipt,
// so it cannot be recorded from a manager's word.
func refundDecidable(ctx context.Context, d *common.Deps, e data.LegEntry) bool {
	saleID, isRefund := data.RefundLegOriginalSale(e.RequestID)
	if !isRefund || e.MethodID == fiscal.MethodKeyOKC || isRefundNoReturnLeg(e) || (e.State != data.LegUnknown && e.State != data.LegWarned) {
		return false
	}
	if _, ok := data.RefundLegAttemptID(e.RequestID, saleID, e.MethodID); !ok {
		return false
	}
	_, ok, err := data.NewRefundLegChoicesRepo(d.Db).Get(ctx, e.RequestID)
	return err == nil && ok
}

// closedRefunds is closed_refunds of a refund call: what a manager decided about
// earlier refunds of this sale and method, so the plugin can clear its records.
func closedRefunds(ctx context.Context, repo *data.PaymentLegJournalRepo, saleID, method string) []map[string]any {
	legs, err := repo.DecidedRefundLegs(ctx, saleID, method)
	if err != nil { // the plugin then only keeps its own record
		logging.L().Warnf("refund of sale %s: closed refunds not read: %v", saleID, err)
		return nil
	}
	out := make([]map[string]any, 0, len(legs))
	for _, e := range legs {
		decision := refundDecisionNotRefunded
		if e.Reason == data.LegReasonManagerRefunded {
			decision = refundDecisionRefunded
		}
		out = append(out, map[string]any{"refund_id": strings.TrimPrefix(e.RequestID, data.RefundLegKey(saleID, method, "")), "decision": decision})
	}
	return out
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
func bookConfirmedRefund(r *http.Request, mux http.Handler, d *common.Deps, cur data.LegEntry, elev elevationCheck) (receipt, refusal string, err error) {
	ctx := context.WithoutCancel(r.Context())
	saleID, _ := data.RefundLegOriginalSale(cur.RequestID)
	attemptID, _ := data.RefundLegAttemptID(cur.RequestID, saleID, cur.MethodID)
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
	m := &managerRefund{legKey: cur.RequestID, managerID: elev.ApproverID}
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
	return "", strings.TrimSpace(rec.body.String()), nil
}

// closeNotRefunded resolves cur with the manager's "not refunded".
func closeNotRefunded(ctx context.Context, repo *data.PaymentLegJournalRepo, cur data.LegEntry) error {
	cur.State, cur.Reason, cur.At = data.LegResolved, data.LegReasonManagerNotRefunded, time.Time{}
	return repo.Append(ctx, cur)
}
