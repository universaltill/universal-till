package pages

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/pages/common"
)

// ut-docs#8655: in a gift voucher + card split the voucher was only checked
// when the sale was saved, after the card plugin had authorized: a refused
// voucher charged the card and then sent the charge back. A voucher leg the
// sale would refuse must be refused before any payment plugin is asked.
//
// Fixture (newFiscalSignDeps): one Apple, 1.00 + 20% = 1.20 due.

func seedTenderVoucher(t *testing.T, dp *common.Deps, id string, balance int64, status string) {
	t.Helper()
	if err := data.NewPOSRepo(dp.Db).CreateVoucher(context.Background(), nil, data.Voucher{
		ID: id, OriginalAmountMinor: 1000, BalanceMinor: balance,
		Currency: "EUR", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("seed voucher %s: %v", id, err)
	}
	if status != "" {
		if _, err := dp.Db.Exec(`UPDATE vouchers SET status = ? WHERE id = ?`, status, id); err != nil {
			t.Fatalf("set voucher %s status: %v", id, err)
		}
	}
}

func tenderVoucherBalance(t *testing.T, dp *common.Deps, id string) int64 {
	t.Helper()
	var n int64
	if err := dp.Db.QueryRow(`SELECT balance FROM vouchers WHERE id = ?`, id).Scan(&n); err != nil {
		t.Fatalf("read voucher %s: %v", id, err)
	}
	return n
}

const voucherCardSplit = `{"payments":[{"method":"demopay","amount":70},{"method":"voucher","amount":50,"voucher_id":"GS-V1"}]}`

func TestTender_RefusedVoucherInCardSplitNeverChargesTheCard(t *testing.T) {
	cases := []struct {
		name    string
		seed    func(t *testing.T, dp *common.Deps)
		message string
	}{
		{"spent", func(t *testing.T, dp *common.Deps) { seedTenderVoucher(t, dp, "GS-V1", 0, "redeemed") }, "Voucher not found or no longer active"},
		// The till has no voucher expiry date; a voucher that can no longer
		// be spent for any other reason is 'void' (cancelled).
		{"void", func(t *testing.T, dp *common.Deps) { seedTenderVoucher(t, dp, "GS-V1", 1000, "void") }, "Voucher not found or no longer active"},
		{"insufficient balance", func(t *testing.T, dp *common.Deps) { seedTenderVoucher(t, dp, "GS-V1", 30, "") }, "Voucher balance does not cover this payment"},
		{"unknown", func(*testing.T, *common.Deps) {}, "Voucher not found or no longer active"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mux, dp := newFiscalSignDeps(t)
			refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
			tc.seed(t, dp)
			if _, err := dp.Engine.Scan("ABC"); err != nil {
				t.Fatal(err)
			}
			rec := postTender(t, mux, voucherCardSplit)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (in-place notice): %s", rec.Code, rec.Body.String())
			}
			if ids := authIDs(); len(ids) != 0 {
				t.Fatalf("the card plugin was asked to authorize %d time(s); a sale whose voucher is refused must never reach it", len(ids))
			}
			if got := refunds(); len(got) != 0 {
				t.Fatalf("nothing was charged, so nothing may be refunded, got %+v", got)
			}
			if body := rec.Body.String(); !strings.Contains(body, "pos-notice error") || !strings.Contains(body, tc.message) {
				t.Fatalf("want the voucher notice %q, got: %s", tc.message, body)
			}
			if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
				t.Fatalf("sales = %d, want 0", n)
			}
			if len(dp.Engine.Basket().Lines) == 0 {
				t.Fatal("the basket must survive the refusal")
			}
		})
	}
}

func TestTender_ValidVoucherInCardSplitStillCompletes(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	seedTenderVoucher(t, dp, "GS-V1", 50, "")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, voucherCardSplit)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("sales = %d, want 1 (response %d: %s)", n, rec.Code, rec.Body.String())
	}
	if len(authIDs()) != 1 || len(refunds()) != 0 {
		t.Fatalf("want one authorize and no refund, got %d / %+v", len(authIDs()), refunds())
	}
	if got := tenderVoucherBalance(t, dp, "GS-V1"); got != 0 {
		t.Fatalf("voucher balance after the sale = %d, want 0", got)
	}
}

// Safety net: the voucher is spent on another till while the customer is at
// the card machine (after the early check, before the sale is saved). The
// sale is refused at commit and the captured card leg is sent back, once.
func TestTender_VoucherSpentDuringAuthorizeStillReversesCapturedLeg(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(int) string {
		if _, err := dp.Db.Exec(`UPDATE vouchers SET balance = 0, status = 'redeemed' WHERE id = 'GS-V1'`); err != nil {
			t.Errorf("drain voucher: %v", err)
		}
		return approvedAnswer
	})
	seedTenderVoucher(t, dp, "GS-V1", 50, "")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, voucherCardSplit)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	got, ids := refunds(), authIDs()
	if len(ids) != 1 || len(got) != 1 || got[0]["reversal"] != true || got[0]["authorize_request_id"] != ids[0] {
		t.Fatalf("want one authorize and exactly one reversal of it, got %+v (authorize ids %v)", got, ids)
	}
	if !strings.Contains(rec.Body.String(), "Voucher not found or no longer active") {
		t.Fatalf("want the voucher notice, got: %s", rec.Body.String())
	}
}

