package pluginview

import (
	"strings"
	"testing"
)

// Owner 2026-12-16 (design S4): a sell-screen overlay may put the customer
// its record is linked to on the sale: add_to_basket may carry "customer",
// and set_customer {customer} is its own candidate. Both need customers:pick.

const cid = "0b6c2d1e-aaaa-4bbb-8ccc-123456789abc"

func pickOverlayCtx(pick bool) Context {
	c := overlayCtx(true)
	c.CustomersPick = pick
	return c
}

func TestOverlaySeam_CustomerOnAddToBasket(t *testing.T) {
	item := `{"label":{"literal":"Beard trim"},"effect":{"add_to_basket":{"sku":"SVC-BEARD","qty":1,"ref":"appt:1:0","customer":"` + cid + `"}}}`
	d, err := DecodeViewAnswer([]byte(sugg(item)), pickOverlayCtx(true))
	if err != nil {
		t.Fatal(err)
	}
	if got := d.Prepare("en").Components[0].Suggestions[0]; got.Customer != cid {
		t.Fatalf("prepared customer = %q, want %q", got.Customer, cid)
	}
	if _, err := DecodeViewAnswer([]byte(sugg(item)), pickOverlayCtx(false)); err == nil || !strings.Contains(err.Error(), "customers:pick") {
		t.Fatalf("without customers:pick: err = %v, want refused", err)
	}
	if _, err := DecodeViewAnswer([]byte(sugg(item)), seamCtx(SeamSellIdentify)); err == nil {
		t.Fatal("customer outside the overlay must be refused")
	}
	bad := strings.Replace(item, cid, "Sam Smith", 1)
	if _, err := DecodeViewAnswer([]byte(sugg(bad)), pickOverlayCtx(true)); err == nil {
		t.Fatal("a customer value that is not an id shape (a name) must be refused")
	}
}

func TestOverlaySeam_SetCustomerEffect(t *testing.T) {
	item := `{"label":{"literal":"Put Ravi on the sale"},"effect":{"set_customer":{"customer":"` + cid + `"}}}`
	d, err := DecodeViewAnswer([]byte(sugg(item)), pickOverlayCtx(true))
	if err != nil {
		t.Fatal(err)
	}
	got := d.Prepare("en").Components[0].Suggestions[0]
	if got.SetCustomer != cid || got.SKU != "" {
		t.Fatalf("prepared = %+v, want set_customer only", got)
	}
	if _, err := DecodeViewAnswer([]byte(sugg(item)), pickOverlayCtx(false)); err == nil {
		t.Fatal("set_customer without customers:pick must be refused")
	}
	two := `{"label":{"literal":"x"},"effect":{"set_customer":{"customer":"` + cid + `"},"add_to_basket":{"sku":"A"}}}`
	if _, err := DecodeViewAnswer([]byte(sugg(two)), pickOverlayCtx(true)); err == nil {
		t.Fatal("two effects on one candidate must be refused")
	}
}
