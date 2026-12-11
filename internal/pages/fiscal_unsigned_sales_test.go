package pages

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	if got.Version != "unsigned_sales.v1" || len(got.Sales) != 1 || got.Sales[0].SaleID != "s2" ||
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
	rec := e.as(t, usManager, "POST", "/api/fiscal/unsigned-sales/send-settings", url.Values{"mode": {"auto"}, "destination": {"https://example.com/x"}, "confirm_host": {"example.com"}})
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

func TestUnsignedSend_EnablingNeedsTheHostConfirmedAndRefusesPrivateTargets(t *testing.T) {
	e := newUSEnv(t, true)
	ctx := context.Background()
	post := func(u auth.User, f url.Values) *httptest.ResponseRecorder {
		return e.as(t, u, "POST", "/api/fiscal/unsigned-sales/send-settings", f)
	}
	f := url.Values{"mode": {"auto"}, "destination": {"https://intake.example.com/in?token=SECRET"}}
	// Step 1: shows the host, saves nothing.
	rec := post(usManager, f)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "intake.example.com") {
		t.Fatalf("step 1 = %d, must show the host", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "" {
		t.Fatalf("mode saved before the confirm: %q", v)
	}
	if strings.Contains(rec.Body.String(), "SECRET") && !strings.Contains(rec.Body.String(), `name="destination"`) {
		t.Fatal("unexpected secret rendering")
	}
	// A cashier cannot.
	if rec := post(usCashier, f); rec.Code != http.StatusForbidden {
		t.Fatalf("cashier = %d", rec.Code)
	}
	// Step 2 with the host confirmed saves it.
	f.Set("confirm_host", "intake.example.com")
	if rec := post(usManager, f); rec.Code != http.StatusSeeOther {
		t.Fatalf("step 2 = %d", rec.Code)
	}
	if v, _, _ := e.dp.Settings.Get(ctx, keyUnsignedSendMode); v != "auto" {
		t.Fatalf("mode = %q", v)
	}
	// The audit row names the host, never the URL's path or token.
	var payload string
	_ = e.dp.Db.QueryRow(`SELECT data_json FROM audit_log WHERE action='unsigned_send_settings'`).Scan(&payload)
	if !strings.Contains(payload, "intake.example.com") || strings.Contains(payload, "SECRET") {
		t.Fatalf("audit payload = %s", payload)
	}
	// The page shows the host, not the saved address.
	page := e.as(t, usManager, "GET", "/ui/fiscal/unsigned-sales", nil).Body.String()
	if !strings.Contains(page, "intake.example.com") || strings.Contains(page, "SECRET") {
		t.Fatal("page must show the host only")
	}
	// Refusals: http, loopback, private, link-local, junk mode.
	for _, d := range []string{"http://example.com/x", "https://127.0.0.1/x", "https://192.168.1.2/x", "https://169.254.169.254/x", "https://localhost/x"} {
		rec := post(usManager, url.Values{"mode": {"manual"}, "destination": {d}, "confirm_host": {"x"}})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("destination %q = %d, want 400", d, rec.Code)
		}
	}
	if rec := post(usManager, url.Values{"mode": {"always"}}); rec.Code != http.StatusBadRequest {
		t.Errorf("bad mode = %d", rec.Code)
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
	hang := &usTestSink{Block: make(chan struct{})}
	orig := unsignedSinkFactory
	unsignedSinkFactory = func(*common.Deps, string) (unsignedsales.UnsignedSalesSink, error) { return hang, nil }
	t.Cleanup(func() { unsignedSinkFactory = orig })
	ctx, cancel := context.WithCancel(context.Background())
	_ = dp.Settings.SetMany(ctx, map[string]string{keyUnsignedSendMode: "auto", keyUnsignedSendDestination: "https://example.com/in"})
	done := make(chan struct{})
	go func() { defer close(done); _, _ = unsignedSenderFor(dp).Run(ctx, false) }()
	time.Sleep(300 * time.Millisecond) // the sender is now inside the hanging Send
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
	if len(o) != 1 || o[0].EndedAt != "" || o[0].Reason != "breaker" || o[0].UnsignedCount < 2 {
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
}

func (s *usTestSink) Send(ctx context.Context, b unsignedsales.Batch) error {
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
