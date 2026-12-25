package okc

import (
	"encoding/json"
	"errors"
)

// The till reads why a payment or refund failed from decline_code (ut-docs
// reference/payment-provider-contract.md). An answer without a code, or with
// outcome_unknown, keeps a refund open, because the device may already have paid
// the customer back. So a code that means "no money moved" is only given when
// the device said no, or was never sent the request.

// SaleRefusal is the stdout answer for a sale that did not end in a receipt.
func SaleRefusal(err error) []byte { return refusal(err, "declined") }

// RefundRefusal is the same for a refund.
func RefundRefusal(err error) []byte { return refusal(err, "refund_denied") }

func refusal(err error, deviceSaidNo string) []byte {
	code := "outcome_unknown" // sent, and no clear answer came back
	switch {
	case errors.Is(err, ErrDeviceDeclined):
		code = deviceSaidNo
	case errors.Is(err, ErrNotConnected):
		code = "terminal_unreachable"
	case errors.Is(err, ErrSplitTender):
		code = "invalid_amount"
	case errors.Is(err, ErrDriverNotImplemented), errors.Is(err, ErrUnknownDriver):
		code = "not_configured"
	}
	out, _ := json.Marshal(map[string]string{"outcome": "declined", "decline_code": code})
	return out
}
