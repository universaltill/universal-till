package cloudsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

// ADR-0276: till-side producer for the cloud sales journal. Drives
// pushSalesJournal against an httptest cloud and asserts what goes over the
// wire and what the ledger remembers.

type journalCloud struct {
	mu     sync.Mutex
	status int
	posts  []journalPost
	// probes are the empty batches the till sends before any row (ADR-0276:
	// dark until the cloud switch is on); kept apart from posts.
	probes []journalPost
}

type journalPost struct {
	path, auth string
	raw        []byte
	rows       []map[string]any
	storeID    string
}

func (c *journalCloud) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			StoreID string           `json:"store_id"`
			Rows    []map[string]any `json:"rows"`
		}
		_ = json.Unmarshal(raw, &body)
		c.mu.Lock()
		jp := journalPost{path: r.URL.Path, auth: r.Header.Get("Authorization"), raw: raw, rows: body.Rows, storeID: body.StoreID}
		if body.Rows != nil && len(body.Rows) == 0 {
			c.probes = append(c.probes, jp)
		} else {
			c.posts = append(c.posts, jp)
		}
		status := c.status
		c.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = w.Write([]byte(`{"data":null,"error":{"code":"x","message":"x"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"accepted":` + itoaJ(len(body.Rows)) + `,"duplicates":0,"rejected":[]},"error":null}`))
	})
}

func itoaJ(n int) string { b, _ := json.Marshal(n); return string(b) }

func (c *journalCloud) setStatus(s int) { c.mu.Lock(); c.status = s; c.mu.Unlock() }
func (c *journalCloud) count() int      { c.mu.Lock(); defer c.mu.Unlock(); return len(c.posts) }
func (c *journalCloud) probeCount() int { c.mu.Lock(); defer c.mu.Unlock(); return len(c.probes) }
func (c *journalCloud) all() []journalPost {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]journalPost(nil), c.posts...)
}

func freshJournal(t *testing.T) {
	t.Helper()
	salesJournalClass.reset()
	salesJournalClass.interval.Store(0)
	t.Cleanup(func() { salesJournalClass.reset(); salesJournalClass.interval.Store(int64(5 * time.Minute)) })
}

func TestPushSalesJournal_PostsWholeSaleWithAllowListOnly(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-post.db")
	aggExec(t, f.db, `UPDATE payments SET reference = 'REF-SECRET', masked_pan = '4111********1111' WHERE sale_id = 's-today'`)

	pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)

	posts := cloud.all()
	if len(posts) != 1 {
		t.Fatalf("posts = %d, want 1 batch", len(posts))
	}
	p := posts[0]
	if p.path != "/v1/stores/sales-journal" || p.auth != "Bearer tok-1" || p.storeID != "store-1" {
		t.Fatalf("path/auth/store = %q %q %q", p.path, p.auth, p.storeID)
	}
	if len(p.rows) != 2 {
		t.Fatalf("rows = %d, want both sales", len(p.rows))
	}
	for _, leak := range []string{"REF-SECRET", "4111", "masked_pan", "reference", "auth_code", "voucher_id", "cashier_id"} {
		if strings.Contains(string(p.raw), leak) {
			t.Fatalf("wire carries %q: %s", leak, p.raw)
		}
	}
	var today map[string]any
	for _, r := range p.rows {
		if r["sale_id"] == "s-today" {
			today = r
		}
	}
	if today == nil {
		t.Fatalf("s-today missing: %v", p.rows)
	}
	if today["rev"] != float64(1) || today["total_minor"] != float64(1190) || today["tax_total_minor"] != float64(190) ||
		today["sale_type"] != "sale" || today["currency"] != "GBP" || today["cashier_name"] != "Alice Example" || today["register_name"] != "Front" {
		t.Fatalf("row = %v", today)
	}
	lines := today["lines"].([]any)
	if len(lines) != 1 || lines[0].(map[string]any)["line_total_minor"] != float64(1190) {
		t.Fatalf("lines = %v", lines)
	}
	pays := today["payments"].([]any)
	if len(pays) != 1 || pays[0].(map[string]any)["method"] != "cash" || pays[0].(map[string]any)["amount_minor"] != float64(1190) {
		t.Fatalf("payments = %v", pays)
	}
}

