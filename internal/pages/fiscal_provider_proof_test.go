package pages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#8922: the German sales gate opens only after the accepted start
// receipt AND a signed sale, both with the production account in use.

const (
	pfOtherAccount = "4f2b8c1a-0d4e-4a7b-9c11-5e6d7f8a9b0d"
	pfReady        = `{"status":"ok","environments":["sandbox","production"],"queue_state":"ready"}`
	pfSigned       = `{"status":"approved","tse":{"transaction_number":7,"signature_counter":42,"serial_number":"s","start_time":"2025-01-01T08:00:00Z","log_time":"2025-01-01T08:00:01Z","signature":"c2ln","signature_algorithm":"ecdsa-plain-SHA384"}}`
)

type pfEnv struct {
	*cnEnv
	status, sign string // what the fake signer answers next
	onSign       func()
	onStatus     func(context.Context)
	onPayload    func(json.RawMessage)
	signMu       sync.Mutex
	signWait     time.Duration // how long the till is ready to wait for the last signature
}

// newPFEnv is the connect test shop with one fake signer that answers the
// status ask and the sale. Nothing here talks to a provider.
func newPFEnv(t *testing.T) *pfEnv {
	t.Helper()
	e := &pfEnv{cnEnv: newCNEnv(t, nil), status: pfReady, sign: pfSigned}
	allowRealSigning(t, e.dp)
	const id = "com.test.signer"
	for _, q := range []string{
		`INSERT INTO plugin_hooks (id, plugin_id, event, action, is_active) VALUES ('hook-status-pf', '` + id + `', '` + fiscalProviderStatusAskEvent + `', 'status', 1)`,
		`INSERT INTO plugin_permissions (id, plugin_id, permission, granted) VALUES ('perm-net-pf', '` + id + `', 'net:` + statusHost + `', 1)`,
	} {
		if _, err := e.dp.Db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	h := func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		if ev.Type == fiscalProviderStatusAskEvent {
			if e.onStatus != nil {
				e.onStatus(ctx)
			}
			return json.RawMessage(e.status), nil
		}
		if until, ok := ctx.Deadline(); ok {
			e.signMu.Lock()
			e.signWait = time.Until(until)
			e.signMu.Unlock()
		}
		if e.onSign != nil {
			e.onSign()
		}
		if ctx.Err() != nil { // the till stopped waiting: a real add-on is cut off
			return nil, ctx.Err()
		}
		if e.onPayload != nil {
			e.onPayload(ev.Payload)
		}
		return json.RawMessage(e.sign), nil
	}
	if _, err := plugins.SharedBus(e.dp.Db).SubscribeWithHandler(context.Background(), id, []string{fiscalSignAskEvent, fiscalProviderStatusAskEvent}, h); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *pfEnv) get(t *testing.T, key string) string {
	t.Helper()
	v, _, err := e.dp.Settings.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (e *pfEnv) set(t *testing.T, key, v string) {
	t.Helper()
	if err := e.dp.Settings.SetMany(context.Background(), map[string]string{key: v}); err != nil {
		t.Fatal(err)
	}
}

func (e *pfEnv) configured(t *testing.T) bool {
	return e.get(t, fiscal.SigningDeviceConfiguredKey("DE")) == "true"
}

func (e *pfEnv) proof(t *testing.T) fiscal.ProviderProof {
	t.Helper()
	p, err := fiscal.ReadProviderProof(context.Background(), e.dp.Settings, "DE")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// connect saves an account and presses Test. The first test is what makes the
// screen offer production, as on a real till.
func (e *pfEnv) connect(t *testing.T, account, env string) {
	t.Helper()
	if env == fiscal.CloudEnvProduction {
		e.connect(t, account, fiscal.CloudEnvSandbox)
	}
	if rec := e.save(t, account, cnToken, env, cnOwnerPIN); rec.Code != http.StatusSeeOther {
		t.Fatalf("save %s: %d %s", env, rec.Code, rec.Body.String())
	}
	e.test(t)
}

func (e *pfEnv) test(t *testing.T) {
	t.Helper()
	if rec := e.do(t, "POST", connectAPI+"/test", url.Values{}); rec.Code != http.StatusSeeOther {
		t.Fatalf("test: %d %s", rec.Code, rec.Body.String())
	}
}

// sell tenders one sale and reports whether it was recorded. A refused tender
// also answers 200 (HTMX) and keeps its basket, so only the sale row counts.
func (e *pfEnv) sell(t *testing.T) bool {
	t.Helper()
	before := countSales(t, e.dp)
	if !e.dp.Engine.HasItems() {
		if _, err := e.dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
	}
	fiscalSignTender(t, e.mux, false)
	return countSales(t, e.dp) == before+1
}

// countUnsigned counts the sales declared as not signed.
func countUnsigned(t *testing.T, e *pfEnv) (n int) {
	t.Helper()
	if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE entity_type = 'sale' AND action = ?`, fiscalSignGapActionSigning).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// goLive runs the whole path to a proven production account.
func (e *pfEnv) goLive(t *testing.T) {
	t.Helper()
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	if !e.sell(t) {
		t.Fatal("self-test sale not recorded")
	}
	if !e.configured(t) || !e.proof(t).Complete() {
		t.Fatalf("not proven: configured %v, proof %+v", e.configured(t), e.proof(t))
	}
}

func TestSigningProof_StartReceiptAndSignedSaleOpenTheGate(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	if e.configured(t) {
		t.Fatal("a passed connection test alone must not mark the shop configured")
	}
	e.set(t, fiscal.KeySystemOfRecord, "true")
	// By card: one cash sale may be the self-test of a live shop (ADR-0241 5(a)).
	before := countSales(t, e.dp)
	if e.tenderText(t, `{"payments":[{"method":"card","amount":120}]}`); countSales(t, e.dp) != before {
		t.Fatal("a real sale went through before the self-test")
	}
	e.set(t, fiscal.KeySystemOfRecord, "false")
	if !e.sell(t) || !e.configured(t) {
		t.Fatalf("self-test sale, configured %v", e.configured(t))
	}
	e.set(t, fiscal.KeySystemOfRecord, "true")
	if !e.sell(t) {
		t.Fatal("a proven shop must sell")
	}
	raw := e.get(t, fiscal.SigningProviderProofKey("DE"))
	if strings.Contains(raw, cnAccountID) || strings.Contains(raw, cnToken) {
		t.Fatal("the proof must hold neither the account id nor the token")
	}
	if len(cnAudit(t, e.dp, "start_receipt_accepted")) == 0 || len(cnAudit(t, e.dp, "self_test_passed")) != 1 {
		t.Fatal("both steps belong in the audit log")
	}
}

func TestSigningProof_SandboxNeverMarksTheShopConfigured(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
	if !e.sell(t) {
		t.Fatal("sandbox sale not recorded")
	}
	if p := e.proof(t); !p.Complete() || p.Environment != fiscal.CloudEnvSandbox {
		t.Fatalf("the sandbox proof is kept for display, got %+v", p)
	}
	if e.configured(t) {
		t.Fatal("a sandbox proof must never mark the shop configured")
	}
}

// Only a sale with complete evidence, after the start receipt, is a self-test.
func TestSigningProof_WhatIsNotASelfTest(t *testing.T) {
	cases := []struct{ name, status, sign string }{
		{"queue state unknown", `{"status":"ok","environments":["sandbox","production"]}`, pfSigned},
		{"queue out of service", `{"status":"ok","environments":["sandbox","production"],"queue_state":"out_of_service"}`, pfSigned},
		{"provider in failed mode", `{"status":"ok","environments":["sandbox","production"],"queue_state":"ready","failed_mode":true}`, pfSigned},
		{"approved without evidence", pfReady, `{"status":"approved"}`},
		{"no transaction number", pfReady, strings.Replace(pfSigned, `"transaction_number":7,`, "", 1)},
		{"no counter", pfReady, strings.Replace(pfSigned, `"signature_counter":42,`, "", 1)},
		{"no TSE serial number", pfReady, strings.Replace(pfSigned, `"serial_number":"s",`, "", 1)},
		{"no log time", pfReady, strings.Replace(pfSigned, `"log_time":"2025-01-01T08:00:01Z",`, "", 1)},
		{"no algorithm", pfReady, strings.Replace(pfSigned, `,"signature_algorithm":"ecdsa-plain-SHA384"`, "", 1)},
		{"unreachable", pfReady, `{"status":"unreachable"}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newPFEnv(t)
			e.status, e.sign = c.status, c.sign
			e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			if !e.sell(t) {
				t.Fatal("the sale itself must go through: the shop is not live")
			}
			if e.configured(t) || e.proof(t).Complete() {
				t.Fatalf("must not count: configured %v, proof %+v", e.configured(t), e.proof(t))
			}
		})
	}
}

