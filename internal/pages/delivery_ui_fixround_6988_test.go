package pages

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#6988 fix round (Tester D3, Reviewer till minors).

// D3: the card, the ended list, the kitchen row and the strip name the
// platform the order came from (the contract's origin_channel, as the
// kitchen ticket does), never the raw plugin key when that is known.
func TestDeliveryUI_ShowsThePlatformNotThePluginKey(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	st, err := data.NewPOSRepo(e.d.Db).CreateKitchenStation(context.Background(), "Grill", "display", "")
	if err != nil {
		t.Fatal(err)
	}
	const key = "com.universaltill.channel-demo"
	nw := e.deliveryOrder("n1", "new", func(in *data.ChannelOrderInput) { in.Delivery.OriginChannel = "deliveroo" })
	acc := e.deliveryOrder("a1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.OriginChannel = "ubereats" })
	bare := e.deliveryOrder("b1", "accepted", nil) // no origin_channel: the plugin key is the fallback

	board := e.get("/ui/delivery/board", manager).Body.String()
	if c := cardHTML(board, nw); !strings.Contains(c, "deliveroo") || strings.Contains(c, key) {
		t.Errorf("new card platform: %s", c)
	}
	if c := cardHTML(board, acc); !strings.Contains(c, "ubereats") || strings.Contains(c, key) {
		t.Errorf("accepted card platform: %s", c)
	}
	if c := cardHTML(board, bare); !strings.Contains(c, key) {
		t.Errorf("fallback to the plugin key missing: %s", c)
	}
	strip := e.get("/ui/delivery/strip", cashier).Body.String()
	if !strings.Contains(strip, "deliveroo") || strings.Contains(strip, key) {
		t.Errorf("strip platform: %s", strip)
	}
	kds := e.get("/ui/kitchen-display/"+st, manager).Body.String()
	i := strings.Index(kds, `id="delivery-row-`+acc+`"`)
	if i < 0 {
		t.Fatalf("kitchen row missing: %s", kds)
	}
	row := kds[i:]
	row = row[:strings.Index(row, "</tr>")]
	if !strings.Contains(row, "ubereats") || strings.Contains(row, key) {
		t.Errorf("kitchen row platform: %s", row)
	}
}

// Reviewer minor: a kitchen display offers no Preparing/Ready on an accepted
// order whose write-back is still pending or failed, the same rule as the
// kitchen ticket (it prints only once the platform confirmed).
func TestDeliveryKDS_NoButtonsUntilTheAcceptIsConfirmed(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	st, err := data.NewPOSRepo(e.d.Db).CreateKitchenStation(context.Background(), "Grill", "display", "")
	if err != nil {
		t.Fatal(err)
	}
	pend := e.deliveryOrder("p1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackPending })
	failed := e.deliveryOrder("f1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackFailed })
	ok := e.deliveryOrder("c1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackConfirmed })
	body := e.get("/ui/kitchen-display/"+st, manager).Body.String()
	rowOf := func(id string) string {
		i := strings.Index(body, `id="delivery-row-`+id+`"`)
		if i < 0 {
			t.Fatalf("row %s missing", id)
		}
		r := body[i:]
		return r[:strings.Index(r, "</tr>")]
	}
	for _, id := range []string{pend, failed} {
		if r := rowOf(id); strings.Contains(r, `data-delivery-action="preparing"`) || strings.Contains(r, `data-delivery-action="ready"`) {
			t.Errorf("unconfirmed accept offers kitchen buttons: %s", r)
		}
	}
	if r := rowOf(ok); !strings.Contains(r, `data-delivery-action="preparing"`) {
		t.Errorf("confirmed accept lost its buttons: %s", r)
	}
}

// Reviewer minor: the reprint route itself refuses an order that is not
// accepted, preparing or ready (the UI hiding the button is not the gate).
func TestDeliveryUIReprint_RefusesOrdersNotInTheKitchen(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	prn := printerFile(t, "k.prn")
	if err := e.d.Settings.Set(context.Background(), keyPrinterKitchen, prn); err != nil {
		t.Fatal(err)
	}
	nw := e.deliveryOrder("n1", "new", nil)
	done := e.deliveryOrder("d1", "collected", nil)
	exp := e.deliveryOrder("x1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.ExpiredByPlatform = true })
	for _, id := range []string{nw, done, exp} {
		rec := e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/reprint", cashier, nil, htmx)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "This order already moved on.") {
			t.Errorf("reprint of %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	rec, _ := e.api(http.MethodPost, "/api/delivery/orders/"+nw+"/reprint", "", cashier)
	if rec.Code != http.StatusConflict {
		t.Errorf("JSON reprint of a new order: %d %s", rec.Code, rec.Body.String())
	}
}
