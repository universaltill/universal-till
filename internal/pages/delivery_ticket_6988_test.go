package pages

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/print"
)

// ut-docs#6988 T2 (#6991): the delivery kitchen ticket prints when the order
// is accepted (and, with write-back, confirmed), at a scheduled order's start
// on the till's own clock, once; a print failure never blocks the order.

func deliveryTicketOrder(ext, status string) data.ChannelOrderInput {
	return data.ChannelOrderInput{
		DirectiveID: "dir-" + ext + "-" + status, ConnectionID: "0b3b9c34-5c1e-4a3e-8f55-3f7f3a9a7c02", PluginKey: "channel-demo",
		ExternalOrderID: ext, Revision: 1, OrderNumber: "#" + ext, PlacedAt: "2026-01-01T10:00:00Z", Currency: "GBP",
		Status: status, LocationID: "loc_main", ActorID: "system", Total: money.FromMinor(1500),
		Note:     "No nuts please",
		Delivery: &data.ChannelDeliveryInput{Service: "delivery", OriginChannel: "deliveroo", Aggregator: "deliverect"},
		Lines: []data.ChannelOrderLineInput{{LineID: "l1", CloudItemID: "itm-steak", SKU: "STEAK", Name: "Steak", Qty: 2,
			UnitPrice: money.FromMinor(750), Note: "rare", Modifiers: []data.ChannelLineModifier{{ExternalID: "m", Name: "Pepper sauce", Qty: 1}}}},
		UnmappedPolicy: data.DeliveryUnmappedPlaceholder,
	}
}

func applyDeliveryTicketOrder(t *testing.T, db *data.ChannelOrdersRepo, in data.ChannelOrderInput) string {
	t.Helper()
	res, err := db.Apply(context.Background(), in)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return res.OrderID
}

func TestPrintDueDeliveryTickets_AcceptedPrintsOnceWithNoPrices(t *testing.T) {
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	prn := printerFile(t, "kitchen.prn")
	if err := dp.Settings.Set(ctx, keyPrinterKitchen, prn); err != nil {
		t.Fatal(err)
	}
	orders := data.NewChannelOrdersRepo(dbase.DB)
	id := applyDeliveryTicketOrder(t, orders, deliveryTicketOrder("t-acc", "accepted"))
	applyDeliveryTicketOrder(t, orders, deliveryTicketOrder("t-new", "new"))

	now := time.Now()
	printDueDeliveryTickets(ctx, dp, now)
	got, _ := os.ReadFile(prn)
	for _, want := range []string{"#t-acc", "DELIVERY", "DELIVEROO via deliverect", "2 x Steak", "- Pepper sauce", "No nuts please", "| rare"} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("ticket lacks %q:\n%s", want, got)
		}
	}
	if bytes.Contains(got, []byte("#t-new")) {
		t.Error("an order not yet accepted printed")
	}
	if bytes.Contains(got, []byte("7.50")) || bytes.Contains(got, []byte("15.00")) {
		t.Error("a price reached the kitchen ticket")
	}
	// A second tick (or a restart) prints nothing more.
	printDueDeliveryTickets(ctx, dp, now.Add(time.Minute))
	again, _ := os.ReadFile(prn)
	if !bytes.Equal(got, again) {
		t.Fatal("the ticket printed twice")
	}
	o, _, _ := orders.Get(ctx, id)
	if o.TicketPrintedAt == "" || o.TicketPrintFailedAt != "" {
		t.Fatalf("ticket state %q %q", o.TicketPrintedAt, o.TicketPrintFailedAt)
	}
}

func TestPrintDueDeliveryTickets_WritebackRules(t *testing.T) {
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	prn := printerFile(t, "kitchen.prn")
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, prn)
	orders := data.NewChannelOrdersRepo(dbase.DB)
	pend := deliveryTicketOrder("t-pend", "accepted")
	pend.Delivery.Writeback = data.DeliveryWritebackPending
	applyDeliveryTicketOrder(t, orders, pend)
	fail := deliveryTicketOrder("t-fail", "accepted")
	fail.Delivery.Writeback = data.DeliveryWritebackFailed
	applyDeliveryTicketOrder(t, orders, fail)
	printDueDeliveryTickets(ctx, dp, time.Now())
	if got, _ := os.ReadFile(prn); len(got) != 0 {
		t.Fatalf("printed before the platform confirmed / after it failed:\n%s", got)
	}
	// The cloud's next revision says the platform confirmed: it prints now
	// (an auto-accepted order takes the same path).
	pend.Revision, pend.DirectiveID, pend.Delivery.Writeback = 2, "dir-t-pend-2", data.DeliveryWritebackConfirmed
	applyDeliveryTicketOrder(t, orders, pend)
	printDueDeliveryTickets(ctx, dp, time.Now())
	got, _ := os.ReadFile(prn)
	if !bytes.Contains(got, []byte("#t-pend")) || bytes.Contains(got, []byte("#t-fail")) {
		t.Fatalf("confirmed=%v failed=%v", bytes.Contains(got, []byte("#t-pend")), bytes.Contains(got, []byte("#t-fail")))
	}
}