// A basket locked on a possibly-charged tender is not stopped by the early
// check: the retry must reach the provider to settle the question, and the
// charge is then sent back when the voucher is refused at commit.
func TestTender_LockedRetrySkipsEarlyVoucherCheckAndReverses(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCardPluginWithAnswerFunc(t, dp, nil, func(n int) string {
		if n == 1 {
			return "UNKNOWN"
		}
		return approvedAnswer
	})
	seedTenderVoucher(t, dp, "GS-V1", 50, "")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	postTender(t, mux, voucherCardSplit)
	if dp.Engine.TenderLock() == "" {
		t.Fatal("setup: the unknown outcome must lock the tender")
	}
	if _, err := dp.Db.Exec(`UPDATE vouchers SET balance = 0, status = 'redeemed' WHERE id = 'GS-V1'`); err != nil {
		t.Fatal(err)
	}
	postTender(t, mux, voucherCardSplit)
	got, ids := refunds(), authIDs()
	if len(ids) != 2 {
		t.Fatalf("the locked retry must ask the provider again, authorize ids %v", ids)
	}
	if len(got) != 1 || got[0]["reversal"] != true {
		t.Fatalf("want exactly one reversal of the settled charge, got %+v", got)
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
}

// An additional till asks the main till, which holds the shop-wide balance: a
// voucher sold on another till (no row here) that the main till knows is
// spent is refused before the card is asked, and nothing is reserved.
func TestTender_AdditionalTillRefusesVoucherTheMainTillKnowsIsSpentBeforeCard(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	primary, _, primaryRepo, calls := newRecordingVoucherPrimaryServer(t, "b-replica")
	seedPrimaryVoucher(t, primaryRepo, "GS-V1", "", 30)
	setReplicaSettings(t, dp.Settings, primary.URL, "b-replica")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, voucherCardSplit)
	if len(authIDs()) != 0 || len(refunds()) != 0 {
		t.Fatalf("want no authorize and no refund, got %d / %+v", len(authIDs()), refunds())
	}
	if !strings.Contains(rec.Body.String(), "Voucher balance does not cover this payment") {
		t.Fatalf("want the voucher notice, got: %s", rec.Body.String())
	}
	for _, c := range calls.all() {
		if strings.HasPrefix(c, "POST ") {
			t.Fatalf("the early check must be read-only on the main till, calls: %v", calls.all())
		}
	}
}

// ...and a voucher sold on another till that the main till says is good goes
// through: the early check must not refuse it for having no row here.
func TestTender_AdditionalTillVoucherKnownOnlyOnMainTillStillCompletes(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	refunds, authIDs := seedCannotSignCardPlugin(t, dp, nil)
	primary, _, primaryRepo := newVoucherPrimaryServer(t, "b-replica")
	seedPrimaryVoucher(t, primaryRepo, "GS-V1", "", 500)
	setReplicaSettings(t, dp.Settings, primary.URL, "b-replica")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, voucherCardSplit)
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 1 {
		t.Fatalf("sales = %d, want 1 (response %d: %s)", n, rec.Code, rec.Body.String())
	}
	if len(authIDs()) != 1 || len(refunds()) != 0 {
		t.Fatalf("want one authorize and no refund, got %d / %+v", len(authIDs()), refunds())
	}
}

// A voucher + cash tender charges nobody before the reservation decides, so
// the early lookup is not made (on an additional till with the main till down
// it would only add a second timeout); the reservation still refuses it.
func TestTender_VoucherAndCashSkipsTheEarlyLookup(t *testing.T) {
	mux, dp := newFiscalSignDeps(t)
	primary, _, primaryRepo, calls := newRecordingVoucherPrimaryServer(t, "b-replica")
	seedPrimaryVoucher(t, primaryRepo, "GS-V1", "", 30)
	setReplicaSettings(t, dp.Settings, primary.URL, "b-replica")
	if _, err := dp.Engine.Scan("ABC"); err != nil {
		t.Fatal(err)
	}
	rec := postTender(t, mux, `{"payments":[{"method":"cash","amount":70},{"method":"voucher","amount":50,"voucher_id":"GS-V1"}]}`)
	if !strings.Contains(rec.Body.String(), "Voucher balance does not cover this payment") {
		t.Fatalf("want the voucher notice, got: %s", rec.Body.String())
	}
	if n := countRows(t, dp, "SELECT COUNT(*) FROM sales"); n != 0 {
		t.Fatalf("sales = %d, want 0", n)
	}
	for _, c := range calls.all() {
		if strings.HasPrefix(c, "GET ") {
			t.Fatalf("no early lookup is expected without a chargeable leg, calls: %v", calls.all())
		}
	}
}
