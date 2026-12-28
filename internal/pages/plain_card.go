package pages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/ui"
)

// ut-docs#8985: the built-in Card method records a card payment and asks no
// terminal. On a till with a connected card terminal one wrong tap books a sale
// as paid that nobody paid, so there it is named for another card machine, and
// the shop can hide it; it is then refused too. While it is hidden and the terminal is broken, a manager enters one card
// payment by hand with a PIN.

// errPlainCardHidden: a plain card leg on a till with a connected terminal.
// Refused before anything is started: nothing recorded, the basket is kept.
var errPlainCardHidden = errors.New("plain card payment refused: this till has a connected card terminal")

// connectedCardTerminal reports whether a payment plugin of this till has a card
// terminal set up: it asks the terminal before the sale (authorize hook) and has
// either a reader this till can use, or the terminal's address in its settings.
// It names no plugin.
func connectedCardTerminal(ctx context.Context, d *common.Deps) (bool, error) {
	plug, readers := data.NewPluginRepo(d.Db), data.NewCardReaderRepo(d.Db)
	entries, err := plug.ListPaymentEntries(ctx)
	if err != nil {
		return false, err
	}
	source := effectiveReaderSource(ctx, d, readerSourcePOS)
	for _, e := range entries {
		asks, err := plug.HasActiveHook(ctx, e.PluginID, "payment."+e.EntryKey+".authorize")
		if err != nil {
			return false, err
		}
		if !asks {
			continue
		}
		rows, managed, err := managedReaders(ctx, d, readers, e.EntryKey)
		if err != nil {
			return false, err
		}
		if managed {
			for _, c := range rows {
				if readerEligible(c, source) {
					return true, nil
				}
			}
		}
		addressed, err := terminalAddressSet(ctx, plug, e.PluginID)
		if err != nil || addressed {
			return addressed, err
		}
	}
	return false, nil
}

// terminalAddressSet: the plugin may open a connection to an address from its
// own settings (tcp:@setting:<host>:<port>), and that address is filled in.
func terminalAddressSet(ctx context.Context, repo *data.PluginRepo, pluginID string) (bool, error) {
	perms, err := repo.ListPermissions(ctx, pluginID)
	if err != nil {
		return false, err
	}
	for _, p := range perms {
		keys, bound, err := plugins.ParseSettingBoundPermission(p.Permission)
		if !p.Granted || !bound || err != nil || len(keys) != 2 {
			continue
		}
		raw, ok, err := repo.GetPluginSetting(ctx, pluginID, keys[0])
		if err != nil {
			return false, err
		}
		var host string
		if ok && json.Unmarshal([]byte(raw), &host) == nil && strings.TrimSpace(host) != "" {
			return true, nil
		}
	}
	return false, nil
}

// plainCardHidden: the plain Card button is off on this till. The reader app has
// its own, stricter rule (readerRecordOnlyCard).
func plainCardHidden(ctx context.Context, d *common.Deps) (bool, error) {
	if buildinfo.OnReaderApp() {
		return false, nil
	}
	on, _, err := d.Settings.Get(ctx, data.PlainCardButtonKey)
	if err != nil {
		return false, err
	}
	if on != "0" {
		return false, nil
	}
	return connectedCardTerminal(ctx, d)
}

// withoutPlainCard drops the built-in Card method. Returns a copy.
func withoutPlainCard(ms []data.PaymentMethod) []data.PaymentMethod {
	out := make([]data.PaymentMethod, 0, len(ms))
	for _, m := range ms {
		if m.ID != data.PaymentMethodCard {
			out = append(out, m)
		}
	}
	return out
}

// plainCardOtherDeviceName names the plain Card button on a till with a connected
// card terminal: it is for a card machine that is not connected. Only a tender
// choice uses it; receipts, reports and the journal keep tender.card.
const plainCardOtherDeviceName = "tender.card_other_device"

// plainCardChoiceName is the name of the plain Card method in a tender choice. An
// unreadable state keeps the plain name: a label never blocks a sale.
func plainCardChoiceName(ctx context.Context, d *common.Deps) string {
	if !buildinfo.OnReaderApp() {
		connected, err := connectedCardTerminal(ctx, d)
		if err != nil {
			logging.L().Warnf("plain card button name: %v", err)
		} else if connected {
			return plainCardOtherDeviceName
		}
	}
	return "tender.card"
}

