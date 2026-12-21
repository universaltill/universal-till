package plugins

import (
	"testing"

	"github.com/universaltill/universal-till/internal/devicepay"
)

func TestTapDeclineWithReason(t *testing.T) {
	cases := []struct {
		name string
		in   devicepay.Result
		want string
	}{
		{"reader not ready", devicepay.Result{Status: "declined", Reason: "not_ready"}, "reader_not_ready"},
		{"connect failed", devicepay.Result{Status: "declined", Reason: "reader_connect_failed"}, "reader_not_ready"},
		{"busy reader", devicepay.Result{Status: "declined", Reason: "reader_busy"}, "reader_busy"},
		{"unsupported reader", devicepay.Result{Status: "declined", Reason: "reader_unsupported"}, "reader_not_ready"},
		{"token failed", devicepay.Result{Status: "declined", Reason: "connection_token_failed"}, "not_enrolled"},
		{"offline", devicepay.Result{Status: "declined", Reason: "offline"}, "network_error"},
		{"not onboarded", devicepay.Result{Status: "declined", Reason: "not_onboarded"}, "not_onboarded"},
		{"unconfirmed role", devicepay.Result{Status: "declined", Reason: "device_role_unconfirmed"}, "not_enrolled"},
		{"card decline keeps issuer code", devicepay.Result{Status: "declined", Reason: "declined_by_issuer", DeclineCode: "insufficient_funds"}, "insufficient_funds"},
		{"issuer reason without code stays a card decline", devicepay.Result{Status: "declined", Reason: "declined_by_issuer"}, ""},
		{"existing code wins", devicepay.Result{Status: "declined", Reason: "not_ready", DeclineCode: "x"}, "x"},
		{"approved untouched", devicepay.Result{Status: "approved", Reason: "not_ready"}, ""},
		{"pending untouched", devicepay.Result{Status: "pending", Reason: "offline"}, ""},
	}
	for _, c := range cases {
		if got := tapDeclineWithReason(c.in).DeclineCode; got != c.want {
			t.Errorf("%s: decline_code %q, want %q", c.name, got, c.want)
		}
	}
}
