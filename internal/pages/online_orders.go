package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fleetlink"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
)

// Orders for pickup from the shop's website (ut-docs#1418, ADR-0285), paid at
// the counter. The order arrives as a guest_order directive of kind "pickup";
// this till checks and prices it, then a person accepts or refuses it. An
// accepted order is the same parked pay-at-counter order a kiosk or a table
// places (placeCounterOrder): payment, receipt and fiscal signing are the
// normal sale's. Nothing here is a sale.
//
// Three things must be on: the cloud's switch (entitlement.OnlineOrders), the
// shop's own setting below, and the shop must not be paused.

// websiteOrdersKey is the shop's own switch: "on", anything else is off.
const websiteOrdersKey = "delivery.online_orders"

// websitePauseKey pauses orders from the shop's website only, not the
// delivery platforms (review H1): "" = not paused, "open" = until resumed,
// else the RFC 3339 end.
const websitePauseKey = "delivery.online_orders_paused_until"

// websitePause reads the website-only pause: paused at now, and its end
// ("" = until resumed).
func websitePause(ctx context.Context, d *common.Deps, now time.Time) (paused bool, until string) {
	v, _, _ := d.Settings.Get(ctx, websitePauseKey)
	switch v {
	case "":
		return false, ""
	case "open":
		return true, ""
	}
	end, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return true, "" // unreadable: paused rather than open by mistake
	}
	return now.Before(end), v
}

// onlineOrdersLimitShown: how long after the cloud's last "limit reached"
// the board still says so (the cloud's window is 10 minutes).
const onlineOrdersLimitShown = 10 * time.Minute

const (
	// onlineOrderMargin is how long before the cloud gives an order up this
	// till does. Without it an order accepted in the last second could be one
	// the customer was just told is off.
	onlineOrderMargin = time.Minute
	// onlineOrderMaxWait bounds the wait whatever the cloud's expiry says.
	onlineOrderMaxWait = 9 * time.Minute
)

// onlineOrderRefusals are the reasons staff may give.
var onlineOrderRefusals = []string{cloudsync.GuestOrderBusy, cloudsync.GuestOrderSoldOut, cloudsync.GuestOrderClosing, cloudsync.GuestOrderOther}

// onlineOrderMu lets one decision run at a time: two taps on Accept must not
// place two orders.
var onlineOrderMu sync.Mutex

// onlineOrdersOffered: this is a main till whose cloud takes website orders.
func onlineOrdersOffered(ctx context.Context, d *common.Deps) bool {
	return deliveryMainTill(ctx, d) && entitlement.OnlineOrders(ctx, d.Settings)
}

func onlineOrdersEnabled(ctx context.Context, d *common.Deps) bool {
	v, _, _ := d.Settings.Get(ctx, websiteOrdersKey)
	return v == "on"
}

// remoteOnlineOrdersReport is the device report's online_orders. ok=false
// leaves it out: the cloud does not offer website orders here, or a read
// failed and it should keep what it has.
func remoteOnlineOrdersReport(ctx context.Context, d *common.Deps) (map[string]any, bool) {
	if !onlineOrdersOffered(ctx, d) {
		return nil, false
	}
	st, err := data.NewDeliveryAvailabilityRepo(d.Db).Service(ctx)
	if err != nil {
		logging.L().Warnf("cloudsync: online orders not reported this check-in: %v", err)
		return nil, false
	}
	now := deliveryUINow()
	if err := data.NewOnlineOrdersRepo(d.Db).Prune(ctx, now); err != nil {
		logging.L().Warnf("online orders: prune: %v", err)
	}
	_, offset := now.Local().Zone()
	rep := map[string]any{"enabled": onlineOrdersEnabled(ctx, d), "paused": st.PausedAt(now),
		"prep_minutes": onlineOrderPrepMinutes(st), "utc_offset_min": offset / 60}
	if st.PausedAt(now) && st.Until != "" {
		rep["paused_until"] = st.Until
	} else if web, until := websitePause(ctx, d, now); web && !st.PausedAt(now) {
		rep["paused"] = true
		if until != "" {
			rep["paused_until"] = until
		}
	}
	return rep, true
}

func onlineOrderPrepMinutes(st data.ServiceState) int64 {
	if st.PrepMinutes > 0 {
		return st.PrepMinutes
	}
	return deliveryFallbackPrepMinutes
}