func TestPushSalesJournal_ResendsNothingUntilASaleChanges(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-idem.db")
	cfg := testCfg(srv.URL)

	pushSalesJournal(context.Background(), cfg, f.db)
	salesJournalClass.reset()
	pushSalesJournal(context.Background(), cfg, f.db)
	if n := cloud.count(); n != 1 {
		t.Fatalf("posts after an unchanged second round = %d, want 1", n)
	}

	// A void is a change: only that sale goes again, at rev 2.
	aggExec(t, f.db, `UPDATE sales SET status = 'voided', voided_at = ? WHERE id = 's-prev'`, aggAt(time.Now()))
	salesJournalClass.reset()
	pushSalesJournal(context.Background(), cfg, f.db)
	posts := cloud.all()
	if len(posts) != 2 || len(posts[1].rows) != 1 {
		t.Fatalf("posts = %d / rows %v, want one more batch with one row", len(posts), posts)
	}
	r := posts[1].rows[0]
	if r["sale_id"] != "s-prev" || r["rev"] != float64(2) || r["status"] != "voided" {
		t.Fatalf("void row = %v", r)
	}
}

func TestPushSalesJournal_ReturnCarriesNegativeTotalsAndOriginalLink(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-return.db")
	aggExec(t, f.db, `INSERT INTO sales (id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, local_date, register_id, cashier_id)
VALUES ('r1', 'R-r1', 'completed', 'return', 'GBP', 1000, 0, 190, 1190, ?, date(?, 'localtime'), 'reg-A', 'u1')`, aggAt(f.todayT.Add(time.Hour)), aggAt(f.todayT))
	aggExec(t, f.db, `INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('l1', 'r1', 's-today', 'wrong size')`)

	pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)

	var ret map[string]any
	for _, r := range cloud.all()[0].rows {
		if r["sale_id"] == "r1" {
			ret = r
		}
	}
	if ret == nil {
		t.Fatal("return not uploaded")
	}
	if ret["sale_type"] != "return" || ret["total_minor"] != float64(-1190) || ret["tax_total_minor"] != float64(-190) || ret["original_sale_id"] != "s-today" {
		t.Fatalf("return row = %v", ret)
	}
}

func TestPushSalesJournal_OfflineQueuesAndBackfillsInChunks(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	cloud.setStatus(http.StatusServiceUnavailable)
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-offline.db")
	for i := 0; i < 230; i++ {
		id := "bulk-" + itoaJ(1000+i)
		aggSeedSale(t, f.db, id, f.prevDayT.Add(-time.Duration(i+1)*time.Minute), 190, 1190)
	}
	cfg := testCfg(srv.URL)

	pushSalesJournal(context.Background(), cfg, f.db)
	if _, held, _ := data.NewPOSRepo(f.db).SalesJournalUploadCounts(context.Background()); held != 0 {
		t.Fatalf("a failed round recorded %d sales; the ledger must stay empty", held)
	}

	cloud.setStatus(http.StatusOK)
	salesJournalClass.reset()
	pushSalesJournal(context.Background(), cfg, f.db)
	total, held, err := data.NewPOSRepo(f.db).SalesJournalUploadCounts(context.Background())
	if err != nil || total != 232 || held != 232 {
		t.Fatalf("after the back-fill total/held = %d/%d (%v), want 232/232", total, held, err)
	}
	for _, p := range cloud.all() {
		if len(p.rows) > 100 || len(p.raw) > 256<<10 {
			t.Fatalf("batch of %d rows, %d bytes exceeds the bounds", len(p.rows), len(p.raw))
		}
	}
	// Oldest first.
	var first string
	for _, p := range cloud.all() {
		if len(p.rows) > 0 {
			first, _ = p.rows[0]["created_at"].(string)
			break
		}
	}
	var oldest string
	_ = f.db.QueryRow(`SELECT min(created_at) FROM sales`).Scan(&oldest)
	if first != oldest {
		t.Fatalf("first uploaded %q, oldest sale %q: back-fill must go oldest first", first, oldest)
	}
}

