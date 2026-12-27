package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#6653 slice 3 (ADR-0136 Decision 9.6): payment legs needing attention.
// A leg whose newest journal row is reverse_failed (the till could not send
// the money back) or warned (a restart left it unsettled) is listed for a
// manager on Settings -> Payments. From there a manager can
//
//   - Retry a reverse_failed leg: ONE more reversal, sent from the row's own
//     exact amount, tip, reference and reader. Never for a warned leg: money
//     may already have moved, and only the provider knows.
//   - Check a warned leg whose plugin declares payment.<key>.status: the provider
//     says what happened (ut-docs#6577).
//   - Resolve a warned or reverse_failed leg once it is refunded or checked at
//     the provider. Nothing is sent; the leg just leaves the list.
//   - A tap leg whose payment_attempts row still needs attention (a restart
//     left both records open, ut-docs#7025) is ONE row here: its Resolve asks
//     what happened (Not charged / Charged, refund at the provider) and settles
//     the attempt by the ADR-0198 §6.8 rules (settleAttentionAttempt: broker
//     first, no silent "not charged", a reason without the broker), then closes
//     the leg. A decision-less "Mark as handled" is refused for it, because it
//     would leave the tap gate shut.
//
// Both need the refund permission AND a fresh manager PIN, are audited, and
// never touch a tender outcome or block checkout.

// legAttentionAction is the permission both routes and the list need (a
// literal, so the permission page guard can see it): the
// same one the tap attention list uses.
const legAttentionAction = "refund"

// legAttentionStates are the newest-row states the list shows.
var legAttentionStates = []string{data.LegReverseFailed, data.LegWarned}

const (
	legAttentionTarget  = "#pay-attention"
	legAttentionMsg     = "#pay-attention-msg"
	legAttentionNoteMax = 200
	legAttentionIDMax   = 200
)

// legAttentionDTO is one listed leg in the JSON list. There is no sale id: a
// leg that needs attention never became one. GET /api/pay/attempts/attention
// leaves out a leg whose request id is a listed attempt's key; that payment is
// described once, under attempts, with leg_state (ut-docs#7025).
type legAttentionDTO struct {
	RequestID      string `json:"request_id"`
	Method         string `json:"method"`
	AmountMinor    int64  `json:"amount_minor"`
	Currency       string `json:"currency"`
	State          string `json:"state"`
	Reason         string `json:"reason"`
	TransactionRef string `json:"transaction_ref,omitempty"`
	// OriginalSaleID is set for a refund leg (ut-docs#7041): the sale the
	// provider refunded against, read from the leg's key.
	OriginalSaleID string `json:"original_sale_id,omitempty"`
	At             string `json:"at"`
}

// maskedLegRef is the provider reference shown anywhere but the journal: the
// last four characters only, like the Problems log.
func maskedLegRef(ref string) string {
	if ref == "" {
		return ""
	}
	return maskTxnRef(ref)
}

// legRefTail is the last four characters of a reference longer than four, for
// the "ending ..." label; shorter references show nothing.
func legRefTail(ref string) string {
	r := []rune(ref)
	if len(r) <= 4 {
		return ""
	}
	return string(r[len(r)-4:])
}

func legAttentionDTOs(ctx context.Context, d *common.Deps) ([]legAttentionDTO, error) {
	rows, err := attentionLegs(ctx, d)
	if err != nil {
		return nil, err
	}
	out := make([]legAttentionDTO, 0, len(rows))
	for _, e := range rows {
		orig, _ := data.RefundLegOriginalSale(e.RequestID)
		out = append(out, legAttentionDTO{
			RequestID: e.RequestID, Method: e.MethodID, AmountMinor: money.FromMinor(e.AmountMinor).Minor(), Currency: e.Currency,
			State: e.State, Reason: e.Reason, TransactionRef: maskedLegRef(e.TransactionRef), OriginalSaleID: orig, At: e.At.UTC().Format(time.RFC3339),
		})
	}
	return out, nil
}

// legPayment names one payment of a refund's sale, for its money field.
type legPayment struct {
	N     int
	Label string
}

// legRow is one listed leg, ready for payment_attention.html.
type legRow struct {
	N                      int
	RequestID              string
	Amount, Method, Reason string
	RefTail                string
	State                  string
	At                     time.Time
	Retryable              bool
	Tap                    bool // an open attempt shares the request id: settle by a decision (ut-docs#7025)
	ChargedNoSale          bool // a charged tap with no sale (ut-docs#7028): one action, record it
	ApprovedNoSale         bool // ...found at boot with an approved attempt (ut-docs#7391): its own explain line
	SaleCleared            bool // the sale was cleared, parked or replaced; no restart (ut-docs#6577)
	Refund                 bool // a refund leg (ut-docs#7041)
	RefundNoReturn         bool // the provider refunded, the return was not recorded (ut-docs#7041)
	OriginalReceipt        string
	Checkable              bool // the plugin can say what happened (payment.<key>.status, ut-docs#6577)
	// A refund row (ut-docs#8587) is closed only by saying what happened.
	Undecided     bool   // an older till version marked it as handled: nobody said
	Recordable    bool   // the till still knows the return, so "Refunded" can record it
	ByHand        bool   // a manager noted it as made by hand on the terminal (ut-docs#8978)
	Confirmed     bool   // the provider approved it: "Not refunded" is not offered
	Partial       bool   // the provider made only a part of it: neither is that
	Unbookable    bool   // recording failed just now: offer "Refunded, not recorded"
	Returns       string // of the sale that this till knows, for the screen
	Currency      string // of the money field
	Decimals      int
	Payments      []legPayment // of the sale at the provider, named; one field each
	OnlyNamed     bool         // the sale was also paid another way
	Recent        bool         // another till's return may still be on its way
	NotChecked    bool         // the other tills could not be checked for one
	Decided       string       // refundDecisionOf, for the list of decisions
	ReturnReceipt string       // of the recorded return
	Held          bool         // closed, but a return of the sale is not among this till's sales
}