// cloudPickupOrder checks a pickup order and puts it in front of staff. What
// cannot be made, or costs more than the customer agreed to, is refused at
// once. An error leaves the directive pending.
func cloudPickupOrder(ctx context.Context, d *common.Deps, o cloudsync.GuestOrder) (cloudsync.GuestOrderOutcome, error) {
	repo := data.NewOnlineOrdersRepo(d.Db)
	now := deliveryUINow()
	if _, err := repo.Waiting(ctx, now); err != nil { // closes what is overdue
		return cloudsync.GuestOrderOutcome{}, err
	}
	if prior, ok, err := repo.Get(ctx, o.ID); err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	} else if ok {
		if prior.Refusal != "" {
			return refuseGuestOrder(prior.Refusal), nil
		}
		return cloudsync.GuestOrderOutcome{Waiting: true}, nil
	}

	st, err := data.NewDeliveryAvailabilityRepo(d.Db).Service(ctx)
	if err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	}
	if web, _ := websitePause(ctx, d, now); !onlineOrdersOffered(ctx, d) || !onlineOrdersEnabled(ctx, d) || st.PausedAt(now) || web {
		return refuseGuestOrder(cloudsync.GuestOrderPaused), nil
	}
	expires := o.ExpiresAt.Add(-onlineOrderMargin)
	if latest := now.Add(onlineOrderMaxWait); expires.After(latest) {
		expires = latest
	}
	if !now.Before(expires) {
		return refuseGuestOrder(cloudsync.GuestOrderOther), nil
	}
	snap, refusal, err := pickupBasket(ctx, d, o.Lines, o.QuotedMinor, now)
	if err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	}
	if refusal != "" {
		return refuseGuestOrder(refusal), nil
	}
	lines, err := json.Marshal(o.Lines)
	if err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	}
	ticket, _ := counterOrderTicketFromSnapshot(&snap)
	preview, err := json.Marshal(ticket)
	if err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	}
	if err := repo.Add(ctx, data.OnlineOrder{ID: o.ID, DirectiveID: o.DirectiveID, LinesJSON: string(lines), PreviewJSON: string(preview),
		Locale: o.Locale, QuotedMinor: o.QuotedMinor, TotalMinor: snap.Total.Minor(), Currency: d.CurrentState().Currency,
		ExpiresAt: expires.UTC().Format(time.RFC3339)}, now); err != nil {
		return cloudsync.GuestOrderOutcome{}, err
	}
	return cloudsync.GuestOrderOutcome{Waiting: true}, nil
}

// pickupBasket prices a pickup order as takeaway. On top of the checks every
// order from outside gets, a website order may hold nothing that is sold out
// or needs an age check, and may not cost more than quoted.
func pickupBasket(ctx context.Context, d *common.Deps, lines []cloudsync.GuestOrderLine, quoted int64, now time.Time) (pos.BasketSnapshot, string, error) {
	soldOut, err := data.NewDeliveryAvailabilityRepo(d.Db).Snapshot(ctx, now)
	if err != nil {
		return pos.BasketSnapshot{}, "", err
	}
	off := map[string]bool{}
	for _, u := range soldOut.Unavailable {
		off[u.ItemID] = true
	}
	catalog := data.NewCatalogRepo(d.Db)
	for _, l := range lines {
		item, found, err := catalog.GetItem(ctx, l.ItemID)
		if err != nil {
			return pos.BasketSnapshot{}, "", err
		}
		if !found || item.AgeRestricted || off[l.ItemID] {
			return pos.BasketSnapshot{}, cloudsync.GuestOrderItemUnavailable, nil
		}
	}
	eng, refusal, err := guestBasket(ctx, d, lines)
	if err != nil || refusal != "" {
		return pos.BasketSnapshot{}, refusal, err
	}
	eng.SetOrderType(pos.OrderTypeTakeaway)
	snap := eng.Snapshot()
	switch {
	case len(snap.Lines) == 0:
		return snap, cloudsync.GuestOrderItemUnavailable, nil
	case snap.Total.Minor() > quoted:
		return snap, cloudsync.GuestOrderPriceChanged, nil
	}
	return snap, "", nil
}

