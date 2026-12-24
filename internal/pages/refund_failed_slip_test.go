package pages

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#8595: a refund the provider refused leaves the customer with paper,
// when the plugin sends the provider's slip. It is not a receipt: no return is
// recorded and it says that no money went back.
func TestRefund_RefusedPrintsTheProvidersSlip(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	for _, c := range []struct {
		name, stdout string
		jobs         int
	}{
		{"refused with a slip", `{"decline_code":"refund_denied","receipt_text":"PROVIDER SLIP\nDECLINED 05"}`, 1},
		{"refused, no slip: as before", `{"decline_code":"refund_denied"}`, 0},
		{"a reason core does not know is unknown", `{"decline_code":"refund_failed","receipt_text":"PROVIDER SLIP"}`, 0},
		{"unknown: nothing is claimed on paper", `{"decline_code":"refund_outcome_unknown","receipt_text":"PROVIDER SLIP"}`, 0},
		{"part of it went back", `{"decline_code":"refund_partial","receipt_text":"PROVIDER SLIP"}`, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newRefCardRig(t, func(n int) string { return fmt.Sprintf(`"pi_%d"`, n) }, "")
			rig.sell(t, `[{"method":"demopay","amount":240}]`)
			printer := newFakeKitchenPrinter(t)
			setNetworkPrinter(t, rig.dp, printer.addr)
			rig.setRefundError(&plugins.HandlerExitError{Code: 2, Stdout: []byte(c.stdout)})
			receipt := rig.receiptNo(t, 1)
			if rec := rig.postRefundQty(t, receipt, 1); rec.Code != http.StatusPaymentRequired {
				t.Fatalf("code = %d: %s", rec.Code, rec.Body.String())
			}
			rig.dp.AsyncWork.Wait()
			got := printer.Settle(c.jobs)
			if len(got) != c.jobs {
				t.Fatalf("printed %d jobs, want %d: %q", len(got), c.jobs, got)
			}
			if c.jobs == 1 {
				for _, want := range []string{"Corner Shop", "REFUND NOT MADE", "No money was sent back", receipt, "PROVIDER SLIP", "DECLINED 05"} {
					if !strings.Contains(got[0], want) {
						t.Errorf("slip lacks %q:\n%s", want, got[0])
					}
				}
			}
			if n := countRows(t, rig.dp, "SELECT COUNT(*) FROM sales WHERE sale_type='return'"); n != 0 {
				t.Fatalf("returns = %d", n)
			}
		})
	}
}