// legCardView is the data of payment_attention.html.
type legCardView struct {
	Rows      []legRow
	Decided   []legRow // refunds a manager decided, newest first (ut-docs#8587)
	ShowList  bool     // false for a refused session: no rows and no empty line
	Flash     string
	FlashWarn bool
	// Unbookable is the refund whose return could not be recorded just now.
	Unbookable string
	// DecidedOpen unfolds the decisions: the answer is about one of them.
	DecidedOpen bool
}

func legReasonKey(reason string) string {
	switch reason {
	case data.LegReasonTapChargedNoSale, data.LegReasonTapApprovedNoSale, data.LegReasonRefundNoReturn, data.LegReasonSaleAbandoned:
		return "" // the row's explanation carries the meaning (ut-docs#7028, ut-docs#7041)
	case data.LegReasonRestart:
		return "pay.attention.reason.till_restarted"
	case data.LegReasonReversalFailed:
		return "pay.attention.reason.reversal_failed"
	case data.LegReasonMainTillOnly:
		return "pay.attention.reason.main_till_only"
	case data.LegReasonNoRefundPlugin:
		return "pay.attention.reason.no_refund_plugin"
	}
	return "" // a legacy or empty reason shows no line
}

// paymentMethodLabels maps payment method ids to their on-screen names: the
// payment_methods name through T, exactly as the tender screen's Pay grid and
// Split select render it (`T .Name`). Inactive methods are included, so a
// method whose plugin was turned off keeps its name in history. A name that
// is just the id (EnsurePaymentMethod's placeholder) and the built-in ids
// (httpx.PaymentMethodKey, whose locale key wins over a stored literal, as on
// the receipt) are left out, so callers fall back to the built-in locale
// text (template `methodLabel`, which falls back to `tenderLabel`; Go
// `receiptMethodLabel`). A read error returns an empty map: names fall back,
// the page still renders.
func paymentMethodLabels(ctx context.Context, d *common.Deps, locale string) map[string]string {
	out := map[string]string{}
	names, err := data.NewPOSRepo(d.Db).PaymentMethodNames(ctx)
	if err != nil {
		logging.L().Warnf("payment method names unavailable: %v", err)
		return out
	}
	for id, name := range names {
		if _, builtin := httpx.PaymentMethodKey(id); builtin {
			continue
		}
		if name = strings.TrimSpace(name); name == "" || name == id {
			continue
		}
		out[id] = httpx.T(locale, name)
	}
	return out
}

func legAmount(e data.LegEntry, locale string) string {
	return httpx.FormatMoneyInDisplay(money.FromMinor(e.AmountMinor).Minor(), strings.ToUpper(e.Currency), locale)
}

// openAttempt reports whether key has an attempt a manager must settle by a
// decision (ut-docs#7025). The register's staff-locked key is not filtered out:
// the settle core refuses it with a 409.
func openAttempt(a data.PaymentAttempt, found bool, now time.Time) bool {
	return found && (a.State == data.AttemptPending || a.State == data.AttemptUnknown) && a.NeedsAttention(now)
}

// openAttemptKeys is the set of attempt keys needing a manager's decision. On
// a read error it logs and returns an empty set: the card then shows plain
// rows, and the POST re-checks under the lock (a decision-less post on a tap
// row is still refused).
func openAttemptKeys(ctx context.Context, d *common.Deps) map[string]bool {
	now := time.Now()
	rows, err := data.NewPaymentAttemptRepo(d.Db).ListNeedingAttention(ctx, now, "", 0)
	if err != nil {
		logging.L().Errorf("payment legs attention: open attempts: %v", err)
		return map[string]bool{}
	}
	keys := make(map[string]bool, len(rows))
	for _, a := range rows {
		if openAttempt(a, true, now) {
			keys[a.Key] = true
		}
	}
	return keys
}

// appendLegResolved appends resolved/manager_resolved after cur. At is zeroed
// so Append stamps now: the old row's time would let the retention sweep delete
// a just-resolved chain.
func appendLegResolved(ctx context.Context, repo *data.PaymentLegJournalRepo, cur data.LegEntry) error {
	next := cur
	next.State, next.Reason = data.LegResolved, data.LegReasonManagerResolved
	next.At = time.Time{}
	return repo.Append(ctx, next)
}

