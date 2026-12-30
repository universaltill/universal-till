package pages

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/plugins"
)

// ut-docs#6962: a plugin decline_code picks a specific, translated message;
// the code and any plugin text never reach the cashier.

func TestTenderDeclineKey_Table(t *testing.T) {
	exit := func(code string) *plugins.HandlerExitError {
		return &plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(`{"decline_code":"` + code + `"}`)}
	}
	cases := []struct {
		name string
		in   *plugins.HandlerExitError
		want string
	}{
		{"nil", nil, "pos.toast.payment_declined"},
		{"no stdout", &plugins.HandlerExitError{Code: 2}, "pos.toast.payment_declined"},
		// ut-docs#8740: the card, a timeout and a failure on the machine each
		// have their own text.
		{"card_declined", exit("card_declined"), "pos.toast.payment_card_declined"},
		{"insufficient_funds", exit("insufficient_funds"), "pos.toast.payment_card_declined"},
		{"expired_card", exit("expired_card"), "pos.toast.payment_card_declined"},
		{"pin_required", exit("pin_required"), "pos.toast.payment_card_declined"},
		{"reader_timeout", exit("reader_timeout"), "pos.toast.payment_timed_out"},
		{"payment_failed", exit("payment_failed"), "pos.toast.payment_failed_on_reader"},
		{"cancelled", exit("cancelled"), "pos.toast.payment_cancelled"},
		{"unknown", exit("weird"), "pos.toast.payment_declined"},
		{"no_reader", exit("no_reader"), "pos.toast.payment_declined_no_reader"},
		// ut-docs#8965: a card machine on the shop network. "Payment declined"
		// sent the cashier to the customer's card instead of the cable.
		{"terminal_unreachable", exit("terminal_unreachable"), "pos.toast.payment_declined_reader_offline"},
		{"no_reply", exit("no_reply"), "pos.toast.payment_declined_reader_offline"},
		{"terminal_busy", exit("terminal_busy"), "pos.toast.payment_declined_reader_busy"},
		{"registration_failed", exit("registration_failed"), "pos.toast.payment_declined_auth_failed"},
		{"invalid_password", exit("invalid_password"), "pos.toast.payment_declined_auth_failed"},
		{"cancelled_on_terminal", exit("cancelled_on_terminal"), "pos.toast.payment_cancelled"},
		{"reader_offline", exit("reader_offline"), "pos.toast.payment_declined_reader_offline"},
		{"reader_busy", exit("reader_busy"), "pos.toast.payment_declined_reader_busy"},
		{"auth_failed", exit("auth_failed"), "pos.toast.payment_declined_auth_failed"},
		{"no_secret_key", exit("no_secret_key"), "pos.toast.payment_declined_key_missing"},
		{"invalid_secret_key", exit("invalid_secret_key"), "pos.toast.payment_declined_key_rejected"},
		{"network_error", exit("network_error"), "pos.toast.payment_declined_network"},
		{"reader_not_ready", exit("reader_not_ready"), "pos.toast.payment_declined_reader_not_ready"},
		{"reader_not_foreground", exit("reader_not_foreground"), "pos.toast.payment_declined_reader_not_foreground"},
		{"not_onboarded", exit("not_onboarded"), "pos.toast.payment_declined_not_onboarded"},
		{"not_enrolled", exit("not_enrolled"), "pos.toast.payment_declined_not_enrolled"},
		{"no_reader_chosen", exit("no_reader_chosen"), "pos.toast.payment_declined_no_reader_chosen"},
		{"invalid_reader", exit("invalid_reader"), "pos.toast.payment_declined_invalid_reader"},
		{"reader_mode_mismatch", exit("reader_mode_mismatch"), "pos.toast.payment_declined_reader_mode_mismatch"},
		{"invalid_host_credential", exit("invalid_host_credential"), "pos.toast.payment_declined_connection_refresh"},
	}
	for _, c := range cases {
		if got := tenderDeclineKey(c.in); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

// ut-docs#8546: SumUp's sandbox gives no reason for a refused card, only
// payment_failed beside not_charged. The cashier is then told that nothing was
// charged; without that proof the text claims nothing.
func TestTenderDeclineKey_FailedOnReaderSaysNotChargedOnlyWithProof(t *testing.T) {
	for stdout, want := range map[string]string{
		`{"decline_code":"payment_failed","not_charged":true}`:   "pos.toast.payment_failed_not_charged",
		`{"decline_code":"payment_failed","not_charged":false}`:  "pos.toast.payment_failed_on_reader",
		`{"decline_code":"payment_failed","not_charged":"true"}`: "pos.toast.payment_failed_on_reader",
		`{"decline_code":"payment_failed"}`:                      "pos.toast.payment_failed_on_reader",
		// Stripe passes on its own code for a refused card.
		`{"decline_code":"generic_decline","not_charged":true}`: "pos.toast.payment_failed_not_charged",
		`{"decline_code":"generic_decline"}`:                    "pos.toast.payment_declined",
	} {
		if got := tenderDeclineKey(&plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(stdout)}); got != want {
			t.Errorf("%s: got %q want %q", stdout, got, want)
		}
	}
}

