package pages

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/plugins"
	"github.com/universaltill/universal-till/internal/settings"
)

// LAN sync (ADR-0011, D3): a replica journals its local sales to the
// primary, which replays them through the SAME engine (pos.CompleteSale)
// with the original ids/receipts so applying a journal batch twice is a
// no-op (idempotent by sale id) — the core guarantee that makes offline
// operation safe to reconcile later without double-counting stock or
// double-charging a customer.

func newSyncSalesTestDeps(t *testing.T) (*http.ServeMux, *common.Deps) {
	t.Helper()
	chdirRoot(t)
	db := openPagesTestDB(t)
	t.Cleanup(func() { db.Close() })
	seedForPages(t, db)
	return newSyncSalesTestDepsOn(t, db)
}

// newSyncSalesTestDepsOn is newSyncSalesTestDeps on a caller-supplied,
// already-migrated DB (e.g. a till built from a join snapshot, ut-docs#5808).
// The caller owns closing db and has seeded it (seedForPages) if needed.
func newSyncSalesTestDepsOn(t *testing.T, db *sql.DB) (*http.ServeMux, *common.Deps) {
	t.Helper()
	// payments.method_id has a real FK to payment_methods(id). The real
	// migration seed only ships cash/card/gift; several sync/voucher tests
	// in this package use payment method id "voucher" directly (matching
	// the live tender path's own EnsurePaymentMethod upsert convention),
	// so seed it once here rather than in each test.
	if _, err := db.Exec(`INSERT OR REPLACE INTO payment_methods (id, name, type, is_active, sort_order) VALUES ('voucher', 'Voucher', 'voucher', 1, 4)`); err != nil {
		t.Fatalf("seed voucher payment method: %v", err)
	}

	cfg := &config.Config{
		Theme:   "default",
		Locales: config.Locales{Currency: "GBP", TaxRateBP: 2000},
		Marketplace: config.MarketplaceConfig{
			EndpointURL: "http://localhost:8081",
		},
	}
	pm, err := plugins.Init(t.Context(), cfg, db)
	if err != nil {
		t.Fatalf("init plugins: %v", err)
	}
	t.Cleanup(func() { pm.Close(context.Background()) })
	state := common.LoadState(t.Context(), settings.NewStore(db), cfg)
	dp := &common.Deps{
		Cfg:      cfg,
		Db:       db,
		State:    state,
		Menu:     []common.MenuItem{{Href: "/", Label: "Home"}},
		Pm:       pm,
		Settings: settings.NewStore(db),
	}
	// Registered AFTER the db.Close cleanup above, so LIFO order runs this
	// FIRST: none of registerSyncSales's own handlers fire AsyncWork today
	// (the two-till stock-ownership tests call pos.CompleteSale directly on
	// this helper's primary, not the pages completeTender handler that
	// fires printReceiptAsync/printKitchenAsync — that goes through the
	// replica, built with newPOSTestDeps, which already drains). Kept here
	// for uniformity/future-proofing, and pinned by the regression test
	// (ut-docs#425, #514).
	t.Cleanup(dp.WaitForAsyncWork)
	mux := http.NewServeMux()
	registerSyncSales(mux, dp)
	return mux, dp
}

func TestBuildJournal_RoundTripsASaleWithReturnLinkage(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)

	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES('sale-j1', 'R-J1', 'completed', 'sale', 'GBP', 100, 0, 20, 120, '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES('line-j1', 'sale-j1', 1, 'itm1', 'Apple', 'ABC', 1, 100, 2000, 20, 100, 120)`); err != nil {
		t.Fatal(err)
	}

	j, found, err := buildJournal(ctx, repo, "R-J1")
	if err != nil || !found {
		t.Fatalf("expected the sale journaled, got found=%v err=%v", found, err)
	}
	if j.Sale.ID != "sale-j1" || len(j.Sale.Lines) != 1 {
		t.Fatalf("unexpected journal payload: %+v", j)
	}
	if j.OriginalSaleID != "" {
		t.Fatalf("expected no original_sale_id for a plain sale, got %q", j.OriginalSaleID)
	}

	// A return sale must carry its original_sale_id.
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES('return-j1', 'R-J2', 'completed', 'return', 'GBP', 50, 0, 10, 60, '2026-01-01T11:00:00Z', '2026-01-01T11:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sale_links(id, sale_id, original_sale_id, reason) VALUES('link-j1', 'return-j1', 'sale-j1', 'test')`); err != nil {
		t.Fatal(err)
	}
	j2, found, err := buildJournal(ctx, repo, "R-J2")
	if err != nil || !found {
		t.Fatal(err)
	}
	if j2.OriginalSaleID != "sale-j1" {
		t.Fatalf("expected original_sale_id=sale-j1 for the return, got %q", j2.OriginalSaleID)
	}

	// An unknown receipt: found=false, not an error.
	if _, found, err := buildJournal(ctx, repo, "NO-SUCH"); err != nil || found {
		t.Fatalf("expected found=false for an unknown receipt, got found=%v err=%v", found, err)
	}
}

