package pages

import (
	"context"
	"encoding/base64"
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/internal/cloudsync"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/print"
)

// Customer order tracking via QR (ut-docs#527), on #526's order-status
// backbone. The customer scans a QR on the self-order confirmation screen or
// on a counter sale's receipt (ut-docs#908) and sees the order's status on
// our cloud's page <cloud>/o/{token} (ut-docs#4238, ADR-0070 amendment
// 2026-12-24). The till serves no such page itself: it only builds the link.
// The main till reports token, order number and status to the cloud
// (cloudsync.pushOrderTrackingIfChanged); a replica's orders reach the main
// till with their token, on the LAN sale journal or as a held order.
//
// Same anonymous-surface invariant as the /self-order handlers (ADR-0020,
// guard-kiosk-engine.sh): this file must never touch common.Deps.Engine or
// KioskEngine.

// orderTrackingOffered (ut-docs#4206) is the plan gate on customer order
// tracking: a Shop-and-up feature (it is served through our cloud), so the
// kiosk confirmation shows a tracking QR, and a token is minted at all,
// only while this till's cached entitlement allows order_tracking (Shop,
// not Local Plus, ut-docs#4243, #5067) — the same
// fail-closed EffectivePlan read every paid capability uses (no cache,
// stale past grace, lapsed → Local → no QR). Used by BOTH kiosk checkout
// paths (pay at kiosk, pay at counter). Display-only, never a sale gate
// (ADR-0060 §5): it runs after the sale committed or the order was
// already accepted, and only decides whether a QR is shown — which is why
// it lives here and not in a sale-path file
// (entitlement/salepath_imports_test.go).
func orderTrackingOffered(ctx context.Context, d *common.Deps) bool {
	if d == nil || d.Settings == nil {
		return false
	}
	return entitlement.Allows(entitlement.EffectivePlan(ctx, d.Settings, time.Now()), entitlement.CapOrderTracking)
}

// orderTrackingQRView mints the sale's tracking token and builds the QR the
// self-order confirmation screen shows (called from the kiosk checkout
// handler in self_order_shop.go, right after the sale commits, and only when
// orderTrackingOffered). Best-effort by contract: the sale is ALREADY
// COMMITTED when this runs, so any failure here returns empty views and the
// confirmation simply renders without a QR (see orderTrackingQRForToken).
// The token is still minted before the link check, so the sale keeps one
// stable token for any later surface.
func orderTrackingQRView(r *http.Request, d *common.Deps, receiptNo, locale string) (qrDataURI template.URL, trackingURL string) {
	token, err := saleTrackingTokenForQR(r.Context(), d, receiptNo)
	if err != nil {
		// No token in the message (it is the customer's capability); the
		// receipt number is what an operator looks the sale up by.
		logging.L().Warnf("order tracking: no tracking QR for sale %s: token: %v", receiptNo, err)
		return "", ""
	}
	return orderTrackingQRForToken(r.Context(), d, token, locale)
}

// saleTrackingTokenForQR is the token a sale's QR carries. The main till (or
// a single till) mints it on first use. A replica only reads it: its sale has
// already gone to the main till, with the token mintReplicaTrackingToken gave
// it, and a token minted later would name an order the cloud never hears of.
// "" for an order the customer's page no longer shows (a reprint of an old
// receipt): its QR would never work.
func saleTrackingTokenForQR(ctx context.Context, d *common.Deps, receiptNo string) (string, error) {
	repo := data.NewPOSRepo(d.Db)
	o, err := repo.TrackedSale(ctx, receiptNo)
	if err != nil || !pos.OrderTrackingVisible(o.Status, o.StatusUpdatedAt, o.CreatedAt, time.Now()) {
		return "", err
	}
	if d.SyncPrimaryURL(ctx) != "" {
		return o.Token, nil
	}
	tok, err := repo.EnsureOrderTrackingToken(ctx, receiptNo)
	if err == nil {
		d.RequestOrderTrackingPush() // the sale was announced before it had a token
	}
	return tok, err
}