// An account changed while its sale is being signed must not inherit it.
func TestSigningProof_AccountChangedDuringTheSale(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.onSign = func() {
		e.onSign = nil
		e.save(t, pfOtherAccount, cnToken, fiscal.CloudEnvProduction, cnOwnerPIN)
		e.test(t)
	}
	e.sell(t)
	if e.configured(t) || e.proof(t).SelfTestAt != "" {
		t.Fatalf("the new account inherited the old one's sale: %+v", e.proof(t))
	}
}

func TestSigningProof_ClearedWhenTheAccountIsNoLongerTheProvenOne(t *testing.T) {
	cases := []struct {
		name string
		do   func(t *testing.T, e *pfEnv)
	}{
		{"another account", func(t *testing.T, e *pfEnv) {
			e.save(t, pfOtherAccount, cnToken, fiscal.CloudEnvProduction, cnOwnerPIN)
		}},
		{"another environment", func(t *testing.T, e *pfEnv) {
			e.save(t, cnAccountID, cnToken, fiscal.CloudEnvSandbox, cnOwnerPIN)
		}},
		{"account removed", func(t *testing.T, e *pfEnv) { e.post(t, "remove", cnOwnerPIN) }},
		{"provider changed", func(t *testing.T, e *pfEnv) {
			e.do(t, "POST", "/api/settings/fiscal-provider", url.Values{"provider": {fiscal.ProviderNone}, "owner_pin": {cnOwnerPIN}})
		}},
		{"country changed", func(t *testing.T, e *pfEnv) {
			if err := clearFiscalStateForCountryChange(context.Background(), e.dp, "own1", "GB"); err != nil {
				t.Fatal(err)
			}
		}},
		{"started without the account on disk", func(t *testing.T, e *pfEnv) {
			if err := fiscal.NewCloudAccountCredentialStore().Delete(); err != nil {
				t.Fatal(err)
			}
			bootTSECredentialCheck(context.Background(), e.dp)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newPFEnv(t)
			e.goLive(t)
			c.do(t, e)
			if e.configured(t) || e.proof(t).Complete() {
				t.Fatalf("still proven: configured %v, proof %+v", e.configured(t), e.proof(t))
			}
		})
	}
}

