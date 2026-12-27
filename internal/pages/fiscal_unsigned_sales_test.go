package pages

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/unsignedsales"
)

// Owner decision 2026-12-11: the unsigned-sales list and export, the outage
// log and the (flag-gated) send. Nothing here signs a sale or changes a stored
// sale (ADR-0056).

type usEnv struct {
	*cnEnv
}

func newUSEnv(t *testing.T, sendOn bool) *usEnv {
	t.Helper()
	e := newCNEnv(t, nil)
	t.Setenv("UT_AUTH", "on") // real role checks: newFiscalSignDeps turns auth off
	e.dp.Cfg.UnsignedSalesSend = sendOn
	registerFiscalUnsignedSales(e.mux, e.dp)
	return &usEnv{e}
}

// seedUS inserts a completed sale and the marker the declare path writes.
func (e *usEnv) seedUS(t *testing.T, id, receipt, at string, total int64, reason string) {
	t.Helper()
	if _, err := e.dp.Db.Exec(`INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at, local_date)
VALUES(?, ?, 'completed', 'sale', 'EUR', ?, 0, 0, ?, ?, ?, substr(?, 1, 10))`, id, receipt, total, total, at, at, at); err != nil {
		t.Fatal(err)
	}
	if err := data.NewPOSRepo(e.dp.Db).InsertAudit(context.Background(), nil, "", "sale", id, "unsigned_fiscal_signing",
		map[string]any{"reason": reason, "outcome": "backend", "known_offline": false, "failed_at": at}, at, ""); err != nil {
		t.Fatal(err)
	}
}

