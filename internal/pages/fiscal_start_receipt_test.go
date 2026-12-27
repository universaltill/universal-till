package pages

import (
	"html"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/fiscal"
)

// ut-docs#8923: the owner starts a live signing queue, once, with the PIN.

const (
	srNotStarted = `{"status":"ok","environments":["sandbox","production"]}`
	srStarted    = `{"status":"ok","environments":["sandbox","production"],"queue_state":"initial_operation_sent"}`
)

func (e *pfEnv) page(t *testing.T) string {
	t.Helper()
	return e.do(t, "GET", connectPath, nil).Body.String()
}

func TestStartReceipt_OwnerStartsALiveQueue(t *testing.T) {
	e := newPFEnv(t)
	allowRealSigning(t, e.dp)
	e.status = srNotStarted
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	if e.proof(t).StartReceiptAt != "" {
		t.Fatal("a test alone counts as the start receipt")
	}
	if !strings.Contains(e.page(t), connectAPI+"/start") {
		t.Fatal("no start card for a live account that passed the test")
	}
	for _, pin := range []string{"", cnMgrPIN} {
		if rec := e.post(t, "start", pin); rec.Code != 403 {
			t.Errorf("PIN %q: %d", pin, rec.Code)
		}
	}
	if len(cnAudit(t, e.dp, "start_receipt_requested")) != 0 || e.proof(t).StartReceiptAt != "" {
		t.Fatal("started without the owner PIN")
	}
	e.status = srStarted
	if body := e.follow(t, e.post(t, "start", cnOwnerPIN)); !strings.Contains(body, en("settings.fiscal_connect.proof.start_receipt")) || strings.Contains(body, connectAPI+"/start") {
		t.Error("the page does not show the accepted start receipt")
	}
	if e.proof(t).StartReceiptAt == "" {
		t.Error("the accepted start receipt is not kept")
	}
	asked, result := cnAudit(t, e.dp, "start_receipt_requested"), cnAudit(t, e.dp, "start_receipt_result")
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "own1 ") || len(result) != 1 || !strings.Contains(result[0], `"ok":true`) || strings.Contains(asked[0]+result[0], cnToken) {
		t.Errorf("audit: %v %v", asked, result)
	}
	if rec := e.post(t, "start", cnOwnerPIN); rec.Code != 409 {
		t.Errorf("a second start: %d", rec.Code)
	}
}

func TestStartReceipt_NotAcceptedCanBeRepeated(t *testing.T) {
	e := newPFEnv(t)
	allowRealSigning(t, e.dp)
	e.status = srNotStarted
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.status = `{"status":"failed","step":"http_status","http_status":503,"environments":["sandbox","production"]}`
	if body := e.follow(t, e.post(t, "start", cnOwnerPIN)); !strings.Contains(body, en("settings.fiscal_connect.start.failed")) || !strings.Contains(body, connectAPI+"/start") {
		t.Error("the failure is not shown, or the card is gone")
	}
	if e.proof(t).StartReceiptAt != "" {
		t.Error("a failed start counts")
	}
	if res := cnAudit(t, e.dp, "start_receipt_result"); len(res) != 1 || !strings.Contains(res[0], `"ok":false`) {
		t.Errorf("audit: %v", res)
	}
}

// A queue that is closed for good cannot be started again: the shop needs a new
// CashBox, and the page says so.
func TestStartReceipt_ClosedQueueNeedsANewAccount(t *testing.T) {
	e := newPFEnv(t)
	allowRealSigning(t, e.dp)
	e.status = srNotStarted
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	e.status = `{"status":"ok","environments":["sandbox","production"],"queue_state":"out_of_service","queue_reason":"queue_closed"}`
	if body := e.follow(t, e.post(t, "start", cnOwnerPIN)); !strings.Contains(body, en("settings.fiscal_connect.step.queue_closed")) {
		t.Error("the page does not say that a new CashBox is needed")
	}
	if e.proof(t).StartReceiptAt != "" {
		t.Error("a closed queue counts as started")
	}
}

func TestStartReceipt_OnlyForALiveAccountThatMaySign(t *testing.T) {
	for name, prepare := range map[string]func(*pfEnv){
		"test environment": func(e *pfEnv) { e.connect(t, cnAccountID, fiscal.CloudEnvSandbox) },
		"switch off": func(e *pfEnv) {
			e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			e.set(t, "entitlement.de_fiscal_production", "false")
		},
		"test shop": func(e *pfEnv) {
			e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			e.set(t, "entitlement.test_shop", "true")
		},
		"last test failed": func(e *pfEnv) {
			e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
			e.status = `{"status":"failed","step":"auth","http_status":401}`
			e.test(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newPFEnv(t)
			allowRealSigning(t, e.dp)
			e.status = srNotStarted
			prepare(e)
			if strings.Contains(e.page(t), connectAPI+"/start") {
				t.Error("the start card is shown")
			}
			if rec := e.post(t, "start", cnOwnerPIN); rec.Code != 409 {
				t.Errorf("start answered %d", rec.Code)
			}
			if len(cnAudit(t, e.dp, "start_receipt_requested")) != 0 {
				t.Error("the signer was asked")
			}
		})
	}
}

// The export takes the shop's name, address and numbers from the provider's
// portal, and the till cannot read them there (ut-docs#8926). So the owner says
// that they are right before the live service is started, next to what the till
// has.
func TestStartReceipt_TheOwnerConfirmsThePortalDetails(t *testing.T) {
	e := newPFEnv(t)
	allowRealSigning(t, e.dp)
	e.set(t, keyInvoiceSellerName, "Example Trading GmbH")
	e.set(t, keyInvoiceSellerAddress, "Example Street 1, 10115 Berlin")
	e.status = srNotStarted
	e.connect(t, cnAccountID, fiscal.CloudEnvProduction)
	body := html.UnescapeString(e.page(t))
	for _, want := range []string{`name="details_checked"`, "Example Trading GmbH", "Example Street 1", en("settings.fiscal_connect.start.details_check")} {
		if !strings.Contains(body, want) {
			t.Errorf("the start card lacks %q", want)
		}
	}
	// The tax number: what was typed at setup, or that there is none.
	none := en("settings.fiscal_connect.start.not_entered")
	if n := strings.Count(body, none); n != 2 { // tax number and VAT number
		t.Errorf("%d details marked as not entered, want 2", n)
	}
	if err := saveTSEProvisioningState(t.Context(), e.dp, &tseProvisioningState{Status: tseStatusPendingKickoff, Country: "DE", Identity: tseBusinessIdentity{TaxNumber: "12/345/67890"}}); err != nil {
		t.Fatal(err)
	}
	if body := e.page(t); !strings.Contains(body, "12/345/67890") || strings.Count(body, none) != 1 {
		t.Error("the tax number from setup is not shown")
	}
	e.status = srStarted
	rec := e.do(t, "POST", connectAPI+"/start", url.Values{"owner_pin": {cnOwnerPIN}})
	if rec.Code != 422 || !strings.Contains(bodyText(rec), en("settings.fiscal_connect.start.details_missing")) {
		t.Errorf("started without the confirmation: %d", rec.Code)
	}
	if e.proof(t).StartReceiptAt != "" || len(cnAudit(t, e.dp, "start_receipt_requested")) != 0 {
		t.Fatal("a start receipt was asked for")
	}
	e.follow(t, e.post(t, "start", cnOwnerPIN))
	if asked := cnAudit(t, e.dp, "start_receipt_requested"); len(asked) != 1 || !strings.Contains(asked[0], `"details_checked":true`) {
		t.Errorf("audit %v", asked)
	}
}
