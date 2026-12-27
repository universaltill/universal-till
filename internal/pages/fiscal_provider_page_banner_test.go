package pages

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// The Fiscal / TSE provider page says "Not ready for real sales" at the top
// until the shop is live for real signing (ut-docs#8918).

const notReadyMark = `data-testid="fiscal-not-ready"`

// liveSigning is everything a shop has once it is really live: the account in
// production, both halves of the proof, and real sales switched on.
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
	}
}

// Every step of the go-live that is still open keeps the banner; a finished
// shop loses it by itself.
func TestFiscalProviderPage_BannerUntilTheShopIsLive(t *testing.T) {
	for name, open := range map[string]map[string]string{
		"nothing done":      {fiscal.KeySystemOfRecord: "false", fiscal.SigningDeviceConfiguredKey("DE"): "false", fiscal.SigningProviderProofKey("DE"): ""},
		"no real sales":     {fiscal.KeySystemOfRecord: "false"},
		"not configured":    {fiscal.SigningDeviceConfiguredKey("DE"): "false"},
		"no proof":          {fiscal.SigningProviderProofKey("DE"): ""},
		"test account":      {fiscal.SigningProviderEnvKey("DE"): fiscal.CloudEnvSandbox},
		"no provider":       {fiscal.SigningProviderKey("DE"): fiscal.ProviderNone},
		"old card provider": {fiscal.SigningProviderKey("DE"): fiscal.ProviderHardware},
	} {
		t.Run(name, func(t *testing.T) {
			e := newCNEnv(t, okAnswer)
			setAll(t, e, liveSigning(t))
			setAll(t, e, open)
			body := providerPageBody(t, e)
			at := strings.Index(body, notReadyMark)
			if at < 0 || !strings.Contains(body, en("settings.fiscal_provider.not_ready.title")) {
				t.Fatal("no banner")
			}
			if at > strings.Index(body, en("settings.fiscal_provider.intro")) {
				t.Fatal("the banner must be above the page's first text")
			}
		})
	}
	e := newCNEnv(t, okAnswer)
	setAll(t, e, liveSigning(t))
	if strings.Contains(providerPageBody(t, e), notReadyMark) {
		t.Fatal("the banner stays on a shop that is live")
	}
	// A signer that fails later has its own banners; this is not an unfinished set-up.
	setAll(t, e, map[string]string{fiscal.SigningDeviceFailingSinceKey("DE"): "2026-01-03T03:04:05Z"})
	if strings.Contains(providerPageBody(t, e), notReadyMark) {
		t.Fatal("the banner is back on a live shop whose signer is failing")
	}
}

// No other country sees it: the page itself answers 404 there, and the rule
// says so on its own too. A setting that cannot be read shows the banner.
func TestFiscalNotReady_OnlyWhereAProviderIsChosen(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	if !fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("a new shop is not ready")
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
	if fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("a country without provider choice shows the banner")
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	setAll(t, e, liveSigning(t))
	_ = e.dp.Db.Close()
	if !fiscalNotReady(context.Background(), e.dp) {
		t.Fatal("settings that cannot be read must show the banner")
	}
}

// The connect page says "Germany is not live yet" only as long as the banner is
// there: on a live shop the two pages must not contradict each other.
func TestConnectPage_TestModeSentenceEndsWithTheBanner(t *testing.T) {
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

// An additional till of a live shop cannot sign, so the banner stays there, but
// it must not say that the shop's set-up is unfinished (ut-docs#8922).
func TestFiscalProviderPage_BannerOnAnAdditionalTill(t *testing.T) {
	e := newCNEnv(t, okAnswer)
	setAll(t, e, liveSigning(t))
	setAll(t, e, map[string]string{"sync.primary_url": "http://primary.example"})
	body := providerPageBody(t, e)
	if !strings.Contains(body, notReadyMark) || !strings.Contains(body, en("settings.fiscal_provider.not_ready.additional_till")) {
		t.Fatal("the additional till does not say that the main till takes real sales")
	}
	if strings.Contains(body, en("settings.fiscal_provider.not_ready.body")) {
		t.Fatal("it says that the set-up of a live shop is not finished")
	}
	if strings.Contains(e.do(t, "GET", connectPath, nil).Body.String(), en("settings.fiscal_provider.shadow_notice")) {
		t.Fatal("the connect page says that Germany is not live, in a live shop")
	}
}