func seedJournalSale(id, receipt, saleType, originalSaleID string, itemID string, qty float64, unitPrice int64) journalSale {
	return journalSale{
		OriginalSaleID: originalSaleID,
		Sale: data.SaleDetail{
			ID: id, ReceiptNo: receipt, Status: "completed", SaleType: saleType,
			Currency: "GBP", Subtotal: int64(float64(unitPrice) * qty), Total: int64(float64(unitPrice) * qty),
			CreatedAt: "2026-01-01T10:00:00Z", CashierID: "user1",
			Lines: []data.SaleDetailLine{
				{Name: "Apple", SKU: "ABC", ItemID: itemID, UnitPrice: unitPrice, Qty: qty, LineTotal: int64(float64(unitPrice) * qty)},
			},
			Payments: []data.SaleDetailPayment{
				{Method: "cash", Amount: int64(float64(unitPrice) * qty)},
			},
		},
	}
}

func TestApplyJournal_AppliesOnceThenIdempotent(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)

	j := seedJournalSale("remote-sale-1", "T2-R001", "sale", "", "itm1", 1, 100)
	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("expected the journal to apply on first replay")
	}
	if exists, err := repo.SaleExists(ctx, "remote-sale-1"); err != nil || !exists {
		t.Fatalf("expected the sale to now exist locally, got exists=%v err=%v", exists, err)
	}

	// The sale is stamped with the originating till and its true creation
	// time (not "now") -- provenance for a journaled-in sale.
	var tillID string
	if err := dp.Db.QueryRowContext(ctx, `SELECT till_id FROM sales WHERE id = 'remote-sale-1'`).Scan(&tillID); err != nil {
		t.Fatal(err)
	}
	if tillID != "till-1" {
		t.Fatalf("expected till_id stamped as till-1, got %q", tillID)
	}

	// Replaying the SAME journal entry again must be a no-op, not a
	// duplicate sale or an error -- this is the whole idempotency
	// guarantee sync relies on to reconcile safely after a retry/replay.
	applied, _, err = applyJournal(ctx, dp, "till-1", j)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("expected the second application of the same sale id to be skipped (already exists)")
	}
	var count int
	if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales WHERE id = 'remote-sale-1'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected exactly one sale row after replaying twice, got %d", count)
	}
}

// ut-docs#2894 AC2: the primary's ingest of a replica's journaled sale must
// reach the my. live view too, attributed to the REPORTING replica's till
// id (not the primary's own) -- the whole point being that a sale rung up
// on a satellite till shows up in the owner's live feed the same as one
// rung up on the main till.
func TestApplyJournal_PublishesCloudLinkSaleFrameWithReplicaTillID(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cloud := newFakeCloudLink(t, true)
	dp.CloudLink = cloud.client(t)
	cloud.waitConnected(t)
	cloud.waitReady(t, dp.CloudLink)

	j := seedJournalSale("remote-sale-cl1", "T2-CL001", "sale", "", "itm1", 1, 150)
	// A real replica's own GetSaleDetail always derives TenderType from its
	// payments before journaling; seedJournalSale (shared by tests that
	// don't care) leaves it unset, so it's set explicitly here.
	j.Sale.TenderType = "cash"
	j.Sale.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	applied, _, err := applyJournal(context.Background(), dp, "replica-42", j)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("expected the journal to apply on first replay")
	}

	frame := cloud.waitForSaleWithID(t, "remote-sale-cl1")
	if frame["till_id"] != "replica-42" {
		t.Fatalf("till_id = %v, want the reporting replica's id (replica-42)", frame["till_id"])
	}
	if frame["total_minor"] != 150.0 || frame["currency"] != "GBP" || frame["tender_kind"] != "cash" {
		t.Fatalf("sale frame = %+v, want the replica's own total/currency/tender", frame)
	}
	if frame["refund"] != false {
		t.Fatalf("refund = %v, want false for a plain sale", frame["refund"])
	}
}

// A refund/return journaled in from a replica must carry refund:true and a
// negative total_minor, same as one taken on the main till.
func TestApplyJournal_ReplicaReturnPublishesRefundFrame(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cloud := newFakeCloudLink(t, true)
	dp.CloudLink = cloud.client(t)
	cloud.waitConnected(t)
	cloud.waitReady(t, dp.CloudLink)

	orig := seedJournalSale("remote-sale-cl2", "T2-CL002", "sale", "", "itm1", 1, 150)
	if _, _, err := applyJournal(context.Background(), dp, "replica-42", orig); err != nil {
		t.Fatal(err)
	}
	ret := seedJournalSale("remote-return-cl2", "T2-CL003", "return", "remote-sale-cl2", "itm1", 1, 150)
	ret.Sale.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	applied, _, err := applyJournal(context.Background(), dp, "replica-42", ret)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("expected the return journal to apply")
	}

	frame := cloud.waitForSaleWithID(t, "remote-return-cl2")
	if frame["refund"] != true {
		t.Fatalf("refund = %v, want true for a journaled return", frame["refund"])
	}
	if frame["total_minor"] != -150.0 {
		t.Fatalf("total_minor = %v, want -150 (negative)", frame["total_minor"])
	}
}

