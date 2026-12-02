//go:build !wasip1

package channel

import (
	"encoding/json"
	"fmt"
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
}

// Contract sales-channel-v1 section 14.5: service.set is
// {state: open|paused, reason?, until?, prep_minutes?}.
func TestServiceSetPayloadMatchesContract(t *testing.T) {
	b, _ := json.Marshal(ServiceSetPayload{State: ServiceOpen})
	if string(b) != `{"state":"open"}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(ServiceSetPayload{State: ServicePaused, Reason: "busy", Until: "2030-01-02T10:30:00Z", PrepMinutes: 40})
	if string(b) != `{"state":"paused","reason":"busy","until":"2030-01-02T10:30:00Z","prep_minutes":40}` {
		t.Fatalf("%s", b)
	}
	var p ServiceSetPayload
	if err := json.Unmarshal([]byte(`{"state":"paused","until":"2030-01-02T10:30:00Z"}`), &p); err != nil || p.State != "paused" || p.Until == "" {
		t.Fatalf("%v %+v", err, p)
	}
}

// AckError.RetryAfterS is the cloud host's retry_after_s (ut-cloud C1,
// section 14.8 rate_limited with Retry-After); omitted when zero so an ack
// to an older host is byte-identical.
func TestAckErrorRetryAfterS(t *testing.T) {
	b, _ := json.Marshal(AckError{Code: "rate_limited", Retryable: true, RetryAfterS: 30})
	if string(b) != `{"code":"rate_limited","retryable":true,"retry_after_s":30}` {
		t.Fatalf("%s", b)
	}
	b, _ = json.Marshal(AckError{Code: "not_found"})
	if string(b) != `{"code":"not_found","retryable":false}` {
		t.Fatalf("%s", b)
	}
	if MaxAckRetryAfterS != 3600 {
		t.Fatal("bound must equal the cloud host's MaxAckRetryAfterS")
	}
}

func TestFakeHostAckRetryAfterBounds(t *testing.T) {
	f := NewFakeHost()
	UseFakeHost(t, f)
	for i, ra := range []int{0, 30, MaxAckRetryAfterS} {
		id := fmt.Sprintf("op-%d", i)
		f.QueueOrderStatus(id, OrderStatusPayload{ExternalOrderID: "o1", Action: "accept", OccurredAt: "2030-01-02T10:00:00Z"})
		if err := OutboxAck(id, Ack{Error: &AckError{Code: "rate_limited", Retryable: true, RetryAfterS: ra}}); err != nil {
			t.Fatalf("retry_after_s %d: %v", ra, err)
		}
		if got := f.Acks[id].Error.RetryAfterS; got != ra {
			t.Fatalf("stored %d want %d", got, ra)
		}
	}
	for i, ra := range []int{-1, MaxAckRetryAfterS + 1} {
		id := fmt.Sprintf("bad-%d", i)
		f.QueueOrderStatus(id, OrderStatusPayload{ExternalOrderID: "o1", Action: "accept", OccurredAt: "2030-01-02T10:00:00Z"})
		if err := OutboxAck(id, Ack{Error: &AckError{Code: "rate_limited", Retryable: true, RetryAfterS: ra}}); err == nil {
			t.Fatalf("retry_after_s %d accepted", ra)
		}
	}
}

// WebhookResult.OccurredAt is the event's own RFC 3339 UTC time (ADR-0215
// Decision 5: an event older than the dedupe window is dropped); the cloud
// host refuses a malformed or non-UTC one, so Validate does too, on any event.
func TestWebhookResultOccurredAt(t *testing.T) {
	b, _ := json.Marshal(WebhookResult{Account: "a", DedupeID: "d", Event: EventOrderChanged, OccurredAt: "2030-01-02T10:00:00Z"})
	if !strings.Contains(string(b), `"occurred_at":"2030-01-02T10:00:00Z"`) {
		t.Fatalf("%s", b)
	}
	if b, _ := json.Marshal(WebhookResult{Account: "a", DedupeID: "d", Event: EventOrderChanged}); strings.Contains(string(b), "occurred_at") {
		t.Fatalf("empty occurred_at must be omitted: %s", b)
	}
	for _, ok := range []string{"", "2030-01-02T10:00:00Z", "2030-01-02T10:00:00.123Z"} {
		if err := (WebhookResult{Event: EventOrderChanged, OccurredAt: ok}).Validate(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"yesterday", "2030-01-02 10:00:00", "2030-01-02T11:00:00+01:00"} {
		if err := (WebhookResult{Event: EventOrderChanged, OccurredAt: bad}).Validate(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	f := NewFakeHost()
	UseFakeHost(t, f)
	res, err := f.AskWebhook(mappedHandlers(WebhookResult{Account: "a", DedupeID: "d1", Event: EventOrderMapped, StoreRef: "loc-1",
		Order: json.RawMessage(`{"external_id":"o1"}`), OccurredAt: "2030-01-02T10:00:00Z"}), WebhookInput{})
	if err != nil || res.OccurredAt != "2030-01-02T10:00:00Z" {
		t.Fatalf("%v %+v", err, res)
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