func TestTender_DeclineCodeMapsTo402Message(t *testing.T) {
	cases := map[string]string{
		"card_declined":         "pos.toast.payment_card_declined",
		"reader_timeout":        "pos.toast.payment_timed_out",
		"payment_failed":        "pos.toast.payment_failed_on_reader",
		"cancelled":             "pos.toast.payment_cancelled",
		"weird":                 "pos.toast.payment_declined",
		"no_reader":             "pos.toast.payment_declined_no_reader",
		"reader_offline":        "pos.toast.payment_declined_reader_offline",
		"reader_busy":           "pos.toast.payment_declined_reader_busy",
		"auth_failed":           "pos.toast.payment_declined_auth_failed",
		"no_secret_key":         "pos.toast.payment_declined_key_missing",
		"invalid_secret_key":    "pos.toast.payment_declined_key_rejected",
		"network_error":         "pos.toast.payment_declined_network",
		"reader_not_ready":      "pos.toast.payment_declined_reader_not_ready",
		"reader_not_foreground": "pos.toast.payment_declined_reader_not_foreground",
		"not_onboarded":         "pos.toast.payment_declined_not_onboarded",
		"not_enrolled":          "pos.toast.payment_declined_not_enrolled",

		"no_reader_chosen":        "pos.toast.payment_declined_no_reader_chosen",
		"invalid_reader":          "pos.toast.payment_declined_invalid_reader",
		"reader_mode_mismatch":    "pos.toast.payment_declined_reader_mode_mismatch",
		"invalid_host_credential": "pos.toast.payment_declined_connection_refresh",
	}
	for code, key := range cases {
		t.Run(code, func(t *testing.T) {
			mux, dp := readerRig(t)
			rp := seedReaderPlugin(t, dp, "p.demo", "demopay", false)
			rp.answer = func(int) string { return "DECLINE:" + code }
			scan(t, dp)
			before := dp.Engine.Basket().Total
			rec := postTender(t, mux, tenderBody(leg("demopay", 120, "")))
			if rec.Code != http.StatusPaymentRequired {
				t.Fatalf("status %d, want 402: %s", rec.Code, rec.Body.String())
			}
			want := httpx.T("en", key)
			if want == key || want == "" {
				t.Fatalf("key %s missing from en.json", key)
			}
			if got := strings.TrimSpace(rec.Body.String()); got != want {
				t.Fatalf("body %q, want %q", got, want)
			}
			if strings.Contains(rec.Body.String(), code) && code != "weird" && !strings.Contains(want, code) {
				t.Fatalf("decline code leaked: %s", rec.Body.String())
			}
			if countRows(t, dp, "SELECT COUNT(*) FROM sales") != 0 {
				t.Fatalf("a declined tender must not create a sale")
			}
			if dp.Engine.TenderLock() != "" {
				t.Fatalf("a definitive decline must not lock the tender")
			}
			if dp.Engine.Basket().Total != before || len(dp.Engine.Basket().Lines) == 0 {
				t.Fatalf("basket changed by a decline")
			}
		})
	}
}
