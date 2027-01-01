package pages

import (
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
)

// ut-docs#8841: Payments needing attention is a card inside Settings, so nobody
// looks there unprompted. A line under the top bar says that payments wait.

func attentionLine(t *testing.T, e *legEnv, u auth.User) string {
	t.Helper()
	rec := e.do(t, u, http.MethodGet, "/ui/payment-attention-line", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: %d", u.Role, rec.Code)
	}
	return strings.TrimSpace(bodyText(rec))
}

func TestPaymentAttentionLine(t *testing.T) {
	e := legRig(t)
	if got := attentionLine(t, e, e.manager); got != "" {
		t.Fatalf("nothing waits, but the line says %q", got)
	}
	e.seed(t, "leg-1", "cardpay", data.LegAsked, data.LegWarned)
	got := attentionLine(t, e, e.manager)
	for _, want := range []string{"1 card payment needs a look", `href="/settings#settings-payments"`, `role="status"`} {
		if !strings.Contains(got, want) {
			t.Errorf("one payment waits; the line lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "notice-dismiss") || strings.Contains(got, "1.35") {
		t.Errorf("the line can be dismissed or shows an amount: %s", got)
	}
	e.seed(t, "leg-2", "cardpay", failedChain...)
	if got := attentionLine(t, e, e.manager); !strings.Contains(got, "2 card payments need a look") {
		t.Errorf("two payments wait: %s", got)
	}
	// The list needs the refund permission and stands on the Settings page.
	if got := attentionLine(t, e, e.cashier); got != "" {
		t.Errorf("a cashier sees %q", got)
	}
	for _, id := range []string{"leg-1", "leg-2"} {
		rec := e.resolve(t, e.manager, id, dataAPITestManagerPIN, "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("HX-Trigger"), "ut:payment-attention") {
			t.Fatalf("resolve %s: %d, HX-Trigger %q; the line must be asked again at once", id, rec.Code, rec.Header().Get("HX-Trigger"))
		}
	}
	if got := attentionLine(t, e, e.manager); got != "" {
		t.Errorf("everything is settled, but the line says %q", got)
	}
}

// Every page of the till loads the line on arrival, so it is there on the start
// page and right after sign-in, and it does not need the notification bell.
func TestPaymentAttentionLineIsOnEveryPage(t *testing.T) {
	base := readFileForTest(t, repoRootForTest(t)+"/web/ui/layouts/base.html")
	const mount = `<div id="payment-attention-line-mount" data-page-notice="calm" data-max-age="60" hx-sync="this:replace" hx-get="/ui/payment-attention-line" hx-trigger="load, ut:page-shown, ut:payment-attention from:body" hx-preserve></div>`
	if !strings.Contains(base, mount) {
		t.Fatalf("base.html lacks %s", mount)
	}
}

// The list cannot be read: 204 leaves the line that is shown in place (an empty
// 200 would take the warning away until the next poll).
func TestPaymentAttentionLineStaysWhenTheListCannotBeRead(t *testing.T) {
	e := legRig(t)
	e.dropTable(t, "payment_leg_journal")
	rec := e.do(t, e.manager, http.MethodGet, "/ui/payment-attention-line", nil)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%d %q, want 204 and nothing", rec.Code, rec.Body.String())
	}
}