func TestPushSalesJournal_PausesWhenCloudSaysNotEnabled(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusPaymentRequired, http.StatusForbidden} {
		freshJournal(t)
		cloud := &journalCloud{}
		cloud.setStatus(status)
		srv := httptest.NewServer(cloud.handler())
		f := seedAggFixture(t, "journal-pause-"+itoaJ(status)+".db")
		cfg := testCfg(srv.URL)
		pushSalesJournal(context.Background(), cfg, f.db)
		// Even with the throttle open, a paused class stays quiet for an hour.
		salesJournalClass.lastNS.Store(0)
		pushSalesJournal(context.Background(), cfg, f.db)
		if n, p := cloud.count(), cloud.probeCount(); n != 0 || p != 1 {
			t.Fatalf("status %d: %d posts, %d probes, want 0 and 1 (paused, no row sent)", status, n, p)
		}
		if _, held, _ := data.NewPOSRepo(f.db).SalesJournalUploadCounts(context.Background()); held != 0 {
			t.Fatalf("status %d recorded %d sales", status, held)
		}
		srv.Close()
	}
}

// A sale the cloud refuses for good (422) must not wedge the sales behind it.
func TestPushSalesJournal_ARefusedSaleDoesNotBlockTheQueue(t *testing.T) {
	freshJournal(t)
	var mu sync.Mutex
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b struct {
			Rows []map[string]any `json:"rows"`
		}
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		posts++
		mu.Unlock()
		for _, row := range b.Rows {
			if row["sale_id"] == "s-prev" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"data":null,"error":{"code":"invalid_request","message":"x"}}`))
				return
			}
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"accepted":1,"duplicates":0,"rejected":[]},"error":null}`))
	}))
	defer srv.Close()
	f := seedAggFixture(t, "journal-refused.db")
	pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)
	repo := data.NewPOSRepo(f.db)
	total, held, _ := repo.SalesJournalUploadCounts(context.Background())
	if total != 2 || held != 1 {
		t.Fatalf("total/held = %d/%d, want 2/1 (refused sale not counted as held, other accepted)", total, held)
	}
	// Not re-sent within the back-off, re-sent after it.
	if pend, _ := repo.SalesJournalPendingList(context.Background(), 10, time.Now().Add(-heldRefusedRetry)); len(pend) != 0 {
		t.Fatalf("refused sale pending again inside the back-off: %v", pend)
	}
	if pend, _ := repo.SalesJournalPendingList(context.Background(), 10, time.Now().Add(time.Minute)); len(pend) != 1 || pend[0].SaleID != "s-prev" {
		t.Fatalf("refused sale not retried after the back-off: %v", pend)
	}
}

