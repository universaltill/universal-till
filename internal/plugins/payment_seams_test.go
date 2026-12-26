package plugins

import (
	"strings"
	"testing"
)

// ut-docs#6577 and the core seams of 2026-12-24: the hooks a payment plugin may
// declare beside authorize/refund are waited for, take the sale-path slot and
// are never logged verbatim.
func TestPaymentSeamEvents(t *testing.T) {
	for ev, want := range map[string]bool{
		"payment.demo.status":     true,
		"payment.demo.x.status":   true,
		"payment.status":          false,
		"payment..status":         false,
		"order.status":            false,
		"payment.demo.requested":  false,
		"payment.demo.status.ask": false,
	} {
		if got := isPaymentSeamEvent(ev); got != want {
			t.Errorf("isPaymentSeamEvent(%q) = %v, want %v", ev, got, want)
		}
	}
	if !isSalePathEvent("payment.demo.status") {
		t.Error("a status look settles a waiting sale: it takes the reserved slot")
	}
	line := wasmResultLogLine("p", "payment.demo.status", `{"outcome":"approved","auth_token":"tok_secret"}`)
	if strings.Contains(line, "tok_secret") {
		t.Errorf("logged verbatim: %s", line)
	}
}