// ut-docs#2894: a replica's retried journal push (the same entry submitted
// twice — e.g. after a push that succeeded but whose 200 the replica never
// saw) is idempotent by sale id (SaleExists), and must publish the cloud
// link's sale frame AT MOST ONCE — never a second frame for a sale the my.
// live panel already showed.
func TestApplyJournal_DuplicateIngestPublishesCloudLinkSaleOnce(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cloud := newFakeCloudLink(t, true)
	dp.CloudLink = cloud.client(t)
	cloud.waitConnected(t)
	cloud.waitReady(t, dp.CloudLink)

	j := seedJournalSale("remote-sale-cl3", "T2-CL004", "sale", "", "itm1", 1, 150)
	j.Sale.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	if _, _, err := applyJournal(context.Background(), dp, "replica-42", j); err != nil {
		t.Fatal(err)
	}
	cloud.waitForSaleWithID(t, "remote-sale-cl3")

	// Replay the identical entry: SaleExists short-circuits before the
	// publish call is ever reached.
	applied, _, err := applyJournal(context.Background(), dp, "replica-42", j)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("expected the duplicate journal entry to be skipped (already exists)")
	}
	// Give any (wrongly re-published) second frame time to arrive before
	// counting.
	time.Sleep(200 * time.Millisecond)
	if n := cloud.countSalesWithID("remote-sale-cl3"); n != 1 {
		t.Fatalf("sale frames for remote-sale-cl3 = %d, want exactly 1 (duplicate ingest must not re-publish)", n)
	}
}

// ut-docs#2894: while the cloud's live_view is off, ingesting a replica's
// sale must never put a frame on the wire — cloudlink.Client.Sale already
// enforces this at the transport level (internal/cloudlink's own
// TestSaleFramesFollowLiveView); this pins that our NEW replica-ingest
// call site actually goes through that same gated Sale() method rather
// than some other path that would bypass it.
func TestApplyJournal_NothingPublishedWhileLiveViewOff(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cloud := newFakeCloudLink(t, false)
	dp.CloudLink = cloud.client(t)
	cloud.waitConnected(t)
	time.Sleep(150 * time.Millisecond) // let the client finish processing the hello

	j := seedJournalSale("remote-sale-cl4", "T2-CL005", "sale", "", "itm1", 1, 150)
	applied, _, err := applyJournal(context.Background(), dp, "replica-42", j)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("expected the journal to apply")
	}
	cloud.expectNoSaleWithID(t, "remote-sale-cl4", 400*time.Millisecond)
}

// A replica coming back online replays its backlog; those old sales must
// not reach the live panel (they'd look live, and would use up the sale
// frame allowance ahead of the main till's own live sales) — ut-docs#2894
// review.
func TestApplyJournal_BacklogSaleNotPublished(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	cloud := newFakeCloudLink(t, true)
	dp.CloudLink = cloud.client(t)
	cloud.waitConnected(t)
	cloud.waitReady(t, dp.CloudLink)

	j := seedJournalSale("remote-sale-old", "T2-CLOLD", "sale", "", "itm1", 1, 150)
	j.Sale.CreatedAt = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	if applied, _, err := applyJournal(context.Background(), dp, "replica-42", j); err != nil || !applied {
		t.Fatalf("applyJournal = %v, %v", applied, err)
	}
	cloud.expectNoSaleWithID(t, "remote-sale-old", 400*time.Millisecond)
}

// ut-docs#543: a journaled-in sale (from a replica till, via the LAN sync
// journal) must carry its card-present reconciliation fields through to the
// primary's local `payments` row, not silently drop them -- the primary is
// exactly the node where cross-till reconciliation happens.
func TestApplyJournal_CarriesCardPresentFields(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	j := seedJournalSale("remote-sale-cp", "T2-R900-CP", "sale", "", "itm1", 1, 100)
	j.Sale.Payments = []data.SaleDetailPayment{
		{Method: "card", Amount: 100, MaskedPAN: "VISA •••• 4242", AuthCode: "013579", TerminalID: "TERM-01", TraceID: "TRACE-99"},
	}
	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("expected the journal to apply")
	}

	var maskedPAN, authCode, terminalID, traceID string
	if err := dp.Db.QueryRowContext(ctx,
		`SELECT masked_pan, auth_code, terminal_id, trace_id FROM payments WHERE sale_id = 'remote-sale-cp'`).
		Scan(&maskedPAN, &authCode, &terminalID, &traceID); err != nil {
		t.Fatalf("read replayed payment: %v", err)
	}
	if maskedPAN != "VISA •••• 4242" || authCode != "013579" || terminalID != "TERM-01" || traceID != "TRACE-99" {
		t.Fatalf("card-present fields dropped by journal replay: %q %q %q %q", maskedPAN, authCode, terminalID, traceID)
	}
}

// TestJournalSale_WireFormatIsSnakeCase guards the LAN sync payload against
// universal-till/CLAUDE.md's "JSON snake_case" rule (ut-docs#262):
// data.SaleDetail had no json tags at all, so Go's default marshaling
// produced PascalCase wire keys ("OrderType", "ReceiptNo", ...) that
// nothing on this till-to-till surface was catching.
func TestJournalSale_WireFormatIsSnakeCase(t *testing.T) {
	j := seedJournalSale("sale-snake-1", "T2-R900", "sale", "", "itm1", 1, 100)

	raw, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var wire map[string]any
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	sale, ok := wire["sale"].(map[string]any)
	if !ok {
		t.Fatalf("expected a \"sale\" object in the wire payload, got %s", raw)
	}

	for _, wantKey := range []string{"id", "receipt_no", "sale_type", "order_type", "created_at", "cashier_id", "lines", "payments"} {
		if _, ok := sale[wantKey]; !ok {
			t.Errorf("expected snake_case key %q in wire payload, got %s", wantKey, raw)
		}
	}
	for _, badKey := range []string{"ID", "ReceiptNo", "SaleType", "OrderType", "CreatedAt", "CashierID"} {
		if _, ok := sale[badKey]; ok {
			t.Errorf("expected no PascalCase key %q in wire payload, got %s", badKey, raw)
		}
	}
}