// ADR-0155 §3's never-list holds for the journal too: every field of the LAN
// sale detail, its lines and its payments is classified as sent or kept off
// the wire, so a field added later cannot leak by accident, and a list that
// names a field which no longer exists fails too. The one card-present
// payment field that travels is ReceiptText, the slip as printed, behind
// internal/cardslip (ADR-0276 Amendment 2026-12-24); the structured card
// fields stay kept.
func TestJournalSaleClassifiesEverySaleDetailField(t *testing.T) {
	for _, tc := range []struct {
		typ        reflect.Type
		sent, kept []string
	}{
		{reflect.TypeOf(data.SaleDetail{}),
			[]string{"ID", "ReceiptNo", "DisplayNo", "Status", "SaleType", "OrderType", "TableLabel", "Currency", "Subtotal",
				"DiscountTotal", "TaxTotal", "Total", "ServiceCharge", "CreatedAt", "RegisterID", "Lines", "Payments"},
			[]string{"TenderType", "TableID", "Offline", "SyncStatus", "ServiceChargeTaxBasisBP", "VoucherIssueTotal",
				"TaxInclusive", "CashierID", "Charges", "VoucherIssues",
				// TestMode (ut-docs#8080): the test-shop stamp stays on the till in this
				// slice, as on the cloud link (ADR-0155 section 3); sending it is a later slice.
				"TestMode"}},
		{reflect.TypeOf(data.SaleDetailLine{}),
			[]string{"Name", "SKU", "ItemID", "VariantID", "Qty", "UnitPrice", "LineDiscount", "TaxRateBP", "TaxAmount",
				"LineTotal", "Modifiers", "OrderType"},
			[]string{"ID", "PluginRef", "PluginRefBy", "StaffID", "StaffName"}},
		{reflect.TypeOf(data.SaleDetailPayment{}),
			[]string{"Method", "Amount", "ChangeGiven", "TipAmount", "ReceiptText"},
			[]string{"ID", "Reference", "MaskedPAN", "AuthCode", "TerminalID", "TraceID", "VoucherID", "PaidAt", "TipRecipient", "ByHand"}},
	} {
		seen := map[string]bool{}
		for i := range tc.typ.NumField() {
			n := tc.typ.Field(i).Name
			seen[n] = true
			if slices.Contains(tc.sent, n) == slices.Contains(tc.kept, n) {
				t.Errorf("data.%s.%s is not classified for the cloud journal exactly once: add it to sent (and map it) or kept (ADR-0276)", tc.typ.Name(), n)
			}
		}
		for _, n := range append(append([]string{}, tc.sent...), tc.kept...) {
			if !seen[n] {
				t.Errorf("the classification names data.%s.%s, which no longer exists", tc.typ.Name(), n)
			}
		}
	}
}

// cardSlipFixture turns s-today into a card sale carrying every card field
// and the given slip.
func cardSlipFixture(t *testing.T, name, slip string) aggFixture {
	t.Helper()
	f := seedAggFixture(t, name)
	aggExec(t, f.db, `INSERT OR IGNORE INTO payment_methods (id, name, type, is_active) VALUES ('card', 'Card', 'card', 1)`)
	aggExec(t, f.db, `UPDATE payments SET method_id = 'card', reference = 'REF-SECRET', masked_pan = 'VISA **** 1111',
  auth_code = 'AUTH-SECRET', terminal_id = 'TID-SECRET', trace_id = 'TRACE-SECRET', receipt_text = ? WHERE sale_id = 's-today'`, slip)
	return f
}

// journalPaymentOf returns the first payment of sale id in the posted rows.
func journalPaymentOf(t *testing.T, posts []journalPost, id string) map[string]any {
	t.Helper()
	for _, p := range posts {
		for _, r := range p.rows {
			if r["sale_id"] == id {
				pays, _ := r["payments"].([]any)
				if len(pays) != 1 {
					t.Fatalf("%s payments = %v", id, pays)
				}
				return pays[0].(map[string]any)
			}
		}
	}
	t.Fatalf("%s not posted", id)
	return nil
}

// ADR-0276 Amendment 2026-12-24: the slip text travels on the payment; the
// structured card fields never do.
func TestPushSalesJournal_CarriesSlipText(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	const slip = "VISA ************1111\nAUTH CODE 123456"
	f := cardSlipFixture(t, "journal-slip.db", slip)

	pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)

	posts := cloud.all()
	if got := journalPaymentOf(t, posts, "s-today")["receipt_text"]; got != slip {
		t.Fatalf("payment receipt_text = %v, want the stored slip", got)
	}
	if _, ok := journalPaymentOf(t, posts, "s-prev")["receipt_text"]; ok {
		t.Fatal("a payment without a slip carries a receipt_text key")
	}
	for _, leak := range []string{"masked_pan", "auth_code", "terminal_id", "trace_id", "\"reference\"", "REF-SECRET",
		"AUTH-SECRET", "TID-SECRET", "TRACE-SECRET", "VISA **** 1111"} {
		if strings.Contains(string(posts[0].raw), leak) {
			t.Fatalf("wire carries %q", leak)
		}
	}
}