// mintReplicaTrackingToken gives a replica's just-completed sale its tracking
// token before the sale is pushed to the main till, so the token travels with
// it (journalSale.TrackingToken, ut-docs#4238). Only when a QR will be
// offered: on the kiosk, or when receipts carry one. No-op on a main till.
// Best-effort: a failure costs the QR, never the sale.
func mintReplicaTrackingToken(ctx context.Context, d *common.Deps, receiptNo, saleType string, kiosk bool) {
	if saleType != "sale" || d.SyncPrimaryURL(ctx) == "" || orderTrackingCloudBase(ctx, d) == "" {
		return
	}
	if !kiosk && !receiptDesignFromSettings(ctx, d).ShowTrackingQR {
		return
	}
	if _, err := data.NewPOSRepo(d.Db).EnsureOrderTrackingToken(ctx, receiptNo); err != nil {
		logging.L().Warnf("order tracking: no tracking QR for sale %s: token: %v", receiptNo, err)
	}
}

// orderTrackingCloudBase is the web base of the customer tracking page, on
// the host of the table page (guestTableBase), or "" when this till must show
// no tracking QR: no plan for it, no cloud link, or a cloud that has not said
// it serves the page. A replica asks for its main till's word instead of its
// own link: only a main till that passes tokens on gives it. Never the till's
// own address: a customer's phone is not on the shop network (ut-docs#4260).
func orderTrackingCloudBase(ctx context.Context, d *common.Deps) string {
	if !orderTrackingOffered(ctx, d) || d.Cfg == nil {
		return ""
	}
	if d.SyncPrimaryURL(ctx) != "" {
		if !entitlement.MainTillOrderTrackingPage(ctx, d.Settings) {
			return ""
		}
	} else if !tableQRRegistered() || !entitlement.OrderTrackingPage(ctx, d.Settings) || orderTrackingRefusedHere(ctx, d) {
		return ""
	}
	base, _ := guestTableBase(enroll.Effective(d.Cfg).Marketplace.EndpointURL)
	return base
}

// orderTrackingLink is the one place a customer tracking link is built:
// the cloud page for token, with locale baked in (?lang=) so the phone
// opens it in the language the order was placed in. ok is false while
// no link may be shown (orderTrackingCloudBase) or the order has no token.
func orderTrackingLink(ctx context.Context, d *common.Deps, token, locale string) (link string, ok bool) {
	base := orderTrackingCloudBase(ctx, d)
	if base == "" || token == "" {
		return "", false
	}
	return strings.TrimSuffix(base, "/") + "/o/" + url.PathEscape(token) + "?lang=" + url.QueryEscape(locale), true
}

// orderTrackingQRForToken builds the tracking link and its QR for an
// already-minted token — shared by the pay-at-kiosk path (a sale's token)
// and the pay-at-counter path (a held order's token, ut-docs#4206).
// Best-effort: it must never fail or delay checkout (offline-first). No
// link (orderTrackingCloudBase) or a QR-encode error returns empty
// views and the screen renders without a QR. qrDataURI is a
// data:image/png URI, typed template.URL because html/template's URL filter
// rejects data: from a plain string.
func orderTrackingQRForToken(ctx context.Context, d *common.Deps, token, locale string) (qrDataURI template.URL, trackingURL string) {
	u, ok := orderTrackingLink(ctx, d, token, locale)
	if !ok {
		return "", ""
	}
	png, err := qrcode.Encode(u, qrcode.Medium, 200)
	if err != nil {
		logging.L().Warnf("order tracking: no tracking QR: encode: %v", err)
		return "", ""
	}
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(png)), u
}

// receiptTrackingQROffered (ut-docs#908) is the one gate on a counter
// sale's receipt carrying the customer order-tracking QR, printed or on
// screen: a normal sale (never a return/refund — there is no order to
// follow), the receipt setting on (rd.ShowTrackingQR), and the plan gate
// (orderTrackingOffered — Shop and up). Display-only, like the plan gate it
// wraps: it runs after the sale committed and only decides whether a QR is
// shown, so it lives here, never in a sale-path file
// (entitlement/salepath_imports_test.go).
//
// A sale that is not completed is excluded too (ut-docs#908 review): a
// reprinted voided sale is no order anyone will prepare.
func receiptTrackingQROffered(ctx context.Context, d *common.Deps, saleType, saleStatus string, rd receiptDesign) bool {
	if saleType != "sale" || saleStatus != "completed" || !rd.ShowTrackingQR {
		return false
	}
	return orderTrackingOffered(ctx, d)
}