// namePlainCard gives the plain Card method its name in this tender choice.
// Returns a copy.
func namePlainCard(ms []data.PaymentMethod, key string) []data.PaymentMethod {
	out := append([]data.PaymentMethod(nil), ms...)
	for i := range out {
		if key == plainCardOtherDeviceName && out[i].ID == data.PaymentMethodCard {
			out[i].Name = key
		}
	}
	return out
}

type cardByHandKey struct{}

// withCardByHand marks the one tender a manager approved by PIN.
func withCardByHand(ctx context.Context) context.Context {
	return context.WithValue(ctx, cardByHandKey{}, true)
}

// plainCardGate is the server side: a stale page, a Split leg or a kiosk request
// cannot record a plain card payment where the button is hidden.
func plainCardGate(ctx context.Context, d *common.Deps, methods []string, customer bool) error {
	if approved, _ := ctx.Value(cardByHandKey{}).(bool); approved {
		return nil
	}
	for _, m := range methods {
		if m != data.PaymentMethodCard {
			continue
		}
		var hidden bool
		var err error
		if customer {
			// An unattended customer must never be able to mark a plain Card
			// payment as complete while this till has a connected terminal.
			hidden, err = connectedCardTerminal(ctx, d)
		} else {
			hidden, err = plainCardHidden(ctx, d)
		}
		if err != nil {
			return fmt.Errorf("plain card check: %w", err)
		}
		if hidden {
			return errPlainCardHidden
		}
		return nil
	}
	return nil
}

// renderBasketToast answers with the unchanged basket and one message.
func renderBasketToast(w http.ResponseWriter, r *http.Request, d *common.Deps, key string) {
	locale := httpx.ResolveLocale(w, r)
	b := d.Engine.Basket()
	b.ToastMessage, b.ToastLevel = httpx.T(locale, key), "error"
	view, _ := ui.NewBasketView(httpx.FuncsFor(locale))
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(http.StatusOK)
	_ = view.Render(w, b)
}

// approveCardByHand runs the manager step of a card payment entered by hand: the
// dialog asks whether the customer has paid this amount on the terminal, and a
// fresh PIN is the yes. ok=false: the answer is written. On ok the sale carries
// its audit row, which is what marks the payment.
func approveCardByHand(w http.ResponseWriter, r *http.Request, d *common.Deps, in *pos.SaleInput, payments []pos.PaymentInput) (ok bool) {
	// The dialog posts from outside the basket, so every answer names its target.
	w.Header().Set("HX-Retarget", "#basket")
	w.Header().Set("HX-Reswap", "outerHTML")
	if hidden, err := plainCardHidden(r.Context(), d); err != nil || !hidden || len(payments) != 1 || payments[0].MethodID != data.PaymentMethodCard {
		renderBasketToast(w, r, d, "pos.toast.card_by_hand_not_here")
		return false
	}
	if d.Engine.TenderLock() != "" {
		renderBasketToast(w, r, d, "pos.toast.card_by_hand_unclear")
		return false
	}
	const endpoint = "/api/pos/tender"
	hidden := []elevationHiddenField{{Name: "by_hand", Value: "1"}, {Name: "method", Value: data.PaymentMethodCard},
		{Name: "amount", Value: "0"}, {Name: "tip_bp", Value: r.Form.Get("tip_bp")}, {Name: "tip", Value: r.Form.Get("tip")},
		{Name: "offline", Value: r.Form.Get("offline")}}
	amount := payments[0].Amount.Minor()
	elev, tok := checkFreshPINBound(d, r, approvalBinding(endpoint, getSessionUserID(r), []string{"refund"}, hidden,
		d.Engine.TenderAttemptID(), strconv.FormatInt(amount, 10)), "refund")
	if elev.Outcome != elevated {
		hidden = append(hidden, elevationHiddenField{Name: "approval", Value: tok})
		w.Header().Set("HX-Retarget", "#shrinkage-hint")
		w.Header().Set("HX-Reswap", "innerHTML")
		locale := httpx.ResolveLocale(w, r)
		renderElevationPrompt(w, r, endpoint, "#shrinkage-hint",
			fmt.Sprintf(httpx.T(locale, "tender.card_by_hand.summary"), httpx.FormatMoneyDisplay(amount, locale)), hidden, elev)
		return false
	}
	in.ReturnAudit = &pos.ReturnAudit{Action: data.AuditCardByHand, ActorID: elev.ApproverID, BlockedActorID: otherActor(elev),
		Payload: map[string]any{"amount_minor": amount, "tip_minor": payments[0].TipAmount.Minor(), "currency": in.Currency, "confirmed_by": "manager"}}
	return true
}