// TestApplyJournal_RejectsMissingRequiredFields guards the corruption path
// a snake_case tag rename opens (ut-docs#262): once SaleDetail's fields
// carry json tags, Go's Unmarshal matches an incoming key against only the
// tag name (case-insensitively). "ID" still matches tag "id" that way (only
// case differs), so Sale.ID actually survives a stale-peer decode fine --
// it's ReceiptNo/"receipt_no" and SaleType/"sale_type" that go silently
// empty (the underscore makes them different strings, not just different
// case). The missing-id case below is still worth guarding (defense in
// depth against any malformed payload, not just a version-skewed one): with
// no guard at all, an empty SaleID reaches pos.CompleteSale, which mints a
// *new* random id for the sale -- writing a row, not a no-op -- so this test
// asserts by row COUNT, not SaleExists(""), which could never see that row.
func TestApplyJournal_RejectsMissingRequiredFields(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	cases := []struct {
		name string
		j    journalSale
	}{
		{"missing id", func() journalSale {
			j := seedJournalSale("", "T2-R901", "sale", "", "itm1", 1, 100)
			return j
		}()},
		{"missing receipt_no", func() journalSale {
			j := seedJournalSale("sale-missing-receipt", "", "sale", "", "itm1", 1, 100)
			return j
		}()},
		{"missing sale_type", func() journalSale {
			j := seedJournalSale("sale-missing-type", "T2-R902", "", "", "itm1", 1, 100)
			return j
		}()},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var before int
			if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&before); err != nil {
				t.Fatal(err)
			}

			applied, _, err := applyJournal(ctx, dp, "till-1", tc.j)
			if err == nil {
				t.Fatal("expected an error for a journal entry with a missing required field")
			}
			if applied {
				t.Fatal("expected applied=false for a rejected journal entry")
			}

			var after int
			if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("expected no sale row written for a rejected journal entry, got %d before, %d after", before, after)
			}
		})
	}
}

// TestApplyJournal_RejectsInvalidCurrency guards the LAN sync boundary
// (ut-docs#647): unlike the live checkout path (internal/pages/pos_api.go's
// completeTender), which always derives SaleInput.Currency server-side from
// d.CurrentState().Currency, applyJournal previously passed a replica's
// claimed sale.currency straight through unchecked -- a wrong-currency
// journal entry was silently applied as-is. Empty currency is untouched by
// this guard: it still degrades gracefully to pos.CompleteSale's own "GBP"
// default, per the documented contract.
func TestApplyJournal_RejectsInvalidCurrency(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t) // test config's shop currency is "GBP"
	ctx := context.Background()

	j := seedJournalSale("remote-sale-badcur", "T2-R903", "sale", "", "itm1", 1, 100)
	j.Sale.Currency = "EUR"

	var before int
	if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&before); err != nil {
		t.Fatal(err)
	}

	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err == nil {
		t.Fatal("expected an error for a journal entry whose currency doesn't match the shop's configured currency")
	}
	if applied {
		t.Fatal("expected applied=false for a rejected journal entry")
	}

	var after int
	if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("expected no sale row written for a rejected journal entry, got %d before, %d after", before, after)
	}
}

// TestApplyJournal_AcceptsEmptyCurrency locks in the graceful-default
// guarantee TestApplyJournal_RejectsInvalidCurrency's new guard must NOT
// break: an empty currency is absence, not a wrong value, and still applies
// (pos.CompleteSale defaults it).
func TestApplyJournal_AcceptsEmptyCurrency(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	j := seedJournalSale("remote-sale-nocur", "T2-R904", "sale", "", "itm1", 1, 100)
	j.Sale.Currency = ""

	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil {
		t.Fatalf("expected an empty currency to still apply gracefully, got err=%v", err)
	}
	if !applied {
		t.Fatal("expected the journal to apply")
	}
}

// TestApplyJournal_AcceptsRealCurrencyWhenPrimaryUnconfigured guards a
// finding from independent review (ut-docs#647): a blank configured
// currency (reachable via /api/settings/upsert, which doesn't validate
// store.currency the way /api/settings/save does) must NOT be treated as
// "the shop's currency is empty, so reject anything non-empty" -- that
// would 422 every well-behaved replica's push shop-wide until the setting
// is fixed or the till restarts. "Not yet configured" must stay
// permissive, the same as before this card's guard existed.
func TestApplyJournal_AcceptsRealCurrencyWhenPrimaryUnconfigured(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	dp.UpdateState(func(s *common.RuntimeState) { s.Currency = "" })

	j := seedJournalSale("remote-sale-unconfigcur", "T2-R905", "sale", "", "itm1", 1, 100)
	j.Sale.Currency = "GBP"

	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil {
		t.Fatalf("expected a real currency to still apply when the primary's own currency isn't configured, got err=%v", err)
	}
	if !applied {
		t.Fatal("expected the journal to apply")
	}
}