func (e *usEnv) as(t *testing.T, u auth.User, method, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if form != nil {
		req = httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

var (
	usManager = auth.User{ID: "mgr1", Role: "manager", DisplayName: "Manager"}
	usCashier = auth.User{ID: "c1", Role: "cashier", DisplayName: "Cash"}
)

func TestUnsignedSalesExport_CSVRowsColumnsAndInjection(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 1250, "signer did not answer")
	e.seedUS(t, "s2", "+2", "2026-06-16T09:00:00Z", 99, "=HYPERLINK(\"http://x\")")
	rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv", nil)
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("code %d type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	body := rec.Body.String()
	if !strings.HasPrefix(body, "\xef\xbb\xbf") {
		t.Fatal("no BOM")
	}
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(body, "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(recs) != 3 {
		t.Fatalf("records %d err %v\n%s", len(recs), err, body)
	}
	if strings.Join(recs[0], ",") != "sale_id,receipt_no,sold_at,total_minor,currency,reason_code,reason,outage_id,exported_at,sent_at" {
		t.Fatalf("header = %v", recs[0])
	}
	if strings.Join(recs[1][:8], "|") != "s1|R-1|2026-06-15T09:00:00Z|1250|EUR|backend|signer did not answer|" {
		t.Fatalf("row 1 = %v", recs[1])
	}
	if recs[2][1] != "'+2" || recs[2][6] != `'=HYPERLINK("http://x")` {
		t.Fatalf("formula cells not escaped: %v", recs[2])
	}
}

// ut-docs#8218: the till's own export also lists the outages, with and without
// an unsigned sale in them. CSV has them in a file of their own.
func TestUnsignedSalesExport_CarriesTheOutages(t *testing.T) {
	e := newUSEnv(t, false)
	if _, err := e.dp.Db.Exec(`INSERT INTO fiscal_signing_outages(id,started_at,ended_at,reason,unsigned_count) VALUES
		('o-1','2026-06-15T10:00:00Z','2026-06-15T11:00:00Z','offline',0), ('o-2','2026-07-15T10:00:00Z',NULL,'signer_unreachable',0)`); err != nil {
		t.Fatal(err)
	}
	body := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=json&from=2026-06-14&to=2026-06-16", nil).Body.String()
	if !json.Valid([]byte(body)) || !strings.Contains(body, `"sales":[],"signing_outages":[{"id":"o-1","started_at":"2026-06-15T10:00:00Z","ended_at":"2026-06-15T11:00:00Z","duration_seconds":3600,"reason":"offline","unsigned_count":0}]}`) {
		t.Errorf("json: %s", body)
	}
	rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=outages", nil)
	want := "outage_id,started_at,ended_at,duration_seconds,reason,unsigned_count\no-1,2026-06-15T10:00:00Z,2026-06-15T11:00:00Z,3600,offline,0\no-2,2026-07-15T10:00:00Z,,,signer_unreachable,0\n"
	if got := strings.TrimPrefix(rec.Body.String(), unsignedsales.UTF8BOM); got != want || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), ".csv") {
		t.Errorf("csv: %q %v", got, rec.Header())
	}
	var facts string
	if err := e.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action = 'unsigned_sales_export' ORDER BY rowid DESC LIMIT 1`).Scan(&facts); err != nil || !strings.Contains(facts, `"format":"outages"`) {
		t.Errorf("audit %s %v", facts, err)
	}
	if rec := e.as(t, usCashier, "GET", "/api/fiscal/unsigned-sales/export?format=outages", nil); strings.Contains(rec.Body.String(), "o-1") {
		t.Error("a cashier got the outages")
	}
	if page := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String(); !strings.Contains(page, "format=outages") {
		t.Error("no download on the page")
	}
}

func TestUnsignedSalesExport_JSONShapeDateFilterAndMarksExported(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 1250, "x")
	e.seedUS(t, "s2", "R-2", "2026-06-16T09:00:00Z", 99, "y")
	rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=json&from=2026-06-16&to=2026-06-16", nil)
	var got struct {
		Version     string `json:"version"`
		GeneratedAt string `json:"generated_at"`
		Sales       []struct {
			SaleID     string `json:"sale_id"`
			ReceiptNo  string `json:"receipt_no"`
			SoldAt     string `json:"sold_at"`
			TotalMinor int64  `json:"total_minor"`
			Currency   string `json:"currency"`
			ReasonCode string `json:"reason_code"`
			ExportedAt string `json:"exported_at"`
		} `json:"sales"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("%v\n%s", err, rec.Body.String())
	}
	if got.Version != "unsigned_sales.v2" || len(got.Sales) != 1 || got.Sales[0].SaleID != "s2" ||
		got.Sales[0].TotalMinor != 99 || got.Sales[0].Currency != "EUR" || got.Sales[0].SoldAt != "2026-06-16T09:00:00Z" {
		t.Fatalf("payload = %+v", got)
	}
	if _, err := time.Parse(time.RFC3339, got.GeneratedAt); err != nil {
		t.Fatalf("generated_at not ISO-8601: %q", got.GeneratedAt)
	}
	// Only the exported sale is marked.
	rows, _ := data.NewPOSRepo(e.dp.Db).ListUnsignedSales(context.Background(), data.UnsignedSalesFilter{})
	if rows[0].ExportedAt != "" || rows[1].ExportedAt == "" {
		t.Fatalf("exported flags: %q %q", rows[0].ExportedAt, rows[1].ExportedAt)
	}
	// An empty range is valid JSON with no sales.
	empty := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=json&from=2030-01-01", nil)
	if !json.Valid(empty.Body.Bytes()) || !strings.Contains(empty.Body.String(), `"sales":[]`) {
		t.Fatalf("empty export = %s", empty.Body.String())
	}
}