// A new token for the same account, and a normal restart, keep the proof: a
// shop that sells must not be stopped by them.
func TestSigningProof_KeptForTheSameAccount(t *testing.T) {
	e := newPFEnv(t)
	e.goLive(t)
	e.save(t, cnAccountID, "another-placeholder", fiscal.CloudEnvProduction, cnOwnerPIN)
	bootTSECredentialCheck(context.Background(), e.dp)
	if !e.configured(t) || !e.proof(t).Complete() {
		t.Fatalf("proof lost: configured %v, proof %+v", e.configured(t), e.proof(t))
	}
}

// An outage of a proven account never stops the shop (ADR-0241 Decision 4.1):
// the sale is recorded, declared as not signed, and the proof stays.
func TestSigningProof_OutageOfAProvenShopKeepsSelling(t *testing.T) {
	for name, answer := range map[string]struct{ status, sign string }{
		"provider unreachable":    {`{"status":"failed","step":"transport"}`, `{"status":"unreachable"}`},
		"provider in failed mode": {`{"status":"ok","queue_state":"ready","failed_mode":true}`, `{"status":"unreachable"}`},
		"provider server error":   {`{"status":"failed","step":"http_status","http_status":503}`, `not json`},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			e.goLive(t)
			e.set(t, fiscal.KeySystemOfRecord, "true")
			e.status, e.sign = answer.status, answer.sign
			e.test(t)
			before := countUnsigned(t, e)
			if !e.sell(t) || !e.sell(t) {
				t.Fatal("an outage stopped a proven shop")
			}
			if got := countUnsigned(t, e); got != before+2 {
				t.Fatalf("sales declared as not signed: %d, want %d", got, before+2)
			}
			if !e.configured(t) || !e.proof(t).Complete() {
				t.Fatal("an outage must not delete the proof")
			}
			e.status, e.sign = pfReady, pfSigned
			if !e.sell(t) || countUnsigned(t, e) != before+2 {
				t.Fatal("after the outage the next sale must be signed again")
			}
		})
	}
}

// An owner who switched the mark off by hand keeps it off: the next signed
// sale must not switch it on again.
func TestSigningProof_NeverReSetsAMarkTheOwnerSwitchedOff(t *testing.T) {
	e := newPFEnv(t)
	e.goLive(t)
	e.set(t, fiscal.SigningDeviceConfiguredKey("DE"), "false")
	e.sell(t)
	if e.configured(t) {
		t.Fatal("a sale re-set the mark the owner had switched off")
	}
}

