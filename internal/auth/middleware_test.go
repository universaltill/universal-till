package auth

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/universaltill/universal-till/internal/logging"
)

// ut-docs#1099: POST /api/settings/exit-to-os is the manager's escape hatch
// off a locked-down kiosk window — and the login screen is exactly where a
// till with no signed-in operator is stuck. The handler already carries its
// own live manager-PIN gate (AuthorizeManager, sharing the device-wide
// keypad lockout), which is the intended authorization; requiring a session
// on top of it locked the escape hatch behind the very screen it exists to
// escape. Same handler-authenticates-itself shape as /api/sync/pair-request.
//
// The exemption must stay exactly this one path: the rest of the
// /api/settings/* surface is session-gated manager tooling, and lookalike
// or deeper paths must not ride along.
func TestExitToOSIsExemptButSettingsSurfaceStaysGated(t *testing.T) {
	if !exempt("/api/settings/exit-to-os") {
		t.Error("/api/settings/exit-to-os is not exempt — a till sitting at the " +
			"login screen would be 401'd before the handler's own manager-PIN " +
			"check ever runs, leaving a kiosk with no escape at all")
	}
	for _, p := range []string{
		"/api/settings",
		"/api/settings/window-mode",
		"/api/settings/window-mode/toggle", // ut-docs#3735: F11 toggle is session-gated
		"/api/settings/osk",
		"/api/settings/exit-to-os/extra",
		"/api/settings/exit-to-os-not-really",
	} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt — only exit-to-os carries its own live PIN gate", p)
		}
	}
}

// The same fact proven through the real middleware, not just the exempt()
// helper: a request with NO session cookie must reach the next handler
// rather than being answered 401 by the middleware itself.
func TestExitToOSReachableWithoutSessionCookie(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	// svc is only consulted when a session cookie is present; this request
	// carries none, which is the whole point.
	h := Middleware(next, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/settings/exit-to-os", nil))
	if !reached {
		t.Fatalf("middleware answered %d itself — the exit-to-os handler (and its own PIN check) was never reached", rec.Code)
	}
}

// POST /api/window/input-heartbeat (ut-docs#1329, split from #1228's
// input-freeze incident) is deliberately NOT exempt — unlike exit-to-os,
// this route carries no PIN/manager check of its own, so the ordinary
// session requirement is the only gate it has. An anonymous LAN caller
// must not be able to fire it (it exists to be trusted telemetry an
// incident review can lean on), and every page it ships on (base.html)
// already carries a session, so this costs the real caller nothing.
func TestInputHeartbeatRouteIsNotExempt(t *testing.T) {
	if exempt("/api/window/input-heartbeat") {
		t.Error("/api/window/input-heartbeat must NOT be exempt — it has no PIN/manager " +
			"gate of its own (unlike exit-to-os), so the session requirement is its only auth")
	}
}

// The same fact proven through the real middleware: a request with NO
// session cookie must be rejected 401 by the middleware itself, never
// reach the handler — the inverse of
// TestExitToOSReachableWithoutSessionCookie above.
func TestInputHeartbeatUnauthenticatedGetsRejectedByMiddleware(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached = true
		w.WriteHeader(http.StatusNoContent)
	})
	h := Middleware(next, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/window/input-heartbeat", nil))
	if reached {
		t.Fatal("handler was reached with no session cookie — this route must require a session")
	}
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

// /o/{token} (ut-docs#527): the customer order-tracking page is reached by
// scanning a QR on the self-order confirmation screen from a personal phone —
// there is no session and can never be one, same anonymous-customer shape as
// /self-order. The exemption must stay a real path-segment prefix: "/o/"
// only, never a bare "/o" and never a lookalike like "/o-not-really" — the
// same boundary-anchoring concern TestSyncPullPathsAreExempt pins for the
// pair-requests prefix.
func TestOrderTrackingRoutesAreExempt(t *testing.T) {
	for _, p := range []string{
		"/o/0123456789abcdef0123456789abcdef",
		"/o/0123456789abcdef0123456789abcdef/status",
		"/o/anything",
	} {
		if !exempt(p) {
			t.Errorf("%s is not exempt — a customer scanning the tracking QR would be bounced to /login", p)
		}
	}
	for _, p := range []string{
		"/o",
		"/o-not-really",
		"/orders", // the operator-facing order-status page must stay gated
	} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt — only /o/{token} paths are the anonymous tracking surface", p)
		}
	}
}

