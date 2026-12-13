package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/money"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7104 (ADR-0136 D9.8): while one refund of a sale is open (asked,
// captured, unknown or warned) a different refund of that sale is refused
// before the TSE start and the provider. Sale "ABC" = 240; qty_0=1 refunds 120.

const unknownRefundBody = `{"decline_code":"refund_outcome_unknown"}`

func (r *refCardRig) postRefundForm(t *testing.T, receipt, attemptID string, qty int, leg, method string) *httptest.ResponseRecorder {
	t.Helper()
	f := url.Values{"receipt": {receipt}, "qty_0": {string(rune('0' + qty))}, "method": {method}}
	if leg != "" {
		f.Set("refund_leg", leg)
	}
	if attemptID != "" {
		f.Set("refund_attempt_id", attemptID)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func (r *refCardRig) setUnknown() {
	r.setRefundError(&plugins.HandlerExitError{Code: 2, Stdout: json.RawMessage(unknownRefundBody)})
}

// openRig sells one 240 sale over two demopay payments and leaves a refund of
// the first one unknown. It returns the receipt, the leg ids, the fiscal-start
// counter (reset) and the first refund's attempt id.
func openRig(t *testing.T) (rig *refCardRig, receipt string, ids []string, starts *atomic.Int32) {
	t.Helper()
	rig = newChoiceRig(t)
	starts = new(atomic.Int32)
	t.Cleanup(func() { plugins.SharedBus(rig.dp.Db).ResetSubscribers() })
	subscribeFiscalSignStartHandler(t, rig.dp, "com.test.fiscal-start-7104", func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		var p map[string]any
		_ = json.Unmarshal(ev.Payload, &p)
		if p["sale_type"] == "return" {
			starts.Add(1)
		}
		return json.RawMessage(`{"status":"acknowledged","tx_id":"tx-7104","tx_revision":1}`), nil
	})
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt = rig.receiptNo(t, 1)
	ids = legPaymentIDs(t, rig, receipt)
	rig.dp.WaitForAsyncWork()
	rig.setUnknown()
	if rec := rig.postRefundForm(t, receipt, "att-A", 1, ids[0], "demopay"); rec.Code < 400 {
		t.Fatalf("first refund = %d, want a failure leaving it unknown", rec.Code)
	}
	if l := rig.refundLegs(t, data.LegUnknown); len(l) != 1 {
		t.Fatalf("unknown legs = %+v, want 1", l)
	}
	rig.dp.WaitForAsyncWork()
	starts.Store(0)
	return rig, receipt, ids, starts
}

func (r *refCardRig) journalRows(t *testing.T) int {
	return r.count(t, `SELECT COUNT(*) FROM payment_leg_journal`)
}

func assertOtherRefundRefused(t *testing.T, rig *refCardRig, rec *httptest.ResponseRecorder, starts *atomic.Int32, asks, rows int) {
	t.Helper()
	if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_open")) {
		t.Fatalf("refund = %d %s, want 409 other_refund_open", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := len(rig.refunds()); n != asks {
		t.Fatalf("provider hook calls = %d, want still %d", n, asks)
	}
	if n := rig.journalRows(t); n != rows {
		t.Fatalf("journal rows = %d, want %d (no write)", n, rows)
	}
	if n := returnCount(t, rig); n != 0 {
		t.Fatalf("return sales = %d, want 0", n)
	}
	if n := starts.Load(); n != 0 {
		t.Fatalf("fiscal.sign.start fired %d time(s), want 0", n)
	}
}

func TestRefund_OtherPaymentWhileUnknown_Refused_7104(t *testing.T) {
	rig, receipt, ids, starts := openRig(t)
	rows := rig.journalRows(t)
	rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
	assertOtherRefundRefused(t, rig, rec, starts, 1, rows)
}

func TestRefund_ChangedQtyWhileUnknown_Refused_7104(t *testing.T) {
	rig, receipt, _, starts := openRig(t)
	rows := rig.journalRows(t)
	// Same attempt id, quantity 2 over all payments: another payload, another key.
	rec := rig.postRefundForm(t, receipt, "att-A", 2, "", "demopay")
	assertOtherRefundRefused(t, rig, rec, starts, 1, rows)
}

func TestRefund_OtherMethodCashWhileUnknown_Refused_7104(t *testing.T) {
	rig, receipt, _, starts := openRig(t)
	rows := rig.journalRows(t)
	rec := rig.postRefundForm(t, receipt, "att-C", 1, "", "cash")
	assertOtherRefundRefused(t, rig, rec, starts, 1, rows)
}

func TestRefund_SameRefundStillReasks_7104(t *testing.T) {
	rig, receipt, ids, starts := openRig(t)
	refundErrOverrides.Delete(rig.dp.Db)
	rec := rig.postRefundForm(t, receipt, "att-A", 1, ids[0], "demopay")
	if rec.Code >= 400 {
		t.Fatalf("same refund = %d %s, want it re-asked", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := len(rig.refunds()); n != 2 {
		t.Fatalf("provider hook calls = %d, want 2", n)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("fiscal.sign.start = %d, want 1", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
}

func TestRefund_UnblockedAfterSettledResolvedDeclined_7104(t *testing.T) {
	for _, c := range []string{"settled", "resolved", "declined"} {
		t.Run(c, func(t *testing.T) {
			rig, receipt, ids, _ := openRig(t)
			repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
			cur := rig.refundLegs(t, data.LegUnknown)[0]
			switch c {
			case "settled":
				refundErrOverrides.Delete(rig.dp.Db)
				if rec := rig.postRefundForm(t, receipt, "att-A", 1, ids[0], "demopay"); rec.Code >= 400 {
					t.Fatalf("settling refund = %d %s", rec.Code, rec.Body.String())
				}
			case "resolved":
				e := cur
				e.State, e.Reason = data.LegWarned, ""
				if err := repo.Append(context.Background(), e); err != nil {
					t.Fatal(err)
				}
				e.State = data.LegResolved
				if err := repo.Append(context.Background(), e); err != nil {
					t.Fatal(err)
				}
			case "declined":
				// A clean decline of a different key: seed it as the only leg.
				rig.exec(t, `DELETE FROM payment_leg_journal`)
				key := data.RefundLegKey(rig.saleID(t, 1), "demopay", "att-D:0123456789abcdef")
				for _, s := range []string{data.LegAsked, data.LegDeclined} {
					if err := repo.Append(context.Background(), data.LegEntry{RequestID: key, State: s, MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			refundErrOverrides.Delete(rig.dp.Db)
			before := len(rig.refunds())
			rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
			if rec.Code >= 400 {
				t.Fatalf("refund B = %d %s, want it to go through", rec.Code, rec.Body.String())
			}
			if n := len(rig.refunds()); n != before+1 {
				t.Fatalf("provider hook calls = %d, want %d", n, before+1)
			}
		})
	}
}

func TestRefund_EachOpenStateBlocks_7104(t *testing.T) {
	cases := []struct {
		name   string
		chain  []string
		blocks bool
	}{
		{"asked", []string{data.LegAsked}, true},
		{"captured", []string{data.LegAsked, data.LegCaptured}, true},
		{"unknown", []string{data.LegAsked, data.LegUnknown}, true},
		{"warned", []string{data.LegAsked, data.LegUnknown, data.LegWarned}, true},
		{"declined", []string{data.LegAsked, data.LegDeclined}, false},
		{"settled", []string{data.LegAsked, data.LegCaptured, data.LegSettled}, false},
		{"resolved", []string{data.LegAsked, data.LegUnknown, data.LegWarned, data.LegResolved}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newChoiceRig(t)
			rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
			receipt := rig.receiptNo(t, 1)
			ids := legPaymentIDs(t, rig, receipt)
			repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
			key := data.RefundLegKey(rig.saleID(t, 1), "demopay", "att-S:0123456789abcdef")
			for _, s := range c.chain {
				if err := repo.Append(context.Background(), data.LegEntry{RequestID: key, State: s, MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}); err != nil {
					t.Fatal(err)
				}
			}
			rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
			if c.blocks {
				if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_open")) {
					t.Fatalf("refund = %d %s, want 409 other_refund_open", rec.Code, rec.Body.String())
				}
				if n := len(rig.refunds()); n != 0 {
					t.Fatalf("provider asked %d time(s)", n)
				}
			} else if rec.Code >= 400 {
				t.Fatalf("refund = %d %s, want it allowed", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRefund_OtherSaleDoesNotBlock_7104(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	key := data.RefundLegKey("some-other-sale", "demopay", "att-S:0123456789abcdef")
	for _, s := range []string{data.LegAsked, data.LegUnknown} {
		if err := repo.Append(context.Background(), data.LegEntry{RequestID: key, State: s, MethodID: "demopay", AmountMinor: 120, Currency: "GBP"}); err != nil {
			t.Fatal(err)
		}
	}
	if rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay"); rec.Code >= 400 {
		t.Fatalf("refund = %d %s, want it allowed", rec.Code, rec.Body.String())
	}
}

func TestRefund_JournalReadFails_503_7104(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	rig.exec(t, `ALTER TABLE payment_leg_journal RENAME TO payment_leg_journal_gone`)
	rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(bodyText(rec), enText(t, "refund.error.journal_unavailable")) {
		t.Fatalf("refund = %d %s, want 503 journal_unavailable", rec.Code, rec.Body.String())
	}
	if n := len(rig.refunds()); n != 0 {
		t.Fatalf("provider asked %d time(s)", n)
	}
}

// The renamed-table test above cannot tell the new open-leg read from the
// same-key Latest read. Here Latest works (the new key has no row) and only the
// open-leg scan meets a row it cannot read: it must fail closed with 503.
func TestRefund_OpenLegScanFails_503_7104(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	var saleID string
	if err := rig.dp.Db.QueryRow(`SELECT id FROM sales WHERE receipt_no = ?`, receipt).Scan(&saleID); err != nil {
		t.Fatal(err)
	}
	// amount_minor has INTEGER affinity, so the text stays text and Scan into int64 fails.
	rig.exec(t, `INSERT INTO payment_leg_journal (request_id, state, method_id, amount_minor, currency, at)
VALUES ('refund:`+saleID+`:demopay:poison:0123456789abcdef', 'unknown', 'demopay', 'not-a-number', 'EUR', '2026-01-01T00:00:00Z')`) // fixed-date:ok never read against a clock
	rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(bodyText(rec), enText(t, "refund.error.journal_unavailable")) {
		t.Fatalf("refund = %d %s, want 503 journal_unavailable", rec.Code, rec.Body.String())
	}
	if n := len(rig.refunds()); n != 0 {
		t.Fatalf("provider asked %d time(s)", n)
	}
}

var attemptIDField = regexp.MustCompile(`name="refund_attempt_id" value="([^"]*)"`)

func pageAttemptID(t *testing.T, page string) string {
	t.Helper()
	m := attemptIDField.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no refund_attempt_id field in page")
	}
	return m[1]
}

func TestRefundPage_ReopenReusesOpenAttemptID_7104(t *testing.T) {
	rig, receipt, ids, _ := openRig(t)
	if got := pageAttemptID(t, getRefundPage(t, rig, receipt)); got != "att-A" {
		t.Fatalf("reopened attempt id = %q, want att-A", got)
	}
	// Round trip: the reopened form's id, same selections -> same key, re-asked.
	refundErrOverrides.Delete(rig.dp.Db)
	id := pageAttemptID(t, getRefundPage(t, rig, receipt))
	if rec := rig.postRefundForm(t, receipt, id, 1, ids[0], "demopay"); rec.Code >= 400 {
		t.Fatalf("repeat refund = %d %s", rec.Code, rec.Body.String())
	}
	if n := len(rig.refunds()); n != 2 {
		t.Fatalf("provider hook calls = %d, want 2", n)
	}
	// Nothing open any more: a fresh uuid per load.
	a, b := pageAttemptID(t, getRefundPage(t, rig, receipt)), pageAttemptID(t, getRefundPage(t, rig, receipt))
	if a == "att-A" || len(a) != 36 || a == b {
		t.Fatalf("settled sale ids = %q, %q, want fresh uuids", a, b)
	}
}

// ---- ut-docs#7692: the reopened refund screen fills in the open refund ----

var (
	inputTagRe    = regexp.MustCompile(`<input[^>]*>`)
	attrNameRe    = regexp.MustCompile(`\sname="([^"]*)"`)
	attrValueRe   = regexp.MustCompile(`\svalue="([^"]*)"`)
	selectRe      = regexp.MustCompile(`(?s)<select name="method">(.*?)</select>`)
	optionRe      = regexp.MustCompile(`<option value="([^"]*)"( selected)?>`)
	legFieldsetRe = regexp.MustCompile(`(?s)<fieldset class="refund-legs" data-legs-for="([^"]*)".*?</fieldset>`)
)

// formValuesFromPage reads the successful controls of the refund form the way a
// browser would after the page script ran: the selected (else first) method,
// only the payment fieldset of that method, a radio only when checked.
func formValuesFromPage(t *testing.T, page string) url.Values {
	t.Helper()
	out := url.Values{}
	sel := selectRe.FindStringSubmatch(page)
	if sel == nil {
		t.Fatal("no method select on page")
	}
	method := ""
	for i, o := range optionRe.FindAllStringSubmatch(sel[1], -1) {
		if i == 0 || o[2] != "" {
			if i == 0 || method == "" || o[2] != "" {
				method = o[1]
			}
		}
	}
	out.Set("method", method)
	body := legFieldsetRe.ReplaceAllStringFunc(page, func(fs string) string {
		if m := legFieldsetRe.FindStringSubmatch(fs); m[1] == method {
			return strings.Replace(fs, " hidden disabled", "", 1)
		}
		return ""
	})
	for _, tag := range inputTagRe.FindAllString(body, -1) {
		n := attrNameRe.FindStringSubmatch(tag)
		if n == nil || strings.Contains(tag, " disabled") {
			continue
		}
		if strings.Contains(tag, `type="radio"`) && !strings.Contains(tag, " checked") {
			continue
		}
		v := attrValueRe.FindStringSubmatch(tag)
		if v == nil {
			continue
		}
		out.Set(n[1], v[1])
	}
	return out
}

func postFormValues(rig *refCardRig, f url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, req)
	return rec
}

func TestRefundPage_ReopenPrefillsOpenRefund_7692(t *testing.T) {
	rig, receipt, ids, _ := openRig(t)
	page := getRefundPage(t, rig, receipt)
	for _, want := range []string{
		`name="qty_0" value="1"`,
		`<option value="demopay" selected>`,
		`data-testid="refund-open-prefilled"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	radio := regexp.MustCompile(`<input type="radio" name="refund_leg" value="` + ids[0] + `"[^>]*checked`)
	if !radio.MatchString(page) {
		t.Errorf("payment %s radio not checked", ids[0])
	}
}

func TestRefundPage_ReopenSubmitUnchangedReasks_7692(t *testing.T) {
	rig, receipt, _, _ := openRig(t)
	f := formValuesFromPage(t, getRefundPage(t, rig, receipt))
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := postFormValues(rig, f); rec.Code >= 400 {
		t.Fatalf("scraped form %v = %d %s, want it re-asked", f, rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := len(rig.refunds()); n != 2 {
		t.Fatalf("provider hook calls = %d, want 2", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
	if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
		t.Fatalf("journal keys = %d, want 1", n)
	}
}

func TestRefundPage_ReopenWithoutRecord_7692(t *testing.T) {
	rig, receipt, _, _ := openRig(t)
	rig.exec(t, `DELETE FROM refund_leg_requests`)
	page := getRefundPage(t, rig, receipt)
	if got := pageAttemptID(t, page); got != "att-A" {
		t.Fatalf("attempt id = %q, want att-A", got)
	}
	for _, want := range []string{`<option value="demopay" selected>`, `name="qty_0" value="2"`, `data-testid="refund-open-not-prefilled"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %s", want)
		}
	}
	if strings.Contains(page, `data-testid="refund-open-prefilled"`) {
		t.Error("prefilled notice shown without a record")
	}
}

func TestRefundPage_RecordNoLongerFits_7692(t *testing.T) {
	for name, upd := range map[string]string{
		"qty above remaining": `UPDATE refund_leg_requests SET qty_json='{"0":"5"}'`,
		"payment gone":        `UPDATE refund_leg_requests SET refund_leg='pay-gone'`,
	} {
		t.Run(name, func(t *testing.T) {
			rig, receipt, _, _ := openRig(t)
			rig.exec(t, upd)
			page := getRefundPage(t, rig, receipt)
			if !strings.Contains(page, `data-testid="refund-open-not-prefilled"`) || !strings.Contains(page, `name="qty_0" value="2"`) {
				t.Errorf("want not_prefilled with default qty 2")
			}
			if !strings.Contains(page, `<option value="demopay" selected>`) {
				t.Errorf("method not pre-selected")
			}
		})
	}
}

func TestRefundPage_WarnedLeg_NeedsManager_7692(t *testing.T) {
	rig, receipt, _, _ := openRig(t)
	e := rig.refundLegs(t, data.LegUnknown)[0]
	e.State, e.Reason = data.LegWarned, ""
	if err := data.NewPaymentLegJournalRepo(rig.dp.Db).Append(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	page := getRefundPage(t, rig, receipt)
	if !strings.Contains(page, `data-testid="refund-open-needs-manager"`) || !strings.Contains(page, `name="qty_0" value="2"`) {
		t.Errorf("want needs_manager notice and no qty prefill")
	}
	// UX S3: "do not refund it again" must not come with a preselected method.
	if strings.Contains(page, `<option value="demopay" selected>`) {
		t.Errorf("needs_manager must not preselect the method")
	}
	// UX S2: warning glyph, hidden from screen readers.
	if !strings.Contains(page, `<span aria-hidden="true">⚠</span>`) {
		t.Errorf("needs_manager notice lacks the warning glyph")
	}
}

// UX B1: app.js auto-expires every non-error .pos-notice after 2.5 s unless it
// carries data-reusable; the open-refund info notices must stay.
func TestRefundPage_OpenInfoNoticesNotAutoExpired_7692(t *testing.T) {
	rig, receipt, _, _ := openRig(t)
	if page := getRefundPage(t, rig, receipt); !regexp.MustCompile(`data-reusable data-testid="refund-open-prefilled"`).MatchString(page) {
		t.Errorf("prefilled notice lacks data-reusable")
	}
	rig2, receipt2, _, _ := openRig(t)
	rig2.exec(t, `DELETE FROM refund_leg_requests`)
	if page := getRefundPage(t, rig2, receipt2); !regexp.MustCompile(`data-reusable data-testid="refund-open-not-prefilled"`).MatchString(page) {
		t.Errorf("not_prefilled notice lacks data-reusable")
	}
}

func TestRefundPage_OpenPrefillBeatsLineQuery_7692(t *testing.T) {
	rig, receipt, _, _ := openRig(t)
	req := httptest.NewRequest(http.MethodGet, "/refund/"+receipt+"?line=1", nil)
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `name="qty_0" value="1"`) {
		t.Errorf("?line=1 overrode the open refund's prefill")
	}
}

func TestRefundPage_NoOpenLeg_NoNotice_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	page := getRefundPage(t, rig, rig.receiptNo(t, 1))
	if strings.Contains(page, `data-testid="refund-open-`) || !strings.Contains(page, `name="qty_0" value="2"`) {
		t.Errorf("page changed with no open leg")
	}
}

func TestRefund_RecordWrittenBeforeAsk_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	rig.setUnknown()
	_ = rig.postRefundForm(t, receipt, "att-R", 1, ids[0], "demopay")
	rig.dp.WaitForAsyncWork()
	var leg, q string
	if err := rig.dp.Db.QueryRow(`SELECT refund_leg, qty_json FROM refund_leg_requests`).Scan(&leg, &q); err != nil {
		t.Fatalf("no request record after a provider refund: %v", err)
	}
	if leg != ids[0] || q != `{"0":"1"}` {
		t.Fatalf("record = %q %q, want %s {\"0\":\"1\"}", leg, q, ids[0])
	}
	// A cash refund writes none.
	rig.exec(t, `DELETE FROM refund_leg_requests`)
	refundErrOverrides.Delete(rig.dp.Db)
	rig.sell(t, `[{"method":"cash","amount":240}]`)
	rec := rig.postRefundForm(t, rig.receiptNo(t, 2), "att-C", 1, "", "cash")
	if rec.Code >= 400 {
		t.Fatalf("cash refund = %d %s", rec.Code, rec.Body.String())
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_leg_requests`); n != 0 {
		t.Fatalf("cash refund wrote %d request rows", n)
	}
}

// Tester gap (ut-docs#7692): the sale above has one line, so ?line=1 is out of
// range and TestRefundPage_OpenPrefillBeatsLineQuery_7692 passes even when the
// query is applied over the open refund. Two lines make ?line=1 bite.
func TestRefundPage_OpenPrefillBeatsLineQuery_TwoLines_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.dp.Engine.AddLineWithModifiers(pos.BasketLine{SKU: "PEAR", Name: "Pear", Qty: 1, PriceCents: money.FromMinor(100), ItemID: "itm1", VariantID: "var1", TaxRateBP: 2000}, 1, nil)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	rig.dp.WaitForAsyncWork()
	if p := getRefundPage(t, rig, receipt); !strings.Contains(p, `name="qty_1"`) {
		var n int
		_ = rig.dp.Db.QueryRow(`SELECT COUNT(*) FROM sale_lines`).Scan(&n)
		t.Fatalf("setup: sale has no second line (sale_lines=%d) %s", n, regexp.MustCompile(`name="qty_[0-9]+"[^>]*`).FindAllString(p, -1))
	}
	rig.setUnknown()
	f := url.Values{"receipt": {receipt}, "qty_0": {"1"}, "qty_1": {"0"}, "method": {"demopay"}, "refund_leg": {ids[0]}, "refund_attempt_id": {"att-2L"}}
	if rec := postFormValues(rig, f); rec.Code < 400 {
		t.Fatalf("first refund = %d, want it left unknown", rec.Code)
	}
	rig.dp.WaitForAsyncWork()
	req := httptest.NewRequest(http.MethodGet, "/refund/"+receipt+"?line=1", nil)
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, req)
	page := rec.Body.String()
	if !strings.Contains(page, `data-testid="refund-open-prefilled"`) {
		t.Fatal("open refund not pre-filled")
	}
	if !strings.Contains(page, `name="qty_0" value="1"`) || !strings.Contains(page, `name="qty_1" value="0"`) {
		t.Errorf("?line=1 overrode the open refund's prefill (want qty_0=1, qty_1=0)")
	}
}

// Tester gap (ut-docs#7692): openRig refunds the FIRST payment, which is also
// what the POST allocates when no refund_leg is sent, so the scraped re-submit
// passes even without the radio pre-checked. Refunding the second payment makes
// the pre-checked radio load-bearing.
func TestRefundPage_ReopenSubmitUnchangedReasks_SecondPayment_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	ids := legPaymentIDs(t, rig, receipt)
	rig.dp.WaitForAsyncWork()
	rig.setUnknown()
	if rec := rig.postRefundForm(t, receipt, "att-B", 1, ids[1], "demopay"); rec.Code < 400 {
		t.Fatalf("first refund = %d, want it left unknown", rec.Code)
	}
	rig.dp.WaitForAsyncWork()
	f := formValuesFromPage(t, getRefundPage(t, rig, receipt))
	if f.Get("refund_leg") != ids[1] {
		t.Errorf("scraped refund_leg = %q, want %s", f.Get("refund_leg"), ids[1])
	}
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := postFormValues(rig, f); rec.Code >= 400 {
		t.Fatalf("scraped form %v = %d %s, want it re-asked", f, rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
}

// Tester gap (ut-docs#7692): the "All payments" pick (refund_leg=all) is
// recorded, re-checked on the reopened screen, and re-asks under the same key.
func TestRefundPage_ReopenAllPayments_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]`)
	receipt := rig.receiptNo(t, 1)
	rig.dp.WaitForAsyncWork()
	rig.setUnknown()
	if rec := rig.postRefundForm(t, receipt, "att-ALL", 2, "all", "demopay"); rec.Code < 400 {
		t.Fatalf("first refund = %d, want it left unknown", rec.Code)
	}
	rig.dp.WaitForAsyncWork()
	page := getRefundPage(t, rig, receipt)
	if !strings.Contains(page, `data-testid="refund-open-prefilled"`) {
		t.Fatal("open all-payments refund not pre-filled")
	}
	if !regexp.MustCompile(`<input type="radio" name="refund_leg" value="all"[^>]*checked`).MatchString(page) {
		t.Error(`"All payments" radio not checked`)
	}
	f := formValuesFromPage(t, page)
	refundErrOverrides.Delete(rig.dp.Db)
	if rec := postFormValues(rig, f); rec.Code >= 400 {
		t.Fatalf("scraped form %v = %d %s, want it re-asked", f, rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
		t.Fatalf("journal keys = %d, want 1 (same key re-asked)", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
}
