package pages

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/pos"
)

// A card payment was cancelled or refunded by hand on the card terminal, and a
// manager records it (ADR-0136 9.10, ut-docs#8978). The money is out already, so
// the claim is written first: from then on every other refund of the sale is
// refused, whatever happens next. The return follows through POST /api/refund
// itself (signature, stock, receipt); if that fails the claim stays on the
// manager's list, which finishes it.

const (
	handKindVoid   = "void"
	handKindRefund = "refund"
)

// A slip number is short; a card number (12 digits or more) never fits.
var handSlipRe = regexp.MustCompile(`^[0-9A-Za-z-]{1,11}$`)

// validHandReason: some text, and nothing that could be a card number.
func validHandReason(s string) bool {
	digits := 0
	for _, c := range s {
		if unicode.IsDigit(c) {
			digits++
		}
	}
	return s != "" && digits < 12 && validLegNote(s)
}

// refundByHandHere: the sale was made on this till, and this is a main or
// standalone till: it alone records and signs (ADR-0086). Another till's own list
// would not know of the claim.
func refundByHandHere(ctx context.Context, d *common.Deps, repo *data.POSRepo, saleID string) (bool, error) {
	if d.SyncPrimaryURL(ctx) != "" {
		return false, nil
	}
	p, ok, err := repo.SaleProvenance(ctx, saleID)
	return ok && p.TillID == "", err
}

// refundByHandMethods lists the sale's payment methods that belong to a connected
// card terminal: a payment plugin's, but no fiscal device (its refund needs the
// device's receipt), no tap and no relay.
func refundByHandMethods(ctx context.Context, d *common.Deps, detail data.SaleDetail) ([]string, error) {
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range detail.Payments {
		if p.Method == "cash" || p.Method == fiscal.MethodKeyOKC || paybroker.IsRelay(p.Method) || slices.Contains(out, p.Method) {
			continue
		}
		if _, tap := tapEntry(ctx, d, p.Method); tap {
			continue
		}
		for _, e := range entries {
			if e.EntryKey == p.Method {
				out = append(out, p.Method)
				break
			}
		}
	}
	return out, nil
}

// handRefundLegs is refundLegsFor, and for a payment the terminal gave no
// reference for, that one payment.
func handRefundLegs(ctx context.Context, repo *data.POSRepo, detail data.SaleDetail, method string) ([]refundLeg, error) {
	legs, err := refundLegsFor(ctx, repo, detail, method)
	if err != nil || len(legs) > 0 {
		return legs, err
	}
	back, err := repo.RefundedByMethod(ctx, detail.ID, method)
	if err != nil {
		return nil, err
	}
	for _, p := range detail.Payments {
		if p.Method == method {
			legs = append(legs, refundLeg{PaymentID: p.ID, Amount: p.Amount, Remaining: max(p.Amount-back, 0), Booked: &back})
		}
	}
	if len(legs) > 1 && back != 0 { // not known on which one
		for i := range legs {
			legs[i].Booked = nil
		}
	}
	return legs, nil
}

// offerRefundByHand: the refund screen shows the way to record one. A read error
// hides it; the handler checks again.
func offerRefundByHand(ctx context.Context, d *common.Deps, repo *data.POSRepo, detail data.SaleDetail, blocked bool) bool {
	if blocked {
		return false
	}
	here, err := refundByHandHere(ctx, d, repo, detail.ID)
	if err != nil || !here {
		return false
	}
	methods, err := refundByHandMethods(ctx, d, detail)
	return err == nil && len(methods) > 0
}