func TestPrintDueDeliveryTickets_ScheduledPrintsAtStartOffline(t *testing.T) {
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	prn := printerFile(t, "kitchen.prn")
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, prn)
	orders := data.NewChannelOrdersRepo(dbase.DB)
	start := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	in := deliveryTicketOrder("t-sched", "accepted")
	in.Delivery.ScheduledStartAt = start.Format(time.RFC3339)
	applyDeliveryTicketOrder(t, orders, in)
	printDueDeliveryTickets(ctx, dp, start.Add(-time.Second)) // fake clock: no network, no sleep
	if got, _ := os.ReadFile(prn); len(got) != 0 {
		t.Fatal("a scheduled order printed before its start")
	}
	printDueDeliveryTickets(ctx, dp, start)
	if got, _ := os.ReadFile(prn); !bytes.Contains(got, []byte("#t-sched")) {
		t.Fatal("a scheduled order did not print at its start")
	}
}

func TestPrintDueDeliveryTickets_FailureFlagsAndReprintClears(t *testing.T) {
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	bad := filepath.Join(t.TempDir(), "no-such-dir", "kitchen.prn")
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, bad)
	orders := data.NewChannelOrdersRepo(dbase.DB)
	id := applyDeliveryTicketOrder(t, orders, deliveryTicketOrder("t-pf", "accepted"))
	printDueDeliveryTickets(ctx, dp, time.Now())
	o, _, _ := orders.Get(ctx, id)
	if o.Status != "accepted" || o.TicketPrintFailedAt == "" {
		t.Fatalf("after a failed print: status %q failed_at %q", o.Status, o.TicketPrintFailedAt)
	}
	good := printerFile(t, "kitchen.prn")
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, good)
	ok, err := reprintDeliveryTicket(ctx, dp, id, "staff-1")
	if err != nil || !ok {
		t.Fatalf("reprint: %v %v", ok, err)
	}
	if got, _ := os.ReadFile(good); !bytes.Contains(got, []byte("#t-pf")) {
		t.Fatal("reprint did not print")
	}
	if o, _, _ = orders.Get(ctx, id); o.TicketPrintFailedAt != "" {
		t.Fatal("a good reprint did not clear the failure")
	}
}

// The note never reaches a log line, whatever happens to the print.
func TestPrintDueDeliveryTickets_NoNoteInLogs(t *testing.T) {
	buf := captureLog(t)
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, filepath.Join(t.TempDir(), "missing", "k.prn"))
	orders := data.NewChannelOrdersRepo(dbase.DB)
	applyDeliveryTicketOrder(t, orders, deliveryTicketOrder("t-log", "accepted"))
	printDueDeliveryTickets(ctx, dp, time.Now())
	if s := buf.String(); strings.Contains(s, "No nuts") || strings.Contains(s, "rare") {
		t.Fatalf("note text in the log:\n%s", s)
	} else if !strings.Contains(s, "#t-log") {
		t.Fatalf("the failure was not reported (Problem) by order number:\n%s", s)
	}
}

// A satellite till never prints delivery tickets (orders reach the main till).
func TestPrintDueDeliveryTickets_SatelliteNeverPrints(t *testing.T) {
	dp, dbase := kitchenRoutingDeps(t)
	ctx := context.Background()
	prn := printerFile(t, "kitchen.prn")
	_ = dp.Settings.Set(ctx, keyPrinterKitchen, prn)
	_ = dp.Settings.Set(ctx, "sync.primary_url", "https://192.0.2.1:8443")
	applyDeliveryTicketOrder(t, data.NewChannelOrdersRepo(dbase.DB), deliveryTicketOrder("t-sat", "accepted"))
	printDueDeliveryTickets(ctx, dp, time.Now())
	if got, _ := os.ReadFile(prn); len(got) != 0 {
		t.Fatal("a satellite printed a delivery ticket")
	}
}

// ut-docs#7486 D2: no origin_channel, no aggregator: the ticket prints the
// generic label, never the raw plugin key; aggregator only: it names the
// platform once, with no "via" repeat.
func TestDeliveryTicket_NoPlatformPrintsTheGenericLabelNotTheKey(t *testing.T) {
	mk := func(aggregator string) string {
		o := data.ChannelOrder{PluginKey: "com.universaltill.channel-demo", OrderNumber: "#7", Service: "delivery", Aggregator: aggregator, PlacedAt: "2026-01-01T10:00:00Z"}
		kt := deliveryKitchenTicket(o, []data.ChannelOrderLine{{Qty: 1, Name: "Steak"}}, "Grill", "", "en")
		return string(print.RenderKitchenTicket(kt))
	}
	got := mk("")
	if !strings.Contains(got, "DELIVERY PLATFORM") || strings.Contains(strings.ToLower(got), "com.universaltill") {
		t.Errorf("bare ticket:\n%s", got)
	}
	got = mk("deliverect")
	if strings.Count(strings.ToUpper(got), "DELIVERECT") != 1 || strings.Contains(got, "via deliverect") || strings.Contains(strings.ToLower(got), "com.universaltill") {
		t.Errorf("aggregator-only ticket:\n%s", got)
	}
}
