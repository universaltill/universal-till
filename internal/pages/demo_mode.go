package pages

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/universaltill/universal-till/internal/httpx"
)

// Public "try the till" demo mode (ADR-0113 §1.3–§1.5, §1.8; ut-docs#2687).
//
// newDemoMiddleware is installed by Init ONLY when cfg.Demo is on, as the
// outermost handler inside recoverMiddleware. Every request, in order:
//
//  1. must carry X-UT-Demo-Token equal to cfg.DemoToken (constant-time;
//     an empty configured token never matches) — only the demo broker,
//     which adds the header and strips any a visitor sends, can talk to a
//     demo till, so a till tricked into dialling another till's loopback
//     port gets 403;
//  2. must resolve (mux.Handler) to a pattern on demoAllowedRoutes and not
//     on demoDeniedRoutes — all methods, GET included; an unmatched path
//     (pattern "") or a new, unclassified route is refused (fail closed),
//     and the catch-all "/" only serves the root path (demoRouteAllowed);
//  3. has its body read through http.MaxBytesReader, capped at 64 KiB, and
//     buffered (then handed to the handler unchanged);
//  4. if multipart, must carry no part with a non-empty filename — uploads
//     cannot be told apart by route (category images ride on the ordinary
//     category form), so this is the upload block.
//
// A refusal answers 403 (413 for an oversized body) with the localised
// "demo.not_available" message: a JSON error envelope for /api/, a
// text/html fragment for htmx requests (app.js force-swaps a non-empty
// text/html error fragment into the request's target, the way admin
// handlers show a specific failure), plain text otherwise.

// demoTokenHeader carries the per-till secret the broker adds (ADR-0113 §1.3).
const demoTokenHeader = "X-UT-Demo-Token"

// demoMaxBodyBytes is the per-request body cap (ADR-0113 §1.8).
const demoMaxBodyBytes = 64 << 10

func newDemoMiddleware(next http.Handler, mux *http.ServeMux, token string) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ConstantTimeCompare answers 0 for unequal lengths; the empty-want
		// check keeps an unset token from matching an empty header.
		if len(want) == 0 || subtle.ConstantTimeCompare([]byte(r.Header.Get(demoTokenHeader)), want) != 1 {
			writeDemoRefusal(w, r, http.StatusForbidden)
			return
		}

		if !demoRouteAllowed(mux, r) {
			writeDemoRefusal(w, r, http.StatusForbidden)
			return
		}

		if r.Body != nil && r.Body != http.NoBody {
			buf, err := io.ReadAll(http.MaxBytesReader(w, r.Body, demoMaxBodyBytes))
			_ = r.Body.Close()
			if err != nil {
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					writeDemoRefusal(w, r, http.StatusRequestEntityTooLarge)
				} else {
					writeDemoRefusal(w, r, http.StatusBadRequest)
				}
				return
			}
			if hasMultipartFile(r.Header.Get("Content-Type"), buf) {
				writeDemoRefusal(w, r, http.StatusForbidden)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(buf))
			r.ContentLength = int64(len(buf))
		}

		next.ServeHTTP(w, r)
	})
}

// demoRouteAllowed reports whether r resolves to an allowed, not-denied
// pattern. The catch-all index pattern "/" is special: ServeMux resolves
// every otherwise-unmatched request to it — unknown paths, a wrong-method
// hit on a denied pattern, and plugin-owned pages the index handler
// dispatches via findPageEntry (plugin_page.go) — so "/" is allowed only
// for the root path itself (the sale screen). /help has its own pattern,
// so the index handler's /help branch is never needed here.
func demoRouteAllowed(mux *http.ServeMux, r *http.Request) bool {
	_, pattern := mux.Handler(r)
	if pattern == "" || !demoAllowedRoutes[pattern] || demoDeniedRoutes[pattern] {
		return false
	}
	if pattern == "/" && r.URL.Path != "/" {
		return false
	}
	return true
}

// hasMultipartFile reports whether body, sent with Content-Type ct, is a
// multipart message with any part carrying a non-empty filename — the same
// test mime/multipart's ReadForm uses to decide "file, not value". A
// multipart Content-Type that doesn't parse, or a body that doesn't, counts
// as a file (fail closed); a non-multipart body never does.
func hasMultipartFile(ct string, body []byte) bool {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ct)), "multipart/") {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil || !strings.HasPrefix(mediaType, "multipart/") || params["boundary"] == "" {
		return true
	}
	mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			return true
		}
		if part.FileName() != "" {
			return true
		}
	}
}

// writeDemoRefusal answers a request the demo does not serve, localised.
func writeDemoRefusal(w http.ResponseWriter, r *http.Request, status int) {
	msg := httpx.T(httpx.RequestLocale(r), "demo.not_available")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case r.Header.Get("HX-Request") != "":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `<p class="muted" role="alert" data-demo-refusal>`+html.EscapeString(msg)+`</p>`)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data":  nil,
			"error": map[string]string{"code": "demo_not_available", "message": msg},
		})
	default:
		http.Error(w, msg, status)
	}
}

