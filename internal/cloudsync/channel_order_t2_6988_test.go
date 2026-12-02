package cloudsync

import (
	"reflect"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
)

// ADR-0215 amendment 2026-11-30 item 9 (ut-docs#6988 T2): the till accepts
// `delivery.expired_by_platform`, `delivery.writeback` and top-level
// `redacted`; a payload without them (an older cloud) decodes exactly as before.

func TestDecodeChannelOrder_T2KeysAccepted(t *testing.T) {
	d := deliveryDirective(t)
	dm := d.Payload["delivery"].(map[string]any)
	dm["expired_by_platform"] = true
	dm["writeback"] = "confirmed"
	dm["origin_channel"] = "deliveroo"
	dm["aggregator"] = "deliverect"
	delete(d.Payload, "note")
	delete(d.Payload["lines"].([]any)[0].(map[string]any), "note")
	d.Payload["redacted"] = true
	in, bad := decodeChannelOrder(d)
	if bad != "" {
		t.Fatalf("refused: %s", bad)
	}
	if !in.Delivery.ExpiredByPlatform || in.Delivery.Writeback != data.DeliveryWritebackConfirmed || !in.Redacted ||
		in.Delivery.OriginChannel != "deliveroo" || in.Delivery.Aggregator != "deliverect" {
		t.Fatalf("decoded = %+v redacted=%v", in.Delivery, in.Redacted)
	}
}

func TestDecodeChannelOrder_T2KeyRefusals(t *testing.T) {
	cases := map[string]func(p map[string]any){
		"expired false":     func(p map[string]any) { p["delivery"].(map[string]any)["expired_by_platform"] = false },
		"expired string":    func(p map[string]any) { p["delivery"].(map[string]any)["expired_by_platform"] = "yes" },
		"writeback unknown": func(p map[string]any) { p["delivery"].(map[string]any)["writeback"] = "done" },
		"writeback empty":   func(p map[string]any) { p["delivery"].(map[string]any)["writeback"] = "" },
		"redacted false":    func(p map[string]any) { p["redacted"] = false },
		"redacted string":   func(p map[string]any) { p["redacted"] = "true" },
	}
	for name, mut := range cases {
		d := deliveryDirective(t)
		mut(d.Payload)
		if _, bad := decodeChannelOrder(d); bad == "" {
			t.Errorf("%s: want a refusal", name)
		}
	}
}

// A redacted revision that still carries text is not refused (refusing would
// leave the old note on the till): it decodes, and the repository blanks
// every note of a redacted order (TestApply_RedactedBlanksAtOnceAndSaysRedact).
func TestDecodeChannelOrder_RedactedWithTextStillDecodes(t *testing.T) {
	d := deliveryDirective(t)
	d.Payload["redacted"] = true
	in, bad := decodeChannelOrder(d)
	if bad != "" || !in.Redacted {
		t.Fatalf("bad=%q redacted=%v", bad, in.Redacted)
	}
}

// An older cloud's payload (none of the new keys) decodes to the same input
// it did before T2: no flag set, nothing else changed.
func TestDecodeChannelOrder_OlderPayloadUnchanged(t *testing.T) {
	in, bad := decodeChannelOrder(deliveryDirective(t))
	if bad != "" {
		t.Fatal(bad)
	}
	if in.Redacted || in.Delivery.ExpiredByPlatform || in.Delivery.Writeback != "" {
		t.Fatalf("new fields set on an old payload: %+v", in)
	}
	want := *in.Delivery
	want.OriginChannel, want.Aggregator = "", ""
	if !reflect.DeepEqual(*in.Delivery, want) {
		t.Fatalf("delivery = %+v", in.Delivery)
	}
}