func registerRefundByHand(mux *http.ServeMux, d *common.Deps) {
	repo := data.NewPOSRepo(d.Db)
	mux.HandleFunc("POST /api/refund/by-hand", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		fail := func(status int, key string, err error) {
			common.LogAndLocalizedError(w, r, status, key, "refund by hand", err)
		}
		refuse := func(status int, key string) { fail(status, "refund.by_hand.error."+key, errors.New("refused: "+key)) }
		broken := func(err error) { fail(http.StatusInternalServerError, "refund.error.server", err) }

		detail, found, err := repo.GetSaleDetail(r.Context(), strings.TrimSpace(r.Form.Get("receipt")))
		if err != nil || !found || detail.SaleType != "sale" {
			http.Error(w, "sale not found", http.StatusNotFound)
			return
		}
		switch here, err := refundByHandHere(r.Context(), d, repo, detail.ID); {
		case err != nil:
			broken(err)
			return
		case !here:
			refuse(http.StatusConflict, "other_till")
			return
		}
		method := strings.ToLower(strings.TrimSpace(r.Form.Get("method")))
		methods, err := refundByHandMethods(r.Context(), d, detail)
		if err != nil {
			broken(err)
			return
		}
		kind, slip, reason := r.Form.Get("hand_kind"), strings.TrimSpace(r.Form.Get("hand_slip")), strings.TrimSpace(r.Form.Get("hand_reason"))
		switch {
		case !slices.Contains(methods, method):
			refuse(http.StatusBadRequest, "method")
			return
		case kind != handKindVoid && kind != handKindRefund:
			refuse(http.StatusBadRequest, "kind")
			return
		case !handSlipRe.MatchString(slip):
			refuse(http.StatusBadRequest, "slip")
			return
		case !validHandReason(reason):
			refuse(http.StatusBadRequest, "reason")
			return
		}

		// The lock of every refund of this sale: all below is read, then written.
		unlock, err := refundSaleLocks.lock(r.Context(), detail.ID)
		if err != nil {
			fail(http.StatusServiceUnavailable, "refund.error.server", err)
			return
		}
		locked := true
		release := func() {
			if locked {
				locked = false
				unlock()
			}
		}
		defer release()

		legRepo := data.NewPaymentLegJournalRepo(d.Db)
		open, err := legRepo.OpenRefundLegs(r.Context(), detail.ID)
		if err != nil {
			fail(http.StatusServiceUnavailable, "refund.error.journal_unavailable", err)
			return
		}
		if k, found := refundSevereOpenKind(open, "", false); found {
			key := "refund.error.other_refund_open"
			switch k {
			case refundKindSent:
				key = "refund.error.other_refund_sent"
			case refundKindUnconfirmed:
				key = "refund.error.other_refund_unconfirmed"
			}
			fail(http.StatusConflict, key, fmt.Errorf("another refund of sale %s is open", detail.ID))
			return
		}
		guard, err := loadRefundGuardState(r.Context(), repo, detail.ID)
		if err != nil {
			broken(err)
			return
		}
		locID, err := pos.ResolveStockLocationID(r.Context(), d.Db, tillRegisterIDBestEffort(r.Context(), d))
		if err != nil {
			broken(err)
			return
		}
		inclusive := saleIsTaxInclusive(detail)
		lines, discount, charges, err := refundLinesFromForm(detail, guard, locID, inclusive, r.Form)
		var badQty *refundInvalidQuantityError
		var tooMany *refundQuantityExceedsRemainingError
		switch {
		case errors.As(err, &badQty):
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		case errors.As(err, &tooMany):
			http.Error(w, err.Error(), http.StatusConflict)
			return
		case err != nil:
			broken(err)
			return
		case len(lines) == 0:
			http.Error(w, "select at least one item to refund", http.StatusBadRequest)
			return
		}
		goods := computeRefundTotal(lines, money.FromMinor(discount), charges, inclusive).Minor()
		tipAmount, _, err := refundTipForWholeSale(r.Context(), d, detail, guard, lines, method)
		if err != nil {
			broken(err)
			return
		}
		legs, err := handRefundLegs(r.Context(), repo, detail, method)
		if err != nil {
			broken(err)
			return
		}
		if len(legs) > 1 && legs[0].TraceID == "" { // the screen has no choice for them
			refuse(http.StatusConflict, "several_payments")
			return
		}
		choice, at := strings.TrimSpace(r.Form.Get("refund_leg")), 0
		if len(legs) > 1 {
			at = slices.IndexFunc(legs, func(l refundLeg) bool { return l.PaymentID == choice })
		}
		if at < 0 || at >= len(legs) {
			refuse(http.StatusBadRequest, "choose_payment")
			return
		}
		leg := legs[at]
		locale := httpx.ResolveLocale(w, r)
		total, totalErr := httpx.ParseMoneyMajorIn(r.Form.Get("hand_total"), saleCurrencyDecimals(detail.Currency), locale)
		// The terminal's own total says whether the tip went back with the goods.
		if kind == handKindVoid || totalErr != nil || leg.Booked == nil || total != *leg.Booked+goods {
			goods += tipAmount
		}
		amount, fits := goods, true
		if kind == handKindVoid { // the terminal gives the whole payment back
			amount = leg.Amount
			fits = goods == amount
			if !fits && !allRemainingChosen(detail, guard, lines) {
				refuse(http.StatusBadRequest, "void_whole")
				return
			}
		}
		if amount <= 0 || amount > leg.Remaining {
			fail(http.StatusConflict, "refund.error.payment_exhausted", fmt.Errorf("%d by hand, %d left on the payment", amount, leg.Remaining))
			return
		}
		if totalErr != nil || leg.Booked == nil || total != *leg.Booked+amount {
			refuse(http.StatusConflict, "total")
			return
		}
		dayStart, _, _ := d.Settings.Get(r.Context(), "reports.business_day_start")
		hh, mm := parseBusinessDayStart(dayStart)
		since := businessDateFor(time.Now(), hh, mm).Add(time.Duration(hh)*time.Hour + time.Duration(mm)*time.Minute)
		switch used, err := repo.HandRefundSlipUsed(r.Context(), nil, method, slip, since); {
		case err != nil:
			broken(err)
			return
		case used:
			refuse(http.StatusConflict, "slip_used")
			return
		}

		// Everything that can refuse has run. A manager's PIN, always fresh, for
		// exactly this sale, payment, goods, amount and slip.
		hidden := append(refundApprovalFields(detail, method, r.Form), elevationHiddenField{Name: "hand_kind", Value: kind},
			elevationHiddenField{Name: "hand_slip", Value: slip}, elevationHiddenField{Name: "hand_reason", Value: reason},
			elevationHiddenField{Name: "hand_total", Value: r.Form.Get("hand_total")})
		const endpoint = "/api/refund/by-hand"
		extras := append(refundApprovalExtras(detail, guard, money.FromMinor(amount), legs, nil), leg.PaymentID)
		elev, tok := checkFreshPINBound(d, r, approvalBinding(endpoint, getSessionUserID(r), []string{"refund"}, hidden, extras...), "refund")
		if elev.Outcome != elevated {
			hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
			w.Header().Set("HX-Retarget", "#refund-msg")
			w.Header().Set("HX-Reswap", "innerHTML")
			renderElevationPrompt(w, r, endpoint, "#refund-msg", fmt.Sprintf(httpx.T(locale, "refund.by_hand.summary"),
				httpx.FormatMoneyInDisplay(amount, strings.ToUpper(detail.Currency), locale), detail.ReceiptNo,
				httpx.MethodLabel(locale, paymentMethodLabels(r.Context(), d, locale), method), slip), hidden, elev)
			return
		}

		ctx := context.WithoutCancel(r.Context()) // a closed tab must not stop it half-way
		key := data.RefundLegKey(detail.ID, method, uuid.NewString())
		entry := legBase(key, method, money.FromMinor(amount), detail.Currency, "")
		entry.TransactionRef = leg.TraceID
		choices := refundChoicesFromForm(key, detail, method, r.Form)
		choices.RefundLeg = ""
		if len(legs) > 1 {
			choices.RefundLeg = leg.PaymentID
		}
		claim := data.HandRefund{Kind: kind, SlipNo: slip, Reason: reason, Method: method, Amount: amount, Total: total,
			OriginalNo: detail.ReceiptNo, ManagerID: elev.ApproverID}
		audit := func(action string, payload any) func(*sql.Tx) error {
			return func(tx *sql.Tx) error {
				return repo.InsertAuditElevated(ctx, tx, elev.ApproverID, otherActor(elev), "payment_leg", key, action, payload, time.Now().UTC().Format(time.RFC3339), "")
			}
		}
		slipTaken := false // asked again where claims are one after the other: the lock above is per sale
		if err := legRepo.ClaimHandRefund(ctx, entry, choices, func(tx *sql.Tx) error {
			used, err := repo.HandRefundSlipUsed(ctx, tx, method, slip, since)
			if err != nil {
				return err
			}
			if used {
				slipTaken = true
				return errors.New("slip number used")
			}
			return audit(data.AuditHandRefundClaimed, claim)(tx)
		}); slipTaken {
			refuse(http.StatusConflict, "slip_used")
			return
		} else if err != nil {
			fail(http.StatusServiceUnavailable, "refund.error.journal_unavailable", err)
			return
		}
		notRecorded := func(key string, err error) { fail(http.StatusConflict, "refund.by_hand.error."+key, err) }
		cur, ok, err := legRepo.Latest(ctx, key)
		if err != nil || !ok {
			notRecorded("not_recorded", fmt.Errorf("claim %s not read back: %w", key, err))
			return
		}
		if !fits { // no return has this amount: the sale stays closed
			if err := legRepo.DecideRefund(ctx, cur, data.LegReasonManagerRefunded, "", audit("payment_leg_resolve", map[string]any{
				"decision": refundDecisionUnrecorded, "method": method, "amount_minor": amount, "goods_minor": goods, "slip_no": slip, "manager_id": elev.ApproverID,
			})); err != nil {
				notRecorded("not_recorded", err)
				return
			}
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = fmt.Fprint(w, httpx.T(locale, "refund.by_hand.closed_unrecorded"))
			return
		}
		release() // POST /api/refund takes it; the claim keeps every other refund out
		receipt, refusal, err := bookConfirmedRefund(r, mux, d, cur, nil, elev)
		if err != nil || receipt == "" {
			why := fmt.Errorf("return of %s not recorded: %v %s", key, err, refusal)
			if errors.Is(err, errHandCannotSign) {
				notRecorded("cannot_sign", why)
				return
			}
			var never *fiscalNeverConfiguredError
			if _, gerr := enforceFiscalGate(ctx, d); errors.Is(err, errHandNoSigner) || errors.As(gerr, &never) {
				notRecorded("no_signing", why)
				return
			}
			notRecorded("not_recorded", why)
			return
		}
		w.Header().Set("HX-Redirect", "/journal/"+url.PathEscape(receipt))
		w.WriteHeader(http.StatusOK)
	})
}

