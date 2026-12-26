//go:build wasip1

// Test guest for ut-docs#8587: a card plugin that follows
// payment-provider-contract.md for refunds (closed_refunds, refunded_amount,
// refund_not_sent). Its provider is a tiny HTTP ledger at providerURL: GET
// /refunds lists what was paid out, POST /refunds pays. Built with
// -ldflags "-X main.providerURL=http://127.0.0.1:<port>".
package main

import (
	"encoding/json"
	"strings"

	"github.com/universaltill/universal-till/sdk/plugin"
)

var providerURL string

type refund struct {
	ID     string `json:"id"`
	Amount int64  `json:"amount"`
}

func refuse(code string) (any, error) {
	return map[string]string{"decline_code": code}, plugin.ExitCode(2)
}

func main() {
	plugin.Run(plugin.Handlers{
		"*": func(e plugin.Event) (any, error) {
			switch {
			case strings.HasSuffix(e.Type, ".authorize"):
				return map[string]string{"outcome": "approved", "transaction_ref": "pi_LEDGER42"}, nil
			case strings.HasSuffix(e.Type, ".refund"):
				return pay(e)
			}
			return nil, nil
		},
	})
}

func pay(e plugin.Event) (any, error) {
	var p struct {
		Amount        int64 `json:"amount"`
		ClosedRefunds []struct {
			RefundID string `json:"refund_id"`
			Decision string `json:"decision"`
		} `json:"closed_refunds"`
		OriginalPayments []struct {
			RefundedAmount *int64 `json:"refunded_amount"`
		} `json:"original_payments"`
	}
	if err := e.Decode(&p); err != nil {
		return nil, err
	}
	res, err := plugin.HTTP(plugin.HTTPRequest{Method: "GET", URL: providerURL + "/refunds"})
	var made []refund
	if err != nil || res.Status != 200 || json.Unmarshal(res.Body, &made) != nil {
		return refuse("refund_not_sent") // not readable: send nothing
	}
	var total int64
	paid := map[string]bool{}
	for _, r := range made {
		total, paid[r.ID] = total+r.Amount, true
	}
	if paid[e.ID] {
		return map[string]string{"outcome": "refunded"}, nil
	}
	for _, c := range p.ClosedRefunds {
		if c.Decision == "not_refunded" && paid[c.RefundID] {
			return refuse("refund_not_sent")
		}
	}
	if len(p.OriginalPayments) == 1 && p.OriginalPayments[0].RefundedAmount != nil && total > *p.OriginalPayments[0].RefundedAmount {
		return refuse("refund_not_sent")
	}
	body, err := json.Marshal(refund{ID: e.ID, Amount: p.Amount})
	if err != nil {
		return nil, err
	}
	res, err = plugin.HTTP(plugin.HTTPRequest{Method: "POST", URL: providerURL + "/refunds", Body: body})
	if err != nil || res.Status != 200 {
		return refuse("outcome_unknown")
	}
	return map[string]string{"outcome": "refunded"}, nil
}
