package okc_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/universaltill/universal-till/plugins/tax-tr/okc"
	"github.com/universaltill/universal-till/plugins/tax-tr/okc/sim"
)

// What the till is told for each way a refund or sale can fail. A code that
// means "no money moved" is only right when the device was never reached or said
// no; once the request was sent and no clear answer came back it is unknown.
func TestDeclineAnswer(t *testing.T) {
	silent := startSim(t, sim.Options{Silent: true})
	no := startSim(t, sim.Options{DeclineAll: true})
	blank := ""
	noReceipt := startSim(t, sim.Options{ReceiptNoOverride: &blank})
	for _, c := range []struct {
		name         string
		cfg          okc.Config
		refund, sale string
	}{
		{"device says no", okc.Config{Port: no.Port()}, "refund_denied", "declined"},
		{"no connection", okc.Config{Port: 1, ConnectTimeoutMs: 500}, "terminal_unreachable", "terminal_unreachable"},
		{"sent, no answer", okc.Config{Port: silent.Port()}, "outcome_unknown", "outcome_unknown"},
		{"garbage answer", okc.Config{Port: rawServer(t, `not json at all`)}, "outcome_unknown", ""},
		{"malformed field", okc.Config{Port: rawServer(t, `{"ok":true,"receipt_no":42}`)}, "outcome_unknown", ""},
		{"ok without a receipt number", okc.Config{Port: noReceipt.Port()}, "outcome_unknown", "outcome_unknown"},
		{"driver not built yet", okc.Config{Driver: "pavo-rest"}, "not_configured", "not_configured"},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.cfg.Host = "127.0.0.1"
			d, err := okc.NewDriver(netTransport{readTimeout: 300 * time.Millisecond}, c.cfg)
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.Refund(okc.RefundRequest{RequestID: "r-1", Amount: 1500})
			wantAnswer(t, okc.RefundRefusal(err), c.refund)
			if c.sale != "" { // the raw servers answer one connection only
				_, err = d.Sale(sale(1))
				wantAnswer(t, okc.SaleRefusal(err), c.sale)
			}
		})
	}
	_, err := okc.NewDriver(netTransport{}, okc.Config{Driver: "nope"})
	wantAnswer(t, okc.RefundRefusal(err), "not_configured")
	split := sale(1)
	split.Total = split.Amount + 1
	_, err = okc.NewBridgeDriver(netTransport{}, okc.Config{Port: no.Port()}).Sale(split)
	wantAnswer(t, okc.SaleRefusal(err), "invalid_amount")
}

func wantAnswer(t *testing.T, raw []byte, code string) {
	t.Helper()
	var got struct {
		Outcome string `json:"outcome"`
		Code    string `json:"decline_code"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("answer %q: %v", raw, err)
	}
	if got.Outcome != "declined" || got.Code != code {
		t.Errorf("answer = %s, want decline_code %s", raw, code)
	}
}
