package pages

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#6988: T3's board reads T2's stored contract state (no test
// override of deliveryContractStateOf here) and offers the kitchen ticket
// reprint on the card.

func TestDeliveryBoard_ContractStateFromStoredColumns(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	pend := e.deliveryOrder("p1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackPending })
	failed := e.deliveryOrder("f1", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackFailed })
	exp := e.deliveryOrder("x1", "new", func(in *data.ChannelOrderInput) { in.Delivery.ExpiredByPlatform = true })
	red := e.deliveryOrder("r1", "accepted", func(in *data.ChannelOrderInput) { in.Redacted = true })

	body := e.get("/ui/delivery/board", manager).Body.String()
	if c := cardHTML(body, pend); !strings.Contains(c, `data-testid="delivery-sending"`) {
		t.Errorf("stored writeback=pending not rendered as Sending: %s", c)
	}
	if c := cardHTML(body, failed); !strings.Contains(c, "Needs attention: the platform did not confirm this order.") {
		t.Errorf("stored writeback=failed not rendered: %s", c)
	}
	if strings.Contains(columnHTML(body, "new"), exp) {
		t.Fatal("a stored expired_by_platform order is still in New")
	}
	ended := body[strings.Index(body, "delivery-ended-list"):]
	if !strings.Contains(ended, exp) || !strings.Contains(ended, "Expired: handled by the platform") {
		t.Fatalf("expired by platform not in Ended: %s", ended)
	}
	o, _, err := data.NewChannelOrdersRepo(e.d.Db).Get(context.Background(), red)
	if err != nil {
		t.Fatal(err)
	}
	if cs := deliveryContractStateOf(o); !cs.Redacted || cs.Writeback != "" || cs.ExpiredByPlatform {
		t.Fatalf("redacted order state = %+v", cs)
	}
}

func TestDeliveryUIReprint_CardButtonAndRoute(t *testing.T) {
	e := newDeliveryUITestEnv(t)
	id := e.deliveryOrder("k1", "accepted", nil)
	newID := e.deliveryOrder("k2", "new", nil)

	// Kitchen printing off: no Reprint button anywhere.
	body := e.get("/ui/delivery/board", manager).Body.String()
	if strings.Contains(body, `data-delivery-action="reprint"`) {
		t.Fatal("reprint offered with kitchen printing off")
	}

	prn := printerFile(t, "k.prn")
	if err := e.d.Settings.Set(context.Background(), keyPrinterKitchen, prn); err != nil {
		t.Fatal(err)
	}
	if err := data.NewChannelOrdersRepo(e.d.Db).SetDeliveryTicketFailed(context.Background(), id, "2031-12-01T12:00:00Z"); err != nil {
		t.Fatal(err)
	}
	body = e.get("/ui/delivery/board", cashier).Body.String()
	c := cardHTML(body, id)
	if !strings.Contains(c, "Kitchen ticket not printed") || !strings.Contains(c, `hx-post="/ui/delivery/orders/`+id+`/reprint"`) ||
		!strings.Contains(c, "Reprint kitchen ticket") {
		t.Fatalf("failed ticket card: %s", c)
	}
	if strings.Contains(cardHTML(body, newID), `data-delivery-action="reprint"`) {
		t.Fatal("a new (unaccepted) order offers a reprint")
	}

	rec := e.do(http.MethodPost, "/ui/delivery/orders/"+id+"/reprint", cashier, nil, htmx)
	if rec.Code != 200 || rec.Header().Get("HX-Trigger") != "delivery-changed" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("reprint: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
	if got, _ := os.ReadFile(prn); !strings.Contains(string(got), "#k1") {
		t.Fatal("nothing printed")
	}
	o, _, _ := data.NewChannelOrdersRepo(e.d.Db).Get(context.Background(), id)
	if o.TicketPrintFailedAt != "" {
		t.Fatalf("failure flag not cleared: %q", o.TicketPrintFailedAt)
	}
	if c := cardHTML(e.get("/ui/delivery/board", cashier).Body.String(), id); strings.Contains(c, "Kitchen ticket not printed") ||
		!strings.Contains(c, `data-delivery-action="reprint"`) {
		t.Fatalf("after reprint: %s", c)
	}

	if rec := e.do(http.MethodPost, "/ui/delivery/orders/nope/reprint", cashier, nil, htmx); rec.Code != http.StatusNotFound ||
		!strings.Contains(rec.Body.String(), `role="alert"`) {
		t.Fatalf("unknown order: %d %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "/ui/delivery/orders/"+id+"/reprint", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, auth.WithUser(req, cashier))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-site reprint: %d", rr.Code)
	}
}
