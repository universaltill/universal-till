package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/print"
)

// ut-docs#4238: the tracking QR opens the cloud's page, never the till.

const testCloudAPI = "https://cloud.example/api"

// linkTracking makes dp a till that may show the tracking QR: Shop plan,
// linked, and the cloud (or, on a replica, the main till) said the page is
// there.
func linkTracking(t *testing.T, dp *common.Deps) {
	t.Helper()
	seedTrackingPlan(t, dp, entitlement.PlanShop)
	if dp.Cfg == nil {
		dp.Cfg = &config.Config{}
	}
	dp.Cfg.Marketplace.EndpointURL = testCloudAPI
	setTracking(t, dp, entitlement.KeyOrderTrackingPage, "true")
	registered(t, true)
}

func registered(t *testing.T, v bool) {
	t.Helper()
	old := tableQRRegistered
	tableQRRegistered = func() bool { return v }
	t.Cleanup(func() { tableQRRegistered = old })
}

func setTracking(t *testing.T, dp *common.Deps, key, val string) {
	t.Helper()
	if err := dp.Settings.Set(context.Background(), key, val); err != nil {
		t.Fatal(err)
	}
}

func TestOrderTrackingLinkNeedsPlanLinkAndCloudPage(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	ctx := context.Background()
	const tok = "0123456789abcdef0123456789abcdef"
	link := func() string { u, _ := orderTrackingLink(ctx, dp, tok, "fa"); return u }

	linkTracking(t, dp)
	if got, want := link(), "https://cloud.example/o/"+tok+"?lang=fa"; got != want {
		t.Fatalf("link = %q, want %q", got, want)
	}
	for name, off := range map[string]func(){
		"plan":           func() { seedTrackingPlan(t, dp, entitlement.PlanLocalPlus) },
		"registration":   func() { registered(t, false) },
		"cloud page":     func() { setTracking(t, dp, entitlement.KeyOrderTrackingPage, "false") },
		"cloud address":  func() { dp.Cfg.Marketplace.EndpointURL = "" },
		"broken address": func() { dp.Cfg.Marketplace.EndpointURL = "cloud" },
	} {
		linkTracking(t, dp)
		off()
		if got := link(); got != "" {
			t.Errorf("without %s: link = %q, want none", name, got)
		}
	}

	// A replica: its main till decides, whether or not it holds a store
	// token of its own.
	linkTracking(t, dp)
	registered(t, false)
	setTracking(t, dp, "sync.primary_url", "http://192.0.2.1:8080")
	if got := link(); got != "" {
		t.Errorf("a replica whose main till does not vouch for the page: link = %q, want none", got)
	}
	setTracking(t, dp, entitlement.KeyMainTillOrderTrackingPage, "true")
	if got := link(); !strings.HasPrefix(got, "https://cloud.example/o/") {
		t.Errorf("replica link = %q, want the cloud page", got)
	}
}

// Printed receipt: the cloud link, on the main till and on a replica; a
// replica never mints a token late, because the sale already went to the main
// till without it.
func TestReceiptPrintsCloudTrackingLink(t *testing.T) {
	_, dp := newPrintAPITestDeps(t)
	setOrderTypePromptMode(t, "top")
	linkTracking(t, dp)
	seedReceiptSale(t, dp, "sale1", "R001", "sale", "", 120, 0, 0)
	doc := func() print.Doc {
		t.Helper()
		doc, err := buildReceiptDoc(context.Background(), dp, "R001")
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}

	setTracking(t, dp, "sync.primary_url", "http://192.0.2.1:8080")
	setTracking(t, dp, entitlement.KeyMainTillOrderTrackingPage, "true")
	if d := doc(); d.TrackingURL != "" || saleTrackingToken(t, dp, "R001") != "" {
		t.Fatalf("a replica minted a token the main till never hears of: %q", d.TrackingURL)
	}
	setTracking(t, dp, "sync.primary_url", "")
	d := doc()
	tok := saleTrackingToken(t, dp, "R001")
	if tok == "" || !strings.HasPrefix(d.TrackingURL, "https://cloud.example/o/"+tok+"?lang=") || len(d.TrackingQR) == 0 || d.TrackingCaption == "" {
		t.Fatalf("main till receipt: url %q, token %q", d.TrackingURL, tok)
	}
	setTracking(t, dp, "sync.primary_url", "http://192.0.2.1:8080")
	if d := doc(); !strings.Contains(d.TrackingURL, tok) {
		t.Fatalf("a replica must reuse the token the sale has: %q", d.TrackingURL)
	}
}

func TestCounterCheckout_ShowsCloudTrackingQR(t *testing.T) {
	h := newCounterHeldHarness(t)
	linkTracking(t, h.dp)
	body := h.kioskOrder().Body.String()
	tok := heldPayloadSnapshot(t, h).TrackingToken
	if tok == "" || !strings.Contains(body, "data:image/png;base64,") || !strings.Contains(body, "https://cloud.example/o/"+tok) {
		t.Fatalf("counter confirmation must show the cloud tracking QR for %q: %s", tok, body)
	}
}

