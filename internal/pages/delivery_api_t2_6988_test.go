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

// ut-docs#6988 T2: the delivery API carries the write-back and ticket state,
// an order the platform expired offers no step, and the ticket reprints.

func TestDeliveryAPI_T2StateAndExpiredOffersNoAction(t *testing.T) {
	e := newDeliveryEnv(t)
	e.deliveryOrder("wb", "accepted", func(in *data.ChannelOrderInput) { in.Delivery.Writeback = data.DeliveryWritebackPending })
	e.deliveryOrder("ex", "new", func(in *data.ChannelOrderInput) { in.Delivery.ExpiredByPlatform = true })
	_, out := e.api("GET", "/api/delivery/orders", "", cashier)
	seen := 0
	for _, o := range out["data"].(map[string]any)["orders"].([]any) {
		m := o.(map[string]any)
		switch m["order_number"] {
		case "#wb":
			seen++
			if m["writeback"] != "pending" || m["ticket_printed"] != false {
				t.Errorf("pending order view = %v", m)
			}
		case "#ex":
			seen++
			if m["expired_by_platform"] != true || len(m["allowed_actions"].([]any)) != 0 {
				t.Errorf("expired order view = %v", m)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("orders seen = %d: %v", seen, out)
	}
}

func TestDeliveryAPI_ReprintPrintsForAnyRoleOnTheMainTill(t *testing.T) {
	e := newDeliveryEnv(t)
	id := e.deliveryOrder("rp", "accepted", nil)
	prn := printerFile(t, "k.prn")
	if err := e.d.Settings.Set(context.Background(), keyPrinterKitchen, prn); err != nil {
		t.Fatal(err)
	}
	rec, out := e.api("POST", "/api/delivery/orders/"+id+"/reprint", "", cashier)
	if rec.Code != 200 || out["error"] != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got, _ := os.ReadFile(prn); !strings.Contains(string(got), "#rp") {
		t.Fatal("nothing printed")
	}
	if rec, out := e.api("POST", "/api/delivery/orders/nope/reprint", "", cashier); rec.Code != 404 || deliveryErrCode(out) != "order_not_found" {
		t.Fatalf("unknown: %d %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest("POST", "/api/delivery/orders/"+id+"/reprint", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rr := httptest.NewRecorder()
	e.mux.ServeHTTP(rr, auth.WithUser(req, cashier))
	if rr.Code != http.StatusForbidden {
		t.Fatalf("cross-site reprint: %d", rr.Code)
	}
}