// Every machine-to-machine sync path the replica's pull/push loop calls must
// be exempt here, because this middleware runs BEFORE the handler's per-till
// bearer check. A path missing from the list is rejected 401 while the till is
// authenticating perfectly — which is not a failure mode anyone debugs
// quickly.
//
// ut-docs#388: /api/sync/stock was missing. Inventory therefore never reached
// any replica, silently and forever. The only symptom was a log line the shop
// owner never sees ("stock sync pull rejected: 401 Unauthorized" every 30s),
// while the second till simply showed no inventory. Found on a real two-till
// shop, not by any test.
//
// Listing the paths literally is the point: this is a hand-maintained
// allow-list, so the test has to be an independent statement of what the
// client needs, not a re-derivation of the same list.
func TestSyncPullPathsAreExempt(t *testing.T) {
	// Paths the replica calls with only a Bearer token (no session cookie).
	for _, p := range []string{
		"/api/sync/enroll",
		"/api/sync/ping",
		"/api/sync/snapshot",
		"/api/sync/sales",
		// ut-docs#3562: the replica push tick's no-sale journal.
		"/api/sync/no-sales",
		// ut-docs#3697: the same push tick's plugin-records batch.
		"/api/sync/plugin-records",
		"/api/sync/order-no",
		"/api/sync/item-photo", // owner 2026-12-13: item photo from an additional till
		// ut-docs#4711: the same push tick's cleared-basket journal.
		"/api/sync/cleared-baskets",
		// ut-docs#4566: a failed join's best-effort enrolment withdrawal.
		"/api/sync/enroll/withdraw",
		// ut-docs#5198: a replica swapping its LAN bearer, syncTill-authed.
		"/api/sync/bearer/rotate",
		"/api/sync/admin",
		// ut-docs#3707: the replica's GET of the main till's today receipts.
		"/api/sync/receipts",
		"/api/sync/stock",
		// ut-docs#7579: a satellite's relay of the main till's cloud notices.
		"/api/sync/notices",
		// ut-docs#7183: the replica pull tick's cloud-links mirror.
		"/api/sync/cloud-links",
		// ut-docs#460: the replica pull tick's plugin-set poll. Missing at
		// first — the exact /api/sync/stock failure class again: the till
		// authenticated perfectly and was still 401'd here, so plugin
		// propagation silently never worked at all.
		"/api/sync/plugins",
		// ut-docs#5074: the sales copy's feed and state re-sync.
		"/api/sync/sales-mirror",
		"/api/sync/sales-mirror/state",
		// ut-docs#5074 M7: the push tick's closes step.
		"/api/sync/closes",
		"/api/sync/assets",
		"/api/sync/assets/file",
		// ut-docs#2566: the categories scope of the photo sync surface.
		"/api/sync/assets/categories",
		"/api/sync/assets/categories/file",
		"/api/setup/join",
		// ut-docs#537: a joining replica has no session on the primary at
		// all (it's a stranger LAN device, not yet enrolled), so both the
		// inbound pair request and the possession-gated status poll it
		// makes against the PRIMARY must be exempt — this is the same
		// class of gap as /api/sync/stock above, just found via the ADR-
		// 0033 pairing surface instead of the sync-pull loop.
		"/api/sync/pair-request",
		"/api/sync/pair-requests/some-request-id",
		// ut-docs#2722: a replica re-finding its moved main till challenges
		// it BEFORE sending any bearer — no session, no bearer by design.
		"/api/sync/primary-proof",
		// ut-docs#611: the desktop shell (unitill-desktop) reads this at
		// launch, before any operator has signed in, to decide which native
		// window mode to apply — same "no session exists yet" shape as the
		// pairing/sync paths above.
		"/api/window-mode",
		// ut-docs#1350: the primary-side cross-till orders board a replica's
		// /ui/orders polls, and the one-tap status write it proxies —
		// missing here at first is the exact /api/sync/stock failure class
		// again (independent review caught it before merge): the till
		// authenticates perfectly at syncTill and is still 401'd by THIS
		// middleware first, so cross-till orders silently never work.
		"/api/sync/orders",
		"/api/sync/orders/R-0001/status",
		// ADR-0079 (ut-docs#1571): the primary-side order-status SSE stream a
		// replica's background bridge holds open. Bearer-authed in the
		// handler (syncTill), same as /api/sync/orders — and NOT covered by
		// the {id}/status exemption (rest="stream" has no /status suffix),
		// so without its own entry the bridge authenticates perfectly and is
		// still 401'd here: the /api/sync/stock failure class, again.
		"/api/sync/orders/stream",
		// ADR-0114 (ut-docs#2734): the main-till link WebSocket. Bearer-
		// authed in the handler (syncTill) on the upgrade request — missing
		// here, every replica's link would be 401'd before syncTill ran.
		"/api/sync/link",
		// ut-docs#1392: the primary-side READ-ONLY cross-till
		// table-occupancy endpoint a replica's tablesWithStateForDisplay
		// proxies to. Bearer-authed in the handler (syncTill), same as
		// /api/sync/orders — missing here at first is the exact
		// /api/sync/stock failure class again.
		"/api/sync/tables",
		// ut-docs#1703: the primary-side table-claim WRITE-THROUGH endpoints
		// a replica's claimTableWriteThrough / releaseTableClaimWriteThrough
		// (tables_claim_proxy.go) proxy to. Bearer-authed in the handler
		// (syncTill), same as /api/sync/tables — without these entries the
		// replica authenticates perfectly and is still 401'd here, so the
		// proxy silently falls back to local-only and two tills can claim
		// one table again: the /api/sync/stock failure class, again.
		"/api/sync/tables/claim",
		"/api/sync/tables/release",
		// ut-docs#1712: the primary-side till-wide release-all a replica
		// calls once at boot, before re-claiming its held orders. Bearer-
		// authed in the handler (syncTill), same as the two entries above
		// — missing here at first is the exact /api/sync/stock failure
		// class again.
		"/api/sync/tables/release-all",
		// ADR-0093 (ut-docs#1920): the primary-side held-sale (open order)
		// write-through trio a replica's heldSaleWriteThrough /
		// (pre-Amendment-B) resume delete / fetchHeldSalesFromPrimary
		// (held_sale_sync_proxy.go) hit. Bearer-authed in the handler
		// (syncTill), same as the table-claim entries above — without
		// these the replica authenticates perfectly and is still 401'd
		// here, so the proxy silently falls back to local-only and a
		// parked order never crosses tills again: the /api/sync/stock
		// failure class, again.
		"/api/sync/held-sales",
		"/api/sync/held-sales/upsert",
		"/api/sync/held-sales/delete",
		// ADR-0093 Amendment B (ut-docs#2712): the atomic claim a replica's
		// resume (claimHeldSaleOnPrimaryIf) makes before restoring an order.
		// Missing here, every claim is 401'd, the resume silently falls back
		// to local-only, and the double-tender this endpoint closes is back.
		"/api/sync/held-sales/claim",
		// ADR-0115 §1 (ut-docs#2755): the main-till user/PIN write-through
		// an additional till's users page and own-PIN change call
		// (user_sync_proxy.go). Bearer-authed in the handler (syncTill).
		// Missing here, every user edit on an additional till is refused
		// as "can't reach the main till" while the main till is right there.
		"/api/sync/users/apply",
		// ut-docs#7417: the sealed-PIN key fetch.
		"/api/sync/directive-key",
		// ut-docs#2791: the main-till shop-wide settings write-through an
		// additional till's Settings handlers call (settings_sync_proxy.go).
		// Bearer-authed in the handler (syncTill). Missing here, every
		// shop-wide settings change on an additional till is refused as
		// "can't reach the main till".
		"/api/sync/settings/apply",
		// ut-docs#2817: the main-till catalogue write-through an additional
		// till's catalogue handlers call (internal/pages/catalogsync).
		// Bearer-authed in the handler (syncTill). Missing here, every
		// catalogue change on an additional till is refused as "can't reach
		// the main till".
		"/api/sync/catalog/apply",
		// ut-docs#1668: the primary-side cross-till voucher lookup a
		// replica's fetchVoucherFromPrimary (voucher_sync_proxy.go) proxies
		// to. Bearer-authed in the handler (syncTill), same as
		// /api/sync/tables — without this entry the replica authenticates
		// perfectly and is still 401'd here, so the proxy silently falls
		// back to local-only and a voucher issued at another till goes back
		// to being unredeemable here: the /api/sync/stock failure class,
		// again.
		"/api/sync/vouchers/GS-0001",
		// ADR-0084 (ut-docs#1716): the primary-side idempotent reservation
		// pair a replica's voucherRedeemWriteThrough / releaseVoucherOnPrimary
		// (voucher_sync_proxy.go) proxy to at tender time. Bearer-authed in
		// the handler (syncTill), same as the lookup above — without these
		// entries the replica authenticates perfectly and is still 401'd
		// here, so the proxy silently falls back to local-only and the
		// two-till double-redemption race this ADR closes is back, with no
		// error anywhere: the /api/sync/stock failure class, again. (/redeem
		// used to sit in the must-NOT-be-exempt list below, pinning the
		// ut-docs#1668 read-only decision; ADR-0084 supersedes that.)
		"/api/sync/vouchers/GS-0001/redeem",
		"/api/sync/vouchers/GS-0001/release",
		// ut-docs#4253: the manager balance correction a replica forwards
		// to the main till (voucher_sync_proxy.go adjustVoucherOnPrimary).
		// Bearer-authed in the handler; without this entry every correction
		// on an additional till is refused as "can't reach the main till".
		"/api/sync/vouchers/GS-0001/adjust",
		// ADR-0082 (ut-docs#1739): the one-shot plugin-settings encryption
		// key fetch a replica's KeyStore makes against its primary on first
		// use. Bearer-authed in the handler (syncTill), same as
		// /api/sync/plugins — without this entry the replica authenticates
		// perfectly and is still 401'd here, so every synced Stripe/SumUp
		// credential reads as "not configured" on the replica forever: the
		// /api/sync/stock failure class, again.
		"/api/sync/secrets-key",
		// ut-docs#2730: a replica's request that the main till register its
		// own cloud device. Bearer-authed in the handler (syncTill); without this
		// entry every replica is 401'd here and never gets its own cloud
		// identity.
		"/api/sync/cloud-device",
		// ut-docs#2781: a joined till reporting its own new role (Settings →
		// Self-order kiosk → "Make satellite", internal/pages/till_role.go's
		// reportOwnRoleToMain). Bearer-authed in the handler (syncTill), and
		// it can only move the caller's own row. Missing here, every
		// make-satellite confirm on an additional till is refused as "can't
		// reach the main till" while the main till is right there — found
		// in review, the /api/sync/stock failure class again.
		"/api/sync/till-role",
	} {
		if !exempt(p) {
			t.Errorf("%s is not exempt — this middleware will 401 it before the "+
				"handler's bearer check runs, so replicas can never use it", p)
		}
	}

	// The exemption must stay narrow: these are operator surfaces and must
	// still require a session, or the allow-list becomes a hole.
	for _, p := range []string{
		"/api/sync/tills/list",
		"/api/sync/promote",
		"/api/sync/pair",
		"/api/inventory/low-stock",
		"/settings",
		// The manager-gated pending-requests LIST (no trailing slash/id) is
		// a completely different handler from the per-id possession-gated
		// GET above — it must stay behind a session, or any LAN caller
		// could read every pending device name + derived verification
		// code. Guards against the /api/sync/pair-requests/ prefix ever
		// being widened to swallow this bare path too.
		"/api/sync/pair-requests",
		// ut-docs#537 review: the manager-PIN-gated approve/deny actions
		// live under the SAME /api/sync/pair-requests/ prefix as the
		// possession-gated status GET, one path segment deeper
		// (/{id}/approve, /{id}/deny). A plain HasPrefix match would
		// exempt these too — turning manager approval, ADR-0033 §8's
		// stated trust boundary for inbound pairing, into an anonymous
		// LAN PIN-guessing oracle that also trips the device-wide login
		// lockout. Pins the segment-boundary fix, not just the bare-list
		// boundary above.
		"/api/sync/pair-requests/some-request-id/approve",
		"/api/sync/pair-requests/some-request-id/deny",
		// ut-docs#1350 review: same segment-boundary concern as
		// pair-requests above, for the new /api/sync/orders/{id}/status
		// exemption — a bare HasPrefix("/api/sync/orders/") would also
		// exempt some future .../{id}/<other action> route that ought to
		// stay session-gated, and the human-facing operator surface
		// (/orders itself, not the /api/sync/ prefix) must never be exempt.
		"/orders",
		"/api/sync/orders/R-0001/void",
		"/api/sync/orders/R-0001/status/extra",
		// ut-docs#1668 review: same segment-boundary concern for the
		// /api/sync/vouchers/{id} exemption — a bare
		// HasPrefix("/api/sync/vouchers/") would also exempt some future
		// .../{id}/<action> route, and the bare list-with-no-id form must
		// stay gated too. ADR-0084 (ut-docs#1716) exempts exactly TWO
		// suffixed actions (/redeem, /release — see the must-be-exempt list
		// above); anything else under the id (/void, an action this card
		// does not add) and an extra path segment past a real suffix
		// (/redeem/extra) must still be gated.
		"/vouchers",
		"/api/sync/vouchers/",
		"/api/sync/vouchers/GS-0001/void",
		"/api/sync/vouchers/GS-0001/redeem/extra",
		"/api/sync/vouchers/GS-0001/release/extra",
		"/api/sync/vouchers/GS-0001/adjust/extra",
		"/api/sync/vouchers//adjust",
		"/api/sync/vouchers//redeem",
	} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt — it is an operator surface", p)
		}
	}
}