// A replica's sale takes its token to the main till with the sale: minted
// before the push, carried beside the sale, adopted there, also when the sale
// is already there without it.
func TestReplicaTokenReachesTheMainTill(t *testing.T) {
	replica := newCounterHeldHarness(t)
	replica.dp.State.KioskPaymentMode = common.KioskPaymentModeKiosk
	linkTracking(t, replica.dp)
	setTracking(t, replica.dp, "sync.primary_url", "http://192.0.2.1:8080")
	setTracking(t, replica.dp, entitlement.KeyMainTillOrderTrackingPage, "true")
	replica.post("/api/self-order/order-type", "order_type=takeaway")
	replica.post("/api/self-order/scan", "code=5000002")
	rec := replica.post("/api/self-order/checkout", "method=card")
	// A replica's screens never mint, so a token here was minted by the
	// tender, before the sale is pushed to the main till.
	var atPush string
	if err := replica.db.DB.QueryRow(`SELECT COALESCE(tracking_token,'') FROM sales`).Scan(&atPush); err != nil || len(atPush) != 32 {
		t.Fatalf("the replica's sale token = %q (%v), want 32 hex characters", atPush, err)
	}
	if !strings.Contains(rec.Body.String(), "https://cloud.example/o/"+atPush) {
		t.Fatalf("the replica kiosk's QR must open the cloud page: %s", rec.Body.String())
	}
	replica.dp.WaitForAsyncWork()

	var receiptNo string
	if err := replica.db.DB.QueryRow(`SELECT receipt_no FROM sales`).Scan(&receiptNo); err != nil {
		t.Fatal(err)
	}
	j, ok, err := buildJournal(t.Context(), data.NewPOSRepo(replica.dp.Db), receiptNo)
	if err != nil || !ok || j.TrackingToken != atPush {
		t.Fatalf("journal token = %q (%v, %v), want %q", j.TrackingToken, ok, err, atPush)
	}
	if raw, _ := json.Marshal(j.Sale); strings.Contains(string(raw), atPush) {
		t.Fatal("the token must not be part of the sale detail, which other surfaces serialise")
	}

	main := newCounterHeldHarness(t)
	without := j
	without.TrackingToken = ""
	bad := j
	bad.TrackingToken = "<script>"
	for name, e := range map[string]journalSale{"without a token": without, "malformed": bad} {
		if _, reason, err := applyJournal(t.Context(), main.dp, "till-2", e); err != nil || reason != "" {
			t.Fatalf("%s: %v %q", name, err, reason)
		}
		if got := saleTrackingToken(t, main.dp, receiptNo); got != "" {
			t.Fatalf("%s: stored token %q", name, got)
		}
	}
	// The re-send of a young sale brings it.
	if applied, _, err := applyJournal(t.Context(), main.dp, "till-2", j); err != nil || applied {
		t.Fatalf("re-send: applied=%v err=%v", applied, err)
	}
	if got := saleTrackingToken(t, main.dp, receiptNo); got != atPush {
		t.Fatalf("main till token after the re-send = %q, want %q", got, atPush)
	}

	fresh := newCounterHeldHarness(t)
	if applied, _, err := applyJournal(t.Context(), fresh.dp, "till-2", j); err != nil || !applied {
		t.Fatalf("first send: applied=%v err=%v", applied, err)
	}
	if got := saleTrackingToken(t, fresh.dp, receiptNo); got != atPush {
		t.Fatalf("main till token after the first send = %q, want %q", got, atPush)
	}
}

// The receipt designer's box works once a link can exist and says what is
// missing until then.
func TestReceiptDesigner_TrackingBoxFollowsTheCloudLink(t *testing.T) {
	t.Setenv("UT_AUTH", "off")
	mux, dp := newReceiptDesignerTestDeps(t)
	setOrderTypePromptMode(t, "top")
	page := func() (tag, body string) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/receipt-designer", nil))
		body = rec.Body.String()
		i := strings.Index(body, `name="show_tracking_qr"`)
		if i < 0 {
			t.Fatalf("no tracking box: %d", rec.Code)
		}
		return body[i : i+strings.Index(body[i:], ">")], body
	}
	note, sample := httpx.T("en", "designer.receipt.tracking_qr_needs_plan"), httpx.T("en", "receipt.tracking.caption")
	if note == "designer.receipt.tracking_qr_needs_plan" {
		t.Fatal("the note has no text")
	}
	if tag, body := page(); !strings.Contains(tag, "disabled") || !strings.Contains(tag, `aria-describedby="rd-tracking-note"`) || !strings.Contains(body, note) || strings.Contains(body, sample) {
		t.Fatalf("unlinked: box %q must be disabled with its note, and the preview without the block", tag)
	}
	linkTracking(t, dp)
	if tag, body := page(); strings.Contains(tag, "disabled") || strings.Contains(body, note) || !strings.Contains(body, sample) {
		t.Fatalf("linked: box %q must be usable, and the preview must show the block", tag)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/receipt-designer/save", strings.NewReader("footer=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(httptest.NewRecorder(), req)
	if got := mustSetting(t, dp, keyReceiptShowTrackingQR); got != "false" {
		t.Fatalf("saving the unticked box = %q, want false", got)
	}
}

// The till serves no customer page any more (ADR-0157 §4).
func TestTillServesNoTrackingPage(t *testing.T) {
	for _, paths := range everyRegisteredRoute(t) {
		for _, p := range paths {
			if strings.HasPrefix(p, "/o/") {
				t.Errorf("route %s is still registered", p)
			}
		}
	}
}
