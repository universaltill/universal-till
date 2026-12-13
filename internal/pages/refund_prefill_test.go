package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pos"
)

// ut-docs#7692: reopening /refund/{receipt} while a refund of the sale is
// unconfirmed fills the form with that refund, so submitting it unchanged is
// the same journal key (re-asked). Sale = ABC (100) + DEF (100) + 20% tax = 240
// paid over two demopay payments of 120; a refund of one line is 120.

// prefillRig sells a two-line sale (lines 0 = ABC, 1 = DEF) over two demopay
// payments. Nothing is refunded yet.
func prefillRig(t *testing.T) (rig *refCardRig, receipt string, ids []string) {
	t.Helper()
	rig = newChoiceRig(t)
	for _, q := range []string{
		`INSERT INTO items(id,sku,name,base_price,tax_code_id,is_active) VALUES('itm2','DEF','Pear',100,'tax_std',1)`,
		`INSERT INTO inventory(id,item_id,variant_id,location_id,quantity,updated_at) VALUES('inv3','itm2',NULL,'loc_main',100000,datetime('now'))`,
	} {
		rig.exec(t, q)
	}
	rig.dp.Engine = pos.NewServiceWithResolver(pos.Config{TaxRateBasisPoints: 2000}, stubResolver{
		"ABC": {SKU: "ABC", Name: "Apple", Qty: 1, PriceCents: 100, ItemID: "itm1", TaxRateBP: 2000},
		"DEF": {SKU: "DEF", Name: "Pear", Qty: 1, PriceCents: 100, ItemID: "itm2", TaxRateBP: 2000},
	})
	for _, c := range []string{"ABC", "DEF"} {
		if _, err := rig.dp.Engine.Scan(c); err != nil {
			t.Fatal(err)
		}
	}
	rec := postTender(t, rig.mux, `{"payments":[{"method":"demopay","amount":120},{"method":"demopay","amount":120}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("tender = %d %s", rec.Code, rec.Body.String())
	}
	receipt = rig.receiptNo(t, 1)
	return rig, receipt, legPaymentIDs(t, rig, receipt)
}

func (r *refCardRig) postRefundValues(t *testing.T, f url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/refund", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	return rec
}

func refundForm(receipt, attempt, method, leg string, qty0, qty1 string) url.Values {
	f := url.Values{"receipt": {receipt}, "refund_attempt_id": {attempt}, "method": {method}, "qty_0": {qty0}, "qty_1": {qty1}}
	if leg != "" {
		f.Set("refund_leg", leg)
	}
	return f
}

// openTwoLine leaves a refund of line 1 (DEF) unknown and returns the rig.
func openTwoLine(t *testing.T, leg string) (*refCardRig, string, []string) {
	t.Helper()
	rig, receipt, ids := prefillRig(t)
	rig.setUnknown()
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", leg, "0", "1")); rec.Code < 400 {
		t.Fatalf("first refund = %d, want a failure leaving it unknown", rec.Code)
	}
	if l := rig.refundLegs(t, data.LegUnknown); len(l) != 1 {
		t.Fatalf("unknown legs = %+v, want 1", l)
	}
	rig.dp.WaitForAsyncWork()
	return rig, receipt, ids
}

var (
	pageQty    = regexp.MustCompile(`<input type="number" name="qty_(\d+)" value="([^"]*)"`)
	pageMethod = regexp.MustCompile(`<option value="([^"]*)" selected>`)
	pageRadio  = regexp.MustCompile(`name="refund_leg" value="([^"]*)"([^>]*)>`)
	pageNotice = regexp.MustCompile(`(?s)data-testid="(refund-open-(?:prefilled|unmatched))">(.*?)</div>`)
)

// formFromPage reads back what a browser would submit from the rendered form.
func formFromPage(t *testing.T, page, receipt string) url.Values {
	t.Helper()
	f := url.Values{"receipt": {receipt}, "refund_attempt_id": {pageAttemptID(t, page)}}
	for _, m := range pageQty.FindAllStringSubmatch(page, -1) {
		f.Set("qty_"+m[1], m[2])
	}
	if m := pageMethod.FindStringSubmatch(page); m != nil {
		f.Set("method", m[1])
	}
	for _, m := range pageRadio.FindAllStringSubmatch(page, -1) {
		if strings.Contains(m[2], "checked") {
			f.Set("refund_leg", m[1])
		}
	}
	return f
}