// ut-docs#2547: the till's subscription entitlement is a manager/admin
// read. It must stay behind the session middleware — in particular it must
// never become reachable from an anonymous self-order kiosk.
func TestEntitlementAPIIsNotExempt(t *testing.T) {
	for _, p := range []string{"/api/entitlement", "/api/entitlement/"} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt — it discloses the shop's subscription state", p)
		}
	}
}

// ut-docs#2788: a background htmx poll that hits an expired session gets
// HX-Redirect, which htmx turns into a whole-page navigation to /login --
// one way a till "refreshes" with no operator action. The middleware must
// leave a log line naming the request path (path only: no query string,
// which may carry ids) and the redirect target.
func TestHTMXRequestWithoutSessionLogsTheRedirect(t *testing.T) {
	var buf lockedLogBuffer
	t.Cleanup(logging.CaptureForTest(&buf))

	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatal("handler reached without a session")
	}), nil)
	req := httptest.NewRequest(http.MethodGet, "/ui/sync-chip?token=secret", nil)
	req.Header.Set("HX-Request", "true")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("HX-Redirect = %q, want /login", rec.Header().Get("HX-Redirect"))
	}
	out := buf.String()
	if !strings.Contains(out, `auth: htmx request "/ui/sync-chip" without a session -> HX-Redirect "/login"`) {
		t.Fatalf("missing HX-Redirect log line; got %q", out)
	}
	if strings.Contains(out, "secret") {
		t.Fatalf("query string leaked into the log: %q", out)
	}
}

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// ut-docs#2558: POST /api/pos/no-sale opens the cash drawer. It must never
// be reachable without a session — not exempt, and rejected 401 by the
// middleware itself before its handler's cash_adjustment gate runs.
func TestNoSaleRouteIsNotExempt(t *testing.T) {
	if exempt("/api/pos/no-sale") {
		t.Fatal("/api/pos/no-sale must NOT be exempt")
	}
	reached := false
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/pos/no-sale", strings.NewReader(`{}`)))
	if reached || rec.Code != http.StatusUnauthorized {
		t.Fatalf("no-session POST /api/pos/no-sale: reached=%v status=%d, want 401 and not reached", reached, rec.Code)
	}
}

