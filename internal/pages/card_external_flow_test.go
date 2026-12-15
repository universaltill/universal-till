package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
)

// ut-docs#6755: the shop's own card terminal (ADR-0205 §7).

func addExternal(t *testing.T, dpRepo *data.CardReaderRepo, name string) data.CardReader {
	t.Helper()
	c, err := dpRepo.Create(context.Background(), data.CardReader{Name: name, MethodKey: data.PaymentMethodCardExternal, Kind: data.CardReaderKindExternal})
	if err != nil {
		t.Fatalf("add external: %v", err)
	}
	return c
}

func postExtTenderForm(t *testing.T, mux *http.ServeMux, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/pos/tender", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func extForm(reader, auth, last4 string) url.Values {
	return url.Values{"method": {"card_external"}, "amount": {"120"}, "reader": {reader}, "auth_code": {auth}, "last4": {last4}}
}

func TestExternalTender_FormPaidStoresFieldsAndAuditsWithoutThem(t *testing.T) {
	mux, dp := readerRig(t)
	ext := addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	scan(t, dp)
	rec := postExtTenderForm(t, mux, extForm(ext.ID, "AB12CD", "4242"))
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d %s", rec.Code, rec.Body.String())
	}
	var method, term, auth, pan string
	if err := dp.Db.QueryRow(`SELECT method_id, COALESCE(terminal_id,''), COALESCE(auth_code,''), COALESCE(masked_pan,'') FROM payments`).Scan(&method, &term, &auth, &pan); err != nil {
		t.Fatal(err)
	}
	if method != "card_external" || term != ext.ReaderRef || auth != "AB12CD" || pan != "•••• 4242" {
		t.Fatalf("payment = %q %q %q %q", method, term, auth, pan)
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM audit_log WHERE action='external_card_tender'`); n != 1 {
		t.Fatalf("audit rows = %d", n)
	}
	var payload string
	if err := dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='external_card_tender'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if leak := auditCardFieldLeak(t, payload); leak != "" || !strings.Contains(payload, `"has_auth_code":true`) {
		t.Fatalf("audit payload = %s (%s)", payload, leak)
	}
}

// auditCardFieldLeak reports the first card field the audit payload holds: a
// key that names one, or any key or value (nested objects, arrays and numbers
// included) containing the test's last4 or auth code. Only the top-level
// reader_row_id is exempt: it is a random UUID that can contain "4242" by
// chance, which made a raw substring check on the payload flaky (ut-docs#7494).
func auditCardFieldLeak(t *testing.T, payload string) string {
	t.Helper()
	var fields map[string]any
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		t.Fatalf("audit payload is not a JSON object: %v: %s", err, payload)
	}
	delete(fields, "reader_row_id")
	return cardLeakIn("", fields)
}

func cardLeakIn(path string, v any) string {
	forbiddenKeys := []string{"last4", "auth_code", "masked_pan", "pan", "card_number", "cvv", "cvc", "track", "bin", "expiry"}
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			for _, f := range forbiddenKeys {
				if strings.EqualFold(k, f) {
					return "key " + path + k
				}
			}
			if strings.Contains(k, "4242") || strings.Contains(k, "AB12CD") {
				return "key " + path + k
			}
			if leak := cardLeakIn(path+k+".", child); leak != "" {
				return leak
			}
		}
	case []any:
		for _, child := range x {
			if leak := cardLeakIn(path+"[].", child); leak != "" {
				return leak
			}
		}
	default:
		if s := fmt.Sprint(x); strings.Contains(s, "4242") || strings.Contains(s, "AB12CD") {
			return "value at " + strings.TrimSuffix(path, ".")
		}
	}
	return ""
}

// ut-docs#7494: a reader_row_id that happens to contain "4242" is not card data.
func TestAuditCardFieldLeak_IgnoresIDsContainingLast4(t *testing.T) {
	clean := `{"amount_minor":120,"has_auth_code":true,"has_last4":true,"reader_row_id":"6e4242f8-cca9-4178-879d-8ec0cc334a64"}`
	if leak := auditCardFieldLeak(t, clean); leak != "" {
		t.Fatalf("clean payload flagged: %s", leak)
	}
	for _, bad := range []string{
		`{"amount_minor":120,"last4":"0000"}`,
		`{"amount_minor":120,"auth_code":""}`,
		`{"amount_minor":120,"masked_pan":"x"}`,
		`{"amount_minor":120,"note":"4242"}`,
		`{"amount_minor":120,"note":"•••• 4242"}`,
		`{"amount_minor":120,"ref":"AB12CD"}`,
		`{"amount_minor":120,"note":"card 4242"}`,
		`{"amount_minor":120,"ref":"AB12CD-1"}`,
		`{"amount_minor":120,"x":{"y":"4242"}}`,
		`{"amount_minor":120,"x":{"Last4":"0000"}}`,
		`{"amount_minor":120,"x":[{"v":4242}]}`,
		`{"amount_minor":120,"n":4242}`,
	} {
		if auditCardFieldLeak(t, bad) == "" {
			t.Errorf("leak not caught: %s", bad)
		}
	}
}

func TestExternalTender_EmptyFieldsStillCompletes(t *testing.T) {
	mux, dp := readerRig(t)
	ext := addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	scan(t, dp)
	if rec := postExtTenderForm(t, mux, extForm(ext.ID, "", "")); rec.Code != http.StatusOK {
		t.Fatalf("tender = %d %s", rec.Code, rec.Body.String())
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM payments WHERE method_id='card_external' AND COALESCE(auth_code,'')='' AND COALESCE(masked_pan,'')=''`); n != 1 {
		t.Fatalf("payment row not as expected: %d", n)
	}
	var payload string
	_ = dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='external_card_tender'`).Scan(&payload)
	if !strings.Contains(payload, `"has_auth_code":false`) || !strings.Contains(payload, `"has_last4":false`) {
		t.Fatalf("audit payload = %s", payload)
	}
}

func TestExternalTender_InvalidFieldsAre422AndRecordNothing(t *testing.T) {
	mux, dp := readerRig(t)
	ext := addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	scan(t, dp)
	for name, form := range map[string]url.Values{"last4": extForm(ext.ID, "", "42x2"), "auth": extForm(ext.ID, "AB-12", "")} {
		rec := postExtTenderForm(t, mux, form)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		if code, _ := errCode(t, rec.Body.String()); code != "card_reader.external.invalid" {
			t.Errorf("%s: code %q", name, code)
		}
	}
	if countRows(t, dp, `SELECT COUNT(*) FROM sales`) != 0 || countRows(t, dp, `SELECT COUNT(*) FROM payments`) != 0 {
		t.Fatal("invalid fields must record nothing")
	}
	if len(dp.Engine.Basket().Lines) != 1 {
		t.Fatal("basket must be untouched")
	}
}

func TestExternalTender_WithoutExternalRowIs409(t *testing.T) {
	mux, dp := readerRig(t)
	scan(t, dp)
	rec := postExtTenderForm(t, mux, extForm("", "", ""))
	if rec.Code != http.StatusConflict {
		t.Fatalf("no row: %d %s", rec.Code, rec.Body.String())
	}
	if code, _ := errCode(t, rec.Body.String()); code != "reader_required" {
		t.Errorf("code %q", code)
	}
	if countRows(t, dp, `SELECT COUNT(*) FROM payments`) != 0 {
		t.Fatal("nothing may be recorded")
	}
}

func TestExternalTender_FieldsIgnoredForOtherMethods(t *testing.T) {
	mux, dp := readerRig(t)
	scan(t, dp)
	form := url.Values{"method": {"cash"}, "amount": {"120"}, "auth_code": {"AB12CD"}, "last4": {"4242"}}
	if rec := postExtTenderForm(t, mux, form); rec.Code != http.StatusOK {
		t.Fatalf("cash = %d %s", rec.Code, rec.Body.String())
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM payments WHERE COALESCE(auth_code,'')='' AND COALESCE(masked_pan,'')=''`); n != 1 {
		t.Fatalf("stray fields stored: %d", n)
	}
}

