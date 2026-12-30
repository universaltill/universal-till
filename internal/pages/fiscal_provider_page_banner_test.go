package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The Fiscal / TSE provider page says "Test mode. Germany is not live yet" until
// the shop is live for real signing, and no longer (ut-docs#8918).

func saysTestMode(body string) bool {
	return strings.Contains(body, en("settings.fiscal_provider.shadow_notice"))
}

// liveSigning is everything a shop has once it is really live: the account in
// production, both halves of the proof, the cloud's switch for real signing (and
// its word that this is no test shop), and real sales switched on.
func liveSigning(t *testing.T) map[string]string {
	t.Helper()
	proof, err := json.Marshal(fiscal.ProviderProof{
		Provider: fiscal.ProviderFiskaltrust, Environment: fiscal.CloudEnvProduction, AccountRef: "ref",
		StartReceiptAt: "2026-01-02T03:04:05Z", SelfTestAt: "2026-01-02T03:05:05Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		fiscal.KeySystemOfRecord:                "true",
		fiscal.SigningDeviceConfiguredKey("DE"): "true",
		fiscal.SigningProviderKey("DE"):         fiscal.ProviderFiskaltrust,
		fiscal.SigningProviderEnvKey("DE"):      fiscal.CloudEnvProduction,
		fiscal.SigningProviderProofKey("DE"):    string(proof),
		fiscal.KeyCloudRealSigning:              "true",
		fiscal.KeyCloudTestShop:                 "false",
	}
}

// Every step of the go-live that is still open keeps the sentence; a finished
// shop loses it by itself.
func TestFiscalProviderPage_TestModeUntilTheShopIsLive(t *testing.T) {
	for name, open := range map[string]map[string]string{
		"nothing done":      {fiscal.KeySystemOfRecord: "false", fiscal.SigningDeviceConfiguredKey("DE"): "false", fiscal.SigningProviderProofKey("DE"): ""},
		"no real sales":     {fiscal.KeySystemOfRecord: "false"},
		"not configured":    {fiscal.SigningDeviceConfiguredKey("DE"): "false"},
		"no proof":          {fiscal.SigningProviderProofKey("DE"): ""},
		"test account":      {fiscal.SigningProviderEnvKey("DE"): fiscal.CloudEnvSandbox},
		"no provider":       {fiscal.SigningProviderKey("DE"): fiscal.ProviderNone},
		"old card provider": {fiscal.SigningProviderKey("DE"): fiscal.ProviderHardware},
		"cloud switch off":  {fiscal.KeyCloudRealSigning: "false"},
		"switch not heard":  {fiscal.KeyCloudRealSigning: ""},
		"test shop":         {fiscal.KeyCloudTestShop: "true"},
		"shop kind unknown": {fiscal.KeyCloudTestShop: ""},
	} {
		t.Run(name, func(t *testing.T) {
			e := newCNEnv(t, okAnswer)
			setAll(t, e, liveSigning(t))
			setAll(t, e, open)
			if !saysTestMode(providerPageBody(t, e)) {
				t.Fatal("an unfinished shop does not read that this is test mode")
			}
		})
	}
	e := newCNEnv(t, okAnswer)
	setAll(t, e, liveSigning(t))
	if saysTestMode(providerPageBody(t, e)) {
		t.Fatal("a live shop still reads that Germany is not live")
	}
	// A signer that fails later has its own banners; this is not an unfinished set-up.
	setAll(t, e, map[string]string{fiscal.SigningDeviceFailingSinceKey("DE"): "2026-01-03T03:04:05Z"})
	if saysTestMode(providerPageBody(t, e)) {
		t.Fatal("test mode is back on a live shop whose signer is failing")
	}
}

// No other country sees it: the page itself answers 404 there, and the rule
// says so on its own too. Settings that cannot be read count as not ready.
func TestFiscalNotReady_OnlyWhereAProviderIsChosen(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	if !fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("a new shop is not ready")
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
	if fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("a country without provider choice counts as not ready")
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	setAll(t, e, liveSigning(t))
	_ = e.dp.Db.Close()
	if !fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("settings that cannot be read must count as not ready")
	}
}

// The connect page follows the same rule: the two pages must not contradict each
// other.
func TestConnectPage_TestModeSentenceEndsWhenLive(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	page := func() string { return e.do(t, "GET", connectPath, nil).Body.String() }
	if !strings.Contains(page(), en("settings.fiscal_provider.shadow_notice")) {
		t.Fatal("an unfinished shop lost the test-mode sentence")
	}
	setAll(t, e, liveSigning(t))
	if strings.Contains(page(), en("settings.fiscal_provider.shadow_notice")) {
		t.Fatal("a live shop still reads that Germany is not live")
	}
}

// An additional till never signs itself, so its shop's test mode is not its own:
// it reads that the main till decides, never that a live shop is not live
// (ut-docs#8922).
func TestFiscalProviderPage_AdditionalTillPointsAtTheMainTill(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	setAll(t, e, liveSigning(t))
	setAll(t, e, map[string]string{"sync.primary_url": "http://primary.example"})
	body := providerPageBody(t, e)
	if !strings.Contains(body, en("settings.fiscal_provider.satellite_readonly")) {
		t.Fatal("the additional till does not point at the main till")
	}
	if saysTestMode(body) || saysTestMode(e.do(t, "GET", connectPath, nil).Body.String()) {
		t.Fatal("an additional till of a live shop reads that Germany is not live")
	}
	// On purpose also while the shop is not live: this till does not know the
	// main till's state, so it points there and says nothing about it.
	setAll(t, e, map[string]string{fiscal.KeySystemOfRecord: "false", fiscal.SigningProviderProofKey("DE"): ""})
	body = providerPageBody(t, e)
	if !strings.Contains(body, en("settings.fiscal_provider.satellite_readonly")) || saysTestMode(body) {
		t.Fatal("an additional till of an unfinished shop must only point at the main till")
	}
}

// Texts that wait for the legal read are not in this build (ut-docs#8918).
func TestFiscalProviderPage_NoTextThatWaitsForTheLegalRead(t *testing.T) {
	for _, key := range []string{"title", "body", "additional_till"} {
		if k := "settings.fiscal_provider.not_ready." + key; en(k) != k {
			t.Errorf("%s is in the bundle: %q", k, en(k))
		}
	}
}