// ADR-0226 Decision 3 / ADR-0048 Decision 1: only the provider's own refusal
// marks the signer failing, never a missing connection.
func TestSigningProof_FailingOnlyOnTheProvidersOwnRefusal(t *testing.T) {
	failing := func(t *testing.T, e *pfEnv) bool { return e.get(t, fiscal.SigningDeviceFailingSinceKey("DE")) != "" }
	for _, step := range []string{"transport", "http_status", "parse", "not_permitted", "no_credential"} {
		t.Run("not on "+step, func(t *testing.T) {
			e := newPFEnv(t)
			e.goLive(t)
			e.status = `{"status":"failed","step":"` + step + `","http_status":503}`
			e.test(t)
			if failing(t, e) {
				t.Fatalf("step %s must never mark the signer failing", step)
			}
		})
	}
	// A test shows the last queue state the plugin knows, which may be old.
	t.Run("not on a stored queue state", func(t *testing.T) {
		e := newPFEnv(t)
		e.goLive(t)
		e.set(t, fiscal.KeySystemOfRecord, "true")
		e.status = `{"status":"ok","queue_state":"out_of_service"}`
		e.test(t)
		if failing(t, e) || !e.sell(t) {
			t.Fatal("a stored queue state stopped a proven shop")
		}
	})
	for name, c := range map[string]struct {
		answer string
		press  func(*testing.T, *pfEnv)
	}{
		"credential refused": {`{"status":"failed","step":"auth","http_status":401}`, func(t *testing.T, e *pfEnv) { e.test(t) }},
		// A recovery receipt was just answered, so this queue state is fresh.
		"queue out of service after Recover": {"", func(t *testing.T, e *pfEnv) {
			e.status = `{"status":"ok","queue_state":"ready","failed_mode":true}`
			e.test(t)
			// No answer at all: the state beside it is an old one.
			e.status = `{"status":"failed","step":"transport","queue_state":"out_of_service"}`
			e.post(t, "recover", cnOwnerPIN)
			if failing(t, e) {
				t.Fatal("a recovery without an answer must not mark the signer failing")
			}
			// Still in failed mode: the queue answers, so the stored state is old.
			e.status = `{"status":"failed","step":"parse","http_status":201,"queue_state":"out_of_service","failed_mode":true}`
			e.post(t, "recover", cnOwnerPIN)
			if failing(t, e) {
				t.Fatal("a queue in failed mode is an outage, not out of service")
			}
			e.status = `{"status":"failed","step":"parse","http_status":201,"queue_state":"out_of_service"}`
			if rec := e.post(t, "recover", cnOwnerPIN); rec.Code != http.StatusSeeOther {
				t.Fatalf("recover: %d", rec.Code)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			e.goLive(t)
			e.set(t, fiscal.KeySystemOfRecord, "true")
			e.status = c.answer
			c.press(t, e)
			if !failing(t, e) {
				t.Fatal("must mark the signer failing")
			}
			if e.sell(t) {
				t.Fatal("a failing signer must block a real sale")
			}
			e.status = pfReady
			e.test(t)
			if failing(t, e) || !e.configured(t) {
				t.Fatal("a healthy test must clear it and keep the proof")
			}
		})
	}
	t.Run("never before the shop is proven", func(t *testing.T) {
		e := newPFEnv(t)
		e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
		e.status = `{"status":"failed","step":"auth","http_status":401}`
		e.test(t)
		if failing(t, e) {
			t.Fatal("nothing is configured yet, so nothing can be failing")
		}
	})
}

// The proof and the environment are written by the till only: a free-text edit
// or a cloud directive could forge them.
func TestSigningProof_NoEditorMayWriteIt(t *testing.T) {
	e := newPFEnv(t)
	for _, key := range []string{
		"fiscal.signing_provider_proof.de", "fiscal.signing_provider_env.de",
		"fiscal.signing_provider_status.de", "fiscal.signing_provider.de",
		"entitlement.de_fiscal_production", "entitlement.test_shop", // ut-docs#8924: the cloud's answers
	} {
		if !tillOwnedFiscalKey(key) {
			t.Errorf("%s must be refused in the settings editors", key)
		}
		if err := rejectRemoteFiscalPostureWrite(e.dp, key); err == nil {
			t.Errorf("%s must be refused as a cloud directive", key)
		}
	}
	for _, key := range []string{fiscal.KeySystemOfRecord, "store.name"} {
		if tillOwnedFiscalKey(key) {
			t.Errorf("%s must stay editable", key)
		}
	}
}

// The owner sees which of the two steps is missing, and is told before
// removing the account that real sales stop.
func TestSigningProof_ConnectScreenShowsTheSteps(t *testing.T) {
	e := newPFEnv(t)
	page := func() string { return e.do(t, "GET", connectPath, nil).Body.String() }
	const accepted, sellOne, signed = "Start receipt accepted.", "Ring up one ordinary sale", "A sale came back signed."
	const stops = "This till then stops taking real sales"

	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	if b := page(); !strings.Contains(b, accepted) || !strings.Contains(b, sellOne) || strings.Contains(b, signed) || strings.Contains(b, stops) {
		t.Fatal("after the start receipt the screen must ask for one sale")
	}
	e.sell(t)
	if strings.Contains(page(), stops) {
		t.Fatal("a shop that takes no real sales loses none")
	}
	e.set(t, fiscal.KeySystemOfRecord, "true")
	if b := page(); !strings.Contains(b, accepted) || !strings.Contains(b, signed) || strings.Contains(b, sellOne) || !strings.Contains(b, stops) {
		t.Fatal("after the signed sale both steps are done and removing warns")
	}
	e.save(t, cnAccountID, cnToken, fiscal.CloudEnvSandbox, cnOwnerPIN)
	e.test(t)
	if b := page(); !strings.Contains(b, "do not count for real sales") {
		t.Fatal("with the test account the screen must say the steps do not count")
	}
}

// The additional till says why it refuses: the sale belongs on the main till.
func TestSigningProof_AdditionalTillSaysWhy(t *testing.T) {
	e := newPFEnv(t)
	e.goLive(t)
	e.set(t, fiscal.KeySystemOfRecord, "true")
	if _, err := enforceFiscalGate(context.Background(), e.dp); err != nil {
		t.Fatalf("the main till is live: %v", err)
	}
	e.set(t, "sync.primary_url", "https://main.example.test")
	if e.sell(t) {
		t.Fatal("a sale that this till cannot sign was recorded")
	}
	_, err := enforceFiscalGate(context.Background(), e.dp)
	var nc *fiscalNeverConfiguredError
	if !errors.As(err, &nc) || !nc.additionalTill {
		t.Fatalf("gate = %v, want the additional till's own refusal", err)
	}
	if sale, refund := nc.saleKey(), nc.refundKey(); sale != "pos.toast.fiscal_additional_till" || refund != "refund.error.fiscal_additional_till" {
		t.Errorf("texts %q, %q", sale, refund)
	}
	e.set(t, "sync.primary_url", "")
	e.set(t, fiscal.SigningProviderProofKey("DE"), "")
	if _, err := enforceFiscalGate(context.Background(), e.dp); !errors.As(err, &nc) || nc.additionalTill || nc.saleKey() != "pos.toast.fiscal_never_configured" {
		t.Fatalf("a main till without proof = %v", err)
	}
}

// ut-docs#8922: in a market with a signing duty a sale that nothing signed is
// declared like an outage: journal and receipt say so. Whether the add-on is
// gone or has no opinion, and whether the shop is live or practises.
func TestSigningProof_NobodySignedIsDeclared(t *testing.T) {
	gone := func(t *testing.T, e *pfEnv) { plugins.SharedBus(e.dp.Db).Unsubscribe("com.test.signer") }
	silent := func(t *testing.T, e *pfEnv) { e.sign = `{"status":"not-this-terminal"}` }
	for name, tc := range map[string]struct {
		breakIt func(*testing.T, *pfEnv)
		real    string
		outages int
	}{
		"live, add-on gone":       {gone, "true", 1},
		"live, add-on silent":     {silent, "true", 1},
		"practice, add-on gone":   {gone, "false", 0},
		"practice, add-on silent": {silent, "false", 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			e.goLive(t)
			e.set(t, fiscal.KeySystemOfRecord, tc.real)
			tc.breakIt(t, e)
			before := countUnsigned(t, e)
			if !e.sell(t) {
				t.Fatal("the shop must go on selling")
			}
			if n := countUnsigned(t, e) - before; n != 1 {
				t.Errorf("declared %d times, want once", n)
			}
			var id string
			if err := e.dp.Db.QueryRow(`SELECT entity_id FROM audit_log WHERE action = ? ORDER BY rowid DESC LIMIT 1`, fiscalSignGapActionSigning).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if kind := saleFiscalSigningGapKind(context.Background(), data.NewPOSRepo(e.dp.Db), id); kind != fiscalSignGapActionSigning {
				t.Errorf("the receipt has no notice (%q)", kind)
			}
			var outages int
			if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM fiscal_signing_outages WHERE ended_at IS NULL`).Scan(&outages); err != nil {
				t.Fatal(err)
			}
			if outages != tc.outages {
				t.Errorf("%d open outages, want %d", outages, tc.outages)
			}
		})
	}
}

// Other markets have no signer and nothing to declare.
func TestSigningProof_NoSignerElsewhereIsNotDeclared(t *testing.T) {
	for _, o := range []fiscalSignOutcome{fiscalSignNoSigner, fiscalSignNoOpinion} {
		if _, gap := unsignedGap(context.Background(), &common.Deps{}, fiscalSignResult{Outcome: o}); gap {
			t.Errorf("outcome %d declared in a market without a signing duty", o)
		}
	}
}

// firstSale is a shop that takes real sales with a new account: the start
// receipt is accepted, nothing has been signed yet.
func firstSale(t *testing.T) *pfEnv {
	t.Helper()
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.set(t, fiscal.KeySystemOfRecord, "true")
	return e
}

// tenderText tenders the basket with body and returns what the screen gets.
func (e *pfEnv) tenderText(t *testing.T, body string) string {
	t.Helper()
	if !e.dp.Engine.HasItems() {
		if _, err := e.dp.Engine.Scan("ABC"); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Body.String() + rec.Header().Get("HX-Trigger")
}

// ADR-0241 point 5(a): a live shop proves a new account with one sale paid in
// cash. It is recorded only because it came back signed; then all is open.
func TestSigningProof_FirstCashSaleOfALiveShopProvesTheAccount(t *testing.T) {
	e := firstSale(t)
	if !e.sell(t) {
		t.Fatal("the signed cash sale was refused")
	}
	if !e.configured(t) || !e.proof(t).Complete() {
		t.Fatalf("configured %v, proof %+v", e.configured(t), e.proof(t))
	}
	if n := countUnsigned(t, e); n != 0 {
		t.Errorf("%d unsigned sales", n)
	}
	e.sign = `{"status":"unreachable"}`
	if !e.sell(t) {
		t.Error("an outage after the proof must not stop the shop")
	}
}

// Without the whole signature there is no sale, and the owner sees the attempt.
func TestSigningProof_FirstSaleNotSignedIsNotRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		sign   string
		change func(*testing.T, *pfEnv)
		asked  bool
	}{
		"no answer":        {`{"status":"unreachable"}`, nil, true},
		"approved, empty":  {`{"status":"approved"}`, nil, true},
		"no serial number": {strings.Replace(pfSigned, `"serial_number":"s"`, `"serial_number":""`, 1), nil, true},
		"no opinion":       {`{"status":"not-this-terminal"}`, nil, false}, // it said that it signed nothing
		"account changed meanwhile": {pfSigned, func(t *testing.T, e *pfEnv) {
			e.onSign = func() { e.save(t, pfOtherAccount, cnToken, fiscal.CloudEnvProduction, cnOwnerPIN) }
		}, true},
		"signing service does not answer the check": {pfSigned, func(_ *testing.T, e *pfEnv) {
			e.status = `{"status":"failed","step":"transport"}`
		}, false},
		"add-on gone": {pfSigned, func(_ *testing.T, e *pfEnv) { plugins.SharedBus(e.dp.Db).Unsubscribe("com.test.signer") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := firstSale(t)
			e.sign = tc.sign
			if tc.change != nil {
				tc.change(t, e)
			}
			before := countSales(t, e.dp)
			text := e.tenderText(t, `{"payments":[{"method":"cash","amount":120}]}`)
			if countSales(t, e.dp) != before || e.configured(t) || e.proof(t).Complete() {
				t.Fatal("a sale that is not proven to be signed was recorded")
			}
			if !strings.Contains(text, "Give the cash back") {
				t.Errorf("the cashier is not told to give the cash back: %s", text)
			}
			if !e.dp.Engine.HasItems() {
				t.Error("the basket is gone")
			}
			var kept int
			if err := e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'fiscal_signed_no_sale'`).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if (kept == 1) != tc.asked {
				t.Errorf("%d attempts kept, asked %v", kept, tc.asked)
			}
		})
	}
	t.Run("the next attempt can succeed", func(t *testing.T) {
		e := firstSale(t)
		e.sign = `{"status":"unreachable"}`
		if e.sell(t) {
			t.Fatal("recorded")
		}
		e.sign = pfSigned
		if !e.sell(t) || !e.configured(t) {
			t.Fatal("the second attempt was refused")
		}
	})
}