// demoDeniedRoutes are refused in the demo whatever the allow-list says
// (ADR-0113 §1.5). Exact mux patterns, grouped by why.
var demoDeniedRoutes = map[string]bool{
	"POST /api/catalog/allergens": true, // ut-docs#8365: writes an allergen declaration
	// A visitor must not change the shared demo menu.
	"POST /api/settings/menu/tile-hide":      true,
	"POST /api/settings/recent-changes/undo": true, // ADR-0254: writes settings, so never in the shared demo
	"POST /api/settings/menu/tile-show":      true,
	// Starting the cloud records terms acceptance and emails a link: a demo till
	// never connects (the Menu's cloud tile is hidden there too).
	"GET /cloud":                  true,
	"POST /api/enrol/claim-email": true,
	// ut-docs#7101: the picture viewer's cache refill talks to the cloud
	// asset host; a demo till never reports or syncs.
	"POST /ui/item-gallery/fetch": true,
	// ut-docs#7720 (ADR-0238): the shop's contact details (a name, phone,
	// email, address) are personal data a visitor must not type into a public
	// demo till, whose card would also tell them "we keep these in our cloud"
	// although a demo till never reports. The reminder is never shown in the
	// demo (shopDetailsReminderDue), so its dismissal is not needed either.
	"POST /api/settings/shop-details": true,
	// ut-docs#7941: the staff roster holds people's names, which a visitor
	// must not type into a public demo till. The page and its writes are
	// refused; the sale screen's "who did it?" picker then simply has no
	// names to show.
	"GET /settings/staff":              true,
	"POST /settings/staff":             true,
	"POST /settings/staff/ask":         true,
	"POST /settings/staff/{id}/active": true,
	"POST /settings/staff/{id}/rename": true,
	// ut-docs#7716: the notice-read screen. A public demo till never reports
	// and never asks; its tick and receipt would store a visitor's choice.
	"GET /notice-read":              true,
	"POST /api/notice-read/confirm": true,
	"POST /api/notice-read/later":   true,
	"POST /api/notice-read/sharing": true,
	// ADR-0289: the terms change notice never appears in the demo.
	"GET /terms-notice":                                true,
	"GET /terms-sign":                                  true,
	"POST /api/terms-notice/read":                      true,
	"POST /api/terms-sign":                             true,
	"POST /api/terms-sign/may-not-decide":              true,
	"POST /api/terms-sign/without-cloud":               true,
	"POST /api/terms-notice/later":                     true,
	"POST /api/settings/shop-details/locate":           true, // ut-docs#7722: a position would leave a demo till
	"POST /ui/customers/address-lookup":                true, // a customer's postcode would leave a demo till
	"POST /api/settings/shop-details/lookup":           true, // a postcode would leave a demo till
	"POST /api/settings/shop-details/dismiss-reminder": true,
	"POST /api/settings/night-update/dismiss":          true, // ut-docs#9054
	// ut-docs#2758: a staff sign-out policy switch, not part of the try-it demo.
	"POST /api/settings/user-change-nudge": true,
	// ut-docs#7452: clears the till-local catalogue-conflict tally; a demo till
	// never uploads, so there is nothing to dismiss.
	"POST /api/catalog-sync-chip/dismiss": true,
	// ut-docs#7247: creates a payee users row (identity write, audited): a public
	// demo visitor never mints users.
	"POST /api/reports/tips-payees": true,
	// ut-docs#7318 (#7306): correcting or removing a payee is the same identity
	// write (audited users row edit/delete); a demo visitor never does it.
	"POST /api/reports/tips-payees/{id}/name":   true,
	"POST /api/reports/tips-payees/{id}/remove": true,
	// ut-docs#6955: network access of the host machine, not a demo concern.
	"GET /ui/settings/lan-access":      true,
	"POST /api/settings/notifications": true, // ADR-0193: the notification centre's dark switch is a settings write
	"POST /api/settings/lan-access":    true,
	// ut-docs#2630 offboarding: asks the cloud about the shop's credential;
	// a demo till has no cloud shop.
	"POST /api/cloud/heal/check-again": true,
	// ADR-0228 (ut-docs#7327): the Android switch's one-time notice, same.
	"POST /api/settings/lan-access/notice-dismiss": true,
	// ADR-0228 Decision 4: the keep-awake card and its battery-settings action.
	"GET /ui/settings/lan-access/keep-awake":         true,
	"POST /api/settings/lan-access/battery-settings": true,
	// Translate mode (ut-docs#4370, ADR-0160 §7): a manager tool that links
	// every string into Weblate and writes shop overrides. A public demo
	// visitor gets neither the mode nor its panel (translateModeAllowed
	// also refuses on a demo till, so a hand-set cookie does nothing).
	"POST /api/translate-mode":          true,
	"GET /ui/translate-mode/panel":      true,
	"POST /api/translate-mode/override": true,
	// Report-only CSP sink and inventory (ut-docs#2913): a dev/test
	// inventory aid, only registered with UT_CSP_REPORT_ONLY on — nothing a
	// demo visitor needs.
	"POST /csp-report": true,
	// Delivery-platform orders and availability (ut-docs#6988): a demo till
	// has no platform connection; deny, GET included.
	"GET /api/delivery/orders":  true,
	"GET /api/delivery/summary": true,
	"GET /ui/delivery/board":    true,
	// Website orders (ut-docs#1418): a demo till has no website.
	"GET /ui/online-orders/board":                true,
	"POST /ui/online-orders/{id}/accept":         true,
	"POST /ui/online-orders/{id}/refuse":         true,
	"POST /ui/online-orders/{id}/ready":          true,
	"POST /ui/online-orders/service":             true,
	"POST /ui/online-orders/enabled":             true,
	"GET /ui/online-orders/items":                true,
	"POST /ui/online-orders/items/{id}/sold-out": true,
	"POST /ui/delivery/orders/{id}/actions":      true,
	"POST /ui/channel-orders/alert":              true,
	"POST /ui/delivery/sound":                    true,
	"POST /api/delivery/orders/{id}/actions":     true,
	"POST /api/delivery/orders/{id}/reprint":     true,
	"POST /ui/delivery/orders/{id}/reprint":      true,
	"GET /api/delivery/service":                  true,
	"POST /api/delivery/service":                 true,
	"GET /api/delivery/availability":             true,
	"POST /api/delivery/availability":            true,
	// Card readers (ut-docs#6566): the manager's per-till reader list holds
	// device ids of a real payment provider; a demo till has no readers to
	// manage and a public visitor must not add one.
	"GET /settings/card-readers":              true,
	"POST /settings/card-readers":             true,
	"POST /settings/card-readers/{id}":        true,
	"POST /settings/card-readers/{id}/remove": true,
	// ADR-0260: Find readers asks a real card provider (and pulls a token): never in the shared demo.
	"POST /settings/card-readers/find":  true,
	"POST /settings/card-readers/found": true,
	// Granting a plugin its connection to the card payment service, and the
	// list redraw after a pairing added a reader: no demo shop pairs a machine.
	"POST /settings/card-readers/allow-connect": true,
	"POST /settings/card-readers/refresh":       true,
	"POST /api/pos/card-readers/{id}/clear":     true, // stops a reader action: no demo reader exists
	"GET /csp-report":                           true,
	// Tap to Pay settings (ut-docs#6458): Apple's terms, the permission grant
	// and the education sheet act on a real device and a real payment plugin.
	"GET /settings/tap-to-pay":            true,
	"GET /settings/tap-to-pay/status":     true,
	"POST /settings/tap-to-pay/setup":     true,
	"POST /settings/tap-to-pay/grant":     true,
	"POST /settings/tap-to-pay/education": true,
	// ADR-0266 E266-1: picking which installed tap entry this till uses
	// writes a setting for a real payment plugin; a demo till has none.
	"POST /settings/tap-to-pay/choose": true,
	// Tap to Pay (ut-docs#6455): settling a card payment against a real
	// payment provider; a demo till has no provider and takes no card.
	"POST /pay/tap/check":           true,
	"GET /ui/pay/tap/resolve":       true,
	"POST /manager/pay/tap/resolve": true,
	// ut-docs#6795: list and settle tap attempts left open; a demo till has none.
	"GET /api/pay/attempts/attention":          true,
	"POST /api/pay/attempts/attention/resolve": true,
	// ut-docs#6653: payment legs needing attention (Retry, Resolve); a demo till
	// takes no card. The lazy-loaded GET list stays allowed: it is read-only and
	// empty on a demo till, and a refusal would show an orphan line in Settings.
	"POST /api/pay/legs/retry":              true,
	"POST /api/pay/legs/resolve":            true,
	"POST /api/pay/legs/check":              true,
	"POST /api/fiscal/sign-journal/handled": true, // ut-docs#7021
	// ut-docs#6538: a phone card reader's progress and cancel; a demo till has no readers.
	"GET /ui/pay/tap/remote":      true,
	"POST /pay/tap/remote/cancel": true,
	// ADR-0235: the on-reader app has no demo; its cancel / open-settings routes are refused there.
	"POST /pay/tap/cancel":           true,
	"POST /pay/card/cancel":          true, // a demo till takes no card
	"GET /api/pay/card/progress":     true, // a demo till takes no card
	"GET /reader/open/{name}":        true,
	"POST /api/reader/open-settings": true,
	// Online orders (ADR-0169 §9, ut-docs#4768): a demo till has no sales
	// channel; the pages are shop data a public visitor has no use for.
	// Slice D (accept/pick/pack/ship/cancel): also writes to a cloud sales channel.
	"GET /channel-orders":                                   true,
	"GET /channel-orders/{id}":                              true,
	"POST /channel-orders/{id}/actions":                     true,
	"POST /channel-orders/{id}/actions/{action_id}/dismiss": true,
	"POST /channel-orders/blocked/dismiss":                  true,
	// Notices from Universal Till and partners (ADR-0176, ut-docs#5366): a
	// demo till is not registered with the cloud and has nothing to receive;
	// the switch and every route stay out of a public demo.
	"GET /notices":               true,
	"GET /notices/bell":          true,
	"GET /notices/strip":         true,
	"GET /notices/toast":         true,
	"GET /notices/{id}/row":      true,
	"POST /notices/{id}/read":    true,
	"POST /notices/{id}/dismiss": true,
	"POST /notices/{id}/ack":     true,
	"POST /api/settings/notices": true,
	// ADR-0193 (ut-docs#6385): the notification centre (page, polls, row
	// actions); the dark switch itself is a write and stays refused in demo.
	"GET /notifications":               true,
	"GET /notifications/bell":          true,
	"GET /notifications/strip":         true,
	"GET /notifications/toast":         true,
	"GET /notifications/{id}/row":      true,
	"GET /notifications/{id}/detail":   true,
	"POST /notifications/{id}/read":    true,
	"POST /notifications/{id}/dismiss": true,
	"POST /notifications/{id}/undo":    true,
	"POST /notifications/{id}/ack":     true,
	"POST /notifications/read-all":     true,
	// Plugins: install, update, side-load, rollback, enable/disable, trust and
	// permission grants, the plugin store, plugin-owned
	// pages/settings/actions (plugin settings can take endpoints) and the
	// marketplace v1 protocol stub (ADR-0113 §1.5).
	"/api/plugins/permissions/grant":                  true,
	"/api/plugins/permissions/revoke":                 true,
	"/api/plugins/trust":                              true,
	"/plugin/":                                        true,
	"/plugins":                                        true,
	"/plugins/store":                                  true,
	"/v1/install/bundles/export":                      true,
	"/v1/install/bundles/import":                      true,
	"/v1/install/intents":                             true,
	"/v1/install/status":                              true,
	"/v1/telemetry/plugins":                           true,
	"GET /api/import/photos/failed.csv":               true, // ut-docs#6527: the caller's own last failed-rows report
	"GET /api/plugins/check-updates":                  true,
	"GET /api/plugins/{id}/export":                    true,
	"GET /api/plugins/{id}/versions":                  true,
	"GET /plugins/{id}/settings":                      true,
	"GET /plugins/{section}/{listing_id}":             true, // the store's listing pages (ut-docs#4180)
	"POST /api/plugins/entries/{plugin}/{key}/action": true,
	"POST /api/plugins/import-from-file":              true,
	"POST /api/plugins/install-from-marketplace":      true,
	"POST /api/plugins/store/delete-download":         true,
	"POST /api/plugins/store/download":                true,
	"POST /api/plugins/store/install":                 true,
	"GET /api/plugins/{id}/data/status":               true, // ut-docs#3157: removed-data info; a demo till has none
	"POST /api/plugins/{id}/data/delete":              true, // ut-docs#3157: hard delete of removed plugin data
	"POST /api/plugins/{id}/disable":                  true,
	"POST /api/plugins/{id}/enable":                   true,
	"POST /api/plugins/{id}/rollback":                 true,
	"POST /api/plugins/{id}/settings":                 true,
	"POST /api/plugins/{id}/secret-code/redeem":       true, // ADR-0213: a demo till has no cloud key delivery
	"GET /api/plugins/{id}/secret-code/status":        true,
	"POST /api/plugins/{id}/settings/{key}/options":   true,
	"POST /api/plugins/{id}/uninstall":                true,
	"POST /api/plugins/{id}/update":                   true,

	// Test connection makes the plugin run and reach out (ut-docs#5961).
	"POST /api/plugins/{id}/settings/tests/{test}/run": true,
	"POST /plugins/restored-secrets/dismiss":           true, // writes the restore-scan marker; a demo till never restores
	"POST /plugins/change-notices/dismiss":             true, // a demo till has no cloud-applied or manifest-notified plugin settings
	// Shop type: saving it re-lays-out the menu and seeds apply-once defaults
	// from the shop-type template (ADR-0190) — a persistent shop change a
	// demo till never makes, so always denied (ADR-0113 §1.5).
	"POST /api/settings/shop-type":                true,
	"POST /api/settings/shop-type/undo":           true, // S7: nothing to undo on a demo till
	"POST /api/settings/shop-type/dismiss-banner": true,
	"POST /api/settings/shop-type/offer/not-now":  true, // S8: a demo till is never offered a template
	"POST /api/settings/shop-type/offer/never":    true,
	// Catalogue/data/voucher import and saving exports to the filesystem
	// (ADR-0113 §1.5: file ingest).
	"GET /import":                                         true,
	"GET /ui/join-sync":                                   true,
	"POST /api/catalog/export-save":                       true,
	"POST /api/data/export":                               true,
	"POST /api/data/import":                               true,
	"POST /api/import":                                    true,
	"POST /api/import/sample-data":                        true,
	"POST /api/import/from-system":                        true, // ut-docs#4431: pulls a catalogue from another system
	"POST /api/import/from-file":                          true, // ut-docs#4526: commits a file through an importer plugin
	"POST /api/customers/quick-add":                       true, // ut-docs#8120: adds a customer at the sale screen
	"POST /ui/customers/quick-add-setting":                true, // ut-docs#8120: the cashier-add switch
	"POST /api/basket/customer":                           true, // ut-docs#8120: attaches a customer to the basket
	"DELETE /api/basket/customer":                         true, // ut-docs#8120: detaches it
	"POST /api/customers/recent":                          true, // owner 2026-12-16: records a pick for the customer field
	"POST /ui/customers":                                  true, // ut-docs#8120: adds a customer; the demo's customers are shared sample data
	"POST /ui/customers/{id}":                             true, // ut-docs#8120: edits a customer
	"POST /ui/settings/staff-language-download":           true, // downloads a language pack from the internet
	"POST /ui/customers/{id}/visit-notes":                 true, // slice 3: free text about a customer's visit
	"POST /ui/customer-card/{id}/notes":                   true, // owner 2026-12-16: adds a note from the customer card
	"POST /ui/customers/{id}/visit-notes/{noteID}/delete": true,
	"POST /ui/customers/{id}/visit-notes/{noteID}":        true, // owner 2026-12-12: edits a note
	"POST /ui/customers/{id}/addresses":                   true, // owner 2026-12-12: adds a customer address (the old one moves to history)
	"POST /ui/customers/{id}/addresses/{aid}":             true, // fixes an address in place
	"POST /ui/customers/{id}/addresses/{aid}/delete":      true, // moves an address to history
	"POST /api/import/photos":                             true, // ut-docs#6527: reads local files / downloads URLs, writes item photos
	"POST /api/vouchers/import":                           true,
	"POST /vouchers/{id}/adjust":                          true, // ut-docs#4253: manager balance correction
	// Backups: create, save-copy, download (a flagged demo database never
	// leaves the demo), restore, and restart.
	"GET /api/backup/download/{name}":   true,
	"POST /api/backup/copied/{name}":    true,
	"POST /api/backup/delete":           true,
	"POST /api/backup/now":              true,
	"POST /api/backup/restart-now":      true,
	"POST /api/backup/restore":          true,
	"POST /api/backup/retention":        true,
	"POST /api/backup/save-copy/{name}": true,
	"POST /api/backup/upload":           true,
	// ut-docs#5066: the cloud copy and cloud restore are never for a demo
	// database: the actions and the restore page are denied.
	"POST /api/offsite/now":            true,
	"POST /api/offsite/recover/start":  true,
	"POST /api/offsite/recover/cancel": true,
	"GET /backups/cloud-restore":       true,
	"GET /backups/cloud-key":           true,
	"POST /api/offsite/link/start":     true,
	"POST /api/offsite/recover/key":    true,
	"POST /api/offsite/key/choice":     true,
	"POST /api/offsite/key/new":        true,
	"POST /api/offsite/key/enter":      true,
	"POST /api/offsite/key/show":       true,
	"POST /api/offsite/key/print":      true,
	// Uploads with their own endpoint (item/variant photos, receipt logo) —
	// the multipart file filter also covers them; denied outright here.
	"POST /api/catalog/item/image":    true,
	"POST /api/catalog/variant/image": true,
	"POST /api/receipt-designer/logo": true,
	// Outbound network at request time: online barcode lookup.
	"GET /api/catalog/lookup": true,
	// Background removal (ut-docs#3126): a photo sent to the shop's own
	// AI server.
	"POST /api/catalog/image/cutout": true,
	// Squaring a built-in (in-browser) cut-out (ut-docs#4137): a multipart
	// photo upload like the ones above; denied with them, so a demo's
	// Remove background shows the panel's own "isn't available" message.
	"POST /api/catalog/image/tile": true,
	// The plugin camera-identify seam (ut-docs#3873): a photo upload
	// and a plugin job; its poll has no job to find in a demo.
	"GET /api/pos/identify/plugin":  true,
	"GET /api/pos/card-readers":     true, // ut-docs#6566: the reader picker is read-only (state + choice), no payment is taken by it
	"POST /api/pos/identify/plugin": true,
	// Its pick (ut-docs#4006): stores a photo; no job to pick from in a demo.
	"POST /api/pos/identify/plugin/pick": true,
	// A sell-screen overlay view's basket suggestion (ut-docs#7206): a demo has no plugin view to pick from.
	"POST /api/pos/plugin-view/pick": true,
	// Its set_customer candidate (owner 2026-12-16): no plugin view in a demo.
	"POST /api/pos/plugin-view/customer": true,
	// Its suggestion thumbnails (ut-docs#3957): a plugin's blob store.
	"GET /api/pos/identify/plugin/thumb": true,
	// Cloud enrolment, registration, telemetry and LAN
	// sync/pairing/discovery/link (all /api/sync/*, /api/setup/*, the Tills
	// pages).
	"GET /api/enrol/devices":                       true,
	"GET /api/setup/discover-primaries":            true,
	"GET /api/setup/pair-status":                   true,
	"GET /api/sync/admin":                          true,
	"GET /api/sync/assets":                         true,
	"GET /api/sync/assets/categories":              true,
	"GET /api/sync/assets/categories/file":         true,
	"GET /api/sync/assets/file":                    true,
	"GET /api/sync/directive-key":                  true, // ut-docs#7417: creates the main till's key file on first use
	"GET /api/sync/discover-primaries":             true,
	"GET /api/sync/held-sales":                     true,
	"GET /api/sync/link":                           true,
	"GET /api/sync/orders":                         true,
	"GET /api/sync/orders/stream":                  true,
	"GET /api/sync/receipts":                       true, // ut-docs#3707
	"GET /api/sync/pair-requests":                  true,
	"GET /api/pairings/stream":                     true,
	"GET /api/sync/pair-requests/{id}":             true,
	"GET /api/sync/pair-status":                    true,
	"GET /api/sync/ping":                           true,
	"GET /api/sync/plugins":                        true,
	"GET /api/sync/cloud-links":                    true,
	"GET /api/sync/secrets-key":                    true,
	"GET /api/sync/snapshot":                       true,
	"GET /api/sync/stock":                          true,
	"GET /api/sync/notices":                        true, // ut-docs#7579
	"GET /api/sync/tables":                         true,
	"GET /api/sync/vouchers/{id}":                  true,
	"GET /sync-quarantine":                         true,
	"GET /tills":                                   true,
	"GET /ui/tills/tab/{id}":                       true, // ut-docs#7057: legacy tab route, kept one release
	"GET /ui/tills/section/{id}":                   true, // ut-docs#7173: the Tills & devices sections are manager tools
	"POST /api/sync/tills/verify-pin":              true, // ut-docs#7173: the inline manager-PIN check of a removal
	"POST /api/sync/tills/revoke-stale":            true, // ut-docs#7057: bulk remove of tills not in the account
	"GET /ui/tills/pending-pairings":               true,
	"GET /ui/tills/reader-requests":                true, // ut-docs#6538: card reader pairing is a manager tool
	"GET /ui/tills/readers":                        true,
	"GET /ui/tills/add-android-lan-access":         true, // opens this till to the network: a manager tool
	"POST /api/settings/power-pin":                 true, // a visitor must not change who may switch the till off
	"GET /ui/tills/reader-settings":                true, // ut-docs#6538 phase 2: the phone card readers switch and the till id
	"POST /ui/tills/reader-settings/phone-pairing": true,
	"POST /ui/tills/readers/{id}/rename":           true,
	"POST /ui/tills/readers/{id}/revoke":           true,
	"POST /api/enrol/check-plan":                   true, // ADR-0148: a demo till never contacts the cloud
	"POST /api/subscription/check-now":             true, // ut-docs#4285: same — a demo till never contacts the cloud
	"POST /api/cloud/sync-now":                     true, // ut-docs#6977: a demo till never contacts the cloud
	"POST /api/subscription/panel":                 true, // ut-docs#4286: refreshes from the cloud first
	"POST /api/subscription/panel/handoff":         true, // ut-docs#4286: a QR to the real plans page
	"POST /api/subscription/panel/poll":            true, // ut-docs#4286: an operator check-in
	"POST /api/enrol/claim-code":                   true,
	"POST /api/enrol/pair":                         true,
	"POST /api/enrol/reconnect":                    true, // ut-docs#5145: a demo till never contacts the cloud
	"POST /api/enrol/new-shop":                     true, // ut-docs#5145: same
	// ut-docs#5127 UT-1b: approving a move signs with the till's key and
	// moves its cloud identity; a demo visitor never gets near it.
	"GET /settings/cloud/move/{id}":             true,
	"POST /api/cloud/move/{id}":                 true,
	"POST /api/enrol/terms":                     true, // ut-docs#4792: a demo till never contacts the cloud
	"POST /api/settings/registration-stop":      true, // ADR-0200: a demo till never registers or reports
	"POST /api/settings/privacy/notice-shown":   true, // ADR-0200: a demo till never registers or reports
	"POST /api/settings/telemetry":              true,
	"POST /api/settings/cloud-staff-breakdown":  true, // ut-docs#2557
	"POST /api/setup/join":                      true,
	"POST /api/setup/language":                  true,
	"POST /api/setup/pair-start":                true,
	"POST /api/setup/cloud-pair":                true, // ut-docs#4610: pairs a till with a cloud shop
	"POST /api/setup/cloud-unpair":              true,
	"POST /api/setup/pairing-restart":           true,
	"POST /api/setup/tax-plugin":                true,
	"POST /api/setup/tax-plugin-skip":           true,
	"GET /api/setup/update-status":              true,
	"POST /api/setup/update-apply":              true,
	"POST /api/setup/update-stop":               true,
	"POST /api/setup/update-check":              true,
	"POST /api/sync/bearer/rotate":              true, // ut-docs#5198: a replica's LAN bearer rotation
	"POST /api/sync/cloud-device":               true,
	"POST /api/sync/enroll":                     true,
	"POST /api/sync/enroll/withdraw":            true,
	"POST /api/sync/enroll-token":               true,
	"POST /api/sync/held-sales/claim":           true,
	"POST /api/sync/held-sales/delete":          true,
	"POST /api/sync/held-sales/upsert":          true,
	"POST /api/sync/join":                       true,
	"POST /api/sync/no-sales":                   true, // ut-docs#3562: replica no-sale journal
	"POST /api/sync/cleared-baskets":            true, // ut-docs#4711: replica cleared-basket journal
	"POST /api/sync/shrinkage-stock":            true, // owner 2026-12-20: replica comp/waste stock journal
	"POST /api/sync/order-no":                   true, // ADR-0259: replica asks the main till for an order number
	"POST /api/sync/item-photo":                 true, // owner 2026-12-13: replica item photo push
	"POST /api/sync/plugin-records":             true, // ut-docs#3697: replica plugin-records push
	"POST /api/sync/orders/{receipt_no}/status": true,
	"POST /api/sync/pair-request":               true,
	"POST /api/sync/pair-requests/{id}/approve": true,
	"POST /api/sync/pair-requests/{id}/deny":    true,
	"POST /api/sync/pair-start":                 true,
	"POST /api/sync/pairing-restart":            true,
	"POST /api/sync/primary-proof":              true,
	"POST /api/sync/promote":                    true,
	"POST /api/sync/sales":                      true,
	// ut-docs#5074: the read-only sales copy (peer feed + the manager switch
	// and status); a demo till has no peers and no shop to copy.
	"GET /api/sync/sales-mirror":            true,
	"GET /api/sync/sales-mirror/state":      true,
	"GET /api/sync/sales-mirror/status":     true,
	"POST /api/sync/sales-mirror/enable":    true,
	"POST /api/sync/sales-mirror/disable":   true,
	"GET /ui/tills/sales-mirror":            true, // ut-docs#5074 M5: the Tills page's sales-copy card
	"POST /api/sync/closes":                 true, // ut-docs#5074 M7: additional tills' own closes for the copy
	"POST /api/sync/tables/claim":           true,
	"POST /api/sync/tables/release":         true,
	"POST /api/sync/tables/release-all":     true,
	"POST /api/sync/tills/{id}/revoke":      true,
	"POST /api/sync/till-role":              true, // ut-docs#2781: a joined till's own role report
	"POST /api/tills/{id}/role":             true, // ut-docs#2781: Tills page Change role
	"POST /api/tills/{id}/update-now":       true, // ut-docs#2945: Tills page Update now
	"POST /api/tills/rotate-tls-key":        true, // ut-docs#4423: Tills page Change network key
	"POST /api/sync/settings/apply":         true,
	"POST /api/sync/catalog/apply":          true,
	"POST /api/sync/users/apply":            true,
	"POST /api/sync/vouchers/{id}/redeem":   true,
	"POST /api/sync/vouchers/{id}/release":  true,
	"POST /api/sync/vouchers/{id}/adjust":   true, // ut-docs#4253
	"POST /ui/join-notice/dismiss":          true, // ut-docs#2721: writes sync.join_banner_dismissed
	"POST /ui/agent/proposals/{id}/confirm": true, // ut-docs#2838: applies an AI-agent change
	"POST /ui/agent/proposals/{id}/cancel":  true, // ut-docs#2838: AI-agent proposals (no agent writes in the demo)
	// First-run setup wizard and first-owner creation (the demo template is
	// already set up).
	"GET /setup":           true,
	"POST /api/auth/setup": true,
	"POST /api/setup":      true,
	// Self-order kiosk (auth-exempt), kiosk controls and display-mode switch.
	"GET /api/self-order/cart":                 true,
	"GET /api/self-order/checkout":             true,
	"GET /api/self-order/grid":                 true,
	"GET /api/self-order/modifiers":            true,
	"GET /api/tables/{id}/qr":                  true,
	"GET /self-order":                          true,
	"GET /self-order/language":                 true, // ut-docs#4200: kiosk language picker
	"GET /self-order/shop":                     true,
	"GET /self-order/type":                     true,
	"POST /self-order/type":                    true,
	"POST /api/self-order/barcode":             true,
	"POST /api/self-order/checkout":            true,
	"POST /api/self-order/line":                true,
	"POST /api/self-order/order-type":          true,
	"GET /api/self-order/receipt/{ticket}":     true,
	"POST /api/self-order/receipt/{ticket}":    true,
	"POST /api/self-order/remove":              true,
	"POST /api/self-order/scan":                true,
	"POST /api/self-order/scan-with-modifiers": true,
	"POST /api/settings/display-mode":          true,
	"POST /api/settings/kiosk-idle-reset":      true,
	"POST /api/settings/kiosk-payment-mode":    true,
	// Updates: check, apply, Android install, schedule, restart status, and
	// the incoming version's release notes (a download, ut-docs#3940).
	"GET /api/update/notes":              true,
	"GET /api/update/status":             true,
	"GET /api/update/offer":              true,
	"POST /api/update/skip-window":       true,
	"POST /api/settings/update-schedule": true,
	"POST /api/update/android-install":   true,
	"POST /api/update/apply":             true,
	"POST /api/update/stop":              true,
	"POST /api/update/check":             true,
	// Printers (set-up and every print), kitchen-station create/edit (they
	// carry a printer host), printer discovery and the "No sale" drawer kick
	// (ut-docs#2558 — it drives the printer's drawer connector).
	"POST /api/kitchen-stations":                   true,
	"POST /api/kitchen-stations/discover-printers": true,
	"POST /api/kitchen-stations/{id}":              true,
	"POST /api/pos/no-sale":                        true,
	"POST /ui/pos/no-sale":                         true, // owner 2026-12-22: the plugin No Sale button
	"POST /api/print/kitchen":                      true,
	"POST /api/print/labels":                       true,
	"POST /api/print/receipt/{receiptNo}":          true,
	"POST /api/print/receipt/{receiptNo}/drawer":   true, // owner 2026-12-22: "No receipt" drawer pulse
	"POST /api/print/test":                         true,
	"POST /vouchers/{id}/print-slip":               true, // ut-docs#5740: prints a voucher slip
	"POST /api/receipt-designer/test":              true,
	"POST /api/reports/eod/print/{period}":         true,
	"POST /api/shifts/{id}/x-report/print":         true, // ut-docs#5798: prints the X report
	"POST /api/reports/eod/x-report/print":         true, // ut-docs#5800: prints the day-so-far X
	"POST /api/reports/library/print":              true, // ut-docs#7947: prints a library report on the receipt printer
	"POST /api/shifts/{id}/close-slip/print":       true, // ut-docs#5841: prints the shift close slip
	"POST /api/settings/printer":                   true,
	// Fiscal devices and registers: TSE override/provisioning, Türkiye ÖKC
	// device, §146a register.
	"GET /fiscal-device":                               true,
	"GET /fiscal-register":                             true,
	"POST /api/fiscal-device/confirm":                  true,
	"POST /api/fiscal-device/unpair":                   true,
	"POST /api/fiscal-register":                        true,
	"POST /api/fiscal-register/locations/{id}/address": true,
	"POST /api/fiscal-register/{id}/decommission":      true,
	// ADR-0226 / ADR-0229 (ut-docs#7349): the hardware signing card, provider
	// choice and wizard: never in the demo.
	"POST /api/dev/tse-sim/{action}":             true, // dev build only (tsesim)
	"GET /ui/settings/fiscal-provider":           true,
	"POST /api/settings/fiscal-provider":         true,
	"POST /api/settings/fiscal-provider/signing": true,
	// ADR-0226 amendment 2026-12-03 (ut-docs#7296): the cloud signing connect
	// screen holds an account token: never in the demo.
	"GET /ui/settings/fiscal-provider/connect":                 true,
	"POST /api/settings/fiscal-provider/connect/save":          true,
	"POST /api/settings/fiscal-provider/connect/remove":        true,
	"POST /api/settings/fiscal-provider/connect/test":          true,
	"POST /api/settings/fiscal-provider/connect/recover":       true,
	"POST /api/settings/fiscal-provider/connect/start":         true,
	"GET /ui/settings/fiscal-provider/cashboxes":               true,
	"POST /api/settings/fiscal-provider/cashboxes/select":      true,
	"POST /api/settings/fiscal-provider/cashboxes/notice-seen": true,
	"GET /ui/fiscal/device":                                    true,
	"POST /api/fiscal/device/check":                            true,
	"GET /ui/fiscal/device/setup":                              true,
	"POST /api/fiscal/device/setup/start":                      true,
	"POST /api/fiscal/device/setup/pin":                        true,
	"POST /api/fiscal/device/setup/confirm":                    true,
	"POST /api/fiscal/device/setup/cancel":                     true,
	"POST /api/fiscal/device/setup/resume":                     true,
	"GET /ui/fiscal/device/unblock":                            true,
	"POST /api/fiscal/device/unblock":                          true,
	"GET /ui/fiscal/device/export":                             true,
	"POST /api/fiscal/device/export":                           true,
	"GET /api/fiscal/device/export/{name}":                     true,
	"POST /api/fiscal/signing-override":                        true,
	// Owner decision 2026-12-11: the unsigned-sales list, its export and the send
	// settings are real-shop fiscal records and a destination: never in the demo.
	"GET /ui/fiscal/unsigned-sales":                 true,
	"GET /api/fiscal/unsigned-sales/export":         true,
	"POST /api/fiscal/unsigned-sales/send-settings": true,
	"POST /api/fiscal/unsigned-sales/send-now":      true,
	"POST /api/settings/retry-tse-provisioning":     true,
	// Bluetooth device pairing.
	"GET /api/bluetooth-devices":         true,
	"GET /api/plugin-switch":             true, // ADR-0287: a demo till never switches a payment plugin
	"GET /bluetooth-devices":             true,
	"POST /api/bluetooth-devices/forget": true,
	"POST /api/bluetooth-devices/pair":   true,
	"POST /api/bluetooth-devices/scan":   true,
	// External plugin/device proxy.
	"/ext/": true,
	// Issue reports (upload) and diagnostic mode.
	"/report-issue":                              true,
	"GET /my-reports":                            true,
	"POST /api/issue-reports":                    true,
	"POST /api/settings/diagnostics/activate":    true,
	"POST /api/settings/diagnostics/cancel-stop": true,
	"POST /api/settings/diagnostics/stop":        true,
	// Desktop shell / OS: window mode and state, input heartbeat, launch on
	// startup, exit to OS (stays visible in the UI; the POST answers the demo
	// message).
	"GET /api/window-mode":                  true,
	"GET /ui/settings/window-mode-status":   true,
	"POST /api/settings/exit-to-os":         true,
	"POST /api/settings/till-restart":       true,
	"GET /api/settings/till-restart/status": true,
	"GET /ui/power-panel":                   true,
	"POST /api/power/restart":               true,
	"POST /api/power/close":                 true,
	"POST /api/power/off":                   true,
	"POST /api/power/update":                true,
	"GET /api/power/update-status":          true,
	"POST /api/settings/launch-on-startup":  true,
	"POST /api/settings/window-mode":        true,
	"POST /api/settings/window-mode/toggle": true,
	"POST /api/window/input-heartbeat":      true,
	// Reload-reason diagnostics (ut-docs#2788): telemetry about the till
	// device itself, like the heartbeat; the page's beacon ignores the
	// answer.
	"POST /api/diag/reload-reason": true,
	// Raw settings key/value editor: takes any key, URL/host settings included.
	"POST /api/settings/upsert": true,
	// ut-docs#7098: a demo till has no shop list and keeps its registers.
	"POST /api/sync/tills/cloud-remove": true,
	"POST /registers/auto-retire":       true,
}

