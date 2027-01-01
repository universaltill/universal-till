package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/logging"
)

type ctxKey struct{}

// sessionKeyCtx carries SessionKey's value (ut-docs#2838).
type sessionKeyCtx struct{}

// Disabled reports whether the middleware is off (UT_AUTH=off escape hatch
// for CI/dev tooling); read once at startup by config.Init into
// Config.AuthDisabled, which pages.Init and the demo start gate use.
func Disabled(env string) bool {
	return strings.EqualFold(strings.TrimSpace(env), "off")
}

// exempt paths never require a session: the login flow itself, static
// assets the login page needs, and health checks.
func exempt(path string) bool {
	// /setup + /api/setup are the first-boot wizard; both refuse to run once
	// an operator exists, so exempting them leaks nothing.
	// /api/window-mode (ut-docs#611): the desktop shell reads this at
	// launch, before any operator has signed in — same shape as /healthz,
	// and no more sensitive (UI display preferences, not shop data).
	if path == "/login" || path == "/healthz" || path == "/setup" || path == "/api/setup" || path == "/api/window-mode" {
		return true
	}
	// Machine-to-machine sync surface (ADR-0011): enroll is one-time-token
	// authed; ping/snapshot/sales/admin are per-till-bearer authed —
	// enforced in the handlers. The /api/setup/* wizard routes (manual join
	// plus the first-boot discovery/pairing trio, ut-docs#289) all refuse
	// once an operator exists — a brand-new till has no operators, so no
	// session can exist and these could never be reached otherwise.
	//
	// KEEP IN SYNC with what the replica's pull/push loop actually calls: a
	// machine-to-machine path missing from this list is rejected 401 by THIS
	// middleware before its handler's bearer check ever runs, so the till
	// authenticates perfectly and is still refused. /api/sync/stock was
	// missing, which meant inventory silently never reached any replica —
	// found in the field on a real two-till shop, where till 2 showed "no
	// inventory" forever while the only symptom was a log line
	// ("stock sync pull rejected: 401 Unauthorized") no shop owner ever sees.
	// TestSyncPullPathsAreExempt pins the list against the client.
	switch path {
	case "/api/sync/enroll", "/api/sync/ping", "/api/sync/snapshot", "/api/sync/sales", "/api/sync/admin",
		// ut-docs#3562: the replica push tick's no-sale journal, syncTill-
		// authed in the handler like /api/sync/sales.
		"/api/sync/no-sales",
		// ut-docs#3697: the same tick's plugin-records batch, syncTill-
		// authed in the handler (exact path, no prefix).
		"/api/sync/plugin-records",
		// Owner 2026-12-13: an item photo taken on an additional till,
		// syncTill-authed in the handler.
		"/api/sync/item-photo",
		// ADR-0259: an additional till asks the main till for the order
		// number of a sale, syncTill-authed in the handler.
		"/api/sync/order-no",
		// ut-docs#5198: a replica swapping its LAN sync bearer, syncTill-
		// authed in the handler. Omitting it here would 401 every rotation
		// -- the /api/sync/stock failure class again -- and the old bearer
		// would die at the end of its grace.
		"/api/sync/bearer/rotate",
		// ut-docs#4711: the same tick's cleared-basket journal, syncTill-authed.
		"/api/sync/cleared-baskets",
		// Owner 2026-12-20: the same tick's comp/waste stock journal, syncTill-authed.
		"/api/sync/shrinkage-stock",
		// ut-docs#4566: a failed join withdraws its own enrolment with the
		// bearer it was just issued, syncTill-authed in the handler.
		"/api/sync/enroll/withdraw",
		// ut-docs#5074: the read-only sales copy's feed and state re-sync,
		// syncTill-authed (and pinned-TLS-only) in the handler. NOT the
		// copy's /status, /enable or /disable: those are a manager's
		// session routes.
		"/api/sync/sales-mirror", "/api/sync/sales-mirror/state",
		// ut-docs#5074 M7: an additional till's own closes for the copy,
		// syncTill-authed and pinned-TLS-only in the handler.
		"/api/sync/closes",
		"/api/sync/stock", "/api/sync/plugins", "/api/sync/assets", "/api/sync/assets/file",
		// ut-docs#7579: the main till's cloud notice rows for a satellite,
		// syncTill-authed in the handler.
		"/api/sync/notices",
		// ut-docs#7183: the main till's cloud_links mirror for a replica,
		// syncTill-authed in the handler.
		"/api/sync/cloud-links",
		// ut-docs#2566: uploaded category photos, the categories scope of
		// the same bearer-authed asset surface (sync_assets.go).
		"/api/sync/assets/categories", "/api/sync/assets/categories/file",
		// ut-docs#1350: the primary-side cross-till orders board a replica's
		// /ui/orders polls. Bearer-authed in the handler (syncTill), same as
		// every other entry on this line — omitting it here would silently
		// no-op the whole feature exactly like the /api/sync/stock incident
		// this switch's own comment documents (independent review caught
		// this before merge).
		"/api/sync/orders",
		// ADR-0079 (ut-docs#1571): the primary-side order-status SSE stream a
		// replica's background bridge (order_status_stream_bridge.go) holds
		// open with its sync bearer — syncTill-authed in the handler exactly
		// like /api/sync/orders above. Deliberately an exact entry here and
		// NOT a widening of the /api/sync/orders/{id}/status rule further
		// down (whose one-segment + /status bound exists precisely so no
		// unlisted /api/sync/orders/<x> route is ever exempted by accident).
		// TestSyncPullPathsAreExempt pins this entry.
		"/api/sync/orders/stream",
		// ut-docs#3707: a replica's GET of the main till's today receipts
		// (the phone-link picker), syncTill-authed in the handler and behind
		// sync.receipts_to_replicas. An exact entry: omitting it would 401 the
		// replica here exactly like the /api/sync/stock incident above.
		"/api/sync/receipts",
		// ADR-0114 (ut-docs#2734): the main-till link WebSocket upgrade,
		// syncTill-authed in the handler like every entry here. Missing,
		// every replica's link would be 401'd before its bearer was read.
		"/api/sync/link",
		// ut-docs#1392: the primary-side READ-ONLY cross-till table-occupancy
		// endpoint a replica's tablesWithStateForDisplay (tables_sync_proxy.go)
		// proxies to — syncTill-authed in the handler exactly like
		// /api/sync/orders above. Omitting it here would silently no-op the
		// whole feature exactly like the /api/sync/stock incident this
		// switch's own comment documents.
		// TestSyncPullPathsAreExempt pins this entry.
		"/api/sync/tables",
		// ut-docs#1703: the primary-side table-claim WRITE-THROUGH endpoints
		// a replica's claimTableWriteThrough / releaseTableClaimWriteThrough
		// (internal/pages/tables_claim_proxy.go) proxy to — syncTill-authed
		// in the handler exactly like /api/sync/tables above. Omitting them
		// here would silently no-op the whole feature (the proxy falls back
		// to local-only on a 401, and two tills can claim one table again)
		// exactly like the /api/sync/stock incident this switch's own comment
		// documents. TestSyncPullPathsAreExempt pins both entries.
		"/api/sync/tables/claim", "/api/sync/tables/release",
		// ut-docs#1712: the primary-side till-wide release-all a
		// replica calls once at boot (internal/pages/init.go), before
		// re-claiming its held orders, to clear whatever a crashed
		// live basket left behind on a table it may never revisit
		// again. syncTill-authed in the handler exactly like the two
		// entries above it. Omitting it here would silently no-op the
		// whole boot step — the proxy call falls back to "not
		// reachable" and does nothing locally, since the orphan was
		// never on this till in the first place — exactly like the
		// /api/sync/stock incident this switch's own comment
		// documents. TestSyncPullPathsAreExempt pins this entry.
		"/api/sync/tables/release-all",
		// ADR-0093 (ut-docs#1920): the primary-side held-sale (open order)
		// write-through trio — the guarded upsert a replica's
		// heldSaleWriteThrough (internal/pages/held_sale_sync_proxy.go)
		// proxies to on every park / re-park, the delete a pre-Amendment-B
		// replica still sends on resume, and the read-only list its Open orders
		// page merges in (fetchHeldSalesFromPrimary). syncTill-authed in
		// the handler exactly like /api/sync/tables/claim above. Omitting
		// them here would silently no-op the whole feature (the proxy
		// falls back to local-only on a 401, and a parked order is once
		// again invisible to every other till) exactly like the
		// /api/sync/stock incident this switch's own comment documents.
		// TestSyncPullPathsAreExempt pins all three entries.
		"/api/sync/held-sales", "/api/sync/held-sales/upsert", "/api/sync/held-sales/delete",
		// ADR-0093 Amendment B (ut-docs#2712): the atomic claim a replica's
		// resume makes BEFORE restoring an order (claimHeldSaleOnPrimaryIf).
		// syncTill-authed in the handler like the trio above. Omitting it
		// 401s every claim, the resume silently falls back to local-only,
		// and the double-tender it closes is back -- the same
		// /api/sync/stock incident class. TestSyncPullPathsAreExempt pins it.
		"/api/sync/held-sales/claim",
		// ADR-0115 §1 (ut-docs#2755): the main-till user/PIN write-through
		// an additional till's users page and own-PIN change call
		// (internal/pages/user_sync_proxy.go). syncTill-authed in the
		// handler like the held-sale trio. Omitting it 401s every call, and
		// every user edit on an additional till is refused as "can't reach
		// the main till" -- the /api/sync/stock failure class again.
		// TestSyncPullPathsAreExempt pins it.
		"/api/sync/users/apply",
		// ut-docs#7417: the main till's directive public key an additional
		// till seals a new PIN to. syncTill-authed in the handler. Missing
		// here, every fetch 401s and PINs silently fall back to hash-only.
		"/api/sync/directive-key",
		// ut-docs#2791: the main-till shop-wide settings write-through an
		// additional till's Settings handlers call
		// (internal/pages/settings_sync_proxy.go). syncTill-authed in the
		// handler like users/apply. Omitting it 401s every call, and every
		// shop-wide settings change on an additional till is refused as
		// "can't reach the main till". TestSyncPullPathsAreExempt pins it.
		"/api/sync/settings/apply",
		// ut-docs#2817: the main-till catalogue write-through an additional
		// till's catalogue handlers call (internal/pages/catalogsync).
		// syncTill-authed in the handler like settings/apply. Omitting it
		// 401s every call, and every catalogue change on an additional till
		// is refused as "can't reach the main till".
		// TestSyncPullPathsAreExempt pins it.
		"/api/sync/catalog/apply",
		// ADR-0082 (ut-docs#1739): the primary-side one-shot fetch of the
		// shop-scoped plugin-settings encryption key a replica's KeyStore
		// makes on first use (internal/pages/sync_admin.go, SecretsKeyFetcher).
		// syncTill-authed in the handler exactly like /api/sync/plugins.
		// Omitting it here would silently leave every replica unable to open
		// a synced payment provider credential (the fetch is 401'd before the
		// handler's bearer check runs, and the setting reads as "not
		// configured" forever) — the /api/sync/stock failure class this
		// switch's own comment documents. TestSyncPullPathsAreExempt pins
		// this entry.
		"/api/sync/secrets-key",
		// ut-docs#2730: a replica's request that the main till register its
		// own cloud device (internal/pages/sync_cloud_device.go) — the main
		// till vouches for it in the cloud. syncTill-authed in the handler
		// exactly like /api/sync/secrets-key. Omitting it here would 401
		// every replica and leave it without its own cloud identity.
		// TestSyncPullPathsAreExempt pins this entry.
		"/api/sync/cloud-device",
		// ut-docs#2781: a joined till reporting its own new role to the main
		// till (internal/pages/till_role.go, reportOwnRoleToMain — the
		// Settings → Self-order kiosk → "Make satellite" confirm). syncTill-
		// authed in the handler like users/apply, and it can only move the
		// caller's own tills row. Omitting it 401s every call, and every
		// make-satellite confirm on an additional till is refused as "can't
		// reach the main till" -- the /api/sync/stock failure class again.
		// TestSyncPullPathsAreExempt pins it.
		"/api/sync/till-role",
		"/api/setup/join",
		"/api/setup/discover-primaries", "/api/setup/pair-start", "/api/setup/pair-status",
		// ut-docs#1550: the wizard's "joined — restarting" trigger, the
		// sibling of /api/setup/pair-status directly above and on the very
		// same first-boot-only window (firstBootGate in the handler). A
		// freshly-joined first-boot till has no operator to sign in as, so
		// without this entry the auto-restart and its manual "Restart now"
		// button both answer 401 before the handler ever runs.
		// TestMiddlewareExemptsFirstBootPairingRoutes pins this entry.
		"/api/setup/pairing-restart",
		// ut-docs#1092: the wizard's install-a-catalog-language action —
		// same first-boot-only window as /api/setup itself (its handler's
		// NeedsFirstBoot gate refuses once an operator exists), and like
		// every /api/setup/* route above it can never be reached with a
		// session because a first-boot till has no operators to mint one.
		// TestSetupLanguageInstallExemptFromAuthMiddleware pins this entry.
		"/api/setup/language",
		// ut-docs#1507: the wizard's step-3 "install the Germany tax plugin"
		// action (ut-docs#1180). Identical window and identical omission to
		// /api/setup/language directly above: setup_tax_catalog.go's handler
		// already documents itself as "Auth-exempt on the same first-boot-only
		// window as POST /api/setup/language — NeedsFirstBoot is the gate",
		// but that exemption only exists if the path is listed HERE. It
		// wasn't, so the tile rendered, the operator pressed Install, and the
		// middleware answered a raw JSON 401 ("sign in required") before the
		// handler ran — on a first-boot till, which by definition has no
		// operator to sign in as, so it could never succeed. Reproduced on
		// the pilot tablet: POST /api/setup/language -> 303, POST
		// /api/setup/tax-plugin -> 401, same request, same boot.
		"/api/setup/tax-plugin",
		// ut-docs#1506: the same step's "Skip for now" action, when it's
		// leaving that fiscal plugin uninstalled — same first-boot-only
		// window, same handler-authenticates-itself shape, and the exact
		// same omission would reproduce here that #1507 (immediately above)
		// fixed for the Install button: without this entry the middleware
		// answers 401 before setupTaxPluginSkipHandler's own NeedsFirstBoot
		// gate ever runs, on a first-boot till that by definition has no
		// operator to sign in as. TestSetupWizardEndpointsClearTheSessionWall
		// pins this entry.
		"/api/setup/tax-plugin-skip",
		// ut-docs#4610 / ADR-0166: the wizard's "Main till" pairing with the
		// shop on my.universaltill.com and its "This is not my shop" undo.
		// Same first-boot-only window (firstBootGate in the handler), plus a
		// per-process wizard nonce, a Host allow-list and Sec-Fetch-Site/
		// Origin checks against cross-site pairing. TestSetupWizardEndpoints-
		// ClearTheSessionWall pins these entries.
		"/api/setup/cloud-pair", "/api/setup/cloud-unpair",
		// ut-docs#1165: step 1's background update-check + its explicit
		// apply action — same first-boot-only window as /api/setup/language
		// above (NeedsFirstBoot refuses both once an operator exists).
		"/api/setup/update-check", "/api/setup/update-apply", "/api/setup/update-status", "/api/setup/update-stop",
		// ut-docs#537: a joining replica has no session on the primary at
		// all — it's a stranger LAN device sending its first-ever request
		// there. The inbound pair request is unauthenticated by design
		// (ADR-0033 §8; rate-limited + sha256-commitment-gated in the
		// handler itself).
		"/api/sync/pair-request",
		// ut-docs#2722: a replica whose main till moved (new port/IP) finds
		// it again over mDNS and challenges it here BEFORE sending its
		// bearer anywhere — so this call carries no session and no bearer
		// by design. The handler is rate-limited, answers only for an
		// enrolled till id, and returns an HMAC proof, never a secret.
		"/api/sync/primary-proof":
		return true
	}
	// /api/settings/exit-to-os (ut-docs#1099): the manager's escape hatch off
	// a locked-down kiosk window — and the login screen is exactly where a
	// till with no signed-in operator is stuck, so a session requirement here
	// locked the escape hatch behind the very screen it exists to escape.
	// Same handler-authenticates-itself shape as /api/sync/pair-request
	// above: the handler's own LIVE manager-PIN check (AuthorizeManager,
	// sharing the device-wide keypad lockout) is the real gate, by product-
	// owner requirement (#549 — a session cookie alone was never enough for
	// this action anyway). TestExitToOSIsExemptButSettingsSurfaceStaysGated
	// pins that the rest of /api/settings/* stays session-gated.
	if path == "/api/settings/exit-to-os" {
		return true
	}
	// /self-order (ADR-0020): the self-order kiosk flow is used by
	// anonymous walk-up customers who can't PIN-login — the whole surface
	// (landing page + its own future browse/cart/checkout API routes) is
	// exempt. Prefixed, not an exact match, since Phase 3/4 add API routes
	// under this same path. Kiosk sales attribute to the seeded "kiosk"
	// user (migration 018), not a session. Nothing else about the till is
	// exempt — a manager needing admin access still goes through /login.
	if path == "/self-order" || strings.HasPrefix(path, "/self-order/") || strings.HasPrefix(path, "/api/self-order/") {
		return true
	}
	for _, p := range []string{"/api/auth/", "/public/", "/themes/", "/plugin-icons/", "/plugin-fonts/"} {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	// The possession-gated per-id status poll a joining replica makes while
	// waiting for approval (pairing_join.go's pairStatusHandler): GET
	// /api/sync/pair-requests/{id} — same unauthenticated-by-design
	// endpoint class as pair-request above, gated in the handler by the
	// request_secret, not a session.
	//
	// This MUST be bounded to exactly one path segment after the prefix —
	// pairing_api.go registers /api/sync/pair-requests/{id}/approve and
	// /deny under this same prefix, and those stay manager-PIN-gated
	// (authorizePairingManager) behind a REQUIRED session; a plain
	// HasPrefix match would exempt them too, turning approve/deny into an
	// anonymous LAN PIN-guessing oracle that also trips the device-wide
	// login lockout (independent review, ut-docs#537 — caught before
	// merge). The bare /api/sync/pair-requests LIST (no id) must also stay
	// gated, or any LAN caller could read every pending device name +
	// derived verification code. TestSyncPullPathsAreExempt pins all three
	// exclusions.
	if rest, ok := strings.CutPrefix(path, "/api/sync/pair-requests/"); ok && rest != "" && !strings.Contains(rest, "/") {
		return true
	}
	// ut-docs#1350: the one-tap status write a replica proxies to the primary,
	// POST /api/sync/orders/{receipt_no}/status — bearer-authed in the
	// handler (syncTill), same shape as pair-requests/{id} above. Bounded to
	// exactly one segment between the prefix and the /status suffix so this
	// can never accidentally exempt some future /api/sync/orders/{id}/<other
	// action> route that ought to stay session-gated.
	if rest, ok := strings.CutPrefix(path, "/api/sync/orders/"); ok {
		if id, ok := strings.CutSuffix(rest, "/status"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
	}
	// ut-docs#1668: the primary-side cross-till voucher lookup a replica's
	// fetchVoucherFromPrimary (voucher_sync_proxy.go) proxies to —
	// syncTill-authed in the handler exactly like /api/sync/tables above.
	// The plain GET is bounded to exactly one id segment, no suffix.
	// Omitting this would silently no-op the whole feature exactly like the
	// /api/sync/stock incident this switch's own comment documents — the
	// proxy falls back to local-only on a 401, and a voucher issued
	// elsewhere goes back to being unredeemable here.
	// TestSyncPullPathsAreExempt pins this shape.
	if rest, ok := strings.CutPrefix(path, "/api/sync/vouchers/"); ok && rest != "" && !strings.Contains(rest, "/") {
		return true
	}
	// ADR-0084 (ut-docs#1716): the primary-side idempotent reservation pair
	// a replica's voucherRedeemWriteThrough / releaseVoucherOnPrimary
	// (voucher_sync_proxy.go) proxy to at tender time — POST
	// /api/sync/vouchers/{id}/redeem and .../{id}/release, syncTill-authed
	// in the handler. Same bounded shape as /api/sync/orders/{id}/status
	// above: exactly one id segment between the prefix and one of the two
	// known suffixes, so this can never accidentally exempt some future
	// .../{id}/<other action> route that ought to stay session-gated.
	// Without these a replica authenticates perfectly, is 401'd here first,
	// and the proxy silently falls back to local-only — reopening the
	// two-till double-redemption race this ADR closes with no error
	// anywhere (the /api/sync/stock failure class, again).
	// TestSyncPullPathsAreExempt pins this shape.
	if rest, ok := strings.CutPrefix(path, "/api/sync/vouchers/"); ok {
		if id, ok := strings.CutSuffix(rest, "/redeem"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
		if id, ok := strings.CutSuffix(rest, "/release"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
		// ut-docs#4253: the manager balance correction a replica forwards to
		// the main till — same bounded shape, bearer-authed in the handler.
		if id, ok := strings.CutSuffix(rest, "/adjust"); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
	}
	return false
}

// backgroundPollPaths are the GETs a page makes on a timer, not because
// anyone touched the till (ut-docs#2901). The middleware resolves them with
// ResolveNoTouch: they still get 401 + HX-Redirect once the session is
// gone, but they never extend it — otherwise the shell's own status chips
// (every 5-30 s on every base.html page) and the sale screen's watchers
// keep an untouched till signed in forever and the idle auto-lock never
// fires. Real input still counts: every real request, plus base.html's
// POST /api/window/input-heartbeat on genuine taps and keys.
//
// The notices above the page (base.html, data-page-notice) are asked as a page
// opens, not on a timer; they stay here because that is no touch either.
//
// EVERY NEW POLLER MUST BE ADDED HERE (or to displayBoardPoll).
// TestEveryPollerIsClassified scans web/ui and internal/pages for timer
// hx-triggers and fails on an unclassified one, or on a stale entry here.
var backgroundPollPaths = map[string]bool{
	// base.html / nav.html shell, on every page.
	"/notices/bell":                   true, // ADR-0176 (ut-docs#5366): the bell's local unread count, every 30 s
	"/notices/strip":                  true, // the critical strip, every 30 s
	"/notices/toast":                  true, // the one important-toast slot, every 15 s
	"/notifications/bell":             true, // ADR-0193 (ut-docs#6385): the centre's bell, every 30 s (204 when unchanged)
	"/notifications/strip":            true,
	"/notifications/toast":            true,
	"/ui/join-sync":                   true, // import.html: the joined till's "Syncing your shop" state, every 3 s (ut-docs#5098)
	"/ui/main-till-status":            true,
	"/settings/tap-to-pay/status":     true, // tap settings: the Set up progress poll (ut-docs#6458)
	"/ui/net-status":                  true, // status-bar light, fetch every 10 s (ut-docs#3095)
	"/ui/subscription-chip":           true, // status-bar subscription chip, every 60 s (ut-docs#2569)
	"/ui/catalog-sync-chip":           true, // status-bar "offline changes replaced" chip, every 60 s (ut-docs#7452)
	"/ui/tax-autoinstall-chip":        true, // import.html + Settings: the automatic tax plugin install chip, every 5 s (ADR-0172 §5)
	"/ui/sync-chip":                   true,
	"/ui/fiscal-chip":                 true,
	"/ui/fiscal/closing-wait":         true, // "the closing is still running" line, every 1 s while it shows (ut-docs#9002)
	"/api/reports/eod/closing":        true, // the line beside the end-of-day report until the closing is confirmed (ut-docs#9002)
	"/ui/diagnostics-chip":            true,
	"/ui/pairing-notice":              true,
	"/ui/join-notice":                 true, // ambient join-discovery notice (ut-docs#2721)
	"/ui/shop-name-notice":            true, // "Name your shop" banner, every 60 s (ut-docs#3114)
	"/ui/shop-details-notice":         true, // "Add your shop's details" reminder, every 300 s (ut-docs#7720)
	"/ui/notice-read-banner":          true, // "Read the notice" reminder between prompts, every 300 s (ut-docs#7716)
	"/ui/theme-sync":                  true,
	"/ui/cloud-auth-chip":             true, // refused cloud credential (ADR-0116 D6, ut-docs#3524)
	"/ui/test-shop-chip":              true, // TEST (sandbox) shop chip, every 60 s (ADR-0204, ut-docs#6739)
	"/ui/cloud-sync-chip":             true, // last cloud sync chip, every 30 s (ut-docs#6977)
	"/ui/move-pending-chip":           true, // status-bar chip, every 60 s (ut-docs#5287)
	"/ui/report-archive-chip":         true, // refused report upload (ADR-0147, ut-docs#574)
	"/ui/disk-space-chip":             true, // low-disk chip, every 60 s (ut-docs#3121)
	"/ui/item-gallery/slide":          true, // a gallery slide polling while its picture downloads, every 4 s (ut-docs#7101)
	"/ui/backup-copy-chip":            true, // copy-a-backup-off reminder, every 10 min (ut-docs#5071)
	"/ui/replaced-banner":             true, // this till was replaced as main till (ut-docs#5058)
	"/ui/payment-attention-line":      true, // card payments wait for a manager, every 60 s (ut-docs#8841)
	"/ui/move-approval-notice":        true, // a move into another shop waits for approval, every 30 s (ut-docs#5127)
	"/ui/shop-currency-chip":          true, // shop currency differs, every 60 s (ut-docs#4539)
	"/ui/backup-cloud-restore/status": true, // cloud restore progress poll (ut-docs#5066)
	"/ui/delivery/strip":              true, // delivery alert strip, every base.html page, 5 s / 30 s (ut-docs#7486)
	"/ui/online-orders/board":         true, // website orders board, 5 s / 15 s (ut-docs#1418)
	"/ui/delivery/board":              true, // delivery board fragment, 5 s / 15 s (ut-docs#7486)
	// Settings → Language download chip, every 3 s (ut-docs#4477).
	"/ui/settings/language-install": true,
	// Sale screen watchers (#2765, #2858).
	"/ui/buttons/version":         true,
	"/ui/open-orders-badge/watch": true,
	// Operator pages that refresh themselves.
	"/ui/tables/state":                true,
	"/ui/tills/pending-pairings":      true,
	"/ui/tills/reader-requests":       true, // card reader requests, every 3 s (ut-docs#6538)
	"/ui/pay/tap/remote":              true, // phone card reader progress, every 1 s while a tap runs (ut-docs#6538)
	"/ui/settings/window-mode-status": true,
	"/ui/settings/lan-access":         true, // Android main-till switch: polls every 3 s while the server restarts (ADR-0228, ut-docs#7327)
	"/api/sync/pair-status":           true,
	// Renew panel's QR re-check, every 20 s for ≤10 min (ut-docs#4286): an
	// open QR must not keep an untouched till signed in.
	"/api/subscription/panel/poll": true,
}

func backgroundPoll(path string) bool { return backgroundPollPaths[path] }

// IsBackgroundRequest reports whether r is a timer-driven poll or stream that
// must not count as operator input. It is the one classifier behind the
// session touch above and the bug report action trail (ut-docs#7792).
func IsBackgroundRequest(r *http.Request) bool {
	p := r.URL.Path
	return backgroundPoll(p) || pluginJobPoll(r) || cardReaderRefreshPoll(r) || tillsSectionPoll(r) || displayBoardPoll(p) || sseStream(p)
}

// pluginJobPoll reports whether r is a plugin job's poll (ADR-0121 §8,
// ut-docs#3908): a GET/HEAD of a plugin page route carrying _job, sent by
// core's poll component about every second. Its path is the plugin's own
// route, so it is matched per request rather than listed above. The sell
// screen's catalog.identify overlay polls its job the same way on core's
// own seam route (ut-docs#3873).
func pluginJobPoll(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if q := r.URL.Query(); !q.Has("_job") && !q.Has("_refresh") { // _refresh: a view document's own timer (G2)
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/plugin/") || r.URL.Path == identifyJobPollPath
}

// cardReaderRefreshPoll reports whether r is the open "Which reader?" picker
// refreshing reader states on its 10 s timer (ut-docs#6566, card-reader-picker.js
// sends poll=1). Like every other poller it must not extend the session: an
// untouched till with the picker left open would otherwise never idle-lock.
// The cashier's own opening of the picker (no poll=1) still counts as input.
func cardReaderRefreshPoll(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	return r.URL.Path == "/api/pos/card-readers" && r.URL.Query().Get("poll") == "1"
}

// tillsSectionPoll reports whether r is the main till's 10 s refresh of the
// Other tills or Old entries section in Settings > Tills & devices
// (ut-docs#7304, tills-tree.js sends poll=1). Like every other poller it must
// not extend the session. Only those two sections are polled; a person opening
// them (no poll=1) still counts as input.
func tillsSectionPoll(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	if r.URL.Path != "/ui/tills/section/others" && r.URL.Path != "/ui/tills/section/old" {
		return false
	}
	return r.URL.Query().Get("poll") == "1"
}

// identifyJobPollPath is the catalog.identify seam's job poll route
// (internal/pages/plugin_identify.go).
const identifyJobPollPath = "/api/pos/identify/plugin"

// Display boards (ut-docs#2935): screens meant to be watched rather than
// touched — the order-status board (/orders) and the per-station kitchen
// display (/kitchen-display/{id}). Their pollers never extend a session,
// like every other poller. When the session goes idle on a board it is
// narrowed to board-only rather than revoked (Service.ResolveFor): the board
// keeps updating and its one-tap actions keep working mid-service, while
// anything else — Settings, a refund, the sale screen — revokes it and shows
// the PIN pad. docs: architecture/pos-auth.md (ut-docs).

// displayBoardPage reports whether path is a board page itself.
func displayBoardPage(path string) bool {
	if path == "/orders" {
		return true
	}
	return singleSegment(path, "/kitchen-display/")
}

// displayBoardPoll marks the boards' own timer-driven fragments.
func displayBoardPoll(path string) bool {
	return path == "/ui/orders" || singleSegment(path, "/ui/kitchen-display/")
}

// singleSegment reports whether path is prefix plus one non-empty segment.
func singleSegment(path, prefix string) bool {
	id, ok := strings.CutPrefix(path, prefix)
	return ok && id != "" && !strings.Contains(id, "/")
}

// displayBoardRequest reports whether a request may be served to a session
// narrowed to the boards: the pages, their fragments and live stream; and,
// only when sent from a board page, its one-tap actions (advance an order,
// resend a kitchen ticket) and the shell's own requests (shellGetPaths,
// shellPostPaths).
func displayBoardRequest(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		if displayBoardPage(p) || displayBoardPoll(p) || p == "/api/orders/stream" {
			return true
		}
		return shellGetPaths[p] && displayBoardPage(refererPath(r))
	case http.MethodPost:
		if p == "/api/print/kitchen" || shellPostPaths[p] || orderStatusPost(p) || deliveryBoardPost(p) {
			return displayBoardPage(refererPath(r))
		}
	}
	return false
}

// shellGetPaths / shellPostPaths are the requests base.html and nav.html
// make on their own on every page — the status chips at load and on a
// timer, the reload-reason beacon after a full reload, and the real-input
// heartbeat. Only these (never another page's pollers) are admitted for a
// board-only session, so reloading an idle kitchen display keeps it
// running (ut-docs#2935 review). TestShellRequestsAreBoardScoped scans the
// two templates and fails on a shell request missing here. The Power panel
// (GET /ui/power-panel, POST /api/power/*) is deliberately absent: it is a
// person's tap, not the shell's own traffic, so on an idle board it revokes
// the narrowed session and the PIN pad asks for sign-in first
// (TestPowerPanelIsNotBoardScoped, ut-docs#8118 review).
var shellGetPaths = map[string]bool{
	"/ui/main-till-status":     true,
	"/ui/net-status":           true,
	"/ui/subscription-chip":    true, // ut-docs#2569
	"/ui/catalog-sync-chip":    true, // ut-docs#7452
	"/ui/sync-chip":            true,
	"/ui/fiscal-chip":          true,
	"/ui/diagnostics-chip":     true,
	"/ui/pairing-notice":       true,
	"/ui/join-notice":          true, // ut-docs#2721
	"/ui/shop-name-notice":     true, // "Name your shop" banner, every 60 s (ut-docs#3114)
	"/ui/shop-details-notice":  true, // ut-docs#7720
	"/ui/night-update-notice":  true, // ut-docs#9054
	"/ui/notice-read-banner":   true, // ut-docs#7716
	"/ui/theme-sync":           true,
	"/ui/session-chip":         true,
	"/ui/bugreport-chip":       true,
	"/notices/bell":            true, // ADR-0176, ut-docs#5366
	"/notices/strip":           true,
	"/notices/toast":           true,
	"/notifications/bell":      true, // ADR-0193, ut-docs#6385
	"/notifications/strip":     true,
	"/notifications/toast":     true,
	"/ui/cloud-auth-chip":      true,
	"/ui/test-shop-chip":       true,
	"/ui/cloud-sync-chip":      true,
	"/ui/move-pending-chip":    true,
	"/ui/report-archive-chip":  true,
	"/ui/disk-space-chip":      true,
	"/ui/backup-copy-chip":     true, // ut-docs#5071
	"/ui/replaced-banner":      true, // ut-docs#5058
	"/ui/move-approval-notice": true, // ut-docs#5127
	"/ui/shop-currency-chip":   true, // ut-docs#4539
	"/ui/delivery/strip":       true, // delivery alert strip (ut-docs#7486)

	"/ui/payment-attention-line": true, // ut-docs#8841
}

var shellPostPaths = map[string]bool{
	"/api/window/input-heartbeat": true,
	"/api/diag/reload-reason":     true,
}

// deliveryBoardPost matches the kitchen display's delivery row taps
// (ut-docs#7486, #6988 review B1): POST /ui/delivery/orders/{id}/actions
// (Preparing, Ready) and POST /ui/delivery/orders/{id}/reprint.
func deliveryBoardPost(path string) bool {
	rest, ok := strings.CutPrefix(path, "/ui/delivery/orders/")
	if !ok {
		return false
	}
	for _, suffix := range []string{"/actions", "/reprint"} {
		if id, ok := strings.CutSuffix(rest, suffix); ok && id != "" && !strings.Contains(id, "/") {
			return true
		}
	}
	return false
}

// orderStatusPost matches POST /api/orders/{receipt_no}/status.
func orderStatusPost(path string) bool {
	rest, ok := strings.CutPrefix(path, "/api/orders/")
	if !ok {
		return false
	}
	receipt, ok := strings.CutSuffix(rest, "/status")
	return ok && receipt != "" && !strings.Contains(receipt, "/")
}

// refererPath is the path of the page a request came from: Referer, or
// htmx's HX-Current-URL when a referrer policy strips it. Both are
// browser-supplied; that is enough here, because a board-only session can
// only ever be narrowed further, never widened.
func refererPath(r *http.Request) string {
	for _, h := range []string{"Referer", "HX-Current-URL"} {
		if v := r.Header.Get(h); v != "" {
			if u, err := url.Parse(v); err == nil {
				return u.Path
			}
		}
	}
	return ""
}

// exemptRequest is exempt() for routes whose exemption depends on the
// method, not just the path.
//
// POST /csp-report (ut-docs#2913): browsers send Content-Security-Policy
// violation reports from every page the report-only policy covers — the
// login and setup pages included, where no session exists yet. The
// handler only counts sanitised, size-capped reports in a bounded
// in-memory set and is registered only when UT_CSP_REPORT_ONLY is on —
// and the exemption follows the flag too (svc.EnableCSPReportSink), so a
// till with the flag off answers this path like any other. The GET inventory of what was collected is NOT exempt: it stays behind the
// session like any other till data.
func exemptRequest(r *http.Request, svc *Service) bool {
	return svc != nil && svc.cspReportSink.Load() &&
		r.Method == http.MethodPost && r.URL.Path == "/csp-report"
}

// tenderPath is the cashier's payment request. It stays open while the
// customer pays on the card machine, up to minutes; the session that sent it
// does not idle-lock until its handler returns (Service.beginTender).
const tenderPath = "/api/pos/tender"

// Middleware gates every route behind a live session. An htmx-driven request
// (HX-Request: true) always gets HX-Redirect to /login — a real browser
// navigation — regardless of path, /api/* included: htmx discards a JSON
// error body on a non-2xx response and fires htmx:responseError instead, so
// a bare JSON 401 under /api/* left hold/resume/scan/tender rendering the
// generic "something went wrong" banner on top of a still-fully-rendered
// sale screen with no indication the operator needed to sign back in
// (ut-docs#2144). Only a NON-htmx caller under /api/* (mobile/sync clients)
// gets the 401 JSON contract; a plain browser page load gets the ordinary
// 303 redirect. The operator lands in the context.
func Middleware(next http.Handler, svc *Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if exempt(r.URL.Path) || exemptRequest(r, svc) {
			// ut-docs#5338: no session means no trust, so bound the body here,
			// in the one place that decides "no session needed".
			if !limitExemptBody(w, r) {
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(CookieName); err == nil {
			touch := !IsBackgroundRequest(r)
			if u, ok := svc.ResolveFor(r.Context(), c.Value, touch, displayBoardRequest(r)); ok {
				// ut-docs#3935: a request-scoped permission snapshot, so
				// the ~10 Can checks a page render makes read the
				// sync_admin_version generation once, not ten times.
				ctx := data.WithPermissionSnapshot(context.WithValue(r.Context(), ctxKey{}, u))
				ctx = WithSessionKey(ctx, c.Value)
				if r.Method == http.MethodPost && r.URL.Path == tenderPath {
					defer svc.beginTender(c.Value)(ctx)
				}
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}
		}
		// ut-docs#2144: this must NOT catch an htmx-driven /api/* request --
		// htmx discards a JSON error body on a non-2xx response (fires
		// htmx:responseError instead), so hold/resume/scan/tender (all
		// hx-post under /api/pos/*) rendered the generic "something went
		// wrong" banner with no indication the session had expired. Only a
		// non-htmx caller (mobile/sync clients) gets this JSON contract; an
		// htmx caller falls through to the same HX-Redirect logic below that
		// every other route already gets.
		if strings.HasPrefix(r.URL.Path, "/api/") && r.Header.Get("HX-Request") != "true" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": nil, "error": map[string]string{"code": "unauthorized", "message": "sign in required"},
			})
			return
		}
		// ut-docs#1259: an anonymous "/" gets sent to /login by default below
		// — but on a self-order-mode till, "/" is where every kiosk launcher
		// actually opens (not /self-order, despite index_page.go's older
		// comment claiming otherwise), so that default would strand a real
		// customer, or a rebooted kiosk device, on the staff PIN keypad.
		// SetAnonymousRootRedirect (installed by pages.Init) answers "" for
		// the ordinary case, leaving dest untouched.
		dest := "/login"
		if r.URL.Path == "/" {
			if alt := svc.anonymousRootDest(r.Context()); alt != "" {
				dest = alt
			}
		}
		// HTMX fragment loads (nav chips, basket polls…) must NOT get a 302:
		// htmx follows it transparently and swaps the ENTIRE login page into
		// the fragment's slot — the PIN pad rendered inside the header bar.
		// HX-Redirect makes htmx do a real browser navigation to dest.
		if r.Header.Get("HX-Request") == "true" {
			// ut-docs#2788: HX-Redirect is a whole-page navigation -- a
			// background poll hitting an expired session is one way a till
			// "refreshes" to the login screen unprompted. Path only (never
			// the query), %q so a crafted path can't forge a log line.
			logging.L().Infof("auth: htmx request %q without a session -> HX-Redirect %q", r.URL.Path, dest)
			w.Header().Set("HX-Redirect", dest)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, dest, http.StatusSeeOther)
	})
}

// FromContext returns the operator attached by the middleware.
func FromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKey{}).(User)
	return u, ok
}