// ut-docs#3935: the ctx Middleware hands to next for a resolved session
// carries a permission snapshot — a second Can inside the request is
// answered from the first check's bitmask, so a revoke is not seen until the next request.
func TestMiddleware_ResolvedSessionCarriesPermissionSnapshot(t *testing.T) {
	db := openAuthTestDB(t)
	db.SetMaxOpenConns(1)
	for _, s := range []string{
		`CREATE TABLE permission_actions (action TEXT PRIMARY KEY)`,
		`CREATE TABLE sync_admin_version (id INTEGER PRIMARY KEY, generation INTEGER NOT NULL)`,
		`INSERT INTO sync_admin_version (id, generation) VALUES (1, 1)`,
		`INSERT INTO permission_actions (action) VALUES ('refund')`,
		`INSERT INTO role_permissions (role, action, granted) VALUES ('cashier', 'refund', 1)`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	seedOperator(t, db, "alice", "cashier", "1122")
	svc := NewService(db)
	_, token, err := svc.Login(context.Background(), "1122")
	if err != nil {
		t.Fatal(err)
	}

	var first, second bool
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := FromContext(r.Context())
		first, _ = svc.Can(r.Context(), u, "refund")
		// A revoke that bumps the generation (as the real triggers do):
		// without a snapshot the second Can would see it; only a snapshot
		// still answers true.
		if _, err := db.Exec(`UPDATE role_permissions SET granted = 0`); err != nil {
			t.Error(err)
		}
		if _, err := db.Exec(`UPDATE sync_admin_version SET generation = generation + 1`); err != nil {
			t.Error(err)
		}
		second, _ = svc.Can(r.Context(), u, "refund")
	}), svc)
	req := httptest.NewRequest(http.MethodGet, "/menu", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: token})
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !first || !second {
		t.Fatalf("snapshot missing from request ctx: first=%v second=%v", first, second)
	}
}