func legRows(ctx context.Context, d *common.Deps, locale string, entries []data.LegEntry, open map[string]bool) []legRow {
	labels := paymentMethodLabels(ctx, d, locale)
	rows := make([]legRow, 0, len(entries))
	hasStatus := map[string]bool{}
	checkable := func(e data.LegEntry) bool {
		if e.State != data.LegWarned || open[e.RequestID] {
			return false
		}
		has, seen := hasStatus[e.MethodID]
		if !seen {
			has = paymentHookDeclared(ctx, d, e.MethodID, "status")
			hasStatus[e.MethodID] = has
		}
		if !has {
			return false
		}
		ok, err := data.NewPaymentLegJournalRepo(d.Db).StatusCheckable(ctx, e.RequestID)
		return err == nil && ok
	}
	for i, e := range entries {
		method := httpx.MethodLabel(locale, labels, e.MethodID)
		reason := ""
		if k := legReasonKey(e.Reason); k != "" {
			reason = httpx.T(locale, k)
		}
		_, isRefund := data.RefundLegOriginalSale(e.RequestID)
		receipt := ""
		if isRefund {
			receipt = refundLegReceipt(ctx, d, e.RequestID)
		}
		facts, pic := data.RefundFacts{}, refundPicture{}
		if isRefund {
			facts = refundFacts(ctx, d, e)
		}
		if isRefund && data.RefundDecisionOpen(e) && !facts.Confirmed {
			var err error
			if pic, err = refundPictureOf(ctx, d, e); err != nil {
				logging.L().Errorf("payment legs: returns of %s: %v", e.RequestID, err)
				pic.NotChecked = true
			}
		}
		var payments []legPayment
		for i := range pic.Payments {
			payments = append(payments, legPayment{N: i + 1, Label: pic.PaymentLabel(i, e.Currency, locale, labels)})
		}
		rows = append(rows, legRow{
			Checkable: checkable(e),
			Payments:  payments, OnlyNamed: pic.Others && len(payments) > 0 && payments[0].Label != "", Recent: pic.OtherTills && !pic.NotChecked,
			Returns: pic.Label(locale), NotChecked: pic.NotChecked, Partial: facts.Partial,
			Currency: currencyLabel(e.Currency), Decimals: saleCurrencyDecimals(e.Currency),
			Held:   refundDecisionOf(e) == refundDecisionNotRefunded && e.SaleID != "" && pic.Uncounted() != "",
			Refund: isRefund, RefundNoReturn: isRefundNoReturnLeg(e), OriginalReceipt: receipt,
			Undecided: data.IsUndecidedRefund(e), Recordable: isRefund && refundRecordable(ctx, d, e), Confirmed: facts.Confirmed, ByHand: facts.ByHand, Decided: refundDecisionOf(e),
			N: i + 1, RequestID: e.RequestID, Amount: legAmount(e, locale), Method: method, Reason: reason,
			RefTail: legRefTail(e.TransactionRef), State: e.State, At: e.At, Retryable: e.State == data.LegReverseFailed,
			Tap: open[e.RequestID], ChargedNoSale: isChargedNoSaleLeg(e), ApprovedNoSale: e.State == data.LegWarned && e.Reason == data.LegReasonTapApprovedNoSale,
			SaleCleared: e.State == data.LegWarned && e.Reason == data.LegReasonSaleAbandoned,
		})
	}
	return rows
}

// refundFacts: a read fault counts as confirmed, so "Not refunded" is not offered.
func refundFacts(ctx context.Context, d *common.Deps, e data.LegEntry) data.RefundFacts {
	f, err := data.NewPaymentLegJournalRepo(d.Db).RefundFacts(ctx, e.RequestID)
	if err != nil {
		logging.L().Errorf("payment legs: %v", err)
		f.Confirmed = true
	}
	return f
}

// decidedRows lists the refunds a manager decided, numbered after the n rows
// above them: first every one that keeps its sale closed, then the newest of the
// others. A read error shows none.
func decidedRows(ctx context.Context, d *common.Deps, locale string, n int) []legRow {
	legs, others, err := data.NewPaymentLegJournalRepo(d.Db).AllDecidedRefundLegs(ctx)
	if err != nil {
		logging.L().Errorf("payment legs decided refunds: %v", err)
		return nil
	}
	slices.Reverse(legs)
	slices.Reverse(others)
	legs = append(legs, others[:min(len(others), attentionListMax)]...)
	rows := legRows(ctx, d, locale, legs, nil)
	for i := range rows {
		rows[i].N += n
		if rows[i].Decided == refundDecisionRefunded {
			if det, ok, err := data.NewPOSRepo(d.Db).GetSaleDetailByID(ctx, legs[i].SaleID); err == nil && ok {
				rows[i].ReturnReceipt = det.ReceiptNo
			}
		}
	}
	return rows
}

// isChargedNoSaleLeg: boot found this tap leg captured with no sale
// (ut-docs#7028), or unknown/asked with an approved attempt (ut-docs#7391).
func isChargedNoSaleLeg(e data.LegEntry) bool {
	return e.State == data.LegWarned && (e.Reason == data.LegReasonTapChargedNoSale || e.Reason == data.LegReasonTapApprovedNoSale)
}

// isRefundNoReturnLeg: the provider refunded this card refund but the return
// sale is not recorded (ut-docs#7041).
func isRefundNoReturnLeg(e data.LegEntry) bool {
	return e.State == data.LegWarned && e.Reason == data.LegReasonRefundNoReturn
}