// SessionKey identifies the signed-in session without being its token: a
// one-way hash of the session cookie (ut-docs#2838 binds an AI-agent
// proposal to the session that asked for it). "" when there is none.
func SessionKey(ctx context.Context) string {
	k, _ := ctx.Value(sessionKeyCtx{}).(string)
	return k
}

// WithSessionKey returns ctx carrying the session key of token: what the
// middleware stamps, and the seam tests use, like WithUser.
func WithSessionKey(ctx context.Context, token string) context.Context {
	return context.WithValue(ctx, sessionKeyCtx{}, sessionKeyOf(token))
}

func sessionKeyOf(token string) string {
	sum := sha256.Sum256([]byte("ut-session-key:" + token))
	return hex.EncodeToString(sum[:16])
}

// UserID returns the session operator's id, or "system" when auth is
// disabled (UT_AUTH=off keeps till-initiated writes attributable).
func UserID(r *http.Request) string {
	if u, ok := FromContext(r.Context()); ok {
		return u.ID
	}
	return "system"
}

// WithUser returns a request carrying the given operator — test helper and
// seam for non-middleware entry points.
func WithUser(r *http.Request, u User) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ctxKey{}, u))
}

// sseStream reports the long-lived session-authed EventSource routes. They
// are excluded from the session touch so an open stream never keeps an idle
// session alive (ADR-0079, ut-docs#2743).
func sseStream(p string) bool {
	return p == "/api/orders/stream" || p == "/api/pairings/stream"
}