// A slip holding a full card number, or one showing leading digits, is
// withheld: the sale goes, its payment without receipt_text.
func TestPushSalesJournal_WithholdsSlipWithCardNumber(t *testing.T) {
	for _, slip := range []string{"CARDHOLDER COPY\nVISA 4111 1111 1111 1111\nAUTH 123456", "VISA 411111******1111"} {
		freshJournal(t)
		cloud := &journalCloud{}
		srv := httptest.NewServer(cloud.handler())
		f := cardSlipFixture(t, "journal-slip-pan.db", slip)

		pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)
		srv.Close()

		posts := cloud.all()
		if _, ok := journalPaymentOf(t, posts, "s-today")["receipt_text"]; ok {
			t.Fatal("a slip with a card number was sent")
		}
		if strings.Contains(string(posts[0].raw), "4111") || strings.Contains(string(posts[0].raw), "CARDHOLDER") {
			t.Fatal("the wire carries the withheld slip")
		}
		if _, held, _ := data.NewPOSRepo(f.db).SalesJournalUploadCounts(context.Background()); held != 2 {
			t.Fatalf("held = %d, want both sales (a withheld slip never holds a sale back)", held)
		}
	}
}

// legacyJournalSale encodes a row exactly as the till did before the slip
// (a payment had four fields): the hash a held sale carries in the ledger.
type legacyJournalPayment struct {
	Method           string `json:"method"`
	AmountMinor      int64  `json:"amount_minor"`
	ChangeGivenMinor int64  `json:"change_given_minor"`
	TipMinor         int64  `json:"tip_minor"`
}

type legacyJournalSale struct {
	JournalSale
	Payments []legacyJournalPayment `json:"payments"`
}