// ut-docs#6755 review F3: a JSON/split leg cannot do the Paid/Declined step, so
// it is refused (4xx) even when exactly one external row would be auto-picked.
func TestExternalTender_SplitJSONRefusesExternalLeg(t *testing.T) {
	mux, dp := readerRig(t)
	ext := addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	scan(t, dp)
	for _, reader := range []string{"", ext.ID} {
		rec := postTender(t, mux, tenderBody(leg("cash", 50, ""), leg("card_external", 70, reader)))
		if rec.Code < 400 || rec.Code >= 500 {
			t.Fatalf("split with external leg (reader %q) = %d %s", reader, rec.Code, rec.Body.String())
		}
	}
	if n := countRows(t, dp, `SELECT COUNT(*) FROM payments`); n != 0 {
		t.Fatalf("payments recorded: %d", n)
	}
}

func TestExternalTender_NotOfferedInSplitOrSettingsLists(t *testing.T) {
	in := []data.PaymentMethod{{ID: "cash"}, {ID: "card_external"}, {ID: "card"}}
	got := withoutExternalCardMethod(in)
	if len(got) != 2 || got[0].ID != "cash" || got[1].ID != "card" {
		t.Fatalf("got %+v", got)
	}
	if len(in) != 3 {
		t.Fatal("input mutated")
	}
}