// ut-docs#5074: the sales copy's manager routes keep needing a session; only
// the bearer-authed feed and state re-sync are exempt.
func TestSalesMirrorManagerRoutesNeedASession(t *testing.T) {
	for _, p := range []string{"/api/sync/sales-mirror/status", "/api/sync/sales-mirror/enable", "/api/sync/sales-mirror/disable"} {
		if exempt(p) {
			t.Errorf("%s is session-exempt; it is a manager route", p)
		}
	}
}

// ut-docs#3697: the plugin-records push is bearer-authed in its handler, so
// the cookie middleware must let exactly that path through — no prefix, no
// sibling path.
func TestPluginRecordsPathIsExemptExactly_3697(t *testing.T) {
	if !exempt("/api/sync/plugin-records") {
		t.Fatal("/api/sync/plugin-records must be exempt: the replica sends only a bearer")
	}
	for _, p := range []string{"/api/sync/plugin-records/", "/api/sync/plugin-records/x", "/api/sync/plugin-recordsx", "/api/plugin-records"} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt", p)
		}
	}
	if got := ExemptBodyLimit("/api/sync/plugin-records"); got != 3<<19 {
		t.Fatalf("body limit = %d, want 1.5 MiB (20 records of 64 KiB)", got)
	}
}

// ut-docs#3707: GET /api/sync/receipts is bearer-authed in its handler, so the
// cookie middleware must let exactly that path through: no prefix, no sibling.
func TestSyncReceiptsPathIsExemptExactly_3707(t *testing.T) {
	if !exempt("/api/sync/receipts") {
		t.Fatal("/api/sync/receipts must be exempt: the replica sends only a bearer")
	}
	for _, p := range []string{"/api/sync/receipts/", "/api/sync/receipts/x", "/api/sync/receiptsx", "/api/receipts"} {
		if exempt(p) {
			t.Errorf("%s must NOT be exempt", p)
		}
	}
}