// Everything but one plain cash sale by staff waits for the proof.
func TestSigningProof_FirstSaleIsCashOnly(t *testing.T) {
	asked := false
	refused := func(t *testing.T, e *pfEnv, body string) string {
		t.Helper()
		asked, e.onSign = false, func() { asked = true }
		before := countSales(t, e.dp)
		text := e.tenderText(t, body)
		if countSales(t, e.dp) != before || asked {
			t.Fatalf("recorded %v, asked %v", countSales(t, e.dp) != before, asked)
		}
		return text
	}
	for name, body := range map[string]string{
		"card":          `{"payments":[{"method":"card","amount":120}]}`,
		"cash and card": `{"payments":[{"method":"cash","amount":20},{"method":"card","amount":100}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if text := refused(t, firstSale(t), body); !strings.Contains(text, "paid in cash") {
				t.Errorf("the cashier is not told what to do: %s", text)
			}
		})
	}
	cash := `{"payments":[{"method":"cash","amount":120}]}`
	t.Run("no start receipt", func(t *testing.T) {
		e := firstSale(t)
		e.set(t, fiscal.SigningProviderProofKey("DE"), "")
		refused(t, e, cash)
	})
	t.Run("sandbox account", func(t *testing.T) {
		e := newPFEnv(t)
		e.connect(t, cnAccountID, fiscal.CloudEnvSandbox)
		e.set(t, fiscal.KeySystemOfRecord, "true")
		refused(t, e, cash)
	})
	t.Run("additional till", func(t *testing.T) {
		e := firstSale(t)
		e.set(t, "sync.primary_url", "https://main.example.test")
		refused(t, e, cash)
	})
	t.Run("offline", func(t *testing.T) {
		refused(t, firstSale(t), `{"payments":[{"method":"cash","amount":120}],"offline":true}`)
	})
	t.Run("kiosk", func(t *testing.T) {
		e := firstSale(t)
		in := pos.SaleInput{Payments: []pos.PaymentInput{{MethodID: "cash", Amount: money.FromMinor(120)}}}
		if firstSaleProblem(e.dp, &pos.Service{}, in, in.Payments, "kiosk") == 0 {
			t.Error("a kiosk sale is not made by staff")
		}
	})
	t.Run("refund and cash movement", func(t *testing.T) {
		if _, err := enforceFiscalGate(context.Background(), firstSale(t).dp); err == nil {
			t.Error("the shared gate is open")
		}
	})
}

// ADR-0241 point 6: "real sales" goes off only with the owner's PIN, typed
// for exactly this, after a plain warning; who did it is recorded.
func TestRealSales_OffNeedsTheOwnersPIN(t *testing.T) {
	off := func(e *pfEnv, value, pin string) *httptest.ResponseRecorder {
		f := url.Values{"key": {fiscal.KeySystemOfRecord}, "value": {value}}
		if pin != "" {
			f.Set("override_pin", pin)
		}
		return e.do(t, http.MethodPost, "/api/settings/upsert", f)
	}
	for _, value := range []string{"false", "", "no"} {
		e := newPFEnv(t)
		registerSettings(e.mux, e.dp)
		e.goLive(t)
		e.set(t, fiscal.KeySystemOfRecord, "true")
		rec := off(e, value, "")
		if e.get(t, fiscal.KeySystemOfRecord) != "true" {
			t.Fatalf("value %q: real sales went off without a PIN", value)
		}
		if b := rec.Body.String(); !strings.Contains(b, "elevation-modal") || !strings.Contains(b, "without a real signature") {
			t.Fatalf("value %q: no dialog that says what happens: %s", value, b)
		}
		for _, pin := range []string{"000000", cnMgrPIN} {
			if off(e, value, pin); e.get(t, fiscal.KeySystemOfRecord) != "true" {
				t.Fatalf("PIN %s turned real sales off", pin)
			}
		}
		off(e, value, cnOwnerPIN)
		if got := e.get(t, fiscal.KeySystemOfRecord); got != value {
			t.Fatalf("the owner could not turn real sales off: %q", got)
		}
		var payload string
		if err := e.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = 'system_of_record_changed' ORDER BY rowid DESC LIMIT 1`).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(payload, `"approved_by":"own1"`) || !strings.Contains(payload, `"from":"true"`) || strings.Contains(payload, cnOwnerPIN) {
			t.Errorf("audit %s", payload)
		}
	}
	t.Run("another market is unchanged", func(t *testing.T) {
		e := newPFEnv(t)
		registerSettings(e.mux, e.dp)
		e.goLive(t)
		e.set(t, fiscal.KeySystemOfRecord, "true")
		e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "TR" })
		if off(e, "false", ""); e.get(t, fiscal.KeySystemOfRecord) != "false" {
			t.Error("a market without provider choice got the new question")
		}
	})
	t.Run("never by a cloud directive", func(t *testing.T) {
		e := newPFEnv(t)
		e.goLive(t)
		e.set(t, fiscal.KeySystemOfRecord, "true")
		if err := rejectRemoteFiscalPostureWrite(e.dp, fiscal.KeySystemOfRecord); err == nil {
			t.Error("the cloud could switch real sales without the owner's PIN")
		}
	})
}