// acceptOnlineOrder places the order and records the answer for the cloud.
// errKey is the message for the person who tapped; "" is success.
func acceptOnlineOrder(ctx context.Context, d *common.Deps, id string, minutes int64, actorID string) (errKey string, err error) {
	onlineOrderMu.Lock()
	defer onlineOrderMu.Unlock()
	repo := data.NewOnlineOrdersRepo(d.Db)
	now := deliveryUINow()
	if _, err := repo.Waiting(ctx, now); err != nil {
		return "", err
	}
	o, ok, err := repo.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if !ok || o.State != data.OnlineOrderWaiting {
		return "online_orders.err.gone", nil
	}
	a := data.OnlineOrderAcceptance{Currency: o.Currency, ReadyAt: now.Add(time.Duration(minutes) * time.Minute).UTC().Format(time.RFC3339)}
	counterRepo := data.NewKioskCounterOrdersRepo(d.Db)
	// A till that died after placing the order: answer with that order.
	prior, placed, err := guestOrderAlreadyPlaced(ctx, d, counterRepo, id, o.Currency)
	if err != nil {
		return "", err
	}
	if placed {
		if prior.Refusal != "" {
			return "online_orders.err.gone", nil
		}
		row, _, err := counterRepo.FindByGuestOrderID(ctx, id)
		if err != nil {
			return "", err
		}
		a.CounterOrderID, a.DisplayNo, a.TotalMinor = row.ID, prior.DisplayNo, prior.TotalMinor
		if held, found, err := data.NewHeldSalesRepo(d.Db).Get(ctx, row.ID); err != nil {
			return "", err
		} else if found {
			var snap pos.BasketSnapshot
			if json.Unmarshal([]byte(held.Payload), &snap) == nil {
				a.TrackingToken = snap.TrackingToken
			}
		}
	} else {
		var lines []cloudsync.GuestOrderLine
		if err := json.Unmarshal([]byte(o.LinesJSON), &lines); err != nil {
			return "", fmt.Errorf("online order %s: lines: %w", id, err)
		}
		guestOrderCurrencyMu.RLock()
		defer guestOrderCurrencyMu.RUnlock()
		snap, refusal, err := pickupBasket(ctx, d, lines, o.QuotedMinor, now)
		if err != nil {
			return "", err
		}
		switch refusal {
		case "":
		case cloudsync.GuestOrderPriceChanged:
			return "online_orders.err.price", nil
		default:
			return "online_orders.err.item", nil
		}
		snap.CustomerLocale = httpx.MatchLocale(o.Locale, httpx.AvailableLocales())
		p, err := placeCounterOrder(ctx, d, counterOrderRequest{Snap: snap, OrderType: pos.OrderTypeTakeaway, GuestOrderID: id, AsyncTicket: true, KitchenNow: true})
		if err != nil {
			return "", err
		}
		a.CounterOrderID, a.DisplayNo, a.TrackingToken, a.TotalMinor = p.Order.ID, p.Order.DisplayNo, p.Snap.TrackingToken, p.Snap.Total.Minor()
	}
	if done, err := repo.Accept(ctx, id, actorID, a, now); err != nil {
		return "", err
	} else if !done {
		return "online_orders.err.gone", nil
	}
	logging.L().Infof("online order %s accepted as %s", id, a.DisplayNo)
	d.NudgeLink(fleetlink.ScopeHeldSales) // open orders on every till, and the customer's page
	kickCloudSync(d)
	return "", nil
}

func refuseOnlineOrder(ctx context.Context, d *common.Deps, id, reason, actorID string) (errKey string, err error) {
	onlineOrderMu.Lock()
	defer onlineOrderMu.Unlock()
	done, err := data.NewOnlineOrdersRepo(d.Db).Refuse(ctx, id, reason, actorID, deliveryUINow())
	if err != nil {
		return "", err
	}
	if !done {
		return "online_orders.err.gone", nil
	}
	kickCloudSync(d)
	return "", nil
}

// kickCloudSync asks for a check-in now: it carries the answers and the
// shop's state to the cloud.
func kickCloudSync(d *common.Deps) {
	select {
	case d.CloudSyncNow <- struct{}{}:
	default:
	}
}

// carryOnlineOrderStage gives a sale just paid for a website order the status
// the kitchen had reached: a ready order is handed over with the payment, one
// still being made stays visible as preparing. Best effort after the commit;
// it never fails the tender.
func carryOnlineOrderStage(ctx context.Context, d *common.Deps, heldID, receiptNo, actorID string) {
	if strings.TrimSpace(heldID) == "" {
		return
	}
	stage, err := data.NewOnlineOrdersRepo(d.Db).StageOfCounterOrder(ctx, heldID)
	if err == nil && stage != "" {
		next := pos.OrderStatusPreparing
		if stage == data.OnlineOrderReady {
			next = pos.OrderStatusCollected
		}
		_, _, err = data.NewPOSRepo(d.Db).ApplyOrderStatus(ctx, receiptNo, next, actorID, time.Now().UTC().Format(time.RFC3339),
			func(current string) bool { return pos.OrderStatusAllowed(current, next) })
	}
	if err != nil {
		logging.L().Warnf("online order: status of sale %s not set: %v", receiptNo, err)
	}
}

// claimPurposeCancel marks a held-order claim made to cancel it (ut-docs#8787,
// round 3 F3), as against a resume.
const claimPurposeCancel = "cancel"

type claimPurposeKey struct{}

func withClaimPurpose(ctx context.Context, purpose string) context.Context {
	return context.WithValue(ctx, claimPurposeKey{}, purpose)
}

func claimPurposeOf(ctx context.Context) string {
	p, _ := ctx.Value(claimPurposeKey{}).(string)
	return p
}

// markWebsiteOrderCancelled records that the parked order heldID was
// cancelled, when it came from the website, and has the customer told at
// once (a check-in now). Not one: nothing happens.
func markWebsiteOrderCancelled(ctx context.Context, d *common.Deps, heldID string) {
	n, err := data.NewOnlineOrdersRepo(d.Db).MarkCancelled(ctx, heldID, time.Now())
	if err != nil {
		logging.L().Errorf("cancel held order %s: mark the website order: %v", heldID, err)
		return
	}
	if n > 0 {
		kickCloudSync(d)
	}
}