func TestUnsignedSalesExport_StreamsMoreThanOnePageWithoutLoadingAll(t *testing.T) {
	e := newUSEnv(t, false)
	n := data.UnsignedSalesMaxPage + 7
	tx, _ := e.dp.Db.Begin()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("s%04d", i)
		at := time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Second).Format(time.RFC3339)
		if _, err := tx.Exec(`INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at, local_date)
VALUES(?, ?, 'completed', 'sale', 'EUR', 1, 0, 0, 1, ?, ?, '2026-06-15')`, id, "R"+id, at, at); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO audit_log(id, entity_type, entity_id, action, data_json, created_at) VALUES(?, 'sale', ?, 'unsigned_fiscal_signing', '{"outcome":"backend","reason":"x"}', ?)`, "a"+id, id, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv", nil)
	recs, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(rec.Body.String(), "\xef\xbb\xbf"))).ReadAll()
	if err != nil || len(recs) != n+1 {
		t.Fatalf("exported %d rows (err %v), want %d", len(recs)-1, err, n)
	}
	seen := map[string]bool{}
	for _, r := range recs[1:] {
		if seen[r[0]] {
			t.Fatalf("row %s exported twice across the page boundary", r[0])
		}
		seen[r[0]] = true
	}
}

func TestUnsignedSalesExport_CashierDeniedManagerAuditedAndBadInput(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 1250, "x")
	for _, p := range []string{"/api/fiscal/unsigned-sales/export?format=csv", "/api/fiscal/unsigned-sales/export?format=json", "/ui/fiscal/unsigned-sales"} {
		if rec := e.as(t, usCashier, "GET", p, nil); rec.Code != http.StatusForbidden {
			t.Errorf("cashier GET %s = %d, want 403", p, rec.Code)
		}
	}
	var audits int
	_ = e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='unsigned_sales_export'`).Scan(&audits)
	if audits != 0 {
		t.Fatal("a refused export must write no export audit row")
	}
	if rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=xml", nil); rec.Code != 400 {
		t.Errorf("unknown format = %d, want 400", rec.Code)
	}
	if rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv&from=15/06/2026", nil); rec.Code != 400 {
		t.Errorf("bad date = %d, want 400", rec.Code)
	}
	if rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv&from=2026-06-01&to=2026-06-30", nil); rec.Code != 200 {
		t.Fatalf("manager export = %d", rec.Code)
	}
	var actor, payload string
	if err := e.dp.Db.QueryRow(`SELECT actor_id, data_json FROM audit_log WHERE action='unsigned_sales_export'`).Scan(&actor, &payload); err != nil {
		t.Fatalf("no export audit row: %v", err)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(payload), &p)
	if actor != "mgr1" || p["format"] != "csv" || p["from"] != "2026-06-01" || p["to"] != "2026-06-30" || p["count"] != float64(1) {
		t.Fatalf("audit = actor %q payload %s", actor, payload)
	}
}

func TestUnsignedSalesPage_ListsRowsAndHidesSendWhileTheFlagIsOff(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 1250, "signer did not answer")
	body := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	for _, want := range []string{"R-1", "signer did not answer", "Download CSV", "Download JSON", "Not exported"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `id="unsigned-send"`) {
		t.Error("the send card must not exist while the feature switch is off")
	}
	// The send routes do not exist either.
	rec := e.as(t, usManager, "POST", "/api/fiscal/unsigned-sales/send-settings", url.Values{"mode": {"auto"}, "destination": {"https://example.com/x"}, "confirm_token": {"deadbeef"}})
	if v, _, _ := e.dp.Settings.Get(context.Background(), keyUnsignedSendMode); v != "" || rec.Code == http.StatusSeeOther {
		t.Fatalf("send settings changed with the switch off (mode %q, code %d)", v, rec.Code)
	}
}

func TestUnsignedSend_EmptyDestinationSaysSoAndNothingIsSent(t *testing.T) {
	e := newUSEnv(t, true)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 1250, "x")
	sink := &usTestSink{}
	orig := unsignedSinkFactory
	unsignedSinkFactory = func(*common.Deps, string) (unsignedsales.UnsignedSalesSink, error) { return sink, nil }
	t.Cleanup(func() { unsignedSinkFactory = orig })
	_ = e.dp.Settings.SetMany(context.Background(), map[string]string{keyUnsignedSendMode: "auto"})
	body := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	if !strings.Contains(body, "No destination set yet") {
		t.Fatal("the page must say plainly that no destination is set")
	}
	rec := e.as(t, usManager, "POST", "/api/fiscal/unsigned-sales/send-now", url.Values{})
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "no_destination") {
		t.Fatalf("send now = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if len(sink.Batches) != 0 {
		t.Fatal("something was sent without a destination")
	}
}

var usTokenRe = regexp.MustCompile(`name="confirm_token" value="([0-9a-f]+)"`)

func (e *usEnv) postSettings(t *testing.T, u auth.User, f url.Values, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/fiscal/unsigned-sales/send-settings", strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, u))
	return rec
}