func noticeOf(page string) (id, text string) {
	m := pageNotice.FindStringSubmatch(page)
	if m == nil {
		return "", ""
	}
	return m[1], html.UnescapeString(m[2])
}

func TestRefundPage_PrefillsOpenRefundLines_7692(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	page := getRefundPage(t, rig, receipt)
	f := formFromPage(t, page, receipt)
	if f.Get("qty_0") != "0" || f.Get("qty_1") != "1" {
		t.Fatalf("qty_0=%q qty_1=%q, want 0 and 1 (the first refund's lines)", f.Get("qty_0"), f.Get("qty_1"))
	}
	if f.Get("method") != "demopay" || f.Get("refund_attempt_id") != "att-A" {
		t.Fatalf("method=%q attempt=%q, want demopay and att-A", f.Get("method"), f.Get("refund_attempt_id"))
	}
	if f.Get("refund_leg") != "all" {
		t.Fatalf("refund_leg = %q, want all (an empty choice allocates like all)", f.Get("refund_leg"))
	}
	id, text := noticeOf(page)
	if id != "refund-open-prefilled" || !strings.Contains(text, enText(t, "refund.notice.open_refund_prefilled")) {
		t.Fatalf("notice = %q %q, want the prefilled notice", id, text)
	}
}

func TestRefundPage_PrefillsChosenLeg_7692(t *testing.T) {
	for _, c := range []string{"second", "all"} {
		t.Run(c, func(t *testing.T) {
			leg := "all"
			rig, receipt, ids := prefillRig(t)
			if c == "second" {
				leg = ids[1]
			}
			rig.setUnknown()
			if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", leg, "0", "1")); rec.Code < 400 {
				t.Fatalf("first refund = %d", rec.Code)
			}
			f := formFromPage(t, getRefundPage(t, rig, receipt), receipt)
			if f.Get("refund_leg") != leg {
				t.Fatalf("checked leg = %q, want %q", f.Get("refund_leg"), leg)
			}
		})
	}
}

