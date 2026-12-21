package pages

import (
	"context"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/paybroker"
	"github.com/universaltill/universal-till/internal/plugins"
)

// Card 8548: a payment entry that declares connect.custody "relay" (the
// cloud keeps the credential, ADR-0265) gets core's binding on its authorize
// and refund dispatches, pulls no token, and refunds only on the main till.
// Nothing here names a provider: the entry key is a made-up one.

const relayEntryConfig = `{"connect":{"source_setting":"credential_source","custody":"relay","relay_refund":{"op":"refund","ref":"/transaction_id"}}}`

type relayRig struct {
	*readerPlugin
	dp *common.Deps
}

func seedRelayEntry(t *testing.T) (relayRig, func() context.Context) {
	t.Helper()
	_, dp := authRig(t)
	rp := seedReaderPlugin(t, dp, "com.test.relaypay", "relayx", false)
	if _, err := dp.Db.Exec(`UPDATE plugin_entries SET config_json = ? WHERE key = 'relayx'`, relayEntryConfig); err != nil {
		t.Fatal(err)
	}
	wireProviderSource(dp)
	t.Cleanup(func() {
		paybroker.SetProviderSource(testProviderSource)
		paybroker.SetCustodySource(nil)
		paybroker.SetRelayRefundSource(nil)
	})
	return relayRig{rp, dp}, context.Background
}

func TestRelayEntry_DeclaresCustodyAndRefundReference(t *testing.T) {
	seedRelayEntry(t)
	if !paybroker.IsRelay("relayx") {
		t.Fatal("the entry's custody relay must reach the broker")
	}
	if paybroker.IsRelay("stripe") {
		t.Fatal("an entry without custody is not relay")
	}
}

func TestRelayEntry_AuthorizeIsBoundToCoresAmount(t *testing.T) {
	rp, bg := seedRelayEntry(t)
	var got paybroker.Binding
	var bound bool
	rp.onAuth = func(ctx context.Context, _ plugins.Event) { got, bound = paybroker.BindingFrom(ctx) }
	_, dispatched, _, err := tapAuthorize(bg(), rp.dp, "relayx", "req-1", money.FromMinor(100), "GBP", map[string]any{"amount": 100})
	if err != nil || !dispatched {
		t.Fatalf("dispatched=%v err=%v", dispatched, err)
	}
	if !bound || got.Kind != paybroker.BindAuthorize || got.Provider != "relayx" || got.AmountMinor != 100 || got.Currency != "GBP" || got.AttemptKey != "req-1" {
		t.Fatalf("binding = %+v (bound %v)", got, bound)
	}
}

func TestRelayEntry_RefundIsBoundToTheOriginalPayment(t *testing.T) {
	rp, bg := seedRelayEntry(t)
	ctx := tapRefundContext(bg(), rp.dp, "relayx", "gw_1", 100, "GBP", "rk-1")
	b, ok := paybroker.BindingFrom(ctx)
	if !ok || b.Kind != paybroker.BindRefund || b.Provider != "relayx" || b.PI != "gw_1" || b.MaxRefundMinor != 100 {
		t.Fatalf("binding = %+v (ok %v)", b, ok)
	}
}

func TestRelayEntry_PullsNoToken(t *testing.T) {
	rp, bg := seedRelayEntry(t)
	if err := data.NewPluginRepo(rp.dp.Db).UpsertPluginSettingScoped(bg(), "com.test.relaypay", "credential_source", `"app"`, "global", false); err != nil {
		t.Fatal(err)
	}
	if appCredentialSource(bg(), rp.dp, "relayx") {
		t.Fatal("a relay provider never pulls a token: its credential stays in the cloud")
	}
	out, err := withHostCredential(bg(), rp.dp, "relayx", "authorize", map[string]any{"amount": 1})
	if err != nil || out["host_credential"] != nil {
		t.Fatalf("relay authorize must go out with no token: %v %v", out, err)
	}
}

func TestRelayEntry_RefundOnlyOnTheMainTill(t *testing.T) {
	rp, bg := seedRelayEntry(t)
	if tapRefundMainOnly(bg(), rp.dp, "relayx") {
		t.Fatal("a main (standalone) till may refund")
	}
	// A till that follows a main till (any joined role) never refunds a relay payment.
	if err := rp.dp.Settings.Set(bg(), "sync.primary_url", "https://main.local:8080"); err != nil {
		t.Fatal(err)
	}
	if !tapRefundMainOnly(bg(), rp.dp, "relayx") {
		t.Fatal("an additional till must never send a relay refund")
	}
}