// receiptTrackingPrint builds the printed receipt's tracking block for a
// sale that passed receiptTrackingQROffered: the sale's (idempotently
// minted) token, its tracking link (orderTrackingLink — never this till's
// own address, ut-docs#4260), that link as a GS v 0 raster, and the caption
// in the shop locale (English when the printer charset can't encode the
// translation — kitchenTicketText's rule). Best-effort by contract: any
// failure (token error, no link yet, encode error) returns empty values, so
// the receipt prints without the QR; it logs a warning but never the token,
// which is the customer's capability. The token is minted before the link
// check, so the sale keeps one stable token for any later surface or
// reprint.
func receiptTrackingPrint(ctx context.Context, d *common.Deps, receiptNo, locale, charset string) (qr []byte, caption, trackingURL string) {
	token, err := saleTrackingTokenForQR(ctx, d, receiptNo)
	if err != nil {
		logging.L().Warnf("order tracking: no tracking QR on printed receipt %s: token: %v", receiptNo, err)
		return nil, "", ""
	}
	u, ok := orderTrackingLink(ctx, d, token, locale)
	if !ok {
		return nil, "", ""
	}
	png, err := qrcode.Encode(u, qrcode.Medium, 240)
	if err != nil {
		logging.L().Warnf("order tracking: no tracking QR on printed receipt %s: encode: %v", receiptNo, err)
		return nil, "", ""
	}
	raster := print.RasterLogo(png)
	if raster == nil {
		logging.L().Warnf("order tracking: no tracking QR on printed receipt %s: raster encode failed", receiptNo)
		return nil, "", ""
	}
	return raster, kitchenTicketText(locale, charset, "receipt.tracking.caption"), u
}

// receiptTrackingView is the on-screen receipt's tracking block
// (receipt.html, data-testid="receipt-tracking-qr"); nil = no block.
// QRDataURI is template.URL for the same reason as
// receiptFiscalView.QRDataURI (ut-docs#906): html/template strips a data:
// URI held in a plain string.
type receiptTrackingView struct {
	QRDataURI template.URL
	URL       string
	// CustomerCopy (ut-docs#4730) is the same link opening in a self-order
	// customer's language, for the receipt's print-only copy; nil when the
	// receipt has no such copy.
	CustomerCopy *receiptTrackingView
}

// receiptTrackingScreenView is the on-screen counterpart of
// receiptTrackingPrint, for the cashier's post-tender receipt: gate, then
// orderTrackingQRView (same idempotent token and link as the kiosk
// confirmation). nil when the gate fails or the QR could not be
// built — the receipt renders without it.
func receiptTrackingScreenView(r *http.Request, d *common.Deps, receiptNo, saleType, locale string, rd receiptDesign) *receiptTrackingView {
	if !receiptTrackingQROffered(r.Context(), d, saleType, "completed", rd) {
		return nil
	}
	qr, u := orderTrackingQRView(r, d, receiptNo, locale)
	if qr == "" {
		return nil
	}
	return &receiptTrackingView{QRDataURI: qr, URL: u}
}

// trackingQRNoteKey is the receipt designer's note under the greyed-out
// tracking box: "" while this till can show the QR, the main-till notice while
// the cloud refuses this till's order list as not the shop's main till
// (ut-docs#4238 round 3, N4), else the plan note.
func trackingQRNoteKey(ctx context.Context, d *common.Deps) string {
	if orderTrackingCloudBase(ctx, d) != "" {
		return ""
	}
	if d.SyncPrimaryURL(ctx) == "" && orderTrackingRefusedHere(ctx, d) {
		return "designer.receipt.tracking_qr_main_till_required"
	}
	return "designer.receipt.tracking_qr_needs_plan"
}

// orderTrackingRefusedHere: the cloud answered this main till's order list
// main_till_required (cloudsync.KeyOrderTrackingRefused).
func orderTrackingRefusedHere(ctx context.Context, d *common.Deps) bool {
	v, _, err := d.Settings.Get(ctx, cloudsync.KeyOrderTrackingRefused)
	return err == nil && v == "main_till_required"
}
