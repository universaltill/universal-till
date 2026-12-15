package pages

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/deliverytimer"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// The delivery kitchen ticket (ADR-0215 Decision 3 and amendment 2026-11-30
// item 5, ut-docs#6988 T2, #6991). The ticket prints when the order is
// accepted and, where the connection pushes order status, once the platform
// confirmed the accept (delivery.writeback = confirmed); an auto-accepted
// order takes the same path. A scheduled order prints at its start, on the
// till's own clock (works offline). Each order prints once (claimed in the
// database first, so a restart or a second tick never prints it again). A
// print failure never blocks the order: it is flagged on the order, raised as
// a Problem (by order number, never the note) and the order can be reprinted.
// Only the main till prints: delivery orders are recorded there (ADR-0086).

// deliveryTicketInterval is how often the offline timer looks for due tickets
// (scheduled starts); an applied order nudges it at once.
const deliveryTicketInterval = 30 * time.Second

// StartDeliveryTickets starts the ticket timer and stores it on Deps so the
// channel-order hook can nudge it. Joined by app.Run's drain.
func StartDeliveryTickets(ctx context.Context, d *common.Deps, wg *sync.WaitGroup) {
	r := deliverytimer.New(deliveryTicketInterval, deliverytimer.SystemClock{}, func(ctx context.Context, now time.Time) {
		printDueDeliveryTickets(ctx, d, now)
	})
	d.DeliveryTickets = r
	wg.Add(1)
	go func() {
		defer logging.RecoverAndLog("pages.deliveryTickets")
		defer wg.Done()
		r.Run(ctx)
	}()
}

// printDueDeliveryTickets prints every delivery ticket due at now, once.
func printDueDeliveryTickets(ctx context.Context, d *common.Deps, now time.Time) {
	if !deliveryMainTill(ctx, d) {
		return
	}
	// A note past its deadline is never printed (legal review R3a).
	if _, err := data.EraseExpiredDeliveryNotesNow(ctx, d.Db); err != nil {
		logging.L().Warnf("delivery tickets: note erasure failed: %v", err)
	}
	orders := data.NewChannelOrdersRepo(d.Db)
	due, err := orders.DueDeliveryTickets(ctx, now)
	if err != nil {
		logging.L().Warnf("delivery tickets: %v", err)
		return
	}
	for _, o := range due {
		won, err := orders.ClaimDeliveryTicket(ctx, o.ID, now)
		if err != nil || !won {
			continue
		}
		enabled, eerr := kitchenPrintingEnabledChecked(ctx, d)
		if eerr == nil && !enabled {
			continue // no kitchen printer anywhere: nothing to print, not a failure
		}
		ok := false
		if eerr == nil {
			ok = sendDeliveryTicket(ctx, d, o)
		}
		recordDeliveryTicketResult(ctx, d, o, ok, now)
	}
}

// errDeliveryNotInKitchen: a reprint of an order not accepted, preparing or
// ready (or expired by the platform).
var errDeliveryNotInKitchen = errors.New("delivery order is not in the kitchen")

// reprintDeliveryTicket prints an order's ticket again on staff request
// (main till only, any role: kitchen work). It reports whether every target
// printed and updates the order's failure flag either way.
func reprintDeliveryTicket(ctx context.Context, d *common.Deps, id, actorID string) (bool, error) {
	if _, err := data.EraseExpiredDeliveryNotesNow(ctx, d.Db); err != nil {
		logging.L().Warnf("delivery tickets: note erasure failed: %v", err)
	}
	o, found, err := data.NewChannelOrdersRepo(d.Db).Get(ctx, id)
	if err != nil {
		return false, err
	}
	if !found || o.Kind != data.ChannelKindDelivery {
		return false, data.ErrChannelOrderNotFound
	}
	// The route is the gate, not the hidden button (ut-docs#6988 review): only
	// an order in the kitchen (accepted, preparing, ready) and not ended by
	// the platform has a ticket to reprint.
	switch o.Status {
	case "accepted", "preparing", "ready":
	default:
		return false, errDeliveryNotInKitchen
	}
	if o.ExpiredByPlatform {
		return false, errDeliveryNotInKitchen
	}
	ok := sendDeliveryTicket(ctx, d, o)
	recordDeliveryTicketResult(ctx, d, o, ok, time.Now())
	_ = data.NewPOSRepo(d.Db).InsertAudit(ctx, nil, actorID, "channel_order", o.ID, "delivery_ticket_reprinted",
		map[string]any{"ok": ok}, time.Now().UTC().Format(time.RFC3339), "")
	return ok, nil
}

func recordDeliveryTicketResult(ctx context.Context, d *common.Deps, o data.ChannelOrder, ok bool, now time.Time) {
	orders := data.NewChannelOrdersRepo(d.Db)
	at := ""
	if !ok {
		at = now.UTC().Format(time.RFC3339)
		// Problem: order number and plugin only, never the note or a line.
		logging.L().Warnf("delivery order %s (%s): the kitchen ticket did not print; the order is not affected, reprint it from the order", o.OrderNumber, o.PluginKey)
	}
	if err := orders.SetDeliveryTicketFailed(ctx, o.ID, at); err != nil {
		logging.L().Warnf("delivery order %s: ticket state not saved: %v", o.OrderNumber, err)
	}
}