// refundLegReceipt is the original sale's receipt number for a refund leg key,
// "" when it cannot be read: the card never fails for it.
func refundLegReceipt(ctx context.Context, d *common.Deps, key string) string {
	id, ok := data.RefundLegOriginalSale(key)
	if !ok {
		return ""
	}
	detail, found, err := data.NewPOSRepo(d.Db).GetSaleDetailByID(ctx, id)
	if err != nil || !found {
		return ""
	}
	return detail.ReceiptNo
}

// legSummary is the PIN dialog's description of the action: amount and method.
func legSummary(ctx context.Context, d *common.Deps, locale, key string, e data.LegEntry) string {
	method := httpx.MethodLabel(locale, paymentMethodLabels(ctx, d, locale), e.MethodID)
	return fmt.Sprintf(httpx.T(locale, key), legAmount(e, locale), method)
}

// writeLegCard answers with the card fragment and, when set, a flash. Every
// answer to an action retargets to #pay-attention (the row forms and the PIN
// dialog aim at the flash region, so the elevation hint never replaces the
// card), whatever the status; app.js swaps a 4xx text/html body.
func writeLegCard(w http.ResponseWriter, r *http.Request, d *common.Deps, status int, flash string, warn, showList bool) {
	renderLegCard(w, r, d, status, legCardView{Flash: flash, FlashWarn: warn, ShowList: showList})
}