// TestApplyJournal_RejectsMissingOrMalformedCreatedAt guards a real
// data-corruption path (ut-docs#647): applyJournal's SetSaleProvenance call
// writes sale.created_at VERBATIM over the sales.created_at column that
// pos.CompleteSale just stamped with the real completion time -- an empty
// or garbage value there previously clobbered the sale's actual creation
// timestamp rather than "degrading gracefully" (there is no downstream
// default for this field, unlike currency). Every real replica
// (buildJournal) always populates this from its own DB row, so tightening
// it to required cannot reject a well-behaved peer.
func TestApplyJournal_RejectsMissingOrMalformedCreatedAt(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	cases := []struct {
		name      string
		createdAt string
	}{
		{"empty", ""},
		{"malformed", "not-a-timestamp"},
		{"date-only, not RFC3339", "2026-01-01"},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			j := seedJournalSale(fmt.Sprintf("remote-sale-badcreated-%d", i), fmt.Sprintf("T2-R91%d", i), "sale", "", "itm1", 1, 100)
			j.Sale.CreatedAt = tc.createdAt

			var before int
			if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&before); err != nil {
				t.Fatal(err)
			}

			applied, _, err := applyJournal(ctx, dp, "till-1", j)
			if err == nil {
				t.Fatal("expected an error for a journal entry with a missing/malformed created_at")
			}
			if applied {
				t.Fatal("expected applied=false for a rejected journal entry")
			}

			var after int
			if err := dp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("expected no sale row written for a rejected journal entry, got %d before, %d after", before, after)
			}
		})
	}
}

func TestSyncSalesAPI_RejectsUnauthorized(t *testing.T) {
	mux, _ := newSyncSalesTestDeps(t)
	req := httptest.NewRequest(http.MethodPost, "/api/sync/sales", bytes.NewReader([]byte(`[]`)))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with no bearer token, got %d", rec.Code)
	}
}

func TestSyncSalesAPI_RejectsOversizedBatch(t *testing.T) {
	mux, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	_, err := tillsRepo.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}

	batch := make([]journalSale, 101)
	raw, _ := json.Marshal(batch)
	req := httptest.NewRequest(http.MethodPost, "/api/sync/sales", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer token-abc")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a batch over 100 entries, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestSyncSalesAPI_AppliesBatchAndReportsAppliedSkipped(t *testing.T) {
	mux, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	tillsRepo := data.NewTillsRepo(dp.Db)
	_, err := tillsRepo.InsertTill(ctx, "Replica 1", hashBearer("token-abc"))
	if err != nil {
		t.Fatal(err)
	}
	j1 := seedJournalSale("remote-sale-a", "T2-R010", "sale", "", "itm1", 1, 100)
	batch := []journalSale{j1}
	raw, _ := json.Marshal(batch)

	req := httptest.NewRequest(http.MethodPost, "/api/sync/sales", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer token-abc")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data struct {
			Applied int `json:"applied"`
			Skipped int `json:"skipped"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Applied != 1 || resp.Data.Skipped != 0 {
		t.Fatalf("expected applied=1 skipped=0, got %+v", resp.Data)
	}

	// Re-submitting the SAME batch (a retried push after a dropped
	// response, for instance) must report it as skipped, not applied
	// again or erroring.
	req = httptest.NewRequest(http.MethodPost, "/api/sync/sales", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer token-abc")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on retry, got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Applied != 0 || resp.Data.Skipped != 1 {
		t.Fatalf("expected a retried batch to be fully skipped, got %+v", resp.Data)
	}
}

// --- syncPushTick ---

// StartSyncPush must register its goroutine on the caller's wg (ut-docs#153)
// so app.Run's shutdown drain can prove it actually exited before
// database.Close() runs, the same join shape as cloudsync.Start. A cancelled
// ctx must let the goroutine finish and call wg.Done() promptly, not leave a
// leaked goroutine that only stops on the next 30s tick.
func TestStartSyncPush_JoinsWaitGroupAndExitsOnCtxCancel(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	StartSyncPush(ctx, dp, &wg)

	// wg.Wait() on a zero counter returns immediately, so without this
	// pre-cancel check the test would pass even if StartSyncPush never
	// called wg.Add at all — proving nothing about registration, only that
	// *something* eventually returns. Confirm the counter is genuinely
	// non-zero (the loop is parked on its 30s ticker, not yet cancelled)
	// before cancelling and checking it drains.
	registered := make(chan struct{})
	go func() { wg.Wait(); close(registered) }()
	select {
	case <-registered:
		t.Fatal("wg.Wait() returned before ctx was even cancelled — StartSyncPush never called wg.Add, so this test cannot prove the join")
	case <-time.After(100 * time.Millisecond):
	}

	cancel()

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("StartSyncPush's goroutine did not call wg.Done() within 2s of ctx cancel — not joined to the shutdown drain")
	}
}

func TestSyncPushTick_NoPrimaryConfigured_NoOp(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	client := &http.Client{Timeout: 1 * time.Second}
	syncPushTick(ctx, dp, client)
	if v, _, _ := dp.Settings.Get(ctx, "sync.push_cursor"); v != "" {
		t.Fatalf("expected sync.push_cursor untouched with no primary configured, got %q", v)
	}
}

func TestSyncPushTick_NoLocalSales_NoOp(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	if err := dp.Settings.Set(ctx, "sync.primary_url", "http://primary.example"); err != nil {
		t.Fatal(err)
	}
	if err := dp.Settings.Set(ctx, "sync.bearer", "token-abc"); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 1 * time.Second}
	syncPushTick(ctx, dp, client)
	if v, _, _ := dp.Settings.Get(ctx, "sync.last_push_at"); v != "" {
		t.Fatalf("expected no push recorded with no local sales queued, got last_push_at=%q", v)
	}
}

func seedLocalSale(t *testing.T, db *common.Deps, id, receipt, createdAt string) {
	t.Helper()
	if _, err := db.Db.ExecContext(context.Background(), `
INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, created_at, completed_at)
VALUES(?, ?, 'completed', 'sale', 'GBP', 100, 0, 20, 120, ?, ?)`, id, receipt, createdAt, createdAt); err != nil {
		t.Fatalf("seed local sale: %v", err)
	}
	if _, err := db.Db.ExecContext(context.Background(), `
INSERT INTO sale_lines(id, sale_id, line_no, item_id, name_snapshot, sku_snapshot, quantity, unit_price, tax_rate_bp, tax_amount, total_before_tax, total_after_tax)
VALUES(?, ?, 1, 'itm1', 'Apple', 'ABC', 1, 100, 2000, 20, 100, 120)`, id+"-line", id); err != nil {
		t.Fatalf("seed local sale line: %v", err)
	}
	if _, err := db.Db.ExecContext(context.Background(), `
INSERT INTO payments(id, sale_id, method_id, amount, currency, paid_at) VALUES(?, ?, 'cash', 120, 'GBP', ?)`,
		id+"-pay", id, createdAt); err != nil {
		t.Fatalf("seed local sale payment: %v", err)
	}
}

func TestSyncPushTick_PushesLocalSalesAndAdvancesCursor(t *testing.T) {
	primaryMux, primaryDp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	if _, err := data.NewTillsRepo(primaryDp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	server := httptest.NewServer(primaryMux)
	t.Cleanup(server.Close)

	_, replicaDp := newSyncSalesTestDeps(t)
	seedLocalSale(t, replicaDp, "push-sale-1", "R-PUSH-1", "2026-01-01T10:00:00Z")
	if err := replicaDp.Settings.Set(ctx, "sync.primary_url", server.URL); err != nil {
		t.Fatal(err)
	}
	if err := replicaDp.Settings.Set(ctx, "sync.bearer", "token-abc"); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	syncPushTick(ctx, replicaDp, client)

	var count int
	if err := primaryDp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales WHERE id = 'push-sale-1'`).Scan(&count); err != nil {
		t.Fatalf("query primary sales: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected the local sale pushed to the primary, got count=%d", count)
	}
	cursor, _, _ := replicaDp.Settings.Get(ctx, "sync.push_cursor")
	if cursor != "2026-01-01T10:00:00Z|push-sale-1" {
		t.Fatalf("expected sync.push_cursor advanced to the pushed sale's created_at|id, got %q", cursor)
	}
	if v, _, _ := replicaDp.Settings.Get(ctx, "sync.last_push_at"); v == "" {
		t.Fatalf("expected sync.last_push_at set")
	}
	if v, _, _ := replicaDp.Settings.Get(ctx, "sync.last_contact_at"); v == "" {
		t.Fatalf("expected sync.last_contact_at set")
	}
}