// demoAllowedRoutes are the only routes a demo till serves (ADR-0113 §1.4).
// Exact mux patterns, as mux.Handler reports them; grouped by area.
var demoAllowedRoutes = map[string]bool{
	// Static assets, health, theme and icons.
	"/healthz": true,
	"/public/": true,
	// ut-docs#7101: viewing an item's pictures is read-only.
	"GET /ui/item-gallery":                           true,
	"GET /ui/item-gallery/slide":                     true,
	"GET /plugin-icons/{plugin}/{version}/{file...}": true,
	"GET /plugin-fonts/bundle-fonts.css":             true,
	"GET /plugin-fonts/{plugin}/{version}/{file}":    true,
	"GET /themes/{file}":                             true,
	"GET /ui/theme-sync":                             true,
	// S7: the shop-type pick/preview/panel fragments only read; the write
	// (POST /api/settings/shop-type and its undo) is denied above.
	"GET /api/settings/shop-type/panel":   true,
	"GET /api/settings/shop-type/pick":    true,
	"GET /api/settings/shop-type/preview": true,
	// Sign-in, lock and session.
	"GET /login":               true,
	"GET /pin":                 true,
	"GET /ui/session-chip":     true,
	"POST /api/auth/login":     true,
	"POST /api/auth/logout":    true,
	"POST /api/auth/idle-lock": true,
	"POST /api/pin/change":     true,
	// Selling: sale screen ("/" — the root path only; see
	// demoRouteAllowed), basket, scan, lines, discounts, tenders (the
	// tender route is shared; card-terminal tenders are a later card),
	// holds/open orders, tables on the basket, suggestions, modifiers,
	// vouchers.
	"/": true,
	// ut-docs#3340: recording an age-restricted line's ID check is part
	// of ringing up a sale, same as /api/pos/line.
	"POST /api/pos/age-check":         true,
	"/api/pos/discount":               true,
	"/api/pos/line":                   true,
	"/api/pos/order-type":             true,
	"/api/pos/remove":                 true,
	"/api/pos/reset":                  true,
	"POST /api/pos/sale/status":       true,
	"/api/pos/scan":                   true,
	"/api/pos/table":                  true,
	"/api/pos/tender":                 true,
	"/ui/basket":                      true,
	"/ui/buttons":                     true,
	"/ui/buttons/all/more":            true,
	"/ui/buttons/category":            true,
	"/ui/buttons/search":              true,
	"GET /ui/buttons/version":         true,
	"GET /api/vouchers/{id}":          true,
	"GET /open-orders":                true,
	"GET /ui/held":                    true,
	"GET /ui/open-orders-badge":       true,
	"GET /ui/open-orders-badge/watch": true,
	"GET /ui/parked-orders":           true,
	"GET /ui/pos/modifiers":           true,
	// ut-docs#7941: reading the "who did it" settings and the shop logo, and
	// setting who did a line already in the basket (a basket edit like the
	// other line edits the demo allows).
	"GET /api/catalog/item/ask-staff": true,
	"GET /api/receipt-logo":           true,
	"GET /ui/pos/line-staff":          true,
	"POST /api/pos/line-staff":        true,
	"GET /ui/pos/table-picker":        true,
	// ut-docs#8465: the "Cash given" panel only reads the basket total; the
	// sale itself still goes through the demo's own tender rules.
	"GET /ui/pos/cash-given": true,
	"GET /ui/suggestions":    true,
	// ut-docs#3582: cancelling a held order is part of the open-orders
	// flow demo already allows (hold, resume, move, line void).
	"POST /api/pos/held/cancel":         true,
	"POST /api/pos/held/table":          true,
	"POST /api/pos/hold":                true,
	"POST /api/pos/resume":              true,
	"POST /api/pos/add-by-hand/dismiss": true,
	"POST /api/pos/scan-with-modifiers": true,
	"POST /api/vouchers/{id}/redeem":    true,
	"POST /open-orders/resume":          true,
	"POST /open-orders/counter/open":    true,
	// Status chips every page loads (local reads only; denying them would
	// stamp the demo message into the nav).
	"GET /ui/bugreport-chip": true,
	// ut-docs#7815: the bug-report panel's contact-email field. A local read
	// of the shop email (demo data only). Allowed rather than denied: a denied
	// HX GET answers a text/html 403 that app.js force-swaps, which would
	// stamp the demo message into #ir-contact in the panel. Sending a report
	// stays denied (POST /api/issue-reports), so the field is inert.
	"GET /ui/bugreport-contact":    true,
	"GET /ui/cloud-auth-chip":      true,
	"GET /ui/test-shop-chip":       true,
	"GET /ui/cloud-sync-chip":      true, // ut-docs#6977: local read, empty on a demo till
	"GET /ui/delivery/strip":       true, // ut-docs#7486: local read, empty on a demo till (no delivery orders)
	"GET /ui/tax-autoinstall-chip": true, // ADR-0172 §5; local settings read only
	"GET /ui/move-pending-chip":    true, // ut-docs#5287: read-only chip, empty unless a move waits
	"GET /ui/disk-space-chip":      true, // ut-docs#3121; local statfs only
	"GET /ui/backup-copy-chip":     true, // ut-docs#5071; reads two settings
	// ut-docs#5066: read-only partials of the cloud backup (local settings
	// only; empty on an unpaired demo till).
	"GET /ui/backup-cloud-card":                true,
	"GET /ui/backup-cloud-restore/status":      true,
	"GET /ui/offsite-nextstep":                 true,
	"GET /ui/settings/staff-language-download": true, // reads local settings only
	"GET /ui/settings/language-install":        true, // ut-docs#4477; reads local settings only
	"GET /ui/settings/payment-attention":       true, // ut-docs#6653; read-only list, empty on a demo till
	"GET /ui/settings/fiscal-sign-attention":   true, // ut-docs#7021; read-only list, empty on a demo till
	"GET /ui/shop-currency-chip":               true, // ut-docs#4539; local settings read only
	"GET /ui/diagnostics-chip":                 true,
	"GET /ui/fiscal-chip":                      true,
	"GET /ui/main-till-status":                 true,
	"GET /ui/net-status":                       true,
	"GET /ui/join-notice":                      true, // ut-docs#2721; always empty in the demo (no LAN browse)
	"GET /ui/pairing-notice":                   true,
	"GET /ui/shop-name-notice":                 true, // ut-docs#3114
	"GET /ui/shop-details-notice":              true, // ut-docs#7720
	"GET /ui/night-update-notice":              true, // ut-docs#9054: answers empty in the demo (never asks)
	"GET /ui/notice-read-banner":               true, // ut-docs#7716: answers empty in the demo (never asks)
	"GET /ui/replaced-banner":                  true, // ut-docs#5058: read-only banner, empty unless replaced
	"GET /ui/payment-attention-line":           true, // ut-docs#8841: read-only line, empty on a demo till
	"GET /ui/move-approval-notice":             true, // ut-docs#5127: read-only banner, empty unless a move waits
	"GET /ui/plugin-buttons":                   true,
	"GET /ui/slot/{slot}":                      true, // ut-docs#3872: core pages' content-slot placeholders; a demo installs no plugins, so it answers empty (panel actions post to /plugin/..., denied above)
	"GET /ui/slot/{slot}/{plugin}/{entry}":     true, // ut-docs#3946: one Settings plugin section's panel; read-only like the route above, and 404 in a demo (no plugins installed)
	"GET /ui/report-archive-chip":              true,
	"GET /ui/refdata/lookup":                   true, // local read of downloaded packs; a demo has none
	"GET /ui/refdata-chip":                     true, // a demo till downloads nothing; the chip is empty
	"GET /ui/catalog-sync-chip":                true, // ut-docs#7452; local read, empty (a demo never uploads); the dismiss POST is not listed
	"GET /ui/subscription-chip":                true, // ut-docs#2569, beside GET /api/entitlement
	"GET /ui/sync-chip":                        true,
	// Catalogue browse and edit, Designer, buttons, categories, modifiers,
	// option sets, inventory, tax codes (form edits; uploads are blocked by
	// the multipart file filter).
	"/api/buttons/add":                                true,
	"/api/buttons/delete-item":                        true,
	"/api/buttons/hide":                               true,
	"/api/buttons/remove":                             true,
	"/api/buttons/remove-from-grid":                   true,
	"/api/buttons/search":                             true,
	"/api/buttons/unhide":                             true,
	"/api/buttons/unhide-all":                         true,
	"/api/catalog/barcode":                            true,
	"/api/catalog/item":                               true,
	"/api/catalog/item-station-routes":                true,
	"/api/catalog/item/deactivate":                    true,
	"/api/catalog/item/update":                        true,
	"/api/catalog/modifier-group":                     true,
	"/api/catalog/modifier-group/attach":              true,
	"/api/catalog/modifier-group/attach-category":     true,
	"/api/catalog/modifier-group/delete":              true,
	"/api/catalog/modifier-group/delete-unassigned":   true,
	"/api/catalog/modifier-group/detach":              true,
	"/api/catalog/modifier-group/detach-category":     true,
	"/api/catalog/modifier-group/opt-in":              true,
	"/api/catalog/modifier-group/opt-out":             true,
	"/api/catalog/modifier-option":                    true,
	"/api/catalog/variant":                            true,
	"/api/catalog/variant/deactivate":                 true,
	"/catalog":                                        true,
	"/designer":                                       true,
	"/inventory":                                      true,
	"/items":                                          true,
	"/modifiers":                                      true,
	"/ui/inventory/stock-table":                       true,
	"GET /api/catalog/barcode-backfill":               true,
	"GET /api/catalog/sku-backfill":                   true,
	"GET /api/catalog/tags":                           true, // ut-docs#7870: a read of the till's own tag list
	"GET /api/catalog/option-tax-example":             true, // ADR-0294: a read, shows the rate before an option is saved
	"GET /api/catalog/allergens-panel":                true, // ut-docs#8365: a read of the item's allergen panel
	"GET /api/catalog/export":                         true,
	"GET /api/catalog/item-variants":                  true,
	"GET /api/catalog/item/icon-state":                true,
	"GET /api/catalog/modifier-groups-panel":          true,
	"GET /api/catalog/variant-options":                true,
	"GET /api/inventory/low-stock":                    true,
	"GET /catalog/option-sets":                        true,
	"GET /catalog/tax-codes":                          true,
	"GET /categories":                                 true,
	"POST /api/buttons/recategorize":                  true,
	"POST /api/buttons/reorder":                       true,
	"POST /api/catalog/barcode-backfill":              true,
	"POST /api/catalog/sku-backfill":                  true,
	"POST /api/catalog/barcode/delete":                true,
	"POST /api/catalog/item-cost":                     true,
	"POST /api/catalog/item-lead-time":                true,
	"POST /api/catalog/item-reorder-level":            true,
	"POST /api/catalog/item/generate-variants":        true,
	"POST /api/catalog/item/icon":                     true,
	"POST /api/catalog/item/option-sets":              true,
	"POST /api/catalog/option-set":                    true,
	"POST /api/catalog/option-set-value":              true,
	"POST /api/catalog/option-set-value/move":         true,
	"POST /api/catalog/option-set-value/remove":       true,
	"POST /api/catalog/option-set-value/update":       true,
	"POST /api/catalog/option-set/active":             true,
	"POST /api/catalog/option-set/delete":             true,
	"POST /api/catalog/option-set/rename":             true,
	"POST /api/catalog/option-tax-unused-till":        true,
	"POST /api/catalog/tax-codes":                     true,
	"POST /api/catalog/tax-codes/update":              true,
	"POST /api/catalog/tax-codes/takeaway-charge":     true,
	"POST /api/catalog/tax-codes/apply-starter-rates": true, // ADR-0275: same kind of tax-code edit as update
	"POST /api/categories":                            true,
	"POST /api/categories/reorder":                    true,
	"POST /api/categories/{id}":                       true,
	"POST /api/categories/{id}/active":                true,
	"POST /api/designer/categories":                   true,
	"POST /api/designer/categories/reorder":           true,
	"POST /api/designer/categories/{id}":              true,
	"POST /api/designer/categories/{id}/active":       true,
	"POST /api/inventory/receipt":                     true,
	"POST /api/inventory/stock-take":                  true,
	"GET /ui/inventory/stock-take":                    true,
	// Orders, kitchen display and routing (staff side, local).
	"GET /api/orders/stream":               true,
	"GET /kitchen-display/{station_id}":    true,
	"GET /kitchen-stations":                true,
	"GET /orders":                          true,
	"GET /orders/{receipt}":                true,
	"GET /ui/kitchen-display/{station_id}": true,
	"GET /ui/orders":                       true,
	"POST /api/kitchen-stations/routes/categories/{categoryID}": true,
	"POST /api/kitchen-stations/routes/items/{itemID}":          true,
	"POST /api/kitchen-stations/{id}/active":                    true,
	"POST /api/orders/{receipt_no}/status":                      true,
	// Journal, refunds, invoices, reports, EOD, shifts, audit (CSV exports are
	// downloads of the visitor's own sample data).
	"/audit":                                                true,
	"/backoffice":                                           true,
	"/journal":                                              true,
	"/journal/{receipt}":                                    true,
	"/reports":                                              true,
	"/shifts":                                               true,
	"POST /shifts/x-report":                                 true,
	"GET /ui/shifts/{id}/count":                             true, // ut-docs#1043: read-only stored denomination count
	"POST /reports/eod/x-report":                            true, // ut-docs#5800: day-so-far view
	"/ui/journal":                                           true,
	"/ui/reports/tab/{name}":                                true,
	"GET /ui/reports/library/run":                           true, // ut-docs#7947: read-only report run
	"GET /reports/library/print":                            true, // ut-docs#7947: the same read-only run as an A4 page
	"GET /ui/reports/library/staff-lines":                   true, // ut-docs#7947: read-only drill-down
	"GET /api/audit/export":                                 true,
	"GET /api/invoices/export":                              true,
	"GET /api/reports/worker-allocations/export":            true,
	"GET /api/reports/tips-suggestions":                     true,
	"GET /api/reports/eod/closing":                          true, // ut-docs#9002: open or confirmed, nothing else
	"GET /ui/fiscal/closing-wait":                           true, // ut-docs#9002: one fixed line, no shop data
	"GET /invoice/{display_no}":                             true,
	"GET /invoices":                                         true,
	"GET /refund/{receipt}":                                 true,
	"POST /api/invoices/issue":                              true,
	"POST /api/refund":                                      true,
	"POST /api/refund/by-hand":                              true,
	"POST /api/refund/preview":                              true,
	"POST /api/reports/archive/export":                      true,
	"POST /api/reports/eod/range":                           true,
	"POST /api/reports/eod/run":                             true,
	"POST /api/reports/worker-allocations":                  true,
	"POST /api/reports/worker-allocations/pool-collections": true,
	// ut-docs#3091: dismiss the after-update "what's new" chip (a per-till
	// seen marker, nothing reaches the network).
	"POST /api/release-notes/seen": true,
	// ut-docs#5058 UT-3: close the "Next steps" card (a per-till marker; the
	// card only follows a cloud setup, which a demo instance never has).
	"POST /ui/next-steps/dismiss": true,
	// ut-docs#3710: the visitor finished or skipped the sale-screen tour
	// (their own tour.done.<user> key on their own instance).
	"POST /api/tour/done":                 true,
	"POST /api/settings/eod":              true,
	"POST /api/settings/invoice":          true,
	"POST /api/settings/report-retention": true,
	"POST /api/shifts/adjustment":         true,
	"POST /api/shifts/close":              true,
	"POST /api/shifts/open":               true,
	"POST /api/shifts/pfandrueckgabe":     true,
	// Admin: users and permissions, locations, registers, tables, promotions,
	// country settings, translations, receipt designer (preview/save), menu
	// layout, data clean-up on the visitor's own instance.
	"/menu":                         true,
	"GET /admin":                    true,
	"GET /api/data/customers":       true,
	"GET /api/data/obsolete-items":  true,
	"GET /api/data/reset-archives":  true,
	"GET /api/entitlement":          true,
	"GET /api/promotions/customers": true,
	"GET /country-settings":         true,
	"GET /locations":                true,
	"GET /promotions":               true,
	"GET /receipt-designer":         true,
	"GET /registers":                true,
	"GET /settings/menu":            true,
	"GET /settings/recent-changes":  true, // ADR-0254: reads the local setting history only
	"GET /tables":                   true,
	"GET /translations":             true,
	"GET /ui/tables/state":          true,
	"GET /ui/translations-table":    true,
	"GET /users":                    true,
	"GET /users/permissions":        true,
	// ut-docs#4251: the Gift vouchers page and its CSV export (a download
	// of the visitor's own sample data, like the audit export); importing
	// stays denied above (file ingest).
	"GET /api/vouchers/export": true,
	"GET /ui/vouchers/list":    true,
	"GET /vouchers":            true,
	"GET /vouchers/{id}":       true,
	// ut-docs#7946: the Customers page reads the demo's own sample data;
	// saving notes stays denied above.
	"GET /customers":                           true,
	"GET /customers/{id}":                      true,
	"GET /api/customers/search":                true, // ut-docs#8120: name and phone tail only, 2+ characters
	"GET /api/customers/recent":                true, // owner 2026-12-16: this user's own last picks, name and phone tail only
	"GET /customers/new":                       true, // ut-docs#8120: the form is only a page; saving is denied
	"GET /customers/{id}/edit":                 true,
	"GET /customers/{id}/addresses/new":        true, // the form is only a page; saving is denied
	"GET /customers/{id}/addresses/{aid}/edit": true,
	"GET /ui/customers/list":                   true,
	"GET /ui/customer-card/{id}":               true, // owner 2026-12-16: the customer card reads the demo's sample data
	"GET /ui/customer-card/{id}/notes":         true,
	"GET /ui/customer-card/{id}/history":       true,
	// ut-docs#4252: a top-up only adds a line to the demo's own basket,
	// like selling a voucher on the sale screen; the paying sale is the
	// demo's own sample data.
	"POST /vouchers/{id}/top-up":                 true,
	"POST /api/country-settings":                 true,
	"POST /api/country-settings/{code}/delete":   true,
	"POST /api/data/cleanup-catalog":             true,
	"POST /api/data/customers/erase":             true,
	"POST /api/data/reset-archives/{id}/purge":   true,
	"POST /api/data/reset-archives/{id}/restore": true,
	"POST /api/data/reset-transactions":          true,
	"POST /api/locations":                        true,
	"POST /api/locations/{id}":                   true,
	"POST /api/locations/{id}/active":            true,
	"POST /api/promotions":                       true,
	"POST /api/promotions/{code}/active":         true,
	"POST /api/promotions/{code}/edit":           true,
	"POST /api/receipt-designer/preview":         true,
	"POST /api/receipt-designer/save":            true,
	"POST /api/registers":                        true,
	"POST /api/registers/{id}":                   true,
	"POST /api/registers/{id}/active":            true,
	"POST /api/settings/menu/rehide":             true,
	"POST /api/settings/menu/restore":            true,
	"POST /api/tables":                           true,
	"POST /api/tables/{id}":                      true,
	"POST /api/tables/{id}/active":               true,
	"POST /api/tables/{id}/position":             true,
	"POST /api/tables/{id}/release":              true,
	"POST /api/translations/clear":               true,
	"POST /api/translations/set":                 true,
	"POST /api/users":                            true,
	"POST /api/users/permissions":                true,
	"POST /api/users/{id}/active":                true,
	"POST /api/users/{id}/pin":                   true,
	"POST /api/users/{id}/promote-super-admin":   true,
	"POST /api/users/{id}/role":                  true,
	// Settings that take no URL or host.
	"/api/settings/theme": true,
	"/settings":           true,
	"POST /api/settings/allow-negative-inventory":       true,
	"POST /api/settings/barcode-symbology":              true,
	"POST /api/settings/basket-panel-width":             true,
	"POST /api/settings/browsing-mode":                  true,
	"GET /my-display":                                   true, // ut-docs#3440: per-operator cosmetic preference, same class as browsing-mode above
	"POST /api/my-display/theme":                        true,
	"POST /api/my-display/browsing-mode":                true,
	"POST /api/settings/catalog-import-barcode-default": true,
	"POST /api/settings/catalog-pre-pack-unit-price":    true,
	"POST /api/settings/locations-address":              true, // ut-docs#7639: plain bool, same class as allow-negative-inventory
	"POST /api/settings/demo-item/{id}/keep":            true,
	"POST /api/settings/demo-item/{id}/remove":          true,
	"POST /api/settings/demo-promo/{code}/keep":         true,
	"POST /api/settings/demo-promo/{code}/remove":       true,
	"POST /api/settings/dismiss-pending-base-plugin":    true,
	"POST /api/settings/dismiss-tse-provisioning":       true,
	"POST /api/settings/idle-lock":                      true,
	"POST /api/settings/order-no-scheme":                true,
	"POST /api/settings/order-type-prompt":              true,
	"POST /api/settings/osk":                            true,
	"POST /api/settings/payments-default":               true,
	"POST /api/settings/payments-tips":                  true,
	"POST /api/settings/payments-card-wait":             true,
	"POST /api/settings/payments-plain-card":            true,
	"POST /api/settings/payments-fee":                   true,
	"POST /api/settings/remove-demo-catalogue":          true,
	"POST /api/settings/save":                           true,
	"POST /api/settings/staff-languages":                true,
	"POST /api/settings/store-name":                     true,
	"GET /name-shop":                                    true, // ut-docs#4391: allowed so an unnamed demo till could still reach the page (denied would 403 every gated admin page); same as POST /api/settings/store-name above
	"POST /name-shop":                                   true,
	"POST /api/settings/till-name":                      true,
	"POST /api/settings/till-register":                  true,
	"POST /api/settings/ui-scale":                       true,
	"POST /api/settings/effects-level":                  true,
	// Help and About (read-only links, ut-docs#6402).
	"GET /about":                    true,
	"GET /about/licences":           true,
	"/help":                         true,
	"GET /help/img/{locale}/{file}": true,
	"GET /help/search":              true,
	"GET /help/{topic}":             true,
}