func TestRefundPage_ResubmitUnchangedReasksSameKey_7692(t *testing.T) {
	rig, receipt, ids := openTwoLine(t, "")
	_ = ids
	first := rig.refunds()
	refundErrOverrides.Delete(rig.dp.Db)
	f := formFromPage(t, getRefundPage(t, rig, receipt), receipt)
	if rec := rig.postRefundValues(t, f); rec.Code >= 400 {
		t.Fatalf("unchanged resubmit = %d %s, want it re-asked", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	got := rig.refunds()
	if len(got) != 2 {
		t.Fatalf("provider hook calls = %d, want 2", len(got))
	}
	if fmt.Sprint(first[0]) != fmt.Sprint(got[1]) {
		t.Fatalf("provider saw another payload on the re-ask:\n%v\n%v", first[0], got[1])
	}
	if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
		t.Fatalf("journal keys = %d, want 1", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
}

func TestRefundPage_EditAfterPrefillStillRefused_7692(t *testing.T) {
	edits := map[string]func(f url.Values){
		"qty":    func(f url.Values) { f.Set("qty_0", "1") },
		"leg":    func(f url.Values) { f.Set("refund_leg", "someone-else") },
		"method": func(f url.Values) { f.Set("method", "cash") },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			rig, receipt, ids := openTwoLine(t, "")
			f := formFromPage(t, getRefundPage(t, rig, receipt), receipt)
			if name == "leg" {
				edit = func(f url.Values) { f.Set("refund_leg", ids[1]) }
			}
			edit(f)
			rec := rig.postRefundValues(t, f)
			if rec.Code != http.StatusConflict || !strings.Contains(bodyText(rec), enText(t, "refund.error.other_refund_open")) {
				t.Fatalf("edited submit = %d %s, want 409 other_refund_open", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestRefundPage_NoticeGoneAfterClose_LineQueryWorks_7692(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	// While open and pre-filled, ?line=0 is ignored.
	open := rig.getRefundPath(t, "/refund/"+receipt+"?line=0")
	if f := formFromPage(t, open, receipt); f.Get("qty_0") != "0" || f.Get("qty_1") != "1" {
		t.Fatalf("open leg + ?line=0: qty_0=%q qty_1=%q, want the pre-fill 0 and 1", f.Get("qty_0"), f.Get("qty_1"))
	}
	// Close the leg as resolved.
	repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
	cur := rig.refundLegs(t, data.LegUnknown)[0]
	for _, s := range []string{data.LegWarned, data.LegResolved} {
		cur.State, cur.Reason = s, ""
		if err := repo.Append(t.Context(), cur); err != nil {
			t.Fatal(err)
		}
	}
	closed := rig.getRefundPath(t, "/refund/"+receipt+"?line=1")
	if id, _ := noticeOf(closed); id != "" {
		t.Fatalf("notice %q shown with no open leg", id)
	}
	if f := formFromPage(t, closed, receipt); f.Get("qty_0") != "0" || f.Get("qty_1") != "1" {
		t.Fatalf("closed leg + ?line=1: qty_0=%q qty_1=%q, want 0 and 1 (narrowed)", f.Get("qty_0"), f.Get("qty_1"))
	}
	plain := rig.getRefundPath(t, "/refund/"+receipt)
	if f := formFromPage(t, plain, receipt); f.Get("qty_0") != "1" || f.Get("qty_1") != "1" {
		t.Fatalf("closed leg: qty_0=%q qty_1=%q, want remaining 1 and 1", f.Get("qty_0"), f.Get("qty_1"))
	}
}

func (r *refCardRig) getRefundPath(t *testing.T, path string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	r.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// unmatchedNotice asserts the page shows the fallback notice with the journal's
// amount and a method name, and no pre-fill (lines at their remaining 1 and 1).
func unmatchedNotice(t *testing.T, rig *refCardRig, page, receipt string) {
	t.Helper()
	id, text := noticeOf(page)
	if id != "refund-open-unmatched" {
		t.Fatalf("notice = %q, want refund-open-unmatched", id)
	}
	var minor int64
	if err := rig.dp.Db.QueryRow(`SELECT amount_minor FROM payment_leg_journal LIMIT 1`).Scan(&minor); err != nil {
		t.Fatal(err)
	}
	amount := httpx.FormatMoneyDisplay(minor, "en")
	if !strings.Contains(text, amount) || !strings.Contains(text, strings.SplitN(enText(t, "refund.notice.open_refund_unmatched"), "%s", 2)[0]) {
		t.Fatalf("notice text %q lacks the amount %q or the en wording", text, amount)
	}
	if f := formFromPage(t, page, receipt); f.Get("qty_0") != "1" || f.Get("qty_1") != "1" {
		t.Fatalf("qty_0=%q qty_1=%q, want no pre-fill (1 and 1)", f.Get("qty_0"), f.Get("qty_1"))
	}
}

func TestRefundPage_LegacyLegWithoutChoices_7692(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	rig.exec(t, `DELETE FROM refund_leg_choices`)
	unmatchedNotice(t, rig, getRefundPage(t, rig, receipt), receipt)
}

func TestRefundPage_ChoicesReadFails_RendersWithoutPrefill_7692(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	rig.exec(t, `ALTER TABLE refund_leg_choices RENAME TO refund_leg_choices_gone`)
	unmatchedNotice(t, rig, getRefundPage(t, rig, receipt), receipt)
}

func TestRefundPage_JournalGone_RendersAndPostFailsClosed_7692(t *testing.T) {
	rig, receipt, ids := prefillRig(t)
	rig.exec(t, `ALTER TABLE payment_leg_journal RENAME TO payment_leg_journal_gone`)
	page := getRefundPage(t, rig, receipt)
	if id, _ := noticeOf(page); id != "" {
		t.Fatalf("notice %q with an unreadable journal", id)
	}
	rec := rig.postRefundValues(t, refundForm(receipt, "att-B", "demopay", ids[1], "0", "1"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST = %d, want 503", rec.Code)
	}
}

func TestRefund_ChoicesWriteFailureNeverFailsRefund_7692(t *testing.T) {
	rig, receipt, _ := prefillRig(t)
	rig.exec(t, `DROP TABLE refund_leg_choices`)
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", "all", "0", "1")); rec.Code >= 400 {
		t.Fatalf("refund = %d %s, want it to complete", rec.Code, rec.Body.String())
	}
	if n := len(rig.refunds()); n != 1 {
		t.Fatalf("provider hook calls = %d, want 1", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 {
		t.Fatalf("settled legs = %+v, want 1", l)
	}
}

func TestRefund_OnlyAskedProviderLegsRecordChoices_7692(t *testing.T) {
	rig, receipt, _ := openTwoLine(t, "")
	rows := rig.count(t, `SELECT COUNT(*) FROM refund_leg_choices`)
	if rows != 1 {
		t.Fatalf("choices rows after the unknown refund = %d, want 1", rows)
	}
	var qty, leg string
	var rowID int64
	if err := rig.dp.Db.QueryRow(`SELECT qty_json, refund_leg, rowid FROM refund_leg_choices`).Scan(&qty, &leg, &rowID); err != nil {
		t.Fatal(err)
	}
	var byLine map[string]float64
	if err := json.Unmarshal([]byte(qty), &byLine); err != nil {
		t.Fatalf("qty_json %q: %v", qty, err)
	}
	var line1 string
	if err := rig.dp.Db.QueryRow(`SELECT id FROM sale_lines WHERE sale_id = ? ORDER BY rowid LIMIT 1 OFFSET 1`, rig.saleID(t, 1)).Scan(&line1); err != nil {
		t.Fatal(err)
	}
	if len(byLine) != 1 || byLine[line1] != 1 || leg != "" {
		t.Fatalf("row = %s / %q, want only line 1 (%s) with qty 1 and the posted leg", qty, leg, line1)
	}
	// A refused different refund and a cash refund write nothing.
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-B", "demopay", "", "1", "0")); rec.Code != http.StatusConflict {
		t.Fatalf("different refund = %d, want 409", rec.Code)
	}
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-C", "cash", "", "1", "0")); rec.Code != http.StatusConflict {
		t.Fatalf("cash refund = %d, want 409 (a refund is open)", rec.Code)
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_leg_choices`); n != 1 {
		t.Fatalf("choices rows = %d, want still 1", n)
	}
	// A re-ask keeps the first row.
	refundErrOverrides.Delete(rig.dp.Db)
	// The same lines re-asked (a different line set at the same total is a new
	// refund and refused, ut-docs#8141): the first row stays.
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", "", "0", "1")); rec.Code >= 400 {
		t.Fatalf("re-ask = %d %s", rec.Code, rec.Body.String())
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_leg_choices`); n != 1 {
		t.Fatalf("choices rows after re-ask = %d, want 1", n)
	}
	// Same lines, so qty_json alone can't tell keep-first from a replace:
	// the rowid must be unchanged too (INSERT OR REPLACE mints a new one).
	var after string
	var afterID int64
	if err := rig.dp.Db.QueryRow(`SELECT qty_json, rowid FROM refund_leg_choices`).Scan(&after, &afterID); err != nil {
		t.Fatal(err)
	}
	if after != qty || afterID != rowID {
		t.Fatalf("row after the re-ask = %s (rowid %d), want the first ask's %s (rowid %d)", after, afterID, qty, rowID)
	}
}

func TestRefund_CashRefundWritesNoChoices_7692(t *testing.T) {
	rig := newChoiceRig(t)
	rig.sell(t, `[{"method":"cash","amount":240}]`)
	receipt := rig.receiptNo(t, 1)
	rec := rig.postRefundForm(t, receipt, "att-X", 1, "", "cash")
	if rec.Code >= 400 {
		t.Fatalf("cash refund = %d %s", rec.Code, rec.Body.String())
	}
	if n := rig.count(t, `SELECT COUNT(*) FROM refund_leg_choices`); n != 0 {
		t.Fatalf("choices rows = %d, want 0 (no provider leg)", n)
	}
}

// Review M1/M2: only an asked or unknown leg can be re-asked, so only those get
// the pre-fill and a notice; a captured or warned leg is refused on resubmit.
func TestRefundPage_WarnedOrCapturedLegGetsNoPrefillNoNotice_7692(t *testing.T) {
	for _, state := range []string{data.LegWarned, data.LegCaptured} {
		t.Run(state, func(t *testing.T) {
			rig, receipt, _ := openTwoLine(t, "")
			repo := data.NewPaymentLegJournalRepo(rig.dp.Db)
			open, err := repo.OpenRefundLegs(context.Background(), rig.saleID(t, 1))
			if err != nil || len(open) != 1 {
				t.Fatalf("open legs = %+v, %v", open, err)
			}
			next := open[0]
			next.State = state
			if state == data.LegCaptured {
				// captured follows asked only
				next.State = data.LegAsked
				if err := repo.Append(context.Background(), next); err != nil {
					t.Fatal(err)
				}
				next.State = data.LegCaptured
			}
			next.Reason = ""
			if err := repo.Append(context.Background(), next); err != nil {
				t.Fatalf("append %s: %v", state, err)
			}
			if l, _ := repo.OpenRefundLegs(context.Background(), rig.saleID(t, 1)); len(l) != 1 || l[0].State != state {
				t.Fatalf("open legs = %+v, want one %s", l, state)
			}
			page := getRefundPage(t, rig, receipt)
			if id, text := noticeOf(page); id != "" {
				t.Fatalf("notice = %q %q, want none for a %s leg", id, text, state)
			}
			f := formFromPage(t, page, receipt)
			// Un-prefilled lines default to their remaining quantity; the open refund
			// had line 0 at 0.
			if f.Get("qty_0") == "0" {
				t.Fatalf("qty_0 = %q, want no pre-fill for a %s leg", f.Get("qty_0"), state)
			}
			if f.Get("refund_attempt_id") != "att-A" {
				t.Fatalf("attempt id = %q, want att-A kept (#7104)", f.Get("refund_attempt_id"))
			}
		})
	}
}

func TestRefundPage_FormDisablesBrowserRestore_7692(t *testing.T) {
	rig, receipt, _ := prefillRig(t)
	if page := getRefundPage(t, rig, receipt); !regexp.MustCompile(`<form id="refund-form"[^>]*autocomplete="off"`).MatchString(page) {
		t.Fatal(`refund form lacks autocomplete="off"`)
	}
}

// A resubmit that names a specific payment keeps the same key.
func TestRefundPage_ResubmitChosenLegKeepsKey_7692(t *testing.T) {
	rig, receipt, ids := prefillRig(t)
	rig.setUnknown()
	if rec := rig.postRefundValues(t, refundForm(receipt, "att-A", "demopay", ids[1], "0", "1")); rec.Code < 400 {
		t.Fatalf("first refund = %d", rec.Code)
	}
	rig.dp.WaitForAsyncWork()
	refundErrOverrides.Delete(rig.dp.Db)
	f := formFromPage(t, getRefundPage(t, rig, receipt), receipt)
	if f.Get("refund_leg") != ids[1] {
		t.Fatalf("checked leg = %q, want %q", f.Get("refund_leg"), ids[1])
	}
	if rec := rig.postRefundValues(t, f); rec.Code >= 400 {
		t.Fatalf("resubmit = %d %s, want it re-asked", rec.Code, rec.Body.String())
	}
	rig.dp.WaitForAsyncWork()
	if n := rig.count(t, `SELECT COUNT(DISTINCT request_id) FROM payment_leg_journal WHERE request_id LIKE 'refund:%'`); n != 1 {
		t.Fatalf("journal keys = %d, want 1", n)
	}
	if l := rig.refundLegs(t, data.LegSettled); len(l) != 1 || l[0].Ask != 2 {
		t.Fatalf("settled = %+v, want one with ask 2", l)
	}
}

// ut-docs#7692 follow-up: app.js's scheduleToastDismiss removes every
// non-error .pos-notice after ~2.5 s unless it carries data-reusable. The
// open-refund notices explain the pre-filled form, so they must stay.
func TestRefundPage_OpenRefundNoticesAreNotAutoDismissed_7692(t *testing.T) {
	src, err := os.ReadFile("web/ui/pages/refund.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"refund-open-prefilled", "refund-open-unmatched"} {
		re := regexp.MustCompile(`<div class="pos-notice[^"]*"[^>]*data-testid="` + id + `"[^>]*>`)
		tag := re.FindString(string(src))
		if tag == "" {
			t.Fatalf("no notice tag for %s", id)
		}
		if !strings.Contains(tag, "data-reusable") {
			t.Errorf("%s notice lacks data-reusable, so app.js auto-removes it: %s", id, tag)
		}
	}
}