// ut-docs#5090: a 50-sale batch edge falling inside one created_at second must
// not strand the rest of that second. Sale #50 and #51 share a second; the
// composite (created_at|id) cursor makes the second tick pick #51 up.
func TestSyncPushSales_BatchEdgeInsideOneSecondLosesNothing(t *testing.T) {
	primaryMux, primaryDp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	if _, err := data.NewTillsRepo(primaryDp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	server := httptest.NewServer(primaryMux)
	t.Cleanup(server.Close)

	_, replicaDp := newSyncSalesTestDeps(t)
	base := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	const total = 51
	var lastAt, lastID string
	for i := 1; i <= total; i++ {
		id := fmt.Sprintf("edge-%03d", i)
		at := base.Add(time.Duration(i) * time.Second)
		if i == total {
			at = base.Add(time.Duration(total-1) * time.Second) // same second as #50
		}
		lastAt, lastID = at.Format(time.RFC3339), id
		seedLocalSale(t, replicaDp, id, "R-"+id, lastAt)
	}
	if err := replicaDp.Settings.Set(ctx, "sync.primary_url", server.URL); err != nil {
		t.Fatal(err)
	}
	if err := replicaDp.Settings.Set(ctx, "sync.bearer", "token-abc"); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 10 * time.Second}
	syncPushSales(ctx, replicaDp, client, server.URL, "token-abc")
	syncPushSales(ctx, replicaDp, client, server.URL, "token-abc")

	var count int
	if err := primaryDp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales WHERE id LIKE 'edge-%'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != total {
		t.Fatalf("primary has %d of %d sales; the batch-edge second was lost", count, total)
	}
	cursor, _, _ := replicaDp.Settings.Get(ctx, "sync.push_cursor")
	if want := lastAt + "|" + lastID; cursor != want {
		t.Fatalf("sync.push_cursor = %q, want %q", cursor, want)
	}
}