// sendDeliveryTicket renders the order's ticket per kitchen station (the same
// routing as a sale's) and sends every target; true when all printed.
func sendDeliveryTicket(ctx context.Context, d *common.Deps, o data.ChannelOrder) bool {
	targets, err := buildDeliveryKitchenTargets(ctx, d, o)
	if err != nil || len(targets) == 0 {
		return false
	}
	ok := true
	for _, target := range targets {
		sendCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		if sendKitchenTicket(sendCtx, target) != nil {
			ok = false
		}
		cancel()
	}
	return ok
}

// buildDeliveryKitchenTargets is buildKitchenTargets for a delivery order:
// lines route by their matched item; unmatched lines go to the default bucket.
func buildDeliveryKitchenTargets(ctx context.Context, d *common.Deps, o data.ChannelOrder) ([]kitchenTarget, error) {
	cfg, err := printerConfigChecked(ctx, d)
	if err != nil {
		return nil, err
	}
	locale := httpx.DefaultLocale()
	ids := make([]string, 0, len(o.Lines))
	for _, l := range o.Lines {
		if l.ItemID != "" {
			ids = append(ids, l.ItemID)
		}
	}
	routes, err := data.NewPOSRepo(d.Db).ResolveKitchenStations(ctx, ids)
	if err != nil {
		return nil, err
	}
	groups, defaultLines := routeKitchenLines(o.Lines, func(l data.ChannelOrderLine) string { return l.ItemID }, routes, "")
	var targets []kitchenTarget
	for _, g := range groups {
		t := kitchenTarget{station: g.station.Name, address: g.station.PrinterAddress}
		t.rendered = print.RenderKitchenTicket(deliveryKitchenTicket(o, g.lines, g.station.Name, cfg.Charset, locale))
		targets = append(targets, t)
	}
	if len(defaultLines) > 0 {
		header := kitchenTicketText(locale, cfg.Charset, "kitchen.ticket.station_default")
		t := kitchenTarget{station: kitchenStation, isDefault: true, address: cfg.KitchenAddress}
		t.rendered = print.RenderKitchenTicket(deliveryKitchenTicket(o, defaultLines, header, cfg.Charset, locale))
		targets = append(targets, t)
	}
	return targets, nil
}

// deliveryPlatformName is what the till shows as an order's platform: the
// contract's origin_channel slug ("deliveroo"), else the aggregator slug
// ("deliverect"), else the translated generic label. Never the plugin key:
// channel plugins run in the cloud, so the till has no display name for them
// and a raw id ("com.vendor.channel-x") is noise to a cook (ut-docs#7486 D2).
// The ticket, the board, the kitchen rows and the strip all use it.
func deliveryPlatformName(locale, originChannel, aggregator string) string {
	return deliveryPlatformLabel(originChannel, aggregator, httpx.T(locale, "delivery.platform.unknown"))
}

// deliveryPlatformLabel is the shared core: first non-blank of origin,
// aggregator, unknown.
func deliveryPlatformLabel(originChannel, aggregator, unknown string) string {
	if v := strings.TrimSpace(originChannel); v != "" {
		return v
	}
	if v := strings.TrimSpace(aggregator); v != "" {
		return v
	}
	return unknown
}

// deliveryKitchenTicket maps a stored order (a subset of its lines) onto the
// pure print builder with translated labels.
func deliveryKitchenTicket(o data.ChannelOrder, lines []data.ChannelOrderLine, station, charset, locale string) print.KitchenTicket {
	when := o.PlacedAt
	if o.ScheduledStartAt != "" {
		when = o.ScheduledStartAt
	}
	if t, err := time.Parse(time.RFC3339, when); err == nil {
		when = t.Local().Format("2006-01-02 15:04")
	}
	in := print.ChannelTicketOrder{Service: o.Service, Platform: deliveryPlatformLabel(o.OriginChannel, o.Aggregator, kitchenTicketText(locale, charset, "delivery.platform.unknown")), Aggregator: o.Aggregator,
		OrderNo: o.OrderNumber, Time: when, Note: o.Note}
	for _, l := range lines {
		tl := print.ChannelTicketLine{Qty: l.Qty, Name: l.Name, Note: l.Note}
		for _, m := range l.Modifiers {
			tl.Modifiers = append(tl.Modifiers, print.ChannelTicketModifier{Qty: m.Qty, Name: m.Name})
		}
		in.Lines = append(in.Lines, tl)
	}
	via := ""
	if o.Aggregator != "" {
		via = fmt.Sprintf(kitchenTicketText(locale, charset, "delivery.ticket.via"), o.Aggregator)
	}
	labels := print.ChannelTicketLabels{
		Order:      kitchenTicketText(locale, charset, "kitchen.ticket.order_label"),
		Delivery:   kitchenTicketText(locale, charset, "delivery.ticket.header_delivery"),
		Collection: kitchenTicketText(locale, charset, "delivery.ticket.header_collection"),
		Via:        strings.TrimSpace(via),
		NoteBox:    kitchenTicketText(locale, charset, "delivery.ticket.note_box"),
	}
	return print.KitchenTicketFromChannelOrder(station, in, labels, charset)
}