// A sale without a slip encodes byte for byte as before the change, so the
// sales the cloud already holds are not sent again.
func TestPushSalesJournal_SaleWithoutSlipHashUnchanged(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := seedAggFixture(t, "journal-legacy-hash.db")
	ctx := context.Background()
	repo := data.NewPOSRepo(f.db)
	pending, err := repo.SalesJournalPendingList(ctx, 10, time.Now())
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	for _, p := range pending {
		detail, _, err := repo.GetSaleDetailByID(ctx, p.SaleID)
		if err != nil {
			t.Fatal(err)
		}
		prov, _, _ := repo.SaleProvenance(ctx, p.SaleID)
		extras, _ := repo.SalesJournalExtrasFor(ctx, p.SaleID)
		row, _ := journalSaleOf(detail, prov, extras)
		legacy := legacyJournalSale{JournalSale: row}
		for _, pm := range row.Payments {
			legacy.Payments = append(legacy.Payments, legacyJournalPayment{pm.Method, pm.AmountMinor, pm.ChangeGivenMinor, pm.TipMinor})
		}
		body, err := json.Marshal(legacy)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		// A stale fingerprint makes both sales pending: they are read, mapped
		// and hashed, and must match the legacy hash.
		if err := repo.RecordSalesJournalUpload(ctx, p.SaleID, 1, hex.EncodeToString(sum[:]), "fp-before-upgrade", time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	pushSalesJournal(ctx, testCfg(srv.URL), f.db)

	if n := cloud.count(); n != 0 {
		t.Fatalf("posts = %d, want 0: a sale without a slip must hash exactly as before", n)
	}
	if pend, _ := repo.SalesJournalPendingList(ctx, 10, time.Now()); len(pend) != 0 {
		t.Fatalf("still pending after the round: %v", pend)
	}
}

// A slip is part of the row's content: a held card sale whose slip appears
// later goes again at rev+1 the next time its sale changes (the ledger's
// fingerprint covers the sales row, not the payments), once, then nothing.
func TestPushSalesJournal_SlipChangeResendsOnce(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := cardSlipFixture(t, "journal-slip-later.db", "")
	aggExec(t, f.db, `UPDATE payments SET receipt_text = NULL WHERE sale_id = 's-today'`)
	cfg := testCfg(srv.URL)
	pushSalesJournal(context.Background(), cfg, f.db)
	if n := cloud.count(); n != 1 {
		t.Fatalf("first round posts = %d, want 1", n)
	}

	aggExec(t, f.db, `UPDATE payments SET receipt_text = 'CARDHOLDER COPY' WHERE sale_id = 's-today'`)
	aggExec(t, f.db, `UPDATE sales SET status = 'voided', voided_at = ? WHERE id = 's-today'`, aggAt(time.Now()))
	salesJournalClass.reset()
	pushSalesJournal(context.Background(), cfg, f.db)
	posts := cloud.all()
	if len(posts) != 2 || len(posts[1].rows) != 1 {
		t.Fatalf("posts = %d, want one more batch with one row", len(posts))
	}
	if r := posts[1].rows[0]; r["sale_id"] != "s-today" || r["rev"] != float64(2) {
		t.Fatalf("resent row = %v", r)
	}
	if got := journalPaymentOf(t, posts[1:], "s-today")["receipt_text"]; got != "CARDHOLDER COPY" {
		t.Fatalf("rev 2 receipt_text = %v", got)
	}

	salesJournalClass.reset()
	pushSalesJournal(context.Background(), cfg, f.db)
	if n := cloud.count(); n != 2 {
		t.Fatalf("posts after an unchanged round = %d, want 2", n)
	}
}

// Reviewer, ut-docs#8722: what the upgrade does to a card sale the cloud
// already holds. The pending check compares the fingerprint of the sales row
// (salesJournalFPExpr), never the payments, so a held card sale is not even
// read again just because its payment has a slip: no upload on upgrade, and
// its ledger hash stays the pre-upgrade one.
func TestPushSalesJournal_HeldCardSaleWithSlipNotResentOnUpgrade(t *testing.T) {
	freshJournal(t)
	cloud := &journalCloud{}
	srv := httptest.NewServer(cloud.handler())
	defer srv.Close()
	f := cardSlipFixture(t, "journal-held-slip.db", "CARDHOLDER COPY\nAUTH CODE 123456")
	ctx := context.Background()
	repo := data.NewPOSRepo(f.db)
	pending, err := repo.SalesJournalPendingList(ctx, 10, time.Now())
	if err != nil || len(pending) != 2 {
		t.Fatalf("pending = %v, %v", pending, err)
	}
	for _, p := range pending { // held before the upgrade: the current fingerprint, the old (slip-less) hash
		if err := repo.RecordSalesJournalUpload(ctx, p.SaleID, 1, "hash-before-upgrade", p.SourceFP, time.Now()); err != nil {
			t.Fatal(err)
		}
	}

	pushSalesJournal(ctx, testCfg(srv.URL), f.db)

	if n := cloud.count() + cloud.probeCount(); n != 0 {
		t.Fatalf("requests = %d, want 0: a held card sale is not sent again for its slip", n)
	}
}

// The slip text never reaches the log, sent or withheld: the warning names
// the sale and the count only (ADR-0276 Amendment 2026-12-24 item 4).
func TestPushSalesJournal_SlipTextNeverLogged(t *testing.T) {
	for _, slip := range []string{"SECRETSLIP COPY\nAUTH CODE 987654", "SECRETSLIP COPY\nVISA 4111 1111 1111 1111"} {
		freshJournal(t)
		buf := &lockedBuf{}
		restore := logging.CaptureForTest(buf)
		cloud := &journalCloud{}
		srv := httptest.NewServer(cloud.handler())
		f := cardSlipFixture(t, "journal-slip-log.db", slip)

		pushSalesJournal(context.Background(), testCfg(srv.URL), f.db)
		srv.Close()
		restore()

		out := buf.String()
		for _, leak := range []string{"SECRETSLIP", "987654", "4111", "1111 1111"} {
			if strings.Contains(out, leak) {
				t.Fatalf("the log carries slip text (%q)", leak)
			}
		}
		if withheld := strings.Contains(slip, "4111"); withheld != strings.Contains(out, "sale s-today: 1 card slip(s) withheld") {
			t.Fatalf("withheld warning present = %v, want %v", !withheld, withheld)
		}
	}
}