func TestReaderEligible_ExternalFailsClosedOnMethod(t *testing.T) {
	ok := data.CardReader{Kind: data.CardReaderKindExternal, Transport: data.CardReaderTransportNone, MethodKey: data.PaymentMethodCardExternal}
	if !readerEligible(ok, readerSourcePOS) {
		t.Fatal("external+card_external must be eligible on the till")
	}
	bad := ok
	bad.MethodKey = "sumup"
	if readerEligible(bad, readerSourcePOS) {
		t.Fatal("external kind with a plugin method must be refused")
	}
	other := ok
	other.Kind, other.Transport = data.CardReaderKindCloud, data.CardReaderTransportInternet
	if readerEligible(other, readerSourcePOS) {
		t.Fatal("card_external with a non-external kind must be refused")
	}
}

func TestCardReaderGrid_ExternalIsNeverItsOwnButton(t *testing.T) {
	_, dp := readerRig(t)
	ctx := context.Background()
	grid := []data.PaymentMethod{{ID: "cash"}, {ID: "card"}, {ID: "card_external"}}
	got, v := cardReaderGrid(ctx, dp, grid, "")
	if len(got) != 2 || v.Show {
		t.Fatalf("no row: grid %v show %v", got, v.Show)
	}
	addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	got, v = cardReaderGrid(ctx, dp, grid, "")
	if !v.Show || !v.LegacyCard {
		t.Fatalf("with row: show %v legacy %v", v.Show, v.LegacyCard)
	}
	for _, m := range got {
		if m.ID == "card_external" {
			t.Fatal("card_external must not be a grid button")
		}
	}
}

func TestExternalSettings_AddNeedsManagerAndNoPlugin(t *testing.T) {
	mux, dp := authRig(t)
	form := url.Values{"kind": {"external"}, "name": {"My terminal"}}
	if rec := postReaderForm(t, mux, "/settings/card-readers", "cashier", form); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d", rec.Code)
	}
	if rec := postReaderForm(t, mux, "/settings/card-readers", "manager", form); rec.Code != http.StatusOK {
		t.Fatalf("manager = %d %s", rec.Code, rec.Body.String())
	}
	rows, _ := data.NewCardReaderRepo(dp.Db).ListActive(context.Background())
	if len(rows) != 1 || rows[0].Kind != data.CardReaderKindExternal || rows[0].PluginID != "" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestExternalPicker_ListsReadyRowWithoutPlugin(t *testing.T) {
	mux, dp := pickerRig(t)
	addExternal(t, data.NewCardReaderRepo(dp.Db), "Counter")
	body := getPickerHTML(t, mux, "?source=pos")
	for _, want := range []string{`data-kind="external"`, "Works without internet", `data-state="ready"`, `id="card-reader-external"`} {
		if !strings.Contains(body, want) {
			t.Errorf("picker lacks %q", want)
		}
	}
}

func TestPaymentMethodKey_CardExternal(t *testing.T) {
	if k, ok := httpx.PaymentMethodKey("card_external"); !ok || k != "tender.card_external" {
		t.Fatalf("got %q %v", k, ok)
	}
}
