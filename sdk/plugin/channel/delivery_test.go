//go:build !wasip1

package channel

import (
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0215 amendment (ut-docs#6988 T1): additive delivery names and fields in
// contract v1. The strings are the wire ABI the cloud host matches.
func TestDeliveryABI(t *testing.T) {
	for got, want := range map[string]string{
		OpOrderStatus: "order.status", OpServiceSet: "service.set", OpMenuPublish: "menu.publish", OpAvailabilitySet: "availability.set",
		EventOrderMapped: "order_mapped", AskRegister: "channel.register.ask",
		CapOrderStatus: "order_status", CapService: "service", CapMenu: "menu", CapPrep: "prep", CapOrderReject: "order_reject",
	} {
		if got != want {
			t.Errorf("%q want %q", got, want)
		}
	}
	if ContractVersion != 1 {
		t.Fatal("contract version must stay 1 (additive)")
	}
}

func TestOrderStatusPayloadShape(t *testing.T) {
	b, _ := json.Marshal(OrderStatusPayload{ExternalOrderID: "o1", Action: "reject", Reason: "busy", OccurredAt: "2030-01-02T10:00:00Z"})
	if string(b) != `{"external_order_id":"o1","action":"reject","reason":"busy","occurred_at":"2030-01-02T10:00:00Z"}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(OrderStatusPayload{ExternalOrderID: "o1", Action: "prep_time", PrepMinutes: 25, OccurredAt: "2030-01-02T10:00:00Z"})
	if !strings.Contains(string(b), `"prep_minutes":25`) || strings.Contains(string(b), "reason") {
		t.Fatalf("%s", b)
	}
	if _, err := json.Marshal(ServiceSetPayload{Open: true}); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterRoundTrip(t *testing.T) {
	var in RegisterInput
	if err := json.Unmarshal([]byte(`{"callback_url":"https://x.example/hooks/channel/a","store_ref":"loc-1"}`), &in); err != nil || in.StoreRef != "loc-1" {
		t.Fatalf("%v %+v", err, in)
	}
	b, _ := json.Marshal(RegisterResult{StoreRef: "loc-1", Capabilities: map[string]string{CapOrderReject: DirPush}})
	if string(b) != `{"store_ref":"loc-1","capabilities":{"order_reject":"push"}}` {
		t.Fatalf("%s", b)
	}
}

func mappedHandlers(res WebhookResult) Handlers {
	return Handlers{AskWebhook: func(Event) (any, error) { return res, nil }}
}

func TestFakeHostMappedOrderAsk(t *testing.T) {
	f := NewFakeHost()
	UseFakeHost(t, f)
	order := json.RawMessage(`{"external_id":"o1","status":"received"}`)
	res, err := f.AskWebhook(mappedHandlers(WebhookResult{Account: "a", DedupeID: "d1", Event: EventOrderMapped, StoreRef: "loc-1", Order: order, ExternalOrderID: "o1", NeverAutoAccept: true}), WebhookInput{Body: []byte(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Order) != string(order) || res.StoreRef != "loc-1" || !res.NeverAutoAccept || res.ExternalOrderID != "o1" || res.Refused != nil {
		t.Fatalf("%+v", res)
	}
}

func TestFakeHostRefusedAsk(t *testing.T) {
	f := NewFakeHost()
	UseFakeHost(t, f)
	for _, code := range []string{RefusedNoteTooLong, RefusedTotalMismatch, RefusedMalformed} {
		res, err := f.AskWebhook(mappedHandlers(WebhookResult{Account: "a", DedupeID: "d", Event: EventOrderMapped, StoreRef: "loc-1", Refused: &Refusal{Code: code}, ExternalOrderID: "o1"}), WebhookInput{})
		if err != nil || res.Refused == nil || res.Refused.Code != code {
			t.Fatalf("%s: %v %+v", code, err, res)
		}
	}
}

func TestFakeHostRefusesBadMappedResults(t *testing.T) {
	f := NewFakeHost()
	UseFakeHost(t, f)
	order := json.RawMessage(`{}`)
	for name, r := range map[string]WebhookResult{
		"order and refused":   {Event: EventOrderMapped, StoreRef: "l", Order: order, Refused: &Refusal{Code: RefusedMalformed}},
		"missing store ref":   {Event: EventOrderMapped, Order: order},
		"missing store ref 2": {Event: EventOrderMapped, Refused: &Refusal{Code: RefusedMalformed}},
		"unknown refusal":     {Event: EventOrderMapped, StoreRef: "l", Refused: &Refusal{Code: "because"}},
		"neither":             {Event: EventOrderMapped, StoreRef: "l"},
	} {
		if _, err := f.AskWebhook(mappedHandlers(r), WebhookInput{}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// An existing event needs no store ref: Shopify adapters are unchanged.
	if _, err := f.AskWebhook(mappedHandlers(WebhookResult{Account: "a", DedupeID: "d", Event: EventOrderChanged}), WebhookInput{}); err != nil {
		t.Fatal(err)
	}
}

func TestFakeHostOrderStatusOutbox(t *testing.T) {
	f := NewFakeHost()
	UseFakeHost(t, f)
	f.QueueOrderStatus("op1", OrderStatusPayload{ExternalOrderID: "o1", Action: "ready", OccurredAt: "2030-01-02T10:00:00Z"})
	ops, err := OutboxNext(10)
	if err != nil || len(ops) != 1 || ops[0].Kind != OpOrderStatus || ops[0].ExternalID != "o1" {
		t.Fatalf("%v %+v", err, ops)
	}
	var p OrderStatusPayload
	if err := json.Unmarshal(ops[0].Payload, &p); err != nil || p.Action != "ready" {
		t.Fatalf("%v %+v", err, p)
	}
}