// ADR-0241 point 6: a German till that takes no real sales says so above every
// page, for everybody, and it cannot be closed.
func TestRealSales_LastingNoticeWhileOff(t *testing.T) {
	notice := func(e *pfEnv) string {
		registerOnce(e)
		return e.do(t, http.MethodGet, "/ui/test-shop-chip", nil).Body.String()
	}
	e := newPFEnv(t)
	if b := notice(e); !strings.Contains(b, "Not ready for real sales") {
		t.Fatalf("no notice: %q", b)
	}
	e.goLive(t)
	e.set(t, fiscal.KeySystemOfRecord, "true")
	if b := notice(e); strings.TrimSpace(b) != "" {
		t.Errorf("a live shop shows %q", b)
	}
	e.set(t, fiscal.KeySystemOfRecord, "false")
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "GB" })
	if b := notice(e); strings.TrimSpace(b) != "" {
		t.Errorf("a market without a signing duty shows %q", b)
	}
	e.dp.UpdateState(func(s *common.RuntimeState) { s.Country = "DE" })
	e.set(t, "entitlement.test_shop", "true")
	if b := notice(e); !strings.Contains(b, "TEST shop") || strings.Contains(b, "Not ready") {
		t.Errorf("a test shop shows %q", b)
	}
}

var chipOn = map[*pfEnv]bool{}

