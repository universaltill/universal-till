package pages

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// signingStateShop is a shop in a market with provider choice whose cloud
// account is proven and which takes real sales; country comes from the caller
// so no test here depends on more than the obligations table.
func signingStateShop(t *testing.T) (*common.Deps, func(key, value string)) {
	t.Helper()
	d := newCloudSyncTestDeps(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	set := func(k, v string) {
		t.Helper()
		if err := d.Settings.Set(t.Context(), k, v); err != nil {
			t.Fatal(err)
		}
	}
	proof, _ := json.Marshal(fiscal.ProviderProof{
		Provider: fiscal.ProviderFiskaltrust, Environment: fiscal.CloudEnvProduction, AccountRef: fiscal.AccountRef("account-secret-id"),
		StartReceiptAt: "2027-06-01T08:00:00Z", SelfTestAt: "2027-06-01T08:05:00Z", SelfTestSale: "sale-secret-id",
	})
	set(fiscal.SigningProviderKey("DE"), fiscal.ProviderFiskaltrust)
	set(fiscal.SigningDeviceConfiguredKey("DE"), "true")
	set(fiscal.SigningProviderEnvKey("DE"), fiscal.CloudEnvProduction)
	set(fiscal.SigningProviderProofKey("DE"), string(proof))
	set(fiscal.KeySystemOfRecord, "true")
	allowRealSigning(t, d)
	orig := fiscalBreakerApplies
	fiscalBreakerApplies = func(context.Context, *common.Deps) bool { return true }
	t.Cleanup(func() { fiscalBreakerApplies = orig; fiscalBreakerFor(d).reset() })
	return d, set
}

func signingReport(t *testing.T, d *common.Deps) (signingStateReport, string) {
	t.Helper()
	v := remoteSigningStateReport(t.Context(), d)
	if v == nil {
		t.Fatal("no report")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return v.(signingStateReport), string(raw)
}

func isBool(p *bool, want bool) bool { return p != nil && *p == want }

func TestSigningState_LivePractisingAndUnproven(t *testing.T) {
	d, set := signingStateShop(t)
	if r, raw := signingReport(t, d); r.Provider != fiscal.ProviderFiskaltrust || !isBool(r.Ready, true) || !isBool(r.RealSales, true) || r.Signing != "on" || r.LastCheck != nil || r.DeviceState != "" || r.Additional {
		t.Errorf("live = %s", raw)
	}
	set(fiscal.KeySystemOfRecord, "false")
	if r, raw := signingReport(t, d); !isBool(r.Ready, true) || !isBool(r.RealSales, false) {
		t.Errorf("practising = %s", raw)
	}
	set(fiscal.KeySystemOfRecord, "true")
	set(fiscal.SigningProviderProofKey("DE"), "")
	if r, raw := signingReport(t, d); !isBool(r.Ready, false) || !isBool(r.RealSales, true) {
		t.Errorf("not proven = %s", raw)
	}
}

// A proven account is not ready while the cloud does not allow this shop real
// signing: the till refuses its sales (ut-docs#8924).
func TestSigningState_NotReadyWithoutTheCloudsPermission(t *testing.T) {
	d, set := signingStateShop(t)
	set(fiscal.KeyCloudRealSigning, "false")
	if r, raw := signingReport(t, d); !isBool(r.Ready, false) {
		t.Errorf("switch off = %s", raw)
	}
	set(fiscal.KeyCloudRealSigning, "true")
	set(fiscal.KeyCloudTestShop, "true")
	if r, raw := signingReport(t, d); !isBool(r.Ready, false) {
		t.Errorf("test shop = %s", raw)
	}
}

// Off, by the owner's hand, wins over the automatic pause.
func TestSigningState_OffAndPaused(t *testing.T) {
	d, set := signingStateShop(t)
	for range fiscalBreakerThreshold {
		fiscalBreakerFor(d).recordFailure()
	}
	if r, _ := signingReport(t, d); r.Signing != "paused" {
		t.Errorf("breaker open: signing = %q", r.Signing)
	}
	set(fiscalSigningSwitchKey, fiscalSigningSwitchOff)
	if r, _ := signingReport(t, d); r.Signing != "off" {
		t.Errorf("switched off and open: signing = %q", r.Signing)
	}
}

// A signing device known to be failing blocks sales: that is never "on", and it
// wins over off and paused.
func TestSigningState_FailingDeviceIsNotOn(t *testing.T) {
	d, set := signingStateShop(t)
	set(fiscal.SigningDeviceFailingSinceKey("DE"), "2027-06-01T09:00:00Z")
	if r, raw := signingReport(t, d); r.Signing != "failing" {
		t.Errorf("failing = %s", raw)
	}
	set(fiscalSigningSwitchKey, fiscalSigningSwitchOff)
	if r, raw := signingReport(t, d); r.Signing != "failing" {
		t.Errorf("failing and switched off = %s", raw)
	}
	set(fiscalSigningSwitchKey, "")
	set(fiscal.SigningDeviceFailingSinceKey("DE"), "")
	if r, raw := signingReport(t, d); r.Signing != "on" {
		t.Errorf("working again = %s", raw)
	}
}

// The last check says when, whether and what, and never where or with which
// account.
func TestSigningState_LastCheckWithoutDetails(t *testing.T) {
	d, _ := signingStateShop(t)
	unsignedSigner(t, d, "com.test.signer")
	makeRecoverReachable(t, d)
	at := time.Date(2027, 6, 1, 9, 0, 0, 0, time.UTC)
	writeFiscalStatusLast(t.Context(), d, providerStatusLast{At: at, Status: "failed", Step: "auth", Host: "host-secret.example.test", Environments: []string{"env-secret"}, QueueState: QueueOutOfService, QueueReason: "not_started", FailedMode: true})
	r, raw := signingReport(t, d)
	want := signingCheckReport{At: "2027-06-01T09:00:00Z", Step: "auth", QueueState: QueueOutOfService, QueueReason: "not_started", FailedMode: true, NeedsRecover: true}
	if r.LastCheck == nil || *r.LastCheck != want {
		t.Errorf("last check = %+v, want %+v", r.LastCheck, want)
	}
	if strings.Contains(raw, "secret") || strings.Contains(raw, fiscal.AccountRef("account-secret-id")) {
		t.Errorf("the report carries more than the state: %s", raw)
	}
	// An unsigned sale raised the flag before any test was pressed.
	writeFiscalStatusLast(t.Context(), d, providerStatusLast{NeedsRecover: true, NeedsRecoverAt: at})
	if r, _ := signingReport(t, d); r.LastCheck == nil || r.LastCheck.At != "" || !r.LastCheck.NeedsRecover {
		t.Errorf("flag only = %+v", r.LastCheck)
	}
	// Where the till offers no recovery (here: another signer was chosen since)
	// my. must not send the owner to look for it.
	if err := d.Settings.Set(t.Context(), fiscal.SigningProviderKey("DE"), fiscal.ProviderNone); err != nil {
		t.Fatal(err)
	}
	if r, _ := signingReport(t, d); r.LastCheck != nil && r.LastCheck.NeedsRecover {
		t.Errorf("asks for a recovery the till does not offer: %+v", r.LastCheck)
	}
}

// Readiness of a signing card is the card's own state, and an additional till
// holds no account: both are "unknown here", not "not ready".
func TestSigningState_ReadyIsUnknownElsewhere(t *testing.T) {
	d, set := signingStateShop(t)
	set("sync.primary_url", "https://main.example.test")
	if r, raw := signingReport(t, d); r.Ready != nil || !r.Additional {
		t.Errorf("additional till = %s", raw)
	}
	set("sync.primary_url", "")
	set(fiscal.SigningProviderKey("DE"), fiscal.ProviderHardware)
	if r, raw := signingReport(t, d); r.Ready != nil || r.DeviceState == "" {
		t.Errorf("signing card = %s", raw)
	}
}

func TestSigningState_OnlyWhereAShopChoosesItsSigner(t *testing.T) {
	d, _ := signingStateShop(t)
	d.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
	if v := remoteSigningStateReport(t.Context(), d); v != nil {
		t.Errorf("report = %v", v)
	}
}

// The state goes with every check-in, not only when it changed: the cloud reads
// a missing one as "not known", so a till that cannot say never keeps an old
// "ready" alive.
func TestSigningState_SentWithEveryCheckinTheCloudAsksFor(t *testing.T) {
	d, set := signingStateShop(t)
	extra := buildCloudHooks(d, func(context.Context) {}).DeviceExtra
	for range 2 {
		if hasKey(extra(t.Context()), "fiscal_signing") {
			t.Error("sent without being asked")
		}
	}
	set(entitlement.KeySetupReports, "fiscal_signing")
	for i := range 3 {
		if !hasKey(extra(t.Context()), "fiscal_signing") {
			t.Errorf("check-in %d without the state", i)
		}
	}
	if slices.Contains(cloudsync.GatedReportKeys, "fiscal_signing") {
		t.Error("a change of the state would not force a check-in")
	}
}

// A till that cannot read its settings says so; it does not say "on".
func TestSigningState_UnreadableIsUnknown(t *testing.T) {
	d, _ := signingStateShop(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, ok := remoteSigningStateReport(ctx, d).(signingStateReport)
	if !ok || r.Provider != "" || r.Ready != nil || r.RealSales != nil || r.Signing != "unknown" {
		t.Errorf("report = %+v (%v)", r, ok)
	}
}