func renderLegCard(w http.ResponseWriter, r *http.Request, d *common.Deps, status int, view legCardView) {
	locale := httpx.ResolveLocale(w, r)
	if view.ShowList {
		entries, err := attentionLegs(r.Context(), d)
		if err != nil {
			logging.L().Errorf("payment legs attention list: %v", err)
			view.Flash, view.FlashWarn = httpx.T(locale, "common.error.server"), true
		} else {
			view.Rows = legRows(r.Context(), d, locale, entries, openAttemptKeys(r.Context(), d))
			view.Decided = decidedRows(r.Context(), d, locale, len(view.Rows))
			for i := range view.Rows {
				view.Rows[i].Unbookable = view.Rows[i].RequestID == view.Unbookable
			}
			for i := range view.Decided {
				view.Decided[i].Unbookable = view.Decided[i].RequestID == view.Unbookable
				view.DecidedOpen = view.DecidedOpen || view.Decided[i].Unbookable
			}
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("HX-Retarget", legAttentionTarget)
	w.Header().Set("HX-Trigger", paymentAttentionEvent)
	w.Header().Set("HX-Reswap", "innerHTML")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	httpx.RenderPartial("ui/partials/payment_attention.html", view)(w, r)
}

// validLegNote: optional, one line, at most legAttentionNoteMax runes.
func validLegNote(note string) bool {
	if utf8.RuneCountInString(note) > legAttentionNoteMax {
		return false
	}
	for _, c := range note {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

func registerLegAttention(mux *http.ServeMux, d *common.Deps) {
	registerPaymentAttentionLine(mux, d) // the line on every page while this list has rows

	// GET /ui/settings/payment-attention: the lazy-loaded card on Settings ->
	// Payments. Empty (and silent) for anyone without the refund permission
	// and when nothing needs attention, so most tills never see it.
	mux.HandleFunc("GET /ui/settings/payment-attention", func(w http.ResponseWriter, r *http.Request) {
		if !tapSignedIn(w, r) {
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !canPerform(d, r, legAttentionAction) {
			return
		}
		entries, err := attentionLegs(r.Context(), d)
		if err != nil {
			logging.L().Errorf("payment legs attention list: %v", err)
			return
		}
		locale := httpx.ResolveLocale(w, r)
		decided := decidedRows(r.Context(), d, locale, len(entries))
		if len(entries) == 0 && len(decided) == 0 {
			return
		}
		httpx.RenderPartial("ui/partials/payment_attention.html", legCardView{ShowList: true, Decided: decided, Rows: legRows(r.Context(), d, locale, entries, openAttemptKeys(r.Context(), d))})(w, r)
	})

	// prelude is the shared start of Retry and Resolve: permission, form, id,
	// the leg (for the PIN dialog's summary), then the step-up PIN. ok=false
	// means the answer was written.
	prelude := func(w http.ResponseWriter, r *http.Request, action, summaryKey, summary string, extra func() ([]elevationHiddenField, bool)) (id string, elev elevationCheck, ok bool) {
		locale := httpx.ResolveLocale(w, r)
		fail := func(status int, key string) {
			writeLegCard(w, r, d, status, httpx.T(locale, key), true, status != http.StatusForbidden)
		}
		if !canPerform(d, r, legAttentionAction) {
			fail(http.StatusForbidden, "pay.attention.forbidden")
			return
		}
		if err := r.ParseForm(); err != nil {
			fail(http.StatusBadRequest, "common.error.server")
			return
		}
		id = r.Form.Get("request_id")
		if id == "" || len(id) > legAttentionIDMax {
			fail(http.StatusBadRequest, "pay.attention.gone")
			return "", elev, false
		}
		cur, found, err := data.NewPaymentLegJournalRepo(d.Db).Latest(r.Context(), id)
		if err != nil {
			logging.L().Errorf("payment legs attention %s: %v", action, err)
			fail(http.StatusInternalServerError, "common.error.server")
			return "", elev, false
		}
		if !found {
			fail(http.StatusNotFound, "pay.attention.gone")
			return "", elev, false
		}
		if action == "resolve" && isChargedNoSaleLeg(cur) {
			summaryKey = "pay.attention.charged_no_sale.summary" // core confirmed the charge: no broker wording
		}
		hidden := []elevationHiddenField{{Name: "request_id", Value: id}}
		if extra != nil {
			more, valid := extra()
			if !valid {
				fail(http.StatusBadRequest, "pay.attention.note_invalid")
				return "", elev, false
			}
			hidden = append(hidden, more...)
		}
		elev = checkStepUp(d, r, legAttentionAction, strings.TrimSpace(r.Form.Get("override_pin")))
		if elev.Outcome != elevated {
			if summary == "" {
				summary = legSummary(r.Context(), d, locale, summaryKey, cur)
			}
			renderElevationPrompt(w, r, "/api/pay/legs/"+action, legAttentionMsg, summary, hidden, elev)
			return "", elev, false
		}
		return id, elev, true
	}

	mux.HandleFunc("POST /api/pay/legs/retry", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		fail := func(status int, key string) {
			writeLegCard(w, r, d, status, httpx.T(locale, key), true, true)
		}
		id, elev, ok := prelude(w, r, "retry", "pay.attention.retry_summary", "", nil)
		if !ok {
			return
		}
		// One Retry or Resolve per leg at a time, in the tap resolve's key
		// space (the authorize request id): a double click, or a Resolve racing
		// a Retry, finds the key busy. BeginRetry refusing a reversing row is
		// the durable backstop if this guard is ever lost.
		if !tapLegInFlight.acquire(id) {
			fail(http.StatusConflict, "pay.attention.in_progress")
			return
		}
		defer tapLegInFlight.release(id)
		repo := data.NewPaymentLegJournalRepo(d.Db)
		cur, found, err := repo.Latest(r.Context(), id)
		switch {
		case err != nil:
			logging.L().Errorf("payment legs retry: %v", err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		case !found:
			fail(http.StatusNotFound, "pay.attention.gone")
			return
		case cur.State != data.LegReverseFailed:
			fail(http.StatusConflict, "pay.attention.not_retryable")
			return
		case tapRefundMainOnly(r.Context(), d, cur.MethodID):
			// An additional till never sends a card tap refund; the main till does.
			fail(http.StatusConflict, "tap.reverse.main_only")
			return
		}
		// From the reversing row on, the send and its records run detached: a
		// dropped connection must neither lose the outcome nor the audit
		// (ut-docs#6805). Bounded by the plugin call timeout.
		ctx := context.WithoutCancel(r.Context())
		row, n, err := repo.BeginRetry(ctx, id)
		switch {
		case errors.Is(err, data.ErrLegJournalTransition):
			fail(http.StatusConflict, "pay.attention.not_retryable")
			return
		case errors.Is(err, data.ErrLegJournalNotFound):
			fail(http.StatusNotFound, "pay.attention.gone")
			return
		case err != nil:
			// Fail closed: nothing is in flight yet, so a journal that cannot
			// record the attempt means nothing is sent.
			logging.L().Errorf("payment legs retry: could not record the attempt for authorize_request_id %s, nothing sent: %v (ut-docs#6653)", id, err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		}
		leg := legFromRow(row)
		dispatched, sendErr := sendLegReversal(ctx, d, leg, n)
		outcome, reason := data.LegReversed, ""
		switch {
		case sendErr != nil:
			outcome, reason = data.LegReverseFailed, data.LegReasonReversalFailed
			logging.L().Warnf("manager retry of a failed reversal FAILED again — method %q, amount %s, authorize_request_id %s, transaction_ref %s, attempt %d: %v — check the payment provider and refund manually if the capture stands (ut-docs#6653)", leg.MethodID, httpx.FormatMoneyCode(leg.Amount.Minor(), leg.Currency), id, maskTxnRef(leg.TransactionRef), n, sendErr)
		case !dispatched:
			// No plugin heard the refund: that is not a refund.
			outcome, reason = data.LegReverseFailed, data.LegReasonNoRefundPlugin
			logging.L().Warnf("manager retry of a failed reversal reached no payment plugin — method %q, amount %s, authorize_request_id %s, transaction_ref %s, attempt %d (ut-docs#6653)", leg.MethodID, httpx.FormatMoneyCode(leg.Amount.Minor(), leg.Currency), id, maskTxnRef(leg.TransactionRef), n)
		}
		journalReversal(ctx, d, leg, outcome, reason)
		settingsAudit(r.WithContext(ctx), data.NewPOSRepo(d.Db), elev, "payment_leg", id, "payment_leg_retry", map[string]any{
			"prior_state": data.LegReverseFailed, "outcome": outcome, "attempt": n, "method": row.MethodID,
			"amount_minor": row.AmountMinor, "currency": row.Currency, "manager_id": elev.ApproverID,
			"transaction_ref": maskedLegRef(row.TransactionRef), "reason_text": httpx.T("en", "pay.attention.audit_retry"),
		})
		if outcome == data.LegReversed {
			writeLegCard(w, r, d, http.StatusOK, fmt.Sprintf(httpx.T(locale, "pay.attention.retry_done"), legAmount(row, locale)), false, true)
			return
		}
		writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.retry_failed"), true, true)
	})

	// Check (ut-docs#6577): ask the provider what happened to a payment a restart
	// left open. Paid: it is sent back once, like any captured leg with no sale.
	// Not paid: the row closes. Anything else changes nothing.
	mux.HandleFunc("POST /api/pay/legs/check", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		fail := func(status int, key string) {
			writeLegCard(w, r, d, status, httpx.T(locale, key), true, true)
		}
		id, elev, ok := prelude(w, r, "check", "pay.attention.check_summary", "", nil)
		if !ok {
			return
		}
		if !tapLegInFlight.acquire(id) {
			fail(http.StatusConflict, "pay.attention.in_progress")
			return
		}
		defer tapLegInFlight.release(id)
		ctx := context.WithoutCancel(r.Context()) // money may move: never lost to a dropped connection
		cur, found, err := data.NewPaymentLegJournalRepo(d.Db).Latest(ctx, id)
		switch {
		case err != nil:
			logging.L().Errorf("payment legs check: %v", err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		case !found:
			fail(http.StatusNotFound, "pay.attention.gone")
			return
		case cur.State != data.LegWarned:
			fail(http.StatusConflict, "pay.attention.not_resolvable")
			return
		}
		v, asked := openLegVerdict(ctx, d, cur)
		if !asked {
			fail(http.StatusConflict, "pay.attention.not_checkable")
			return
		}
		outcome, flash, warn := v.Status, httpx.T(locale, "pay.attention.check_unknown"), true
		switch v.Status {
		case verdictNotFound:
			flash = httpx.T(locale, "pay.attention.check_not_found")
		case verdictApproved, verdictDeclined, verdictCancelled:
			leg, serr := settleOpenLeg(ctx, d, cur, v)
			switch {
			case errors.Is(serr, data.ErrLegJournalTransition):
				fail(http.StatusConflict, "pay.attention.not_resolvable")
				return
			case serr != nil:
				logging.L().Errorf("payment legs check: could not record the provider's answer for authorize_request_id %s, nothing sent: %v (ut-docs#6577)", id, serr)
				fail(http.StatusInternalServerError, "common.error.server")
				return
			case leg == nil:
				flash, warn = httpx.T(locale, "pay.attention.check_not_charged"), false
			case reversePaymentLegs(ctx, d, []pos.CapturedLeg{*leg}, "payment confirmed by the provider after a manager's check never became a sale") > 0:
				outcome, flash = data.LegReverseFailed, httpx.T(locale, "pay.attention.check_return_failed")
			default:
				outcome, warn = data.LegReversed, false
				flash = fmt.Sprintf(httpx.T(locale, "pay.attention.check_returned"), httpx.FormatMoneyInDisplay(leg.Amount.Minor(), strings.ToUpper(leg.Currency), locale))
			}
		}
		settingsAudit(r.WithContext(ctx), data.NewPOSRepo(d.Db), elev, "payment_leg", id, "payment_leg_check", map[string]any{
			"prior_state": data.LegWarned, "verdict": v.Status, "outcome": outcome, "method": cur.MethodID,
			"amount_minor": cur.AmountMinor, "currency": cur.Currency, "manager_id": elev.ApproverID,
			"reason_text": httpx.T("en", "pay.attention.audit_check"),
		})
		writeLegCard(w, r, d, http.StatusOK, flash, warn, true)
	})

	// legTapFlashKey maps the settle core's refusal to the card's own wording: the
	// sale screen's copy names buttons (Approve) this card does not have.
	legTapFlashKey := func(res attentionSettle) string {
		switch res.Code {
		case "broker_says_paid":
			return "pay.attention.tap_says_paid"
		case "nothing_to_approve":
			return "pay.attention.tap_says_not_paid"
		case "reason_required":
			return "pay.attention.tap_reason_required"
		case "settled":
			return "pay.attention.attempt_settled"
		case "not_found":
			return "pay.attention.gone"
		}
		return res.MsgKey
	}

	mux.HandleFunc("POST /api/pay/legs/resolve", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		fail := func(status int, key string) {
			writeLegCard(w, r, d, status, httpx.T(locale, key), true, true)
		}
		// A tap row posts decision (and an optional reason); a plain row posts
		// neither (ut-docs#7025).
		decision, reason := r.PostFormValue("decision"), r.PostFormValue("reason")
		summaryKey, summary := "pay.attention.resolve_summary", ""
		switch decision {
		case refundDecisionRefunded:
			summaryKey = "pay.attention.refund_decision.summary_refunded"
		case refundDecisionUnrecorded:
			summaryKey = "pay.attention.refund_decision.summary_unrecorded"
		case "not_charged":
			summaryKey = "pay.attention.tap_summary.not_charged"
		case "charged_refund_at_provider":
			summaryKey = "pay.attention.tap_summary.charged"
		}
		if decision == refundDecisionLater && canPerform(d, r, legAttentionAction) {
			writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.total.later_done"), false, true)
			return
		}
		seen := r.PostFormValue("total_seen")
		if decision == refundDecisionTotal && seen == "" {
			r.Form.Del("override_pin") // a PIN counts only for what the dialog said
		}
		if decision == refundDecisionTotal && canPerform(d, r, legAttentionAction) {
			// The totals are weighed before the PIN is looked at: the dialog says
			// what they mean, also after a wrong PIN.
			cur, found, err := data.NewPaymentLegJournalRepo(d.Db).Latest(r.Context(), r.PostFormValue("request_id"))
			if _, isRefund := data.RefundLegOriginalSale(cur.RequestID); err == nil && found && isRefund {
				var ok bool
				if summary, seen, ok = refundTotalSummary(w, r, d, cur); !ok {
					return
				}
			}
		}
		var note string
		id, elev, ok := prelude(w, r, "resolve", summaryKey, summary, func() ([]elevationHiddenField, bool) {
			note = strings.TrimSpace(r.Form.Get("note"))
			fields := []elevationHiddenField{{Name: "note", Value: note}, {Name: "decision", Value: decision}, {Name: "reason", Value: reason}, {Name: "other_tills_looked", Value: r.PostFormValue("other_tills_looked")}, {Name: "total_seen", Value: seen}}
			for _, total := range r.PostForm["provider_total"] { // one per payment of the sale
				fields = append(fields, elevationHiddenField{Name: "provider_total", Value: total})
			}
			return fields, validLegNote(note)
		})
		if !ok {
			return
		}
		if (decision != "" && !isRefundDecision(decision) && decision != "not_charged" && decision != "charged_refund_at_provider") ||
			(reason != "" && (!tapResolveReasons[reason] || reason == "mismatch_refund_later")) {
			fail(http.StatusBadRequest, "tap.resolve.bad_choice")
			return
		}
		if !tapLegInFlight.acquire(id) {
			fail(http.StatusConflict, "pay.attention.in_progress")
			return
		}
		defer tapLegInFlight.release(id)
		repo := data.NewPaymentLegJournalRepo(d.Db)
		cur, found, err := repo.Latest(r.Context(), id)
		switch {
		case err != nil:
			logging.L().Errorf("payment legs resolve: %v", err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		case !found:
			fail(http.StatusNotFound, "pay.attention.gone")
			return
		}
		if _, isRefund := data.RefundLegOriginalSale(id); isRefund {
			resolveRefundLeg(w, r, mux, d, elev, cur, decision, note)
			return
		}
		if cur.State != data.LegWarned && cur.State != data.LegReverseFailed {
			fail(http.StatusConflict, "pay.attention.not_resolvable")
			return
		}
		if isRefundDecision(decision) { // only for a refund
			fail(http.StatusBadRequest, "tap.resolve.bad_choice")
			return
		}
		if isChargedNoSaleLeg(cur) {
			resolveChargedNoSale(w, r, d, elev, cur, decision, note)
			return
		}
		att, attFound, err := data.NewPaymentAttemptRepo(d.Db).Get(r.Context(), id)
		if err != nil {
			logging.L().Errorf("payment legs resolve: attempt %s: %v", id, err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		}
		open := openAttempt(att, attFound, time.Now())
		ctx := context.WithoutCancel(r.Context())
		switch {
		case open && decision == "":
			fail(http.StatusConflict, "pay.attention.choose_outcome")
			return
		case !open && decision != "":
			fail(http.StatusConflict, "pay.attention.attempt_settled")
			return
		case open:
			extra := map[string]any{"source": "settings_card", "leg_state": cur.State}
			if note != "" {
				extra["note"] = note
			}
			res := settleAttentionAttempt(r, d, elev, id, decision, reason, extra)
			if res.Status != 0 {
				fail(res.Status, legTapFlashKey(res))
				return
			}
			if err := appendLegResolved(ctx, repo, cur); err != nil {
				logging.L().Errorf("payment legs resolve: attempt %s settled but its journal leg is still listed: %v (ut-docs#7025)", id, err)
				writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.journal_failed"), true, true)
				return
			}
			flash := httpx.T(locale, "pay.attention.tap_resolved.not_charged")
			if res.Outcome == "charged_no_sale" {
				flash = fmt.Sprintf(httpx.T(locale, "pay.attention.tap_resolved.charged"), legAmount(cur, locale))
			}
			writeLegCard(w, r, d, http.StatusOK, flash, false, true)
			return
		}
		// The free-text note goes to the audit only, never to the journal.
		switch err := appendLegResolved(ctx, repo, cur); {
		case errors.Is(err, data.ErrLegJournalTransition):
			fail(http.StatusConflict, "pay.attention.not_resolvable")
			return
		case err != nil:
			logging.L().Errorf("payment legs resolve: %v", err)
			fail(http.StatusInternalServerError, "common.error.server")
			return
		}
		p := map[string]any{
			"prior_state": cur.State, "method": cur.MethodID, "amount_minor": cur.AmountMinor, "currency": cur.Currency,
			"manager_id": elev.ApproverID, "transaction_ref": maskedLegRef(cur.TransactionRef),
			"reason_text": httpx.T("en", "pay.attention.audit_resolve"),
		}
		if note != "" {
			p["note"] = note
		}
		settingsAudit(r.WithContext(ctx), data.NewPOSRepo(d.Db), elev, "payment_leg", id, "payment_leg_resolve", p)
		writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.resolved"), false, true)
	})
}

// chargedNoSaleSettle is settleChargedNoSale's answer: Status 0 = settled (or stamped with the
// journal still open when JournalFailed); else the HTTP status, error code and locale key.
type chargedNoSaleSettle struct {
	Status        int
	Code, MsgKey  string
	JournalFailed bool   // stamp kept, leg still listed, NO audit (answer 200)
	AttemptState  string // attempt state after the call; "" when there is no row
}

// settleChargedNoSale settles a warned/tap_charged_no_sale or
// warned/tap_approved_no_sale leg (ut-docs#7028, ut-docs#7391, ADR-0198 §6.8
// "charged, refund at the provider"). Core confirmed the charge (captured, or
// an approved attempt found at boot), so there is no broker call and no network: the
// approved attempt (if any) is stamped charged_no_sale so its key can never
// become a sale, the journal leg is closed, then one tap_resolve audit is
// written. "Not charged" and a missing decision are refused. The caller holds
// tapLegInFlight for the request id and an elevated step-up. source is
// "settings_card" | "api"; note "" = none (only the card passes one).
func settleChargedNoSale(r *http.Request, d *common.Deps, elev elevationCheck, cur data.LegEntry, decision, source, note string) chargedNoSaleSettle {
	switch decision {
	case "":
		return chargedNoSaleSettle{Status: http.StatusConflict, Code: "charged_no_sale_choose", MsgKey: "pay.attention.charged_no_sale.choose"}
	case "not_charged":
		return chargedNoSaleSettle{Status: http.StatusConflict, Code: "charged_no_sale_not_charged_refused", MsgKey: "pay.attention.charged_no_sale.not_charged_refused"}
	}
	id := cur.RequestID
	ctx := context.WithoutCancel(r.Context())
	changed, prior, err := data.NewPaymentAttemptRepo(d.Db).MarkChargedNoSale(ctx, id)
	attemptFound := true
	switch {
	case errors.Is(err, data.ErrAttemptNotFound):
		attemptFound = false // nothing to stamp: the journal leg alone closes
	case errors.Is(err, data.ErrAttemptSettled):
		// The attempt is in another state (never stamped, never changed): the
		// charge is in the journal leg, so it still closes; the audit records
		// the attempt's state (prior is the row as it was).
	case err != nil:
		logging.L().Errorf("payment legs resolve: charged-no-sale stamp for %s: %v (ut-docs#7028)", id, err)
		return chargedNoSaleSettle{Status: http.StatusInternalServerError, Code: "attempts_unreadable", MsgKey: "common.error.server"}
	}
	attemptState := ""
	if attemptFound {
		attemptState = prior.State
	}
	switch err := appendLegResolved(ctx, data.NewPaymentLegJournalRepo(d.Db), cur); {
	case errors.Is(err, data.ErrLegJournalTransition):
		return chargedNoSaleSettle{Status: http.StatusConflict, Code: "not_resolvable", MsgKey: "pay.attention.not_resolvable"}
	case err != nil:
		// The stamp is kept (the safe direction); a repeat is idempotent and audits once.
		logging.L().Errorf("payment legs resolve: charged tap %s stamped but its journal leg is still listed: %v (ut-docs#7028)", id, err)
		return chargedNoSaleSettle{JournalFailed: true, AttemptState: attemptState}
	}
	// manager_override: the approval did not come from the broker. A retry after
	// a journal failure finds the stamp already kept and cannot know the
	// original reason, so it says already_stamped instead of guessing.
	mode := "core_confirmed"
	if attemptFound && prior.Reason == "manager_override" {
		mode = "manager_override"
	}
	noSaleContext := "captured_no_sale"
	if cur.Reason == data.LegReasonTapApprovedNoSale {
		noSaleContext = "approved_no_sale"
	}
	p := map[string]any{
		"decision": "charged_refund_at_provider", "outcome": "charged_no_sale", "mode": mode, "context": noSaleContext,
		"source": source, "leg_state": data.LegWarned, "amount_minor": cur.AmountMinor, "currency": cur.Currency,
		"transaction_ref": maskedLegRef(cur.TransactionRef), "manager_id": elev.ApproverID, "stamped": changed,
		"reason_text": httpx.T("en", "tap.resolve.audit_reason"),
	}
	if attemptFound {
		p["attempt_state"], p["attempt_reason"] = prior.State, prior.Reason
		if prior.State == data.AttemptApproved && prior.Reason == data.AttemptReasonChargedNoSale {
			p["already_stamped"] = true
		}
	}
	if note != "" {
		p["note"] = note
	}
	settingsAudit(r.WithContext(ctx), data.NewPOSRepo(d.Db), elev, "payment_attempt", id, "tap_resolve", p)
	return chargedNoSaleSettle{AttemptState: attemptState}
}

// resolveChargedNoSale is the settings card's HTML wrapper around settleChargedNoSale.
func resolveChargedNoSale(w http.ResponseWriter, r *http.Request, d *common.Deps, elev elevationCheck, cur data.LegEntry, decision, note string) {
	locale := httpx.ResolveLocale(w, r)
	res := settleChargedNoSale(r, d, elev, cur, decision, "settings_card", note)
	switch {
	case res.Status != 0:
		writeLegCard(w, r, d, res.Status, httpx.T(locale, res.MsgKey), true, true)
	case res.JournalFailed:
		writeLegCard(w, r, d, http.StatusOK, httpx.T(locale, "pay.attention.charged_no_sale.journal_failed"), true, true)
	default:
		writeLegCard(w, r, d, http.StatusOK, fmt.Sprintf(httpx.T(locale, "pay.attention.charged_no_sale.resolved"), legAmount(cur, locale)), false, true)
	}
}