func registerOnce(e *pfEnv) {
	if !chipOn[e] {
		chipOn[e] = true
		registerTestShopChip(e.mux, e.dp)
	}
}

// ut-docs#8924: "real sales" goes on only while the cloud's switch is on and
// the shop is known not to be a test shop. Turning it off always works.
func TestRealSales_NeedTheCloudSwitch(t *testing.T) {
	for name, c := range map[string]struct {
		sw, test string
		ok       bool
	}{
		"on": {"true", "false", true}, "off": {"false", "false", false}, "never received": {"", "false", false},
		"test shop": {"true", "true", false}, "test shop unknown": {"true", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			registerSettings(e.mux, e.dp)
			e.set(t, "entitlement.de_fiscal_production", c.sw)
			e.set(t, "entitlement.test_shop", c.test)
			e.set(t, keyInvoiceSellerName, "Example Trading GmbH")
			e.set(t, keyInvoiceSellerAddress, "Example Street 1, 10115 Berlin")
			want := map[bool]string{true: "true", false: ""}[c.ok]
			rec := e.do(t, "POST", "/api/settings/upsert", url.Values{"key": {fiscal.KeySystemOfRecord}, "value": {"true"}, "override_pin": {cnOwnerPIN}})
			if got := e.get(t, fiscal.KeySystemOfRecord); got != want {
				t.Fatalf("settings editor: stored %q, want %q (%d %s)", got, want, rec.Code, rec.Body.String())
			}
			if err := rejectRealSalesOn(context.Background(), e.dp, fiscal.KeySystemOfRecord, "1"); (err == nil) != c.ok {
				t.Fatalf("other writers: %v, want allowed=%v", err, c.ok)
			}
			if err := rejectRealSalesOn(context.Background(), e.dp, fiscal.KeySystemOfRecord, "false"); err != nil {
				t.Fatalf("turning real sales off: %v", err)
			}
		})
	}
}