func TestUnsignedSend_EnablingNeedsTheServerIssuedTokenForThatHost(t *testing.T) {
	e := newUSEnv(t, true)
	ctx := context.Background()
	post := func(u auth.User, f url.Values) *httptest.ResponseRecorder { return e.postSettings(t, u, f, nil) }
	f := url.Values{"mode": {"auto"}, "destination": {"https://intake.example.com/in?token=SECRET"}}
	// Step 1: shows the host, issues a token, saves nothing.
	rec := post(usManager, f)
	body := rec.Body.String()
	m := usTokenRe.FindStringSubmatch(body)
	if rec.Code != 200 || !strings.Contains(body, "intake.example.com") || m == nil {
		t.Fatalf("step 1 = %d, must show the host and a token", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "" {
		t.Fatalf("mode saved before the confirm: %q", v)
	}
	// The confirm form names its verb and is a plain boosted post (no hx-post
	// without a target: that swapped the whole page into the form).
	for _, want := range []string{`hx-confirm="`, `data-confirm-ok="Turn sending on"`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm form lacks %s", want)
		}
	}
	// Only the confirm form is read: the page's status bar may carry chips
	// that post on their own (update ready, release notes), depending on what
	// other tests left in the process (a -shuffle order showed one).
	form := body
	if i := strings.Index(body, `name="confirm_token"`); i >= 0 {
		start := strings.LastIndex(body[:i], "<form")
		end := strings.Index(body[i:], "</form>")
		if start < 0 || end < 0 {
			t.Fatalf("the confirm token is not inside a form")
		}
		form = body[start : i+end]
	}
	if strings.Contains(form, "hx-post=") {
		t.Error("the confirm form must not hx-post (it nested the whole page inside the form)")
	}
	// The old trick (posting a host) does nothing; a made-up token does nothing.
	for _, bad := range []url.Values{
		{"mode": {"auto"}, "destination": f["destination"], "confirm_host": {"intake.example.com"}},
		{"mode": {"auto"}, "destination": f["destination"], "confirm_token": {"00000000000000000000000000000000"}},
	} {
		if r := post(usManager, bad); r.Code != 200 || usTokenRe.FindStringSubmatch(r.Body.String()) == nil {
			t.Fatalf("a bad confirmation must only show the confirm step again, got %d", r.Code)
		}
		if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "" {
			t.Fatal("sending was enabled without a valid token")
		}
	}
	// A fresh token (the bad attempts above re-issued one) bound to ANOTHER host is refused.
	other := post(usManager, url.Values{"mode": {"auto"}, "destination": {"https://other.example.org/in"}})
	otherTok := usTokenRe.FindStringSubmatch(other.Body.String())[1]
	if r := post(usManager, url.Values{"mode": {"auto"}, "destination": f["destination"], "confirm_token": {otherTok}}); r.Code != 200 {
		t.Fatalf("a token for another host must not confirm, got %d", r.Code)
	}
	// A cashier cannot, even with a good token.
	good := usTokenRe.FindStringSubmatch(post(usManager, f).Body.String())[1]
	f.Set("confirm_token", good)
	if r := post(usCashier, f); r.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d", r.Code)
	}
	// Step 2, with the HX-Request header the boosted form really sends: a 303,
	// never a page that would be swapped inside the form.
	rec = e.postSettings(t, usManager, f, map[string]string{"HX-Request": "true", "HX-Boosted": "true"})
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(rec.Header().Get("Location"), "/ui/fiscal/unsigned-sales") {
		t.Fatalf("step 2 = %d %q, want a 303 to the page", rec.Code, rec.Header().Get("Location"))
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "auto" {
		t.Fatalf("mode = %q", v)
	}
	// The token is single use.
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendConfirmToken); v != "" {
		t.Fatalf("token not consumed: %q", v)
	}
	// The audit row names the host, never the URL's path or token.
	var payload string
	_ = e.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='unsigned_send_settings'`).Scan(&payload)
	if !strings.Contains(payload, "intake.example.com") || strings.Contains(payload, "SECRET") {
		t.Fatalf("audit payload = %s", payload)
	}
	page := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	if !strings.Contains(page, "intake.example.com") || strings.Contains(page, "SECRET") {
		t.Fatal("page must show the host only")
	}
}

// Reviewer finding 3: state-changing posts are same-origin only.
func TestUnsignedSend_CrossSitePostsAreRefused(t *testing.T) {
	e := newUSEnv(t, true)
	f := url.Values{"mode": {"manual"}, "destination": {"https://intake.example.com/in"}}
	for name, hdr := range map[string]map[string]string{
		"cross-site Origin":   {"Origin": "https://evil.example.net"},
		"Sec-Fetch-Site":      {"Sec-Fetch-Site": "cross-site"},
		"same-site other app": {"Sec-Fetch-Site": "same-site"},
	} {
		if rec := e.postSettings(t, usManager, f, hdr); rec.Code != http.StatusForbidden {
			t.Errorf("send-settings with %s = %d, want 403", name, rec.Code)
		}
		req := httptest.NewRequest("POST", "/api/fiscal/unsigned-sales/send-now", nil)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		e.mux.ServeHTTP(rec, auth.WithUser(req, usManager))
		if rec.Code != http.StatusForbidden {
			t.Errorf("send-now with %s = %d, want 403", name, rec.Code)
		}
	}
	if v, _, _ := e.dp.Settings.Get(context.Background(), keyUnsignedSendMode); v != "" {
		t.Fatalf("a refused post changed the mode to %q", v)
	}
}

func TestUnsignedSend_RefusedDestinationShowsInlineAndKeepsTheInput(t *testing.T) {
	e := newUSEnv(t, true)
	for _, d := range []string{"http://example.com/x", "https://127.0.0.1/x", "https://192.168.1.2/x", "https://169.254.169.254/x", "https://localhost/x"} {
		rec := e.postSettings(t, usManager, url.Values{"mode": {"manual"}, "destination": {d}}, nil)
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, `role="alert"`) ||
			!strings.Contains(body, "This destination is not allowed") || !strings.Contains(body, `value="`+d+`"`) ||
			!strings.Contains(body, `id="unsigned-send"`) {
			t.Errorf("destination %q: code %d, want the page with an inline error and the input kept", d, rec.Code)
		}
	}
	if rec := e.postSettings(t, usManager, url.Values{"mode": {"always"}}, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `id="unsigned-send"`) {
		t.Errorf("bad mode = %d", rec.Code)
	}
}

// Reviewer finding 5: an empty field keeps the stored destination; Clear drops it
// together with its confirmed host.
func TestUnsignedSend_EmptyFieldKeepsAndClearRemoves(t *testing.T) {
	e := newUSEnv(t, true)
	ctx := context.Background()
	if err := e.dp.Settings.SetMany(ctx, map[string]string{keyUnsignedSendMode: "manual", keyUnsignedSendDestination: "https://intake.example.com/in", keyUnsignedSendConfirmedHost: "intake.example.com"}); err != nil {
		t.Fatal(err)
	}
	// Change the mode only: destination field left empty.
	if rec := e.postSettings(t, usManager, url.Values{"mode": {"off"}, "destination": {""}}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendDestination); v != "https://intake.example.com/in" {
		t.Fatalf("an empty field wiped the destination: %q", v)
	}
	if rec := e.postSettings(t, usManager, url.Values{"mode": {"off"}, "destination": {""}, "clear_destination": {"1"}}, nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("clear = %d", rec.Code)
	}
	for _, k := range []string{keyUnsignedSendDestination, keyUnsignedSendConfirmedHost} {
		if v, _, _ := e.dp.Settings.Get(ctx, k); v != "" {
			t.Errorf("%s = %q after Clear, want empty", k, v)
		}
	}
	if page := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String(); !strings.Contains(page, "No destination set yet") {
		t.Fatal("after Clear the page must say no destination is set")
	}
}

// Reviewer finding 4: sales confirmed signed afterwards are not listed, with a note.
func TestUnsignedSalesPage_NotesSalesConfirmedSignedAfterwards(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 100, "x")
	e.seedUS(t, "s2", "R-2", "2026-06-15T10:00:00Z", 100, "x")
	_ = data.NewPOSRepo(e.dp.Db).InsertAudit(context.Background(), nil, "", "sale", "s2", "fiscal_signing_reconciled", map[string]any{}, "2026-06-15T12:00:00Z", "")
	body := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	if strings.Contains(body, "R-2") || !strings.Contains(body, "R-1") || !strings.Contains(body, "1 sales were confirmed signed afterwards") {
		t.Fatalf("page = list without R-2, with the afterwards note; got:\n%s", body)
	}
	csvOut := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv", nil).Body.String()
	if strings.Contains(csvOut, "R-2") {
		t.Fatal("a sale confirmed signed afterwards was exported as unsigned")
	}
}

// Reviewer finding 14: a restart that left an outage open closes it, unless the
// owner's switch is still off.
func TestOutageLog_BootClosesAStaleOutageUnlessTheSwitchIsOff(t *testing.T) {
	e := newCNEnv(t, nil)
	repo := data.NewPOSRepo(e.dp.Db)
	ctx := context.Background()
	_, _, _ = repo.OpenSigningOutage(ctx, "breaker", time.Now().Add(-time.Hour))
	_ = e.dp.Settings.Set(ctx, fiscalSigningSwitchKey, fiscalSigningSwitchOff) // settings-write:allow test
	closeStaleSigningOutageAtBoot(e.dp)
	if o, _ := repo.ListSigningOutages(ctx, 5); len(o) != 1 || o[0].EndedAt != "" {
		t.Fatalf("switch off: the outage must stay open, got %+v", o)
	}
	_ = e.dp.Settings.Set(ctx, fiscalSigningSwitchKey, "") // settings-write:allow test
	closeStaleSigningOutageAtBoot(e.dp)
	if o, _ := repo.ListSigningOutages(ctx, 5); len(o) != 1 || o[0].EndedAt == "" {
		t.Fatalf("signing fine: the stale outage must be closed, got %+v", o)
	}
}

// A hanging destination never delays a sale: the sale path does not touch the
// sender, and the sender holds no database transaction while it waits.
func TestUnsignedSend_AutoModeNeverBlocksASale(t *testing.T) {
	var asks atomic.Int32
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		asks.Add(1)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	dp.Cfg.UnsignedSalesSend = true
	for i := 0; i < 3; i++ {
		tenderOne(t, mux, dp) // three unsigned sales to queue
	}
	hang := &usTestSink{Block: make(chan struct{}), Entered: make(chan struct{}, 1)}
	orig := unsignedSinkFactory
	unsignedSinkFactory = func(*common.Deps, string) (unsignedsales.UnsignedSalesSink, error) { return hang, nil }
	t.Cleanup(func() { unsignedSinkFactory = orig })
	ctx, cancel := context.WithCancel(context.Background())
	_ = dp.Settings.SetMany(ctx, map[string]string{keyUnsignedSendMode: "auto", keyUnsignedSendDestination: "https://example.com/in"})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = unsignedSenderFor(dp).Run(ctx, false) }()
	select { // wait until the sender is really inside the hanging Send
	case <-hang.Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the sender never reached the sink")
	}
	start := time.Now()
	tenderOne(t, mux, dp)
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("a sale took %v while the sink hung", d)
	}
	cancel()
	<-done
}

// --- outage log, driven by the real breaker and the owner switch ---------------

func TestOutageLog_BreakerOpensAndTheProbeCloses(t *testing.T) {
	mux, dp := breakerTestSetup(t, func(ctx context.Context, ev plugins.Event) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	var healthy atomic.Bool
	origProbe := fiscalBreakerProbe
	fiscalBreakerProbe = func(context.Context, *common.Deps) (bool, bool) { return healthy.Load(), false }
	t.Cleanup(func() { fiscalBreakerProbe = origProbe })
	fiscalBreakerProbeEvery = 20 * time.Millisecond
	repo := data.NewPOSRepo(dp.Db)
	ctx := context.Background()

	if o, _ := repo.ListSigningOutages(ctx, 5); len(o) != 0 {
		t.Fatalf("outage before any failure: %+v", o)
	}
	for i := 0; i < fiscalBreakerThreshold+2; i++ {
		tenderOne(t, mux, dp)
	}
	o, _ := repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt != "" || o[0].Reason != "signer_unreachable" || o[0].UnsignedCount < 2 {
		t.Fatalf("open outage = %+v", o)
	}
	healthy.Store(true)
	deadline := time.Now().Add(5 * time.Second)
	for {
		o, _ = repo.ListSigningOutages(ctx, 5)
		if len(o) == 1 && o[0].EndedAt != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe closed the breaker but the outage stayed open: %+v", o)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if o[0].UnsignedCount < 2 {
		t.Fatalf("closed outage count = %d", o[0].UnsignedCount)
	}
	// The sales made during the outage are tied to it.
	rows, _ := repo.ListUnsignedSales(ctx, data.UnsignedSalesFilter{})
	tied := 0
	for _, r := range rows {
		if r.OutageID == o[0].ID {
			tied++
		}
	}
	if tied < 2 {
		t.Fatalf("only %d of %d sales tied to the outage", tied, len(rows))
	}
}

func TestOutageLog_OwnerSwitchOpensAndCloses(t *testing.T) {
	e := newCNEnv(t, nil)
	repo := data.NewPOSRepo(e.dp.Db)
	ctx := context.Background()
	post := func(state string) {
		if rec := e.do(t, "POST", "/api/settings/fiscal-provider/signing", url.Values{"state": {state}, "owner_pin": {cnOwnerPIN}}); rec.Code != http.StatusSeeOther {
			t.Fatalf("switch %s = %d", state, rec.Code)
		}
	}
	post("off")
	o, _ := repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt != "" || o[0].Reason != "switch" {
		t.Fatalf("after off: %+v", o)
	}
	post("on")
	o, _ = repo.ListSigningOutages(ctx, 5)
	if len(o) != 1 || o[0].EndedAt == "" {
		t.Fatalf("after on: %+v", o)
	}
}

// The unsigned_send settings are this till's own and the new routes are
// refused in the demo.
func TestUnsignedSales_SettingsArePerTillAndDemoDeniesTheRoutes(t *testing.T) {
	for _, k := range []string{keyUnsignedSendMode, keyUnsignedSendDestination, keyUnsignedSendConfirmedHost} {
		if data.SettingScope(k) != data.SettingPerTill {
			t.Errorf("%s must be per-till", k)
		}
	}
	for _, r := range []string{"GET /ui/fiscal/unsigned-sales", "GET /api/fiscal/unsigned-sales/export", "POST /api/fiscal/unsigned-sales/send-settings", "POST /api/fiscal/unsigned-sales/send-now"} {
		if !demoDeniedRoutes[r] {
			t.Errorf("%s must be denied in the demo", r)
		}
	}
}

// usTestSink records batches; Block (if set) models a hanging destination.
type usTestSink struct {
	Batches []unsignedsales.Batch
	Block   chan struct{}
	Entered chan struct{} // signalled when Send is entered
}

func (s *usTestSink) Send(ctx context.Context, b unsignedsales.Batch) error {
	if s.Entered != nil {
		select {
		case s.Entered <- struct{}{}:
		default:
		}
	}
	if s.Block != nil {
		select {
		case <-s.Block:
		case <-ctx.Done():
			return &unsignedsales.SendError{Code: "timeout"}
		}
	}
	s.Batches = append(s.Batches, b)
	return nil
}

// Second review, finding 3: the 10-minute token expiry is enforced.
func TestUnsignedSend_AnExpiredConfirmTokenIsRefused(t *testing.T) {
	e := newUSEnv(t, true)
	ctx := context.Background()
	f := url.Values{"mode": {"auto"}, "destination": {"https://intake.example.com/in"}}
	tok := usTokenRe.FindStringSubmatch(e.postSettings(t, usManager, f, nil).Body.String())[1]
	// Age the stored token past its expiry.
	past := strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
	if err := e.dp.Settings.Set(ctx, keyUnsignedSendConfirmToken, tok+"|intake.example.com|"+past); err != nil { // settings-write:allow test
		t.Fatal(err)
	}
	f.Set("confirm_token", tok)
	rec := e.postSettings(t, usManager, f, nil)
	if rec.Code != 200 || usTokenRe.FindStringSubmatch(rec.Body.String()) == nil {
		t.Fatalf("an expired token must only show the confirm step again, got %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "" {
		t.Fatalf("sending was enabled with an expired token: %q", v)
	}
}

// Second review, finding 5: the download changes state, so it is same-origin only
// and a refused one stamps and audits nothing.
func TestUnsignedSalesExport_CrossSiteIsRefusedAndStampsNothing(t *testing.T) {
	e := newUSEnv(t, false)
	e.seedUS(t, "s1", "R-1", "2026-06-15T09:00:00Z", 100, "x")
	req := httptest.NewRequest("GET", "/api/fiscal/unsigned-sales/export?format=csv", nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, auth.WithUser(req, usManager))
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "R-1") {
		t.Fatalf("cross-site export = %d", rec.Code)
	}
	rows, _ := data.NewPOSRepo(e.dp.Db).ListUnsignedSales(context.Background(), data.UnsignedSalesFilter{})
	var audits int
	_ = e.dp.Db.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action='unsigned_sales_export'`).Scan(&audits)
	if rows[0].ExportedAt != "" || audits != 0 {
		t.Fatalf("a refused download stamped %q / audited %d", rows[0].ExportedAt, audits)
	}
	// The same download from the page's own origin works and stamps afterwards.
	if rec := e.as(t, usManager, "GET", "/api/fiscal/unsigned-sales/export?format=csv", nil); rec.Code != 200 {
		t.Fatalf("same-origin export = %d", rec.Code)
	}
	rows, _ = data.NewPOSRepo(e.dp.Db).ListUnsignedSales(context.Background(), data.UnsignedSalesFilter{})
	if rows[0].ExportedAt == "" {
		t.Fatal("a completed download must stamp exported_at")
	}
}