// otherActor is the signed-in user when another person's PIN approved.
func otherActor(e elevationCheck) string {
	if e.ActorID == e.ApproverID {
		return ""
	}
	return e.ActorID
}

// allRemainingChosen: the lines are everything this sale has left to return.
func allRemainingChosen(detail data.SaleDetail, guard refundGuardState, lines []pos.SaleLineInput) bool {
	var left, chosen float64
	for _, l := range detail.Lines {
		left += l.Qty - guard.returnedQtyByLine[l.ID]
	}
	for _, l := range lines {
		chosen += l.Qty
	}
	return chosen > left-0.0005
}

// handRefundOf is the claim behind the refund a manager confirmed; nil when it was
// not made by hand.
func handRefundOf(ctx context.Context, repo *data.POSRepo, m *managerRefund) (*data.HandRefund, error) {
	if m == nil {
		return nil, nil
	}
	h, ok, err := repo.HandRefundOf(ctx, m.leg.RequestID)
	if err != nil || !ok {
		return nil, err
	}
	return &h, nil
}

// saleMustBeSigned: this till records real sales in a country whose sales a
// signer signs one by one. A country whose payment device prints the legal
// receipt itself has no such signer.
func saleMustBeSigned(ctx context.Context, d *common.Deps) (bool, error) {
	country := d.CurrentState().Country
	if !fiscal.RequiresHardGate(country) || fiscal.RequiresPerSaleDeviceReceipt(country) {
		return false, nil
	}
	return fiscal.IsSystemOfRecord(ctx, fiscalSettingsReader(d))
}

// handReturnAudit is the audit row of the return of h: a person confirmed it, not
// the terminal. It is written in the return's own transaction. With a failing
// signing device it is also the manager's override for this one return.
func handReturnAudit(h *data.HandRefund, m *managerRefund, signingFailing bool) *pos.ReturnAudit {
	return &pos.ReturnAudit{Action: data.AuditHandRefund, ActorID: m.managerID, BlockedActorID: m.blockedID, Payload: map[string]any{
		"confirmed_by": "person", "terminal_confirmed": false, "kind": h.Kind, "slip_no": h.SlipNo, "reason": h.Reason, "method": h.Method,
		"amount": h.Amount, "terminal_total": h.Total, "original": h.OriginalNo, "manager_id": h.ManagerID, "leg": m.leg.RequestID, "signing_device_failing": signingFailing,
	}}
}