// allowRealSigning is what the cloud tells a live shop whose switch is on.
func allowRealSigning(t *testing.T, dp *common.Deps) {
	t.Helper()
	if err := dp.Settings.SetMany(context.Background(), map[string]string{"entitlement.de_fiscal_production": "true", "entitlement.test_shop": "false"}); err != nil {
		t.Fatal(err)
	}
}

// ut-docs#8924: with the switch off nothing gets through, also not the first
// cash sale, and the till says that it is the switch.
func TestRealSigningOff_SaysWhy(t *testing.T) {
	for name, live := range map[string]bool{"proven shop": true, "new account": false} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			if live {
				e.goLive(t)
			} else {
				e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			}
			e.set(t, fiscal.KeySystemOfRecord, "true")
			e.set(t, "entitlement.de_fiscal_production", "false")
			before := countSales(t, e.dp)
			text := e.tenderText(t, `{"payments":[{"method":"cash","amount":120}]}`)
			if countSales(t, e.dp) != before || !strings.Contains(text, "Real signing is not switched on for this shop") {
				t.Errorf("%d sales, %s", countSales(t, e.dp)-before, text)
			}
			registerOnce(e)
			e.set(t, fiscal.KeySystemOfRecord, "false")
			if b := e.do(t, http.MethodGet, "/ui/test-shop-chip", nil).Body.String(); !strings.Contains(b, "Not ready for real sales") || !strings.Contains(b, "Universal Till has not switched on real signing") {
				t.Errorf("notice %q", b)
			}
			e.set(t, "entitlement.de_fiscal_production", "true")
			if b := e.do(t, http.MethodGet, "/ui/test-shop-chip", nil).Body.String(); strings.Contains(b, "Universal Till has not") {
				t.Errorf("switch on, notice %q", b)
			}
		})
	}
}

// ut-docs#8922: the check before the first cash sale holds a customer, so it
// gets the limit of a signature, not the longer one of the Test button.
func TestFirstSale_TheCheckHasTheLimitOfASignature(t *testing.T) {
	e := newPFEnv(t)
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	allowRealSigning(t, e.dp)
	e.set(t, fiscal.KeySystemOfRecord, "true")
	var left time.Duration
	e.onStatus = func(ctx context.Context) {
		if at, ok := ctx.Deadline(); ok {
			left = time.Until(at)
		}
	}
	e.sell(t)
	if left <= 0 || left > fiscalSignAskBudget {
		t.Fatalf("the check may take %v, want at most %v", left, fiscalSignAskBudget)
	}
}

// The refusal names what is wrong with this sale, and a refund before the first
// signed sale says that this sale is missing, not that there is no signer.
func TestSigningProof_TheRefusalNamesTheReason(t *testing.T) {
	e := firstSale(t)
	cash := func() (pos.SaleInput, []pos.PaymentInput) {
		p := []pos.PaymentInput{{MethodID: "cash", Amount: money.FromMinor(120)}}
		return pos.SaleInput{SaleType: "sale", Currency: "EUR", Payments: p}, p
	}
	for want, spoil := range map[string]func(*pos.SaleInput, []pos.PaymentInput){
		"pos.toast.fiscal_first_sale_cash": func(_ *pos.SaleInput, p []pos.PaymentInput) { p[0].MethodID = "card" },
		"pos.toast.fiscal_first_sale_tip":  func(_ *pos.SaleInput, p []pos.PaymentInput) { p[0].TipAmount = money.FromMinor(20) },
		"pos.toast.fiscal_first_sale_voucher": func(in *pos.SaleInput, _ []pos.PaymentInput) {
			in.VoucherIssues = []pos.VoucherIssueInput{{Amount: 500}}
		},
	} {
		in, p := cash()
		spoil(&in, p)
		_, refused := enforceFiscalGate(t.Context(), e.dp)
		var nc *fiscalNeverConfiguredError
		if _, err := beginFirstSale(t.Context(), e.dp, e.dp.Engine, in, p, "own1", refused); !errors.As(err, &nc) || nc.saleKey() != want {
			t.Errorf("%s: %v", want, err)
		}
	}
	in, p := cash()
	p[0].VoucherID = "GS-1"
	_, refused := enforceFiscalGate(t.Context(), e.dp)
	var nc *fiscalNeverConfiguredError
	if _, err := beginFirstSale(t.Context(), e.dp, e.dp.Engine, in, p, "own1", refused); !errors.As(err, &nc) || nc.saleKey() != "pos.toast.fiscal_first_sale_voucher" {
		t.Errorf("paid with a voucher: %v", err)
	}
	if !errors.As(refused, &nc) || nc.refundKey() != "refund.error.fiscal_first_sale" {
		t.Errorf("a refund before the first signed sale says %q", nc.refundKey())
	}
	e.set(t, "entitlement.de_fiscal_production", "false")
	if _, off := enforceFiscalGate(t.Context(), e.dp); !errors.As(off, &nc) || nc.refundKey() != "refund.error.fiscal_real_signing_off" {
		t.Error("with the switch off the refund says something else")
	}
}