// pushSettleHarness wires a replica->primary pair with a controllable clock.
func pushSettleHarness(t *testing.T, now time.Time) (primaryDp, replicaDp *common.Deps, push func()) {
	t.Helper()
	primaryMux, pdp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	if _, err := data.NewTillsRepo(pdp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(primaryMux)
	t.Cleanup(server.Close)
	_, rdp := newSyncSalesTestDeps(t)
	// A real replica has a sync.primary_url; the push steps check it (ut-docs#5922).
	if err := rdp.Settings.Set(ctx, "sync.primary_url", server.URL); err != nil {
		t.Fatal(err)
	}
	prev := salesPushNow
	salesPushNow = func() time.Time { return now }
	t.Cleanup(func() { salesPushNow = prev })
	client := &http.Client{Timeout: 10 * time.Second}
	return pdp, rdp, func() { syncPushSales(ctx, rdp, client, server.URL, "token-abc") }
}

func primarySaleCount(t *testing.T, dp *common.Deps, like string) int {
	t.Helper()
	var n int
	if err := dp.Db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM sales WHERE id LIKE ?`, like).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ut-docs#5090: ids are random, so a sale completing in the same second as an
// already-pushed one may sort BEFORE the cursor id; the settle window keeps
// the cursor behind the current second so it is still picked up.
func TestSyncPushSales_SameSecondSmallerIDLaterIsNotLost(t *testing.T) {
	at := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	pdp, rdp, push := pushSettleHarness(t, at.Add(time.Second)) // "now" is inside the window
	seedLocalSale(t, rdp, "sx-zzz", "R-sx-zzz", at.Format(time.RFC3339))
	push()
	seedLocalSale(t, rdp, "sx-aaa", "R-sx-aaa", at.Format(time.RFC3339))
	push()
	if n := primarySaleCount(t, pdp, "sx-%"); n != 2 {
		t.Fatalf("primary has %d of 2 same-second sales", n)
	}
}

func TestSyncPushSales_CursorHeldInsideSettleWindow(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)
	pdp, rdp, push := pushSettleHarness(t, at.Add(2*time.Second))
	var kicks []time.Duration
	prevKick := salesPushRekick
	salesPushRekick = func(_ *common.Deps, after time.Duration) { kicks = append(kicks, after) }
	t.Cleanup(func() { salesPushRekick = prevKick })
	seedLocalSale(t, rdp, "st-1", "R-st-1", at.Format(time.RFC3339))
	push()
	if n := primarySaleCount(t, pdp, "st-%"); n != 1 {
		t.Fatalf("sale should still be POSTed inside the window, primary has %d", n)
	}
	if v, _, _ := rdp.Settings.Get(ctx, "sync.push_cursor"); v != "" {
		t.Fatalf("cursor advanced inside the settle window: %q", v)
	}
	if v, _, _ := rdp.Settings.Get(ctx, "sync.last_push_at"); v == "" {
		t.Fatal("last_push_at should still be recorded")
	}
	if len(kicks) != 1 || kicks[0] != salesPushSettle+time.Second {
		t.Fatalf("held-back push should schedule one follow-up kick, got %v", kicks)
	}
	kicks = nil
	salesPushNow = func() time.Time { return at.Add(salesPushSettle + time.Second) }
	push()
	if v, _, _ := rdp.Settings.Get(ctx, "sync.push_cursor"); v != at.Format(time.RFC3339)+"|st-1" {
		t.Fatalf("cursor after settling = %q", v)
	}
	if len(kicks) != 0 {
		t.Fatalf("no follow-up kick expected once the cursor reached the last sale, got %v", kicks)
	}
	// The clock stepped back behind a sale's stamp: the sale can't settle in
	// one window, so a kick would only re-send the batch every few seconds.
	seedLocalSale(t, rdp, "st-2", "R-st-2", at.Add(time.Hour).Format(time.RFC3339))
	push()
	if n := primarySaleCount(t, pdp, "st-%"); n != 2 {
		t.Fatalf("future-stamped sale should still be POSTed, primary has %d", n)
	}
	if len(kicks) != 0 {
		t.Fatalf("no follow-up kick expected for a future-stamped sale, got %v", kicks)
	}
}

// TestSyncPushTick_RejectedResponse_CursorNotAdvanced guards the offline-first
// retry guarantee: if the primary rejects a push (auth failure, transient
// error, etc.), the cursor must NOT move -- otherwise the next tick would
// silently skip re-sending sales that were never actually accepted.
func TestSyncPushTick_RejectedResponse_CursorNotAdvanced(t *testing.T) {
	primaryMux, primaryDp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	if _, err := data.NewTillsRepo(primaryDp.Db).InsertTill(ctx, "Replica 1", hashBearer("token-abc")); err != nil {
		t.Fatalf("enrol till: %v", err)
	}
	server := httptest.NewServer(primaryMux)
	t.Cleanup(server.Close)

	_, replicaDp := newSyncSalesTestDeps(t)
	seedLocalSale(t, replicaDp, "push-sale-2", "R-PUSH-2", "2026-01-01T10:00:00Z")
	if err := replicaDp.Settings.Set(ctx, "sync.primary_url", server.URL); err != nil {
		t.Fatal(err)
	}
	// Wrong bearer -- the primary will reject with 401.
	if err := replicaDp.Settings.Set(ctx, "sync.bearer", "wrong-token"); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	syncPushTick(ctx, replicaDp, client)

	var count int
	if err := primaryDp.Db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sales WHERE id = 'push-sale-2'`).Scan(&count); err != nil {
		t.Fatalf("query primary sales: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected the rejected sale NOT applied on the primary, got count=%d", count)
	}
	if v, _, _ := replicaDp.Settings.Get(ctx, "sync.push_cursor"); v != "" {
		t.Fatalf("expected sync.push_cursor to stay at the start so the next tick retries, got %q", v)
	}
}

