package pages

import (
	"context"
	"testing"
	"time"

	"github.com/universaltill/universal-till/internal/entitlement"
)

// ut-docs#4238 review: the cloud no longer shows an old order, so a reprint of
// its receipt carries no QR, and no token is minted for it.
func TestReprintOfAnOldReceiptHasNoTrackingQR(t *testing.T) {
	dp := newTrackingPrintDeps(t)
	seedReceiptSale(t, dp, "s-new", "R-NEW", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "s-old", "R-OLD", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "s-done", "R-DONE", "sale", "", 120, 0, 0)
	seedReceiptSale(t, dp, "s-open", "R-OPEN", "sale", "", 120, 0, 0)
	for _, q := range []struct{ no, status, at string }{
		{"R-OLD", "", ""},
		{"R-DONE", "collected", time.Now().UTC().Add(-3 * time.Hour).Format(time.RFC3339)},
		{"R-OPEN", "preparing", time.Now().UTC().Add(-20 * time.Hour).Format(time.RFC3339)},
	} {
		if _, err := dp.Db.Exec(`UPDATE sales SET created_at = datetime('now','-13 hours'), order_status = ?, order_status_updated_at = ? WHERE receipt_no = ?`, q.status, q.at, q.no); err != nil {
			t.Fatal(err)
		}
	}
	for no, want := range map[string]bool{"R-NEW": true, "R-OLD": false, "R-DONE": false, "R-OPEN": true} {
		doc, err := buildReceiptDoc(context.Background(), dp, no)
		if err != nil {
			t.Fatal(err)
		}
		if got := doc.TrackingURL != "" && len(doc.TrackingQR) > 0; got != want {
			t.Errorf("%s: QR = %v, want %v", no, got, want)
		}
		if tok := saleTrackingToken(t, dp, no); (tok != "") != want {
			t.Errorf("%s: token %q, want one = %v", no, tok, want)
		}
	}
}

// A replica mints a token for a counter sale only when its receipts carry the
// QR; its kiosk always shows one.
func TestReplicaMintsOnlyWhenAQRWillBeShown(t *testing.T) {
	dp := newTrackingPrintDeps(t)
	setTracking(t, dp, "sync.primary_url", "http://192.0.2.1:8080")
	setTracking(t, dp, entitlement.KeyMainTillOrderTrackingPage, "true")
	n := 0
	for _, c := range []struct {
		setting  string
		saleType string
		kiosk    bool
		want     bool
	}{{"true", "sale", false, true}, {"false", "sale", false, false}, {"false", "sale", true, true}, {"true", "return", false, false}} {
		n++
		no := "R-" + string(rune('A'+n))
		seedReceiptSale(t, dp, "s"+no, no, c.saleType, "", 120, 0, 0)
		setTracking(t, dp, keyReceiptShowTrackingQR, c.setting)
		mintReplicaTrackingToken(context.Background(), dp, no, c.saleType, c.kiosk)
		if got := saleTrackingToken(t, dp, no) != ""; got != c.want {
			t.Errorf("%+v: minted = %v", c, got)
		}
	}
}

// Round 3 N4: while the cloud answers main_till_required (it has another till
// recorded as the shop's main till), this till prints no tracking QR and the
// receipt designer says why.
func TestNoTrackingQRWhileTheCloudRefusesThisMainTill(t *testing.T) {
	dp := newTrackingPrintDeps(t)
	seedReceiptSale(t, dp, "s1", "R-1", "sale", "", 120, 0, 0)
	if orderTrackingCloudBase(context.Background(), dp) == "" {
		t.Fatal("no tracking base before the refusal; the test setup shows no QR at all")
	}
	setTracking(t, dp, "cloudsync.order_tracking_refused", "main_till_required")
	if base := orderTrackingCloudBase(context.Background(), dp); base != "" {
		t.Errorf("tracking base = %q while the cloud refuses this till, want none", base)
	}
	if got := trackingQRNoteKey(context.Background(), dp); got != "designer.receipt.tracking_qr_main_till_required" {
		t.Errorf("designer note = %q, want the main-till notice", got)
	}
}

// Round 4 F2 and F3: a replica follows its main till's vouched word, which
// carries the main till's refusal; and the designer's main-till notice is
// for the refused main till only, never on a replica (a replica sends no
// list of its own), which keeps the plan note.
func TestReplicaFollowsTheRefusedMainTillAndKeepsThePlanNote(t *testing.T) {
	dp := newTrackingPrintDeps(t)
	setTracking(t, dp, "sync.primary_url", "http://192.0.2.1:8080")
	setTracking(t, dp, entitlement.KeyMainTillOrderTrackingPage, "true")
	if orderTrackingCloudBase(context.Background(), dp) == "" {
		t.Fatal("no tracking base on a replica whose main till vouches the page; the setup shows no QR at all")
	}
	// What the refused main till now vouches (entitlement.ReadCached).
	setTracking(t, dp, entitlement.KeyMainTillOrderTrackingPage, "false")
	setTracking(t, dp, "cloudsync.order_tracking_refused", "main_till_required")
	if base := orderTrackingCloudBase(context.Background(), dp); base != "" {
		t.Errorf("replica tracking base = %q while its main till is refused, want none", base)
	}
	if got := trackingQRNoteKey(context.Background(), dp); got != "designer.receipt.tracking_qr_needs_plan" {
		t.Errorf("replica designer note = %q, want the plan note", got)
	}
}
