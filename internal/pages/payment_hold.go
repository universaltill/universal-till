package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// Held payments (ut-docs#8590, payment-provider-contract.md section C): money
// reserved on a card now, captured or released later. A hold is not a sale
// and not a payment: nothing here writes a sale, a receipt or a fiscal
// signature. Dark: offered only while holdsEnabledKey is on (default off).

// holdsEnabledKey is the runtime switch, default off.
const holdsEnabledKey = "payments.holds_enabled"

// holdReasonChargedSentBack: the plugin charged instead of holding; core sent
// the money back and placed no hold. holdReasonChargedNotSentBack: it could
// not be sent back; a manager refunds it at the provider.
const (
	holdReasonChargedSentBack    = "charged_sent_back"
	holdReasonChargedNotSentBack = "charged_not_sent_back"
	holdReasonUnclear            = "place_unclear"
)

var (
	errHoldNotOffered = errors.New("holds are not offered for this payment method")
	// errHoldNotSettled: the step ended without a definite answer, or with
	// one that leaves the hold as it was; the returned hold says which.
	errHoldNotSettled = errors.New("payment hold step did not settle")
)

// holdDeclineCodes are the place answers that prove no hold was placed.
var holdDeclineCodes = map[string]bool{
	"hold_not_supported": true, "declined": true, "card_declined": true, "insufficient_funds": true,
	"expired_card": true, "cancelled_on_terminal": true, "cancelled": true,
}

// holdCapable: the switch is on and the method's entry declares hold:true
// (never with tap:true) and its plugin declares both capture and release.
func holdCapable(ctx context.Context, d *common.Deps, method string) bool {
	if v, _, err := data.NewSettingsRepo(d.Db).Get(ctx, holdsEnabledKey); err != nil || v != "true" {
		return false
	}
	entries, err := data.NewPluginRepo(d.Db).ListPaymentEntries(ctx)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.EntryKey != method || e.TriggerEvent == "" || plugins.IsTapEntryConfig(e.ConfigJSON) {
			continue
		}
		var c struct {
			Hold bool `json:"hold"`
		}
		if json.Unmarshal([]byte(e.ConfigJSON), &c) != nil || !c.Hold {
			return false
		}
		base := e.TriggerEvent[:len(e.TriggerEvent)-len("requested")]
		for _, h := range []string{"authorize", "capture", "release"} {
			ok, err := data.NewPluginRepo(d.Db).HasActiveHook(ctx, e.PluginID, base+h)
			if err != nil || !ok {
				return false
			}
		}
		return true
	}
	return false
}

type holdRequest struct {
	Method    string
	Amount    money.Money
	Currency  string
	ReaderRef string
	ActorID   string
}

// placeHold writes the hold down, then asks the plugin once under hold:<id>.
// A nil error means the hold is placed.
func placeHold(ctx context.Context, d *common.Deps, req holdRequest) (data.PaymentHold, error) {
	if !holdCapable(ctx, d, req.Method) {
		return data.PaymentHold{}, errHoldNotOffered
	}
	repo := data.NewPaymentHoldRepo(d.Db)
	h, err := repo.Begin(ctx, data.PaymentHold{MethodID: req.Method, AmountMinor: req.Amount.Minor(), Currency: req.Currency, ReaderRef: req.ReaderRef, ActorID: req.ActorID})
	if err != nil {
		return data.PaymentHold{}, err
	}
	payload := map[string]any{"method": req.Method, "amount": h.AmountMinor, "currency": h.Currency, "reference": "", "hold": true}
	if req.ReaderRef != "" {
		payload["reader_id"] = req.ReaderRef
	}
	detached := context.WithoutCancel(ctx)
	resp, dispatched, err := blockingPaymentEventDispatch(detached, d, req.Method, "authorize", h.AuthorizeRequestID, payload)
	state, reason, ref, expires := readHoldPlace(resp, dispatched, err)
	switch state {
	case data.HoldHeld:
		err = repo.Placed(detached, h.ID, ref, expires)
	case "charged":
		state, reason = data.HoldGone, holdReasonChargedSentBack
		leg := pos.CapturedLeg{MethodID: req.Method, Currency: h.Currency, RequestID: h.AuthorizeRequestID, Amount: req.Amount, TransactionRef: ref, ReaderRef: req.ReaderRef}
		if sent, rerr := sendLegReversal(detached, d, leg, 0); rerr != nil || !sent {
			state, reason = data.HoldUnknown, holdReasonChargedNotSentBack
			logging.L().Errorf("payment hold %s: the plugin charged %d %s instead of holding and it could NOT be sent back: refund it at the provider (ut-docs#8590): %v", h.ID, h.AmountMinor, h.Currency, rerr)
		}
		err = repo.PlaceEnded(detached, h.ID, state, reason)
	default:
		err = repo.PlaceEnded(detached, h.ID, state, reason)
	}
	got, _, gerr := repo.Get(detached, h.ID)
	if err != nil {
		return got, fmt.Errorf("payment hold %s: %w", h.ID, err)
	}
	if gerr != nil {
		return got, gerr
	}
	if got.State != data.HoldHeld {
		return got, errHoldNotSettled
	}
	return got, nil
}