// ut-docs#2067 regression guard: a journaled sale naming no register (an
// older peer, or a shop that never assigned one) draws from Main exactly
// as before.
func TestApplyJournal_NoRegisterDrawsFromMain(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	j := seedJournalSale("remote-sale-2067a", "T2-R2067A", "sale", "", "itm1", 1, 100)
	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil || !applied {
		t.Fatalf("expected the journal applied, got applied=%v err=%v", applied, err)
	}
	if got := inventoryQtyAt(t, dp, "itm1", "loc_main"); got != 49 {
		t.Fatalf("expected Main to go 50 -> 49 with no register on the journal, got %v", got)
	}
}

// ut-docs#2067: the REPORTING till's register (carried on the journal as
// sale.register_id) is pinned to a second location on the primary, so the
// replayed sale draws that location's stock down here — not the primary's
// own register's location, and not Main.
func TestApplyJournal_RemoteRegisterPinnedToLocationDrawsFromThatLocation(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)
	locID, err := repo.CreateStockLocation(ctx, "Loading Bay")
	if err != nil {
		t.Fatal(err)
	}
	remoteReg, err := repo.CreateRegister(ctx, "Loading Bay Till", &locID)
	if err != nil {
		t.Fatal(err)
	}

	j := seedJournalSale("remote-sale-2067b", "T2-R2067B", "sale", "", "itm1", 1, 100)
	j.Sale.RegisterID = remoteReg
	applied, reason, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil || !applied || reason != "" {
		t.Fatalf("expected the journal applied, got applied=%v reason=%q err=%v", applied, reason, err)
	}
	if got := inventoryQtyAt(t, dp, "itm1", locID); got != -1 {
		t.Fatalf("expected the remote register's location to go 0 -> -1 (remote sale already happened, negative allowed), got %v", got)
	}
	if got := inventoryQtyAt(t, dp, "itm1", "loc_main"); got != 50 {
		t.Fatalf("expected Main untouched at 50, got %v", got)
	}
}

// ut-docs#2067: a register id the primary has never heard of (a peer whose
// register never synced here) must fall back to Main AND must not
// quarantine — applyJournal deliberately never sets SaleInput.RegisterID,
// so no FK on sales.register_id is reachable from this field.
func TestApplyJournal_UnknownRemoteRegisterFallsBackToMainNotQuarantined(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()

	j := seedJournalSale("remote-sale-2067c", "T2-R2067C", "sale", "", "itm1", 1, 100)
	j.Sale.RegisterID = "reg-only-on-the-replica"
	applied, reason, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil || !applied || reason != "" {
		t.Fatalf("expected the journal applied with no quarantine, got applied=%v reason=%q err=%v", applied, reason, err)
	}
	if got := inventoryQtyAt(t, dp, "itm1", "loc_main"); got != 49 {
		t.Fatalf("expected the unknown register to fall back to Main (50 -> 49), got %v", got)
	}
}

// ut-docs#2067: the journal carries the originating sale's register so the
// primary can resolve the reporting till's stock location — additive on
// the wire (omitempty snake_case "register_id"), absent for a sale with none.
func TestBuildJournal_CarriesRegisterID(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	repo := data.NewPOSRepo(dp.Db)
	regID, err := repo.CreateRegister(ctx, "Loading Bay Till", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dp.Db.ExecContext(ctx, `INSERT INTO sales(id, receipt_no, status, sale_type, currency, subtotal, discount_total, tax_total, total, register_id, created_at, completed_at)
VALUES('sale-j2067', 'R-J2067', 'completed', 'sale', 'GBP', 100, 0, 20, 120, ?, '2026-01-01T10:00:00Z', '2026-01-01T10:00:00Z')`, regID); err != nil {
		t.Fatal(err)
	}
	j, found, err := buildJournal(ctx, repo, "R-J2067")
	if err != nil || !found {
		t.Fatalf("expected the sale journaled, got found=%v err=%v", found, err)
	}
	if j.Sale.RegisterID != regID {
		t.Fatalf("expected the journal to carry register_id %s, got %q", regID, j.Sale.RegisterID)
	}
	raw, err := json.Marshal(j)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Sale map[string]any `json:"sale"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	if got, ok := wire.Sale["register_id"]; !ok || got != regID {
		t.Fatalf("expected snake_case register_id=%s on the wire, got %v (present=%v)", regID, got, ok)
	}

	// A sale with no register omits the key entirely (additive wire).
	rawNone, err := json.Marshal(seedJournalSale("sale-none", "R-NONE", "sale", "", "itm1", 1, 100))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNone), `"register_id"`) {
		t.Fatalf("expected register_id omitted for a sale with none, got %s", rawNone)
	}
}

// ut-docs#7594 pin: the tender-time negative-discount refusal lives in
// CheckPaymentCoverage only; a journaled sale (already recorded on the
// replica) carrying one still applies, never quarantined by the new check.
func TestJournalReplay_NegativeDiscountSaleStillApplies(t *testing.T) {
	_, dp := newSyncSalesTestDeps(t)
	ctx := context.Background()
	j := seedJournalSale("remote-neg-disc", "T2-R777", "sale", "", "itm1", 1, 100)
	j.Sale.DiscountTotal = -500
	applied, _, err := applyJournal(ctx, dp, "till-1", j)
	if err != nil || !applied {
		t.Fatalf("a journaled sale with a negative discount must still apply: applied=%v err=%v", applied, err)
	}
	if exists, err := data.NewPOSRepo(dp.Db).SaleExists(ctx, "remote-neg-disc"); err != nil || !exists {
		t.Fatalf("sale must exist: exists=%v err=%v", exists, err)
	}
}