// readHoldPlace reads the place answer: held, "charged" (approved without
// held: money taken), declined (a listed code), else unknown.
func readHoldPlace(resp json.RawMessage, dispatched bool, err error) (state, reason, ref, expires string) {
	if err != nil {
		var exit *plugins.HandlerExitError
		if errors.As(err, &exit) && holdDeclineCodes[exit.DeclineCode()] {
			return data.HoldDeclined, exit.DeclineCode(), "", ""
		}
		return data.HoldUnknown, holdReasonUnclear, "", ""
	}
	if !dispatched {
		return data.HoldUnknown, holdReasonUnclear, "", ""
	}
	var a struct {
		Outcome        string `json:"outcome"`
		Held           bool   `json:"held"`
		TransactionRef string `json:"transaction_ref"`
		ExpiresAt      string `json:"expires_at"`
	}
	if json.Unmarshal(resp, &a) != nil || a.Outcome != "approved" {
		return data.HoldUnknown, holdReasonUnclear, "", ""
	}
	if !a.Held {
		return "charged", "", a.TransactionRef, ""
	}
	if a.TransactionRef == "" {
		return data.HoldUnknown, holdReasonUnclear, "", ""
	}
	return data.HoldHeld, "", a.TransactionRef, a.ExpiresAt
}

// runHoldOp captures (amount) or releases a hold: written down first, then
// asked under capture|release:<id>:<n>. A nil error means it settled as
// asked; otherwise the returned hold shows where it stands.
func runHoldOp(ctx context.Context, d *common.Deps, id, op string, amount money.Money) (data.PaymentHold, error) {
	repo := data.NewPaymentHoldRepo(d.Db)
	h, found, err := repo.Get(ctx, id)
	if err != nil {
		return data.PaymentHold{}, err
	}
	if !found {
		return data.PaymentHold{}, data.ErrHoldNotFound
	}
	started, err := repo.BeginOp(ctx, id, op, amount.Minor())
	if err != nil {
		return h, err
	}
	payload := map[string]any{"method": h.MethodID, "held_amount": h.AmountMinor, "currency": h.Currency,
		"transaction_ref": h.TransactionRef, "authorize_request_id": h.AuthorizeRequestID}
	if op == data.HoldOpCapture {
		payload["amount"] = started.AmountMinor
	}
	if h.ReaderRef != "" {
		payload["reader_id"] = h.ReaderRef
	}
	detached := context.WithoutCancel(ctx)
	resp, dispatched, err := blockingPaymentEventDispatch(detached, d, h.MethodID, op, started.EventID, payload)
	res := readHoldOpAnswer(resp, dispatched, err)
	if res.OK && res.Ref == "" {
		res.Ref = h.TransactionRef
	}
	if ferr := repo.FinishOp(detached, started, res); ferr != nil {
		return h, ferr
	}
	got, _, gerr := repo.Get(detached, id)
	if gerr != nil {
		return got, gerr
	}
	want := data.HoldReleased
	if op == data.HoldOpCapture {
		want = data.HoldCaptured
	}
	if got.State == want || (op == data.HoldOpRelease && got.State == data.HoldGone) {
		return got, nil
	}
	return got, errHoldNotSettled
}

// readHoldOpAnswer reads a capture or release answer. The error code may come
// in the answer or in the output of a plugin that exited non-zero.
func readHoldOpAnswer(resp json.RawMessage, dispatched bool, err error) data.HoldResult {
	var a struct {
		OK             bool   `json:"ok"`
		CapturedAmount int64  `json:"captured_amount"`
		TransactionRef string `json:"transaction_ref"`
		Error          string `json:"error"`
	}
	if err != nil {
		var exit *plugins.HandlerExitError
		if errors.As(err, &exit) && json.Unmarshal(exit.Stdout, &a) == nil && !a.OK {
			return data.HoldResult{Error: a.Error}
		}
		return data.HoldResult{}
	}
	if !dispatched || json.Unmarshal(resp, &a) != nil {
		return data.HoldResult{}
	}
	return data.HoldResult{OK: a.OK, CapturedMinor: a.CapturedAmount, Ref: a.TransactionRef, Error: a.Error}
}

// listOpenHoldsAtBoot logs every hold that may still hold money, so a manager
// sees it. It never asks a plugin and never changes a hold: an open capture
// or release is sent again only with its own event id, by a person.
func listOpenHoldsAtBoot(ctx context.Context, d *common.Deps) int {
	open, err := data.NewPaymentHoldRepo(d.Db).Open(ctx)
	if err != nil {
		logging.L().Warnf("payment holds: could not list open holds at start: %v (ut-docs#8590)", err)
		return 0
	}
	for _, h := range open {
		if h.State == data.HoldHeld {
			continue
		}
		logging.L().Warnf("payment hold %s (%s, %d %s) is %s since the last run: not sent again by itself; check it with the provider (ut-docs#8590)", h.ID, h.MethodID, h.AmountMinor, h.Currency, h.State)
	}
	return len(open)
}
