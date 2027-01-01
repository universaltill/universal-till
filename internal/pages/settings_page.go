package pages

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/universaltill/universal-till/internal/db"

	qrcode "github.com/skip2/go-qrcode"

	"github.com/universaltill/universal-till/catimport/barcode"
	"github.com/universaltill/universal-till/internal/auth"
	"github.com/universaltill/universal-till/internal/config"
	"github.com/universaltill/universal-till/internal/credheal"
	"github.com/universaltill/universal-till/internal/data"
	"github.com/universaltill/universal-till/internal/data/seeddata"
	"github.com/universaltill/universal-till/internal/enroll"
	"github.com/universaltill/universal-till/internal/entitlement"
	"github.com/universaltill/universal-till/internal/fiscal"
	"github.com/universaltill/universal-till/internal/fxlevel"
	"github.com/universaltill/universal-till/internal/httpx"
	"github.com/universaltill/universal-till/internal/localetag"
	"github.com/universaltill/universal-till/internal/logging"
	"github.com/universaltill/universal-till/internal/numtext"
	"github.com/universaltill/universal-till/internal/pages/common"
	"github.com/universaltill/universal-till/internal/pages/settingsnav"
	"github.com/universaltill/universal-till/internal/pos"
	"github.com/universaltill/universal-till/internal/taxrate"
	"github.com/universaltill/universal-till/internal/uislot"
)

// isPiKioskAppliance reports whether the wired WindowController is the Pi
// kiosk appliance's systemd controller — the source of truth for the
// Display card's topology note (review of ut-docs#1039, finding 8),
// because it is the same fact pages.Init decided window control on.
func isPiKioskAppliance(wc common.WindowController) bool {
	_, ok := wc.(common.KioskSystemdWindowController)
	return ok
}

// windowControlTopology reports which of the three mutually-exclusive
// window-control topologies (ADR-0064, ut-docs#1039 finding 8) this till is
// actually in — shellAttached: a desktop shell is holding a live control
// poll; piKioskAppliance: kiosk is real and systemd-driven, read off the
// controller pages.Init actually wired. ut-docs#1060: extracted from the
// main /settings render so GET /ui/settings/window-mode-status's own
// standalone poll response computes the exact same two facts the same way
// — one copy of this logic, not two independently-maintained ones. Nil-safe
// for bare-Deps tests.
func windowControlTopology(d *common.Deps) (shellAttached, piKioskAppliance bool) {
	return d.Shell != nil && d.Shell.Attached(common.ShellAttachedWindow), isPiKioskAppliance(d.WindowCtl)
}

// shortDeviceID trims a long "till-<uuid>" id to a readable prefix for display.
func shortDeviceID(id string) string {
	if len(id) > 16 {
		return id[:16] + "…"
	}
	return id
}

// demoBasketMatch names which live basket demoDataInLiveBasket found a
// demo item/customer in, so the caller can tell the manager specifically
// which basket to clear (ut-docs#746 — a single combined bool left a
// kiosk-basket match reported as a generic "current basket," which the
// manager at the Settings screen (not the kiosk) has no way to act on).
type demoBasketMatch string

const (
	noBasketMatch      demoBasketMatch = ""
	cashierBasketMatch demoBasketMatch = "cashier"
	kioskBasketMatch   demoBasketMatch = "kiosk"
)

// demoDataInLiveBasket reports which currently in-progress basket — cashier
// and/or self-order kiosk, both passed in — references a demo catalogue
// item/variant or a demo customer, if either does. ut-docs#633: unlike a
// HELD (parked) sale, a live basket has no held_sales row for
// remove_demo.sql/remove_demo_customers_promos.sql's own safety check to
// catch, so "Remove sample data" must guard against it directly here —
// otherwise the referenced row disappears and tender later FK-fails with
// no clear way to recover. nil engines (KioskEngine is nil in some test
// harnesses, per ADR-0020) are skipped, not treated as a match. Checked in
// a fixed order (cashier before kiosk) so the result is deterministic even
// if both baskets happen to match at once.
//
// ut-docs#746: deliberately over-blocks — this only checks list
// membership, not the shared seeddata removal scripts' own full
// "untouched" predicates: remove_demo.sql's item rule (PRISTINE
// sku/name/base_price, no sale_lines/stock_movements/held_sales
// reference, live or archived) and remove_demo_customers_promos.sql's
// customer rule (no sales/held_sales reference or promotion targeting,
// live or archived — a differently-shaped check, see that script's own
// header). Reimplementing either predicate here would duplicate a
// safety-critical rule in a second language, and the two copies drifting
// apart is a worse failure mode than an occasional over-cautious block —
// so a demo item/customer merely sitting in a basket blocks removal even
// when the SQL script itself would have kept it anyway.
//
// ut-docs#745: deliberately does NOT check an applied demo promo code
// (PROMO50/PROMO500/DISC10), unlike the item/variant lines and the
// customer above. This is safe today, not an oversight: sale_discounts
// (see 001_init.sql) records only the resulting discount amount for a
// redeemed promo, not which code produced it, so removing a demo
// promotion mid-basket can't leave a dangling reference the way an
// item/customer FK could — there's nothing in this basket for the removed
// row to break. remove_demo_customers_promos.sql's own header spells out
// the same gap for its "untouched" check. If promo-code redemption ever
// becomes durable (there's no promotions management UI yet, so it hasn't
// needed to), this stops being true silently — a change there should
// revisit this function too.
func demoDataInLiveBasket(cashier, kiosk *pos.Service) demoBasketMatch {
	baskets := []struct {
		kind demoBasketMatch
		e    *pos.Service
	}{
		{cashierBasketMatch, cashier},
		{kioskBasketMatch, kiosk},
	}
	for _, b := range baskets {
		if b.e == nil {
			continue
		}
		if slices.Contains(seeddata.DemoCustomerIDs, b.e.CustomerID()) {
			return b.kind
		}
		for _, l := range b.e.Lines() {
			if slices.Contains(seeddata.ItemIDs, l.ItemID) || slices.Contains(seeddata.VariantIDs, l.VariantID) {
				return b.kind
			}
		}
	}
	return noBasketMatch
}

// applyDisplayMode persists the per-till device profile ("register",
// "backoffice" or "self_order"; "register" is stored as "") and updates the
// live template flags. Shared by POST /api/settings/display-mode and the
// kiosk-user PIN login (ut-docs#3136), so both switches leave the till in
// the same state.
func applyDisplayMode(ctx context.Context, d *common.Deps, rawMode string) error {
	mode := rawMode
	if mode == "register" {
		mode = "" // empty = default register profile
	}
	if err := d.Settings.Set(ctx, "display.mode", mode); err != nil {
		return err
	}
	// ut-docs#2154: keep httpx's live display mode in step with the mode
	// that was JUST persisted — without this it would only reflect the value
	// pages.Init read at boot, stale until the till restarts. Mirrors
	// httpx.InitOSKMode(mode) in the OSK handler.
	httpx.InitDisplayMode(mode)
	return nil
}

// settingsAudit writes the audit entry for one settings mutation wired to
// checkOrElevate (ut-docs#796, mechanism ADR-0052/ut-docs#557): plain
// InsertAudit attributed to the session user on the allowed path,
// InsertAuditElevated (dual attribution — approver acted, session user was
// blocked) once an approver's PIN got the request past the gate.
// Best-effort like backup_api.go's precedent — the settings write itself
// already succeeded by the time this runs, so a failed audit insert doesn't
// fail the request — but logged rather than silently swallowed (same
// posture as the ADR-0048 fiscal-toggle audit in the upsert handler).
func settingsAudit(r *http.Request, repo *data.POSRepo, elev elevationCheck, entityType, entityID, action string, payload map[string]any) {
	now := time.Now().UTC().Format(time.RFC3339)
	var err error
	if elev.Outcome == elevated {
		err = repo.InsertAuditElevated(r.Context(), nil, elev.ApproverID, elev.ActorID, entityType, entityID, action, payload, now, "")
	} else {
		err = repo.InsertAudit(r.Context(), nil, elev.ActorID, entityType, entityID, action, payload, now, "")
	}
	if err != nil {
		logging.L().Errorf("settings audit: %s %s/%s failed: %v", action, entityType, entityID, err)
	}
}

// settingsActorID resolves the audit actor for a plain (non-elevation)
// manager-gated handler: the session user when one exists, else "system"
// (the UT_AUTH=off dev/CI bypass has no session to attribute — "system" is
// the seeded fallback actor, migration 003, so the FK still holds).
func settingsActorID(r *http.Request) string {
	if u, ok := auth.FromContext(r.Context()); ok && u.ID != "" {
		return u.ID
	}
	return "system"
}

// renderTSEProvisioningBlock re-renders the Settings TSE provisioning block
// (web/ui/partials/tse_provisioning_block.html) for an htmx outerHTML swap —
// the retry endpoint's response shape (ut-docs#1174 item A). A nil/cleared
// state renders an empty 200 body, the same "swap the block away" contract
// the dismiss endpoint already has.
func renderTSEProvisioningBlock(w http.ResponseWriter, r *http.Request, st *tseProvisioningState) {
	renderTSEProvisioningBlockStatus(w, r, st, http.StatusOK, "", tseBusinessIdentity{})
}

// renderTSEProvisioningBlockStatus is renderTSEProvisioningBlock with an
// optional non-200 status and the identity form's error key + entered values
// (ut-docs#7050: the 422 re-render keeps what the manager typed).
func renderTSEProvisioningBlockStatus(w http.ResponseWriter, r *http.Request, st *tseProvisioningState, status int, errKey string, entered tseBusinessIdentity) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	view := tseProvisioningViewFor(st)
	if view == nil {
		return
	}
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	httpx.RenderPartial("ui/partials/tse_provisioning_block.html", map[string]any{
		"tseProvisioning":  view,
		"tseRetryable":     tseProvisioningRetryable(st),
		"tseCanDismiss":    !tseProvisioningDismissBlocked(st),
		"tseNeedsIdentity": tseNeedsIdentity(st),
		"tseIdentityErr":   errKey,
		"tseIdentity":      entered,
	})(w, r)
}

// settingsRespondSaved answers success on an elevation-wired handler whose
// plain-session contract is a bare 204: unchanged (204) for an ordinarily
// authorized session, but a real confirmation body once elevation was
// involved — the elevation dialog's retry lands its response in an
// hx-target, and a 204 never swaps under htmx, so the approver would get no
// feedback at all (same reasoning as eod_api.go's report-retention handler,
// ut-docs#794 review finding). X-UT-Response: ok (ut-docs#796 review
// finding #4) is what elevation_prompt.html's own retry-form handler
// actually keys its post-close reload off — without it, the dialog closes
// but shop-type/till-name/till-register/save/upsert's own form still shows
// the pre-change value, exactly the staleness those forms' plain
// window.location.reload() exists to prevent on the ordinary 204 path.
func settingsRespondSaved(w http.ResponseWriter, r *http.Request, elev elevationCheck) {
	if elev.Outcome == elevated {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-UT-Response", "ok")
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(httpx.ResolveLocale(w, r), "elevation.approved"))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// storeNameForCard is the Shop name card's prefill (ut-docs#3115): the
// stored name, or blank while it is still a placeholder so the owner types
// the real one instead of editing "My Store".
func storeNameForCard(stored string) string {
	if config.IsPlaceholderStoreName(stored) {
		return ""
	}
	return strings.TrimSpace(stored)
}

// applyStoreName: the Shop name card's write (ut-docs#3115) — unchanged-name
// short circuit on a main till, saveShopSettings (joined-till write-through),
// audit store_name_changed {old,new}. Shared with POST /name-shop
// (ut-docs#4391). The caller has validated name and passed the elevation gate.
func applyStoreName(r *http.Request, d *common.Deps, posRepo *data.POSRepo, elev elevationCheck, name string) error {
	old, _, err := d.Settings.Get(r.Context(), common.KeyStoreName)
	if err != nil {
		return err
	}
	// Unchanged: nothing to write or audit (ut-cloud's RenameStore
	// treats a same-name rename the same way). Only on a till that
	// decides for itself: an additional till's store.name is a mirror
	// that can lag the main till (a rename from my. or another till not
	// pulled yet), so a match here proves nothing and short-circuiting
	// would silently drop the rename. It always forwards, and "old" in
	// its audit entry is its mirror's value.
	if strings.TrimSpace(old) == name && !tillFollowsMain(r.Context(), d) {
		return nil
	}
	if err := saveShopSettings(r.Context(), d, elev, map[string]string{common.KeyStoreName: name}); err != nil {
		return err
	}
	settingsAudit(r, posRepo, elev, "settings", common.KeyStoreName, "store_name_changed",
		map[string]any{"old": old, "new": name})
	return nil
}

// applyOwnTillName: this till's own name — till.name on a main till,
// sync.till_name on a joined one (ut-docs#3292), audit till_name_changed
// {name,key}, renameOwnRegisterAfterTill. name must be non-empty and already
// validated. Shared with POST /name-shop (ut-docs#4391).
func applyOwnTillName(r *http.Request, d *common.Deps, posRepo *data.POSRepo, elev elevationCheck, name string) error {
	// The key enroll.DeviceName reads for this till's role, as the
	// cloud's rename_till does (cloudRenameTill): the main till's
	// own name is till.name; a joined till's is its per-till
	// sync.till_name, which saveShopSettings keeps local. till.name
	// is shop-wide there (it holds the main till's name), so writing
	// it would rename the main till instead (ut-docs#3292).
	key := "till.name"
	if tillFollowsMain(r.Context(), d) {
		key = "sync.till_name"
	}
	if err := saveShopSettings(r.Context(), d, elev, map[string]string{key: name}); err != nil {
		return err
	}
	settingsAudit(r, posRepo, elev, "settings", key, "till_name_changed",
		map[string]any{"name": name, "key": key})
	if key == "till.name" {
		renameOwnRegisterAfterTill(r.Context(), d, name)
	}
	return nil
}

// storeNameErrorKey maps a config.CheckStoreName refusal to the
// message the Shop name card shows.
func storeNameErrorKey(err error) string {
	switch {
	case errors.Is(err, config.ErrStoreNameTooLong):
		return "settings.store_name.error_too_long"
	case errors.Is(err, config.ErrStoreNameInvalidChars):
		return "settings.store_name.error_invalid_chars"
	default:
		return "settings.store_name.error_required"
	}
}

// staffLocaleSet is the effective staff-language list as a set, for the
// Settings card's checkboxes (ut-docs#3086).
func staffLocaleSet(stored string) map[string]bool {
	set := map[string]bool{}
	for _, c := range httpx.StaffLocales(stored) {
		set[c] = true
	}
	return set
}

// writeKeptDemoItemsHTML renders the "kept" list ut-docs#1840 AC2/AC3 asks
// for — WHICH sample items were kept and the ACTUAL reason per row (never
// again a single count with one blanket "already in use" that's simply
// false for an edited-but-otherwise-untouched item), plus, for exactly the
// reason a merchant can act on, inline resolution buttons (AC3). Nothing is
// written when items is empty (the common case — most removals keep
// nothing).
func writeKeptDemoItemsHTML(b *strings.Builder, locale string, items []data.KeptDemoItem) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, `<p class="muted">%s</p><ul class="demo-kept-list">`, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_list_intro")))
	for _, it := range items {
		id := html.EscapeString(it.ID)
		fmt.Fprintf(b, `<li class="demo-kept-item" data-testid="demo-kept-item" data-item-id="%s">`, id)
		fmt.Fprintf(b, `<strong>%s</strong> <span class="muted">(%s)</span> — `,
			html.EscapeString(it.Name), html.EscapeString(it.SKU))
		switch it.Reason {
		case data.KeptReasonEdited:
			fmt.Fprintf(b, `<span>%s</span> `, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_reason_edited")))
			fmt.Fprintf(b, `<button class="btn secondary" data-testid="demo-item-remove-anyway" `+
				`hx-post="/api/settings/demo-item/%s/remove" hx-confirm="%s" data-confirm-ok="%s" `+
				`hx-target="%s" hx-swap="innerHTML" hx-disabled-elt="this">%s</button> `,
				id, html.EscapeString(httpx.T(locale, "settings.data.demo_item_remove_anyway_confirm")),
				html.EscapeString(httpx.T(locale, "settings.data.demo_item_remove_anyway_btn")),
				html.EscapeString(demoItemMsgSelector(it.ID)), html.EscapeString(httpx.T(locale, "settings.data.demo_item_remove_anyway_btn")))
			fmt.Fprintf(b, `<button class="btn secondary" data-testid="demo-item-keep-own" `+
				`hx-post="/api/settings/demo-item/%s/keep" `+
				`hx-target="%s" hx-swap="innerHTML" hx-disabled-elt="this">%s</button>`,
				id, html.EscapeString(demoItemMsgSelector(it.ID)), html.EscapeString(httpx.T(locale, "settings.data.demo_item_keep_own_btn")))
		case data.KeptReasonHeld:
			fmt.Fprintf(b, `<span>%s</span>`, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_reason_held")))
		default: // data.KeptReasonHistory
			// ut-docs#1840 AC4 / review finding F1: name the real mechanism
			// (deactivate the item from Catalog, then run Catalog cleanup
			// from Settings → Data — manager only) rather than a positional
			// "below", which is simply wrong here: Catalog cleanup lives on
			// THIS SAME /settings page, in a manager-only block ABOVE the
			// Sample Data section, not below it, and this section itself is
			// visible to non-managers too (gated on sampleCount, not
			// isManager) — so a cashier reading "below" has no such section
			// on their page at all. The reason text names the location
			// explicitly instead; the button still links to /catalog, which
			// is genuinely step one (deactivating the item).
			fmt.Fprintf(b, `<span>%s</span> <a class="btn secondary" href="/catalog">%s</a>`,
				html.EscapeString(httpx.T(locale, "settings.data.demo_kept_reason_history")),
				html.EscapeString(httpx.T(locale, "settings.data.demo_go_to_catalog_btn")))
		}
		fmt.Fprintf(b, ` <span id="%s" class="muted" aria-live="polite"></span></li>`, html.EscapeString(demoItemMsgID(it.ID)))
	}
	b.WriteString(`</ul>`)
}

// demoItemMsgID is the DOM id shared by a kept-item row's message span, the
// row's own buttons' hx-target, and the elevation prompt's hxTarget for the
// two per-item endpoints (RemoveDemoItem/KeepDemoItemAsOwn) — one definition
// so the three call sites can't drift apart.
func demoItemMsgID(itemID string) string { return "demo-item-msg-" + itemID }

// demoItemMsgSelector is demoItemMsgID as an htmx hx-target: the
// attribute-selector form, not a bare "#"+id (ut-docs#1840 review finding
// F3, mirroring dismiss-pending-base-plugin's own
// `[id="pending-plugin-msg-%s"]` above) — itemID is never validated against
// CSS identifier syntax, so a bare "#"+id could break on a value that would
// need escaping there.
func demoItemMsgSelector(itemID string) string {
	return fmt.Sprintf(`[id="%s"]`, demoItemMsgID(itemID))
}

// demoPromoMsgID/demoPromoMsgSelector mirror demoItemMsgID/
// demoItemMsgSelector exactly (ut-docs#1858), for the promo code's own
// per-record endpoints (RemoveDemoPromo/KeepDemoPromoAsOwn) — a promo code
// is not validated against CSS identifier syntax either, so the same
// attribute-selector escaping applies.
func demoPromoMsgID(code string) string { return "demo-promo-msg-" + code }

func demoPromoMsgSelector(code string) string {
	return fmt.Sprintf(`[id="%s"]`, demoPromoMsgID(code))
}

// writeKeptDemoCustomersHTML renders the "kept" list for demo customers
// (ut-docs#1858, mirroring writeKeptDemoItemsHTML) — named + reasoned, never
// a blanket count. No row here ever gets resolution buttons: every
// KeptDemoCustomer reason is a genuine, unresolvable live reference (see
// that type's own doc comment), unlike an item or promo's ReasonEdited.
func writeKeptDemoCustomersHTML(b *strings.Builder, locale string, customers []data.KeptDemoCustomer) {
	if len(customers) == 0 {
		return
	}
	fmt.Fprintf(b, `<p class="muted">%s</p><ul class="demo-kept-list">`, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_customers_intro")))
	for _, c := range customers {
		fmt.Fprintf(b, `<li class="demo-kept-customer" data-testid="demo-kept-customer" data-customer-id="%s">`, html.EscapeString(c.ID))
		fmt.Fprintf(b, `<strong>%s</strong> — `, html.EscapeString(c.Name))
		var reasonKey string
		switch c.Reason {
		case data.KeptReasonHeld:
			reasonKey = "settings.data.demo_kept_reason_customer_held"
		case data.KeptReasonTargeted:
			reasonKey = "settings.data.demo_kept_reason_customer_targeted"
		default: // data.KeptReasonHistory
			reasonKey = "settings.data.demo_kept_reason_customer_sold"
		}
		fmt.Fprintf(b, `<span>%s</span></li>`, html.EscapeString(httpx.T(locale, reasonKey)))
	}
	b.WriteString(`</ul>`)
}

// writeKeptDemoPromosHTML renders the "kept" list for demo promo codes
// (ut-docs#1858, mirroring writeKeptDemoItemsHTML) — named + reasoned,
// with the same "remove anyway"/"keep as my own" resolution items got,
// offered only for ReasonEdited (ReasonTargeted, like an item's
// ReasonHistory/ReasonHeld, is never resolvable — it's a real reference).
func writeKeptDemoPromosHTML(b *strings.Builder, locale string, promos []data.KeptDemoPromo) {
	if len(promos) == 0 {
		return
	}
	fmt.Fprintf(b, `<p class="muted">%s</p><ul class="demo-kept-list">`, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_promos_intro")))
	for _, p := range promos {
		code := html.EscapeString(p.Code)
		fmt.Fprintf(b, `<li class="demo-kept-promo" data-testid="demo-kept-promo" data-promo-code="%s">`, code)
		fmt.Fprintf(b, `<strong>%s</strong> <span class="muted">(%s)</span> — `,
			code, html.EscapeString(p.Description))
		switch p.Reason {
		case data.KeptReasonEdited:
			fmt.Fprintf(b, `<span>%s</span> `, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_reason_promo_edited")))
			fmt.Fprintf(b, `<button class="btn secondary" data-testid="demo-promo-remove-anyway" `+
				`hx-post="/api/settings/demo-promo/%s/remove" hx-confirm="%s" data-confirm-ok="%s" `+
				`hx-target="%s" hx-swap="innerHTML" hx-disabled-elt="this">%s</button> `,
				code, html.EscapeString(httpx.T(locale, "settings.data.demo_promo_remove_anyway_confirm")),
				html.EscapeString(httpx.T(locale, "settings.data.demo_promo_remove_anyway_btn")),
				html.EscapeString(demoPromoMsgSelector(p.Code)), html.EscapeString(httpx.T(locale, "settings.data.demo_promo_remove_anyway_btn")))
			fmt.Fprintf(b, `<button class="btn secondary" data-testid="demo-promo-keep-own" `+
				`hx-post="/api/settings/demo-promo/%s/keep" `+
				`hx-target="%s" hx-swap="innerHTML" hx-disabled-elt="this">%s</button>`,
				code, html.EscapeString(demoPromoMsgSelector(p.Code)), html.EscapeString(httpx.T(locale, "settings.data.demo_promo_keep_own_btn")))
		default: // data.KeptReasonTargeted
			fmt.Fprintf(b, `<span>%s</span>`, html.EscapeString(httpx.T(locale, "settings.data.demo_kept_reason_promo_targeted")))
		}
		fmt.Fprintf(b, ` <span id="%s" class="muted" aria-live="polite"></span></li>`, html.EscapeString(demoPromoMsgID(p.Code)))
	}
	b.WriteString(`</ul>`)
}

// disableDemoRowButtonsScript is appended to a successful remove/keep
// response (ut-docs#1840 review finding F9): without it, the row's OTHER
// button stays clickable after one resolves the item, and clicking it next
// returns a confusing "already gone" for an item just deliberately kept (or
// vice versa). Same allowScriptTags convention this codebase already uses
// for self-contained post-swap behavior (see elevation_prompt.html's own
// dialog.show() and GetLowStock's low-stock badge script) — the script tag
// lands inside the row's own message span (this handler's only swap
// target), so `.closest` reaches the row without needing an id. rowClass
// (ut-docs#1858: generalized from a hardcoded ".demo-kept-item" so the
// promo rows below can share this instead of duplicating it) is the row
// li's own class — ".demo-kept-item" or ".demo-kept-promo".
func disableDemoRowButtonsScript(rowClass string) string {
	return `<script>(function(s){var li=s.closest('` + rowClass + `');if(li){li.querySelectorAll('button').forEach(function(b){b.disabled=true;});}})(document.currentScript)</script>`
}

// filterSettingsNavForRender drops any settingsnav.Row this specific
// request's own `.card` conditionals (below, in registerSettings' /settings
// handler) will NOT actually render this time — ut-docs#1913. Without this,
// a gated card's title would leak into #settings-nav-index (and therefore
// the response body) even when its `.card` is genuinely absent from the
// DOM, which is exactly what
// TestSettingsPage_DataCardHiddenFromCashierWhenNothingPending pins must
// never happen for a cashier session with nothing pending. Keeps whatever
// ORDER settingsnav.Resolve produced (a `layout` plugin's reorder still
// applies) — this only removes rows, never reorders the survivors.
func filterSettingsNavForRender(rows []settingsnav.Row, isManager, canReportIssue, hasPayMethods, showDataCard, showStaffLinks, canTills bool) []settingsnav.Row {
	hiddenThisRequest := map[string]bool{
		"settings-issuereport": !canReportIssue, // ut-docs#3135: same action as /report-issue
		// ut-docs#7173: the five Tills & devices sections that need the
		// sync_management action (the old /tills page's gate).
		"settings-tills-this":    !canTills,
		"settings-tills-others":  !canTills,
		"settings-tills-old":     !canTills,
		"settings-tills-add":     !canTills,
		"settings-tills-readers": !canTills,
		"settings-privacy":       !isManager, // ADR-0200: the Privacy card is managers-only
		"settings-diagnostics":   !isManager, // ADR-0092 §7, ut-docs#2169
		"settings-menulayout":    !isManager,
		"settings-payments":      !hasPayMethods,
		"settings-data":          !showDataCard,
		"settings-all":           !isManager,
		"settings-cloud-staff":   !isManager,               // ut-docs#2557: manager-only, like the card
		"settings-staff-links":   !showStaffLinks,          // ut-docs#3208: user_management || permission_management
		"settings-notices":       !accountLinkOutAllowed(), // ut-docs#6622: the inbox is off on store channels
	}
	out := make([]settingsnav.Row, 0, len(rows))
	for _, row := range rows {
		if hiddenThisRequest[row.Key] {
			continue
		}
		out = append(out, row)
	}
	return out
}

// pluginSettingsCategory is the landing-grid category plugin sections
// share (ut-docs#3946); a core key never takes it, and a `layout` group's
// id always starts "g-" (settingsnav.catOf).
const pluginSettingsCategory = "plugins"

// pluginSettingsNavRows is the sidebar row of each plugin section, in the
// Plugins group, appended after every core and `layout` row so the
// category tile lands just before Advanced.
func pluginSettingsNavRows(locale string, secs []pluginSlotSection) []settingsnav.Row {
	if len(secs) == 0 {
		return nil
	}
	group := httpx.T(locale, "nav.plugins")
	out := make([]settingsnav.Row, len(secs))
	for i, s := range secs {
		icon := s.Icon
		if !uislot.IsKnownIconName(icon) {
			icon = "puzzle" // none declared, or a legacy file path (ut-docs#7646)
		}
		out[i] = settingsnav.Row{Key: s.Key, Label: s.Label, Icon: icon, Group: group, Cat: pluginSettingsCategory}
	}
	return out
}

// settingsNavIconSprite is the drawn icon of each distinct Row.Icon, in
// first-seen order, plus the generic puzzle every row falls back to
// (ut-docs#7646). Each svg carries data-icon="<name>".
func settingsNavIconSprite(rows []settingsnav.Row) []template.HTML {
	seen := map[string]bool{"puzzle": true}
	out := []template.HTML{httpx.Icon("puzzle")}
	for _, r := range rows {
		if r.Icon == "" || seen[r.Icon] {
			continue
		}
		seen[r.Icon] = true
		out = append(out, httpx.Icon(r.Icon))
	}
	return out
}

// settingsCategoryTile is one /settings landing-grid tile as the template
// renders it (ut-docs#3090): the resolved category plus its icon's SVG.
type settingsCategoryTile struct {
	settingsnav.Category
	IconSVG template.HTML
}

// settingsCategoriesFor builds the landing tiles; a legacy salon replay shop
// (type set, no ledger) keeps the frozen plain plugin-group tile (ADR-0190).
func settingsCategoriesFor(ctx context.Context, d *common.Deps, locale string, rows []settingsnav.Row) []settingsnav.Category {
	if d.TemplateState(ctx).Mode == common.TemplateLegacy {
		return settingsnav.CategoriesLegacy(locale, rows)
	}
	return settingsnav.Categories(locale, rows)
}

func settingsCategoryTiles(cats []settingsnav.Category) []settingsCategoryTile {
	out := make([]settingsCategoryTile, len(cats))
	for i, c := range cats {
		out[i] = settingsCategoryTile{Category: c, IconSVG: httpx.Icon(c.Icon)}
	}
	return out
}

// credentialSettingKey reports a settings row that is a credential or a
// till's cloud identity (ut-docs#2769 review): this till's own cloud token
// (ADR-0116, not reissuable), its device id and the LAN sync bearer. The
// "All settings" card never shows them and its editor never writes them.
func credentialSettingKey(k string) bool {
	if k == "sync.bearer" {
		return true
	}
	for _, p := range db.TillCloudIdentityPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// visibleSettings is all without the credential rows.
func visibleSettings(all map[string]string) map[string]string {
	out := make(map[string]string, len(all))
	for k, v := range all {
		if !credentialSettingKey(k) {
			out[k] = v
		}
	}
	return out
}

func registerSettings(mux *http.ServeMux, d *common.Deps) {
	posRepo := data.NewPOSRepo(d.Db)
	// ut-docs#7720/#7717 (ADR-0238): Settings "Shop details" and its one
	// reminder banner.
	registerShopDetails(mux, d)
	registerTillRestart(mux, d, posRepo)    // ut-docs#8118: Settings > Display "Restart the till"
	registerPower(mux, d, posRepo)          // ut-docs#8118 follow-up: the rail's Power panel
	registerReleaseNotes(mux, d)            // ut-docs#3091: the after-update chip's dismiss
	registerSettingsLanguageInstall(mux, d) // ut-docs#4477: the Language card's install chip
	registerStaffLanguageDownload(mux, d)   // Languages shown to staff: download a pack on tick
	mux.HandleFunc("/settings", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#3079: a cashier is sale-only — the whole page is gated,
		// not just its individual cards/actions.
		if !requirePage(d, w, r, "settings") {
			return
		}
		locale := httpx.ResolveLocale(w, r)
		all, _ := d.Settings.All(r.Context())
		st := d.CurrentState()
		scale := st.UIScale
		if scale <= 0 {
			scale = 1
		}
		payMethods, _ := data.NewPOSRepo(d.Db).ListActivePaymentMethods(r.Context())
		payMethods = withoutExternalCardMethod(payMethods)                          // ut-docs#6755: no grid button, so no default/fee rule
		payMethods = namePlainCard(payMethods, plainCardChoiceName(r.Context(), d)) // named as its button is
		payDefault, _, _ := d.Settings.Get(r.Context(), "payments.default_method")
		tipPresetsValue := pos.FormatTipPresets(common.TipPresetBPs(r.Context(), d.Settings))
		cardWaitRaw, _, _ := d.Settings.Get(r.Context(), data.CardWaitMinutesKey)
		plainCardOn, _, _ := d.Settings.Get(r.Context(), data.PlainCardButtonKey)
		type feeRow struct {
			ID, Name   string
			PercentMaj string
			FixedMaj   string
		}
		feeRows := make([]feeRow, 0, len(payMethods))
		for _, m := range payMethods {
			fr := feeRow{ID: m.ID, Name: m.Name}
			if raw, ok, _ := d.Settings.Get(r.Context(), "payments.fee."+m.ID); ok && raw != "" {
				var f struct {
					BP    int64 `json:"bp"`
					Fixed int64 `json:"fixed"`
				}
				if json.Unmarshal([]byte(raw), &f) == nil {
					if f.BP > 0 {
						fr.PercentMaj = fmt.Sprintf("%.2f", float64(f.BP)/100)
					}
					if f.Fixed > 0 {
						// ut-docs#1290: was hardcoded %.2f against /100,
						// silently wrong on a 0-decimal currency (IRR/IRT/
						// IQD/AFN/JPY) -- 500 minor units rendered as
						// "5.00" instead of "500". Same fix as
						// ut-docs#1274's CarryForwardDisplay.
						fr.FixedMaj = httpx.FormatMajorPlain(f.Fixed, httpx.ActiveCurrency().Decimals)
					}
				}
			}
			feeRows = append(feeRows, fr)
		}
		// The effective schedule, not the raw rows: an untouched till shows
		// On at 03:00 because that is what the scheduler does (ut-docs#2726).
		autoUpdateEnabled, autoUpdateTime := autoUpdateSchedule(func(k string) string {
			v, _, _ := d.Settings.Get(r.Context(), k)
			return v
		})
		// ut-docs#2949: an additional till follows its main till's version
		// (ut-docs#2738) instead of running the nightly schedule, so the
		// page says that rather than showing a box that reads Off there.
		// The version is device input from the main till: print it only
		// when it is a release version.
		autoUpdateFollowsMain := tillFollowsMain(r.Context(), d)
		autoUpdateMainVersion := ""
		// ut-docs#4031, #4053: in a state where the replica does not follow
		// (main till's updates off, UT_UPDATE_CHECK off here, an install
		// that can't replace itself, a failed attempt) the line says that
		// instead of claiming it follows (followLine).
		autoUpdateFollowLine := ""
		autoUpdateFollowFrom, autoUpdateFollowTo := "", ""
		// ut-docs#2739: when additional tills update (update.fleet_follow).
		fleetFollowStored, _, _ := d.Settings.Get(r.Context(), keyFleetFollow)
		autoUpdateFleetFollow := followPolicyOf(fleetFollowStored)
		if autoUpdateFollowsMain {
			in := followInputsOf(r.Context(), d)
			autoUpdateFollowLine = followLine(in)
			// ut-docs#6552: the window THIS till installs in, not the raw
			// replicated time; empty when auto_time is invalid.
			autoUpdateFollowFrom, autoUpdateFollowTo, _ = followNightlyWindow(autoUpdateTime, autoUpdateJitter(r.Context(), d))
			if releaseVersion(in.Target) {
				autoUpdateMainVersion = "v" + normVersion(in.Target)
			}
		}
		// ut-docs#6551: on a main/standalone till the window THIS till's nightly
		// step opens in (time + its own offset); the template shows it only on
		// a sideload Android till, where that step is a download, not an
		// install. Empty when auto-update is off or auto_time is not canonical HH:MM
		// (the nightly tick ignores a legacy value like "3:05").
		autoUpdateWindowFrom, autoUpdateWindowTo := "", ""
		if !autoUpdateFollowsMain && autoUpdateEnabled && eodTimeRe.MatchString(autoUpdateTime) {
			autoUpdateWindowFrom, autoUpdateWindowTo, _ = followNightlyWindow(autoUpdateTime, autoUpdateJitter(r.Context(), d))
		}
		// Sample-data note (ut-docs#539, extended to customers/promos by
		// ut-docs#567): best-effort — a schema-less test DB or a query
		// error just renders the page without the note, same posture as
		// payMethods above. Combined across catalogue items + customers +
		// promo codes, since "Remove sample data" now clears all three
		// together and the note should describe what the button actually
		// does.
		demoSeedRepo := data.NewDemoSeedRepo(d.Db)
		sampleItemCount, _ := demoSeedRepo.SampleItemCount(r.Context())
		sampleCustomerPromoCount, _ := demoSeedRepo.SampleCustomerPromoCount(r.Context())
		sampleCount := sampleItemCount + sampleCustomerPromoCount
		shopType, _, _ := d.Settings.Get(r.Context(), common.KeyShopType)
		// Country base-plugin auto-install (ut-docs#591): whatever the setup
		// wizard's own attempt and the background retry haven't installed
		// yet, so the merchant can see it's happening (or failing) and
		// dismiss it — best-effort like everything else on this page, a
		// read error just renders with nothing pending.
		pendingBasePlugins, _ := loadPendingBasePlugins(r.Context(), d)
		// German TSE provisioning status (ADR-0053, ut-docs#802): whatever
		// the wizard's kickoff / the background retry / the ready-directive
		// handler has left in flight or failed, so the merchant sees exactly
		// where it stands (still pending vs kickoff rejected vs credential
		// fetch failed) and can dismiss it — best-effort like everything
		// else on this page, a read error just renders with nothing pending.
		tseState, _ := loadTSEProvisioningState(r.Context(), d)
		// Missing fiscal signer (DE hard-gate visibility card): a
		// system-of-record DE shop with no active fiscal.sign.ask plugin
		// gets a persistent, non-dismissable banner here --
		// detection-and-visibility only, never touches the gate itself.
		// Best-effort like tseState above: a read error just renders
		// with the banner absent.
		missingSigner, missingSignerErr := missingFiscalSigner(r.Context(), d, d.CurrentState().Country)
		if missingSignerErr != nil {
			logging.L().Errorf("missing-fiscal-signer check: %v", missingSignerErr)
		}
		// Missing tax-rate switcher (ADR-0068): a mandated country (today:
		// DE) with no active, working tax.rate.ask answerer gets a
		// persistent Settings banner — detection-and-visibility only,
		// never touches tax_hook.go's actual rate-switching behaviour.
		// Best-effort like missingSigner above: a read error just renders
		// with the banner absent.
		missingSwitcher, missingSwitcherErr := missingTaxRateSwitcher(r.Context(), d, d.CurrentState().Country)
		if missingSwitcherErr != nil {
			logging.L().Errorf("missing-tax-rate-switcher check: %v", missingSwitcherErr)
		}
		exportEntries, exportEntriesErr := data.NewPluginRepo(d.Db).ListExportEntries(r.Context())
		if exportEntriesErr != nil {
			// Non-fatal: the settings page still renders without the
			// export section, matching a genuinely-empty install — but a
			// real DB error here shouldn't look identical to that in the
			// logs (ut-docs#189 review).
			logging.L().Errorf("list export entries: %v", exportEntriesErr)
		}
		// ADR-0040 (ut-docs#571 card 1): the current retention mode
		// (defaulting to "till", same fallback the prune step itself uses)
		// and how far back the archive goes, for the Report Retention
		// card. Non-fatal on error, same reasoning as exportEntries above.
		reportRetentionMode, _, _ := d.Settings.Get(r.Context(), common.KeyReportRetentionMode)
		if reportRetentionMode == "" {
			reportRetentionMode = common.ReportRetentionModeTill
		}
		// ADR-0147 (ut-docs#574): whether cloud/both may be chosen, and on
		// the main till in an uploading mode, the pending count and a
		// standing 402 refusal.
		reportArchiveCloud := loadReportArchiveCloudStatus(r.Context(), d, reportRetentionMode, time.Now())
		reportArchiveCoverage, coverageErr := data.NewPOSRepo(d.Db).ReportArchiveCoverage(r.Context())
		if coverageErr != nil {
			logging.L().Errorf("report archive coverage: %v", coverageErr)
		}
		// ADR-0042: archived reset batches for the Data card's restore list.
		// Best-effort like the other Data-card queries above — a schema-less
		// test DB just renders the page without the list.
		resetBatchesRaw, resetBatchesErr := data.NewPOSRepo(d.Db).ListResetBatches(r.Context())
		if resetBatchesErr != nil {
			logging.L().Errorf("list reset batches: %v", resetBatchesErr)
		}
		// Locale-aware date format (ut-docs#1130/#1632/#1894). The .backups
		// table below used to be a separate gap (ut-docs#1936 — it was
		// still a hardcoded "2006-01-02 15:04" in listBackupsForUI,
		// backup_api.go) but now goes through the same httpx.FormatDateTime
		// call as everything else on this page.
		// Purgeable/RetainedUntilDisplay (ut-docs#698) let the template show
		// per-row purge eligibility instead of every row offering a
		// Delete-permanently control that a gated batch will just refuse.
		type resetBatchView struct {
			ID                   string
			CreatedAt            string
			SalesCount           int64
			Purgeable            bool
			RetainedUntilDisplay string
		}
		resetBatches := make([]resetBatchView, 0, len(resetBatchesRaw))
		for _, b := range resetBatchesRaw {
			display := b.CreatedAt
			if t, err := time.Parse(time.RFC3339, b.CreatedAt); err == nil {
				display = httpx.FormatDateTime(t.Local(), locale)
			}
			view := resetBatchView{ID: b.ID, CreatedAt: display, SalesCount: b.SalesCount, Purgeable: b.Purgeable}
			if !b.RetainedUntil.IsZero() {
				view.RetainedUntilDisplay = httpx.FormatDate(b.RetainedUntil.Local(), locale)
			}
			resetBatches = append(resetBatches, view)
		}
		// This till's register identity for the Tills card's picker
		// (ut-docs#268). Ambiguous is a normal state here — a
		// multi-register shop where nobody has picked yet renders the
		// dropdown unselected — and any other resolution error is
		// best-effort like the other queries above, never a failed page.
		tillRegisterID := ""
		if resolved, resolveErr := pos.ResolveTillRegisterID(r.Context(), d.Db, d.Settings); resolveErr == nil {
			tillRegisterID = resolved
		} else if !errors.Is(resolveErr, pos.ErrRegisterIdentityAmbiguous) {
			logging.L().Errorf("resolve till register: %v", resolveErr)
		}
		// Listed AFTER resolving, so a register the resolver just
		// self-created on an empty shop shows up as an option too.
		registers, registersErr := data.NewPOSRepo(d.Db).ListRegisters(r.Context())
		if registersErr != nil {
			logging.L().Errorf("list registers: %v", registersErr)
		}
		// Quarantined LAN-sync journal entries (ut-docs#1133, ADR-0065
		// follow-up): a primary-only concept (InsertJournalQuarantine only
		// ever runs on the till applying a replica's pushed batch), so this
		// stays 0 on a replica rather than querying at all — best-effort
		// like the other reads on this page, a count error just hides the
		// card's warning line instead of failing the page.
		isPrimaryTill := d.SyncPrimaryURL(r.Context()) == ""
		// The Tills card's role line (ut-docs#2782): "Main till" on a main
		// or standalone till, the joined role plus the main till's address
		// on a joined one.
		tillRoleKey, mainTillAddr := "settings.tills.role_main", ""
		if role := ownTillRole(r.Context(), d); role != "" {
			tillRoleKey = "tills.role.replica"
			if role == data.TillRoleSatellite {
				tillRoleKey = "tills.role.satellite"
			}
			mainTillAddr = mainTillHostPort(d.SyncPrimaryURL(r.Context()))
		}
		var quarantineCount int
		var hasEnrolledTills bool
		if isPrimaryTill {
			if n, qErr := data.NewPOSRepo(d.Db).CountJournalQuarantine(r.Context()); qErr != nil {
				logging.L().Errorf("count sync journal quarantine: %v", qErr)
			} else {
				quarantineCount = n
			}
			// ut-docs#1133 review: a single-till shop that has never
			// enrolled a replica cannot structurally have a quarantine row
			// (InsertJournalQuarantine only ever fires while applying a
			// REPLICA's pushed batch) — showing the quarantine help text
			// and "View quarantined entries" button there is premature
			// noise contradicting the nav chip's own "nothing to sync yet"
			// design. Once a replica has ever joined, keep showing it even
			// after every replica is later revoked: quarantineCount alone
			// (checked in the template) still covers that case.
			if list, tillsErr := data.NewTillsRepo(d.Db).ListTills(r.Context()); tillsErr != nil {
				logging.L().Errorf("list tills: %v", tillsErr)
			} else {
				hasEnrolledTills = len(list) > 0
			}
		}
		// ListTills only returns CURRENTLY enrolled tills, so this must be
		// an OR, not hasEnrolledTills alone: a shop that revoked the one
		// replica that ever produced a quarantine row would otherwise hide
		// the section again right as it matters most (the same "signal
		// vanishes when the misbehaving till is revoked" gap the nav chip
		// fix above closes).
		showQuarantineSection := hasEnrolledTills || quarantineCount > 0
		// Barcode symbology checklist (ADR-0059 Decision §2, ut-docs#935):
		// every catimport/barcode registry entry, plus whether this shop
		// currently has it enabled. Best-effort like the other reads on
		// this page — EnabledBarcodeSymbologies already falls back to the
		// compatibility-preserving default set on error, so the checklist
		// still renders (with the pre-ADR-0059 defaults) rather than the
		// whole page failing.
		type symbologyRow struct {
			ID      string
			NameKey string
			Enabled bool
		}
		barcodeReg := barcode.Default()
		enabledSymbologies, enabledErr := data.NewSettingsRepo(d.Db).EnabledBarcodeSymbologies(r.Context())
		if enabledErr != nil {
			logging.L().Errorf("enabled barcode symbologies: %v", enabledErr)
		}
		enabledSymbologySet := make(map[string]bool, len(enabledSymbologies))
		for _, id := range enabledSymbologies {
			enabledSymbologySet[id] = true
		}
		barcodeSymbologies := make([]symbologyRow, 0, len(barcodeReg.IDs()))
		for _, id := range barcodeReg.IDs() {
			sym, _ := barcodeReg.Lookup(id)
			barcodeSymbologies = append(barcodeSymbologies, symbologyRow{ID: sym.ID, NameKey: sym.NameKey, Enabled: enabledSymbologySet[id]})
		}
		// ut-docs#1060: shared with GET /ui/settings/window-mode-status
		// below via windowControlTopology, so both computations agree.
		shellAttached, piKioskAppliance := windowControlTopology(d)
		isManager := canPerform(d, r, "settings")
		// ut-docs#3135: the Report-an-issue card links to /report-issue, so
		// it follows that page's own action, not "settings".
		canReportIssue := canPerform(d, r, issueReportingAction)
		var notPublished map[basePluginSpec]bool
		if len(pendingBasePlugins) > 0 {
			notPublished = loadBasePluginsNotPublished(r.Context(), d)
		}
		pendingBasePluginRows := pendingBasePluginViews(pendingBasePlugins, notPublished)
		// ADR-0172 §5: an automatically queued tax spec shows the status chip.
		for i := range pendingBasePluginRows {
			if pendingBasePluginRows[i].AutoTax {
				loc := httpx.RequestLocale(r)
				pendingBasePluginRows[i].Chip = taxAutoInstallChipView(r.Context(), d, loc)
				name := httpx.T(loc, "setup.tax_autoinstall.plugin_fallback_name")
				if st := loadTaxAutoInstallStatus(r.Context(), d); st != nil && st.PluginName != "" {
					name = st.PluginName
				}
				pendingBasePluginRows[i].ConfirmText = sprintfKey(loc, "settings.plugins.dismiss_tax_pending_confirm", name)
			}
		}
		// ut-docs#1913: the same four conditions that gate whether
		// settings-issuereport/settings-menulayout/settings-payments/
		// settings-data/settings-all actually RENDER their `.card` this
		// request (below), restated so settingsNav's filter can drop a
		// gated row from the sidebar index too — otherwise a cashier with
		// nothing pending would see the Data card's title leak into
		// #settings-nav-index even though its own `.card` never renders
		// (TestSettingsPage_DataCardHiddenFromCashierWhenNothingPending's
		// whole point: the heading text must not appear in the body at
		// all, not merely be visually hidden).
		showDataCard := isManager || sampleCount > 0 || len(pendingBasePluginRows) > 0
		// ut-docs#3208: same gates as GET /users and GET /users/permissions.
		canManageUsers := canPerform(d, r, "user_management")
		canEditPermissions := canPerform(d, r, lockoutAction)
		// ut-docs#6332 (ADR-0190): the shop-type template's classes demote
		// rows to More settings; nil (unset type / legacy mode) = as before.
		tmpl := settingsTemplateResolved(r.Context(), d)
		settingsNav := filterSettingsNavForRender(
			settingsnav.ResolveClassed(locale, d.SettingsAmendmentsSnapshot(), settingsTemplateClassFunc(tmpl)),
			isManager, canReportIssue, len(payMethods) > 0, showDataCard,
			canManageUsers || canEditPermissions,
			canPerform(d, r, "sync_management"),
		)
		// ut-docs#7173: the count tag on Old entries comes from what is
		// already known (local roster + the cached account list): never a
		// fetch, so /settings makes no network call for it (ADR-0003).
		for i := range settingsNav {
			if settingsNav[i].Key == "settings-tills-old" {
				if n := oldEntriesCountCached(r.Context(), d); n > 0 {
					settingsNav[i].Badge = strconv.Itoa(n)
				}
			}
		}
		// ut-docs#3946: each settings.sections plugin entry is a section of
		// its own, under a Plugins group, instead of a panel drawn under
		// whichever core section is open.
		pluginSections := pluginSlotSections(d, r, "settings.sections", "settings-plugin-")
		settingsNav = append(settingsNav, pluginSettingsNavRows(locale, pluginSections)...)
		data := map[string]any{
			"title":       httpx.T(httpx.RequestLocale(r), "page.title.settings"),
			"theme":       d.ResolvedTheme(r),
			"tillTheme":   st.Theme,
			"themes":      availableThemes(r.Context(), d),
			"settings":    st,
			"settingsMap": visibleSettings(all),
			"menuItems":   d.MenuSnapshot(),
			"uiScale":     strconv.FormatFloat(scale, 'f', -1, 64),
			// ADR-0119: the effects selector and what Auto detected.
			"fxView":    effectsLevelViewFrom(all),
			"isManager": isManager,
			// ut-docs#6399: the store apps' way to account deletion.
			"deleteAccountURL": settingsDeleteAccountURL(),
			// ut-docs#6550: the Android app saves backups through its file picker.
			"backupNativePicker": hostIsAndroid,
			"canReportIssue":     canReportIssue,
			"canManageUsers":     canManageUsers,
			"canEditPermissions": canEditPermissions,
			// ADR-0148 §5: the registration card says plainly that cloud
			// sync is off (and offers "Check for a paid plan") while the
			// cached entitlement doesn't allow the periodic check-in.
			"cloudSyncOff": !entitlement.SyncAllowed(r.Context(), d.Settings),
			// ADR-0092 §7 / ut-docs#2169: the diagnostic-mode card's state
			// (web/ui/partials/diagnostics_block.html). Only computed for a
			// manager: #settings-diagnostics (settings.html) is the ONLY
			// consumer of this key and is wrapped in {{ if .isManager }}, so
			// a cashier never renders it — but diagnosticsViewFor
			// unconditionally called PendingSummary, which unmarshals every
			// pending batch file on disk (up to ~40MB worst case, see
			// queue.go's maxPendingBatches/maxBatchBytes) on every cashier
			// GET /settings too. Gate it so a cashier gets the zero-value
			// view instead (review finding on ut-docs#2169, ut-docs#2235).
			"diagnostics": diagnosticsViewIfManager(r.Context(), d, locale, isManager),
			// ut-docs#2569 (ADR-0060 §6): the Subscription card and the
			// paused banners on #registration and the TSE block. Settings
			// KV reads only — no network, and never a gate.
			"subscription": subscriptionViewWithCheck(r, d, locale),
			// ut-docs#1537: will the Android install endpoint accept this
			// caller's session on its own, or is it going to demand a PIN?
			// Rendered up front so a cashier (or anyone on a self-order kiosk)
			// sees the PIN field immediately, instead of submitting once to
			// find out. Mirrors update_api.go's own decision exactly — if the
			// two ever disagree the 403 branch still reveals the field, so a
			// drift here degrades to the old extra round trip, never to a
			// bypass.
			"androidUpdateSessionAuth": androidUpdateSessionAuthorizes(d, r),
			"printer":                  printerConfigForSettings(r.Context(), d),
			// ut-docs#6182: advisory under Connection when Regular printer (system)
			// cannot print on this device. Render-time probe read only.
			"printerSystemUnavailable": systemPrinterMissing(d),
			// ADR-0124: the receipt policy above is the shop's stored choice;
			// in a forbidden market the till still prints nothing, and says so.
			"receiptPolicyShadowNote": customerDocumentsSuppressed(r.Context(), d),
			// ADR-0089 addendum (2026-09-16, ut-docs#2286): Decision 3's DE
			// lock is rescinded — German shops choose freely among the three
			// policies. This only decides whether the factual advisory shows
			// under the control, read from the same settings row the save
			// handler and printerConfig key off (not CurrentState), so a
			// country changed via /api/settings/upsert in this same session
			// renders consistently.
			"receiptPolicyAdvisoryDE": strings.EqualFold(strings.TrimSpace(all[common.KeyCountry]), "DE"),
			"backups":                 listBackupsForUI(d, locale),
			"backupRetentionDays":     data.BackupRetentionDays(r.Context(), d.Db),
			// ut-docs#1613: a restore staged in an earlier visit (or before
			// a page reload) must still offer its restart trigger here —
			// otherwise the operator who reloads mid-flow lands back on the
			// exact dead end this card exists to remove, with the restore
			// still silently staged on disk (db.PendingRestore is a
			// persistent, on-disk fact; nothing else re-checks it once the
			// original POST response is gone).
			"restorePending":        backupRestorePending(d.Cfg.DBPath),
			"restoreRefused":        db.RestoreRefused(d.Cfg.DBPath),
			"restartSupported":      backupRestartSupported(),
			"payMethods":            payMethods,
			"payDefault":            payDefault,
			"tipsEnabled":           common.TipsEnabled(r.Context(), d.Settings),
			"tipPresetsValue":       tipPresetsValue,
			"cardWaitMinutes":       data.CardWaitMinutes(cardWaitRaw), // ut-docs#8740
			"plainCardOn":           plainCardOn != "0",
			"payFees":               feeRows,
			"tapSettingsAvailable":  tapSettingsAvailable(), // ut-docs#6458: link only with a native bridge
			"exportEntries":         exportEntries,
			"autoUpdateFollowsMain": autoUpdateFollowsMain,
			"autoUpdateFollowLine":  autoUpdateFollowLine,
			"autoUpdateFollowFrom":  autoUpdateFollowFrom,
			"autoUpdateFollowTo":    autoUpdateFollowTo,
			"autoUpdateWindowFrom":  autoUpdateWindowFrom,
			"autoUpdateWindowTo":    autoUpdateWindowTo,
			"autoUpdateMainVersion": autoUpdateMainVersion,
			"autoUpdateEnabled":     autoUpdateEnabled,
			"autoUpdateTime":        autoUpdateTime,
			"autoUpdateFleetFollow": autoUpdateFleetFollow,
			"about":                 aboutView(r.Context(), d.Settings, locale), // ut-docs#3091
			"TillName":              deviceNameOrDefault(r.Context(), d, locale),
			"TillRegisterID":        tillRegisterID,
			"TillRoleKey":           tillRoleKey,
			"MainTillAddr":          mainTillAddr,
			// The Registers link is only offered to whoever /registers admits
			// (ut-docs#2782 review) — same action as its nav slot.
			"CanManageRegisters":     canPerform(d, r, "stock_location_management"),
			"registers":              registers,
			"QuarantineCount":        quarantineCount,
			"ShowQuarantineSection":  showQuarantineSection,
			"reportRetentionMode":    reportRetentionMode,
			"reportArchiveCoverage":  reportArchiveCoverage,
			"reportArchiveCloud":     reportArchiveCloud,
			"shopType":               shopType,
			"shopTypes":              setupShopTypes,
			"storeName":              storeNameForCard(all[common.KeyStoreName]),  // ut-docs#3115
			"shopDetails":            shopDetailsCardView(r, d, all),              // ut-docs#7720
			"staffLocaleSet":         staffLocaleSet(all[common.KeyStaffLocales]), // ut-docs#3086
			"defaultStaffLocale":     httpx.DefaultStaffLocale(),
			"staffLangRows":          staffLanguageRows(r.Context(), d, all[common.KeyStaffLocales]), // ut-docs#8123 follow-up: every project language with its percent
			"pendingBasePlugins":     pendingBasePluginRows,
			"installableLangs":       settingsInstallableLanguagesCached(r.Context(), d),
			"languageSwitchPending":  all[common.KeyLocaleSwitchPending] != "", // ut-docs#4477, with installableLangs
			"tseProvisioning":        tseProvisioningViewFor(tseState),
			"tseRetryable":           tseProvisioningRetryable(tseState),
			"tseNeedsIdentity":       tseNeedsIdentity(tseState),
			"tseIdentity":            tseBusinessIdentity{},
			"tseIdentityErr":         "",
			"tseCanDismiss":          !tseProvisioningDismissBlocked(tseState),
			"tseFollowsMain":         tseRequireMainTill(r.Context(), d) != nil,
			"missingFiscalSigner":    missingSigner,
			"missingTaxRateSwitcher": missingSwitcher,
			"resetBatches":           resetBatches,
			"sampleCount":            sampleCount,
			"windowMode":             st.WindowMode,
			"tillRestartSupported":   tillRestartSupported(),
			// ut-docs#2499: clamped here (not the raw field) so a Deps whose
			// State was never populated by LoadState still pre-selects the
			// real default in the Sell screen card's <select>.
			"browsingMode": common.ClampBrowsingMode(st.BrowsingMode),
			// ut-docs#5410: the Currency display select, examples included.
			"currencyDisplayOptions": currencyDisplayOptions(st.CurrencyDisplay, locale),
			"currencyOwnSymbol":      currencyOwnSymbolView(st),
			"launchOnStartup":        st.LaunchOnStartup,
			// shellAttached + piKioskAppliance (ADR-0064, ut-docs#1039;
			// finding 8 of its review): which of the three window-control
			// topologies this till is actually in, so the Display card can
			// say the true thing in each — a desktop shell holding a live
			// control poll; a Pi kiosk appliance (kiosk is real and
			// systemd-driven, no desktop app will ever run); or neither,
			// where chrome-hiding modes stay off (the fail-closed
			// downgrade) until the desktop app runs. The appliance case is
			// read off the controller pages.Init actually wired — the one
			// fact that decides where exit-to-os and apply really go.
			// Nil-safe for bare-Deps tests.
			"shellAttached":      shellAttached,
			"piKioskAppliance":   piKioskAppliance,
			"barcodeSymbologies": barcodeSymbologies,
			// ADR-0088, ut-docs#1913: the sidebar's resolved order/label/
			// grouping (core defaults + any active `layout` plugin's
			// Settings-slot amendments), grouped by category (ut-docs#3090)
			// — see settingsnav's own doc comment for why this resolves the
			// sidebar and its categories only, not the on-page card
			// content/order.
			"settingsNav": settingsNav,
			// ut-docs#7646: one drawn icon per distinct name in the rows,
			// cloned into each tree row by the page script.
			"settingsNavIcons": settingsNavIconSprite(settingsNav),
			"settingsTmpl":     settingsTemplateViewFor(locale, shopType, isManager, tmpl != nil),
			// S7: the Shop type card body, the 7 day undo banner, the status line after an undo.
			"shopTypePanel":      shopTypePanelFor(r.Context(), d, r, locale),
			"shopTypeBanner":     shopTypeUndoBannerFor(d, r, locale),
			"templateOffer":      templateOfferFor(r, d, locale),
			"shopTypeUndoneNote": shopTypeUndoneNotice(r.Context(), d, r, locale),
			"pluginSections":     pluginSections,
			// ut-docs#3090: the landing grid's category tiles, built from
			// the SAME filtered rows so a category whose every section is
			// gated out for this session gets no tile.
			"settingsCategories": settingsCategoryTiles(settingsCategoriesFor(r.Context(), d, locale, settingsNav)),
			// ut-docs#2981: shop-wide regions render read-only while this
			// additional till cannot reach its main till.
			"lockedRegions": lockedSettingsRegions(r.Context(), d),
			// ut-docs#4720: the cloud-terms accept step / accepted line.
			"terms": termsView(r.Context(), d, locale),
			// ADR-0289: the fixed row while a terms change notice is unread.
			"termsNotice": termsNoticeSettingsRow(r.Context(), d, isManager),
			// ADR-0200: the Privacy card (status, notice, Send usage facts switch).
			"registrationCard": registrationCardView(r, d, isManager),
			// ut-docs#5145: the cloud will not re-register this till yet.
			"registerBlocked": registerBlockedView(r, d, locale),
			"registerFacts":   registerFactsView(r, d, locale),
			"reconnectPanel":  reconnectPanelView(r, d),
			// ADR-0222: the same sentence as the status-bar chip, and the code
			// field open when its button brought the person here.
			"healNotice": healNoticeView(r, d, locale),
			// ut-docs#6959: unknown counts as unclaimed (Claim button stays).
			"storeClaimed": storeHasOwner(r.Context(), d.Settings),
			// ut-docs#7173: the Tills & devices sections that need sync_management
			// render only for a session that has it, and read ?need= / ?refresh=
			// (the old /tills query) from this page's own URL.
			"canTills":     canPerform(d, r, "sync_management"),
			"tillsNeed":    tillsNeedFromQuery(r),
			"tillsRefresh": r.URL.Query().Get("refresh") == "1",
		}
		httpx.Render("ui/pages/settings.html", data)(w, r)
	})

	// GET /ui/settings/window-mode-status (ut-docs#1060): the fragment
	// window_mode_status.html's own root now self-polls, so the Display
	// card's status note stays true after a desktop shell attaches or
	// detaches while Settings is already open, instead of only being
	// correct at the moment of page load. Same auth tier as the rest of
	// /settings (normal signed-in session -- this is nested INSIDE an
	// already-authenticated page, unlike GET /api/window-mode, the shell's
	// own pre-login control channel this deliberately does not touch). No
	// PIN/manager gate: this is the exact same read-only topology fact the
	// full page already shows any signed-in user.
	mux.HandleFunc("GET /ui/settings/window-mode-status", func(w http.ResponseWriter, r *http.Request) {
		shellAttached, piKioskAppliance := windowControlTopology(d)
		httpx.RenderPartial("ui/partials/window_mode_status.html", map[string]any{
			"shellAttached":    shellAttached,
			"piKioskAppliance": piKioskAppliance,
		})(w, r)
	})

	// Preferred payment method: leads the tender UI (ADR-0016 manual mode —
	// the shop's cheaper/house provider is the one-tap default).
	mux.HandleFunc("POST /api/settings/payments-default", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// ParseForm moved ahead of the gate solely so override_pin is
		// readable — it validates nothing, so an already-authorized
		// request is checked exactly as before (ut-docs#796).
		_ = r.ParseForm()
		method := strings.TrimSpace(r.Form.Get("method"))
		// Mutating + audit-writing (ut-docs#796, mechanism ut-docs#557): a
		// denied session gets an in-place PIN re-auth instead of the flat
		// forbidden span.
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/payments-default", "#pay-default-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.payments_default"), method),
				[]elevationHiddenField{{Name: "method", Value: method}}, elev)
			return
		}
		// ut-docs#2791: shop-wide -- through the main till on an
		// additional till (settings_sync_proxy.go).
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{"payments.default_method": method}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", "payments.default_method", "payments_default_changed",
			map[string]any{"method": method})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Cashier tip entry at checkout: the on/off switch and the preset
	// percentages. An unchecked box is an explicit "0" (not unset), because
	// unset means "on for a service shop". Same elevation + audit shape as
	// payments-default.
	mux.HandleFunc("POST /api/settings/payments-tips", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		enabled := "0"
		if v := strings.ToLower(strings.TrimSpace(r.Form.Get("enabled"))); v == "on" || v == "1" || v == "true" {
			enabled = "1"
		}
		rawPresets := strings.TrimSpace(r.Form.Get("presets"))
		presets := ""
		if rawPresets != "" {
			bps := pos.ParseTipPresetList(rawPresets)
			if len(bps) == 0 {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(httpx.T(locale, "settings.payments.tip_presets_invalid")))
				return
			}
			presets = pos.FormatTipPresets(bps)
		} else {
			presets = pos.TipPresetsDefault
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/payments-tips", "#pay-tips-msg",
				httpx.T(locale, "elevation.summary.payments_tips"),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}, {Name: "presets", Value: rawPresets}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{common.KeyTipsEnabled: enabled, common.KeyTipPresets: presets}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", common.KeyTipsEnabled, "payments_tips_changed",
			map[string]any{"enabled": enabled, "presets": presets})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// How long the card machine may wait for the customer (ut-docs#8740):
	// 2, 3 or 4 minutes, shop-wide. The plugin runtime reads the stored value
	// at each card payment (data.CardWait); nothing is cached here. Same
	// elevation + audit shape as payments-tips.
	mux.HandleFunc("POST /api/settings/payments-card-wait", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		rawMinutes := strings.TrimSpace(r.Form.Get("minutes"))
		n, err := strconv.Atoi(rawMinutes)
		if err != nil || n < data.CardWaitMinutesMin || n > data.CardWaitMinutesMax {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(httpx.T(locale, "settings.payments.card_wait_invalid")))
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/payments-card-wait", "#pay-card-wait-msg",
				httpx.T(locale, "elevation.summary.payments_card_wait"),
				[]elevationHiddenField{{Name: "minutes", Value: rawMinutes}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.CardWaitMinutesKey: strconv.Itoa(n)}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.CardWaitMinutesKey, "payments_card_wait_changed",
			map[string]any{"minutes": n})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Show or hide the plain Card button beside a connected card terminal (ut-docs#8985).
	mux.HandleFunc("POST /api/settings/payments-plain-card", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		on := "0"
		if r.Form.Get("on") == "1" {
			on = "1"
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/payments-plain-card", "#pay-plain-card-msg",
				httpx.T(locale, "elevation.summary.payments_plain_card"), []elevationHiddenField{{Name: "on", Value: on}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.PlainCardButtonKey: on}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.PlainCardButtonKey, "payments_plain_card_changed", map[string]any{"on": on == "1"})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Order-number scheme (ut-docs#1817): how NextDisplayNo counts the
	// short, customer-facing order number -- a SEPARATE setting from
	// receipt_no, which this never touches. Same elevation+audit shape as
	// payments-default just above.
	mux.HandleFunc("POST /api/settings/order-no-scheme", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		scheme := strings.TrimSpace(r.Form.Get("scheme"))
		if scheme != data.DisplayNoSchemeTradingPeriodReset && scheme != data.DisplayNoSchemeLifetimeNoReset {
			http.Error(w, "scheme must be trading_period_reset or lifetime_no_reset", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/order-no-scheme", "#order-no-scheme-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.order_no_scheme"), httpx.T(locale, "settings.order_no.scheme_"+scheme)),
				[]elevationHiddenField{{Name: "scheme", Value: scheme}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.SaleDisplayNoSchemeKey: scheme}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.SaleDisplayNoSchemeKey, "order_no_scheme_changed",
			map[string]any{"scheme": scheme})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Dine-in/takeaway prompt placement (ut-docs#2282): WHEN/WHERE the sale
	// screen asks the cashier -- top of basket (always visible, the
	// pre-this-card default), before the first item lands in an empty
	// basket, deferred until Pay, or never ("off", ut-docs#3632: a shop
	// with no eat-in). Same elevation+audit shape as
	// order-no-scheme just above, and the same live-republish-after-write
	// pattern as display-mode (further down this file): the setting must
	// take effect on THIS till immediately, not just after a restart.
	mux.HandleFunc("POST /api/settings/order-type-prompt", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		if !validOrderTypePromptMode(mode) {
			http.Error(w, "mode must be top, before_item, at_pay, or off", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/order-type-prompt", "#order-type-prompt-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.order_type_prompt"), httpx.T(locale, "settings.order_type_prompt.mode_"+mode)),
				[]elevationHiddenField{{Name: "mode", Value: mode}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.OrderTypePromptModeKey: mode}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		httpx.InitOrderTypePromptMode(mode)
		settingsAudit(r, posRepo, elev, "settings", data.OrderTypePromptModeKey, "order_type_prompt_changed",
			map[string]any{"mode": mode})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Per-provider fee rules (B4): percent + fixed per transaction, feeding
	// the checkout cost hints. Stored as JSON per method.
	mux.HandleFunc("POST /api/settings/payments-fee", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// Validate BEFORE checking elevation (permission_settings_page.go's
		// reviewed convention, ut-docs#557): burning a manager's live PIN
		// entry on a request that was always going to reject is a needless
		// cost.
		_ = r.ParseForm()
		method := strings.TrimSpace(r.Form.Get("method"))
		if method == "" {
			fmt.Fprintf(w, `<span class="error">✗ method</span>`)
			return
		}
		// ut-docs#2954: the percent reads a decimal comma ("1,5") too, and a
		// malformed one is refused -- ParseFloat's ignored error used to
		// store "1,5" as 0%. Empty stays 0.
		var bp int64
		var pctErr error
		if pctRaw := strings.TrimSpace(r.Form.Get("percent")); pctRaw != "" {
			bp, pctErr = httpx.ParsePercentBP(pctRaw)
		}
		// ut-docs#2925: the fixed fee is money -- ParseMoneyMajor accepts a
		// decimal comma ("0,30") and refuses a malformed amount, which
		// ParseFloat's ignored error used to store as 0. Empty stays 0.
		fixedRaw := strings.TrimSpace(r.Form.Get("fixed"))
		var fixedMinor int64
		var fixedErr error
		if fixedRaw != "" {
			fixedMinor, fixedErr = httpx.ParseMoneyMajorIn(fixedRaw, httpx.ActiveCurrency().Decimals, httpx.ResolveLocale(w, r))
		}
		if pctErr != nil || fixedErr != nil || bp > 10000 {
			fmt.Fprintf(w, `<span class="error">✗ range</span>`)
			return
		}
		// Mutating + audit-writing (ut-docs#796): in-place PIN re-auth
		// instead of the flat forbidden span. Numbers pre-formatted in Go
		// so every locale's summary string takes plain %s args.
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/payments-fee", "#fee-msg-"+method,
				fmt.Sprintf(httpx.T(locale, "elevation.summary.payments_fee"), method,
					formatBPAsPercent(bp), httpx.FormatMajorPlain(fixedMinor, httpx.ActiveCurrency().Decimals)),
				[]elevationHiddenField{
					{Name: "method", Value: method},
					{Name: "percent", Value: r.Form.Get("percent")},
					{Name: "fixed", Value: r.Form.Get("fixed")},
				}, elev)
			return
		}
		raw, _ := json.Marshal(map[string]int64{
			"bp":    bp,
			"fixed": fixedMinor,
		})
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{"payments.fee." + method: string(raw)}); err != nil {
			if !respondSettingsSyncFragment(w, r, err) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", "payments.fee."+method, "payments_fee_changed",
			map[string]any{"method": method, "percent_bp": bp, "fixed_minor": fixedMinor})
		fmt.Fprintf(w, `<span>✓ %s</span>`, httpx.T(locale, "plugins.settings.saved"))
	})

	// Immediate marketplace registration attempt (the Settings card's
	// the (removed) registration button). Registration also runs automatically in the
	// background; this just gives the operator a button and instant feedback.
	// "Claim this store" (ADR-0013 layer 2): mint a short-lived claim code
	// on the marketplace and show it with the redemption link. The owner
	// signs in with their Universal Till ID and enters the code.
	mux.HandleFunc("POST /api/enrol/claim-code", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// ut-docs#865: same checkOrElevate/InsertAuditElevated mechanism as
		// #796 — a denied session gets an in-place PIN re-auth instead of the
		// flat forbidden span. No other form fields, so ParseForm only reads
		// override_pin.
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/enrol/claim-code", "#claim-code-msg",
				httpx.T(locale, "elevation.summary.enrol_claim_code"), nil, elev)
			return
		}
		info, err := enroll.ClaimCode(r.Context(), d.Cfg)
		if err != nil {
			// Same rule as an explicit operator registration (ut-docs#3861, #3990): the raw
			// reason — the cloud's English JSON, which can name why the shop
			// is refused — is logged, never rendered.
			logging.L().Warnf("claim code failed: %v", err)
			key := "settings.enrol.claim_failed"
			switch {
			case enroll.IsServiceRefused(err):
				key = "settings.enrol.service_unavailable"
			case errors.Is(err, enroll.ErrTillNotRegistered):
				key = "settings.enrol.not_registered"
			default:
				// A 401 is the cloud refusing this till's credential, not a
				// network problem: say so, and tell the heal engine (it probes
				// first, so a stray 401 never rotates anything).
				var he *enroll.RegisterHTTPError
				if errors.As(err, &he) && he.Status == http.StatusUnauthorized {
					key = "settings.enrol.claim_unauthorized"
					switch he.Code {
					case "unauthorized", "token_retired", "device_revoked":
						credheal.Report(credheal.Signal{Source: "claim", Code: he.Code})
					}
				}
			}
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(httpx.T(locale, key)))
			return
		}
		settingsAudit(r, posRepo, elev, "enrollment", "-", "claim_code_generated", nil)
		// ADR-0200: the operator is claiming this shop, so it is no longer a
		// merely auto-registered till (its check-ins may carry the names).
		enroll.MarkOperatorClaimed(r.Context(), d.Settings)
		// ADR-0148 §2: check in for the code's lifetime, so a claim (and a
		// paid plan behind it) reaches this till without a background poll.
		requestOperatorCheckin(d, claimCheckinWindow)
		// ADR-0194 §2.3 (ut-docs#6401): on Google Play and App Store builds the
		// claim URL leads to an account area with checkout, so it is never
		// rendered: the code shows as plain text with instructions for
		// another device. No link, no QR. info.ClaimURL is dropped here.
		if !accountLinkOutAllowed() {
			fmt.Fprintf(w,
				`<div class="claim-code-box" data-testid="claim-code-text-only"><p>%s <strong class="claim-code">%s</strong></p>`+
					`<p>%s</p><div class="muted">%s</div></div>`,
				html.EscapeString(httpx.T(locale, "settings.enrol.claim_store_code")),
				html.EscapeString(info.Code),
				html.EscapeString(httpx.T(locale, "settings.enrol.claim_store_how")),
				html.EscapeString(httpx.T(locale, "settings.enrol.claim_expires")))
			return
		}
		// QR of the claim URL: the owner scans it and claims FROM THEIR
		// PHONE — the only escape hatch on shells that can't open an
		// external browser (Pi kiosk, windows/linux webview).
		qrHTML := ""
		if png, err := qrcode.Encode(info.ClaimURL, qrcode.Medium, 180); err == nil {
			qrHTML = fmt.Sprintf(
				`<div class="claim-qr"><img src="data:image/png;base64,%s" alt="" width="180" height="180">`+
					`<div class="muted">%s</div></div>`,
				base64.StdEncoding.EncodeToString(png),
				html.EscapeString(httpx.T(locale, "settings.enrol.claim_scan")))
		}
		fmt.Fprintf(w,
			`<div class="claim-code-box"><div class="claim-code">%s</div>`+
				`<div class="muted">%s</div>`+
				`<a href="%s" target="_blank" rel="noopener">%s</a>%s</div>`,
			html.EscapeString(info.Code),
			html.EscapeString(httpx.T(locale, "settings.enrol.claim_expires")),
			html.EscapeString(info.ClaimURL),
			html.EscapeString(httpx.T(locale, "settings.enrol.claim_open")),
			qrHTML)
	})

	// "Reconnect this till" (ADR-0116 D6, ut-docs#5145): a registered till of an
	// ownerless shop whose cloud sign-in was refused proves its approval key and
	// gets a new credential in the SAME shop. An operator action (a locked-out
	// till never re-registers on its own); elevation-wired like an explicit operator registration.
	// Always-200 HTMX shape; the raw cloud text is logged, never rendered, and a
	// refusal leaves the till exactly as it was.
	mux.HandleFunc("POST /api/enrol/reconnect", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		// Hidden AND server-refused outside the anonymous lock-out, the same
		// gate as new-shop (Fable review M2): a healthy till or one of a
		// claimed shop never reaches the cloud from here.
		if !tillLockedOutAnonymous(r.Context(), d) {
			fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, reconnectRefusalKey(r.Context(), d))))
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/enrol/reconnect", "#reconnect-msg",
				httpx.T(locale, "elevation.summary.enrol_reconnect"), nil, elev)
			return
		}
		status, err := enroll.Reconnect(r.Context(), d.Cfg, d.Settings)
		if err != nil {
			logging.L().Warnf("enrol reconnect failed: %v", err)
			if _, live := enroll.IsDeviceLive(err); live {
				fmt.Fprintf(w, `<span class="muted" tabindex="-1">%s</span>`, reconnectResultHTML(locale, err))
				return
			}
			fmt.Fprintf(w, `<span class="error" tabindex="-1">❌ %s</span>`, reconnectResultHTML(locale, err))
			return
		}
		clearAuthLockout()
		settingsAudit(r, posRepo, elev, "enrollment", status.StoreID, "reconnected", map[string]any{"store_id": status.StoreID})
		requestOperatorCheckin(d, operatorCheckinWindow) // ADR-0148 §2
		fmt.Fprintf(w, `<span role="status" tabindex="-1">✅ %s</span>`, html.EscapeString(httpx.T(locale, "settings.till_registration.reconnect_ok")))
	})

	// "Register as a new shop" (ADR-0116 D6, ut-docs#5145, ut-docs#6424): the
	// cloud is asked first; only a 2xx wipes the old identity and saves the new
	// one. Not undoable, so it asks first (confirm, then elevate, as POST
	// /api/enrol/pair). Any failure leaves the till exactly as it was.
	mux.HandleFunc("POST /api/enrol/new-shop", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		if !tillLockedOutAnonymous(r.Context(), d) {
			fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, reconnectRefusalKey(r.Context(), d))))
			return
		}
		if r.Form.Get("confirm_new_shop") != "1" {
			renderConfirmPrompt(w, r, confirmPrompt{
				Action:    "/api/enrol/new-shop",
				HxTarget:  "#new-shop-msg",
				Title:     httpx.T(locale, "settings.till_registration.new_shop_title"),
				Body:      httpx.T(locale, "settings.till_registration.new_shop_confirm"),
				Confirm:   httpx.T(locale, "settings.till_registration.new_shop_yes"),
				HelpTopic: "claim",
				Danger:    true,
				Hidden:    []elevationHiddenField{{Name: "confirm_new_shop", Value: "1"}},
			})
			return
		}
		// Irreversible and the panel is manager-only: a step-up, so even a
		// manager session proves a PIN and the request is same-origin (L3).
		elev := checkStepUp(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome != elevated {
			renderElevationPrompt(w, r, "/api/enrol/new-shop", "#new-shop-msg",
				httpx.T(locale, "elevation.summary.enrol_new_shop"),
				[]elevationHiddenField{{Name: "confirm_new_shop", Value: "1"}}, elev)
			return
		}
		oldStore := enroll.CurrentStatus().StoreID
		status, err := enroll.StartAsNewStore(r.Context(), d.Cfg, d.Settings)
		if errors.Is(err, enroll.ErrNewShopKeyLater) {
			// Registered, but the follow-up signing-key fetch failed: the till
			// IS in the new shop. Same as success; the key is fetched again by
			// the next plugin action.
			logging.L().Warnf("enrol new shop: registered, signing key fetch failed: %v", err)
			clearAuthLockout()
			settingsAudit(r, posRepo, elev, "enrollment", status.StoreID, "new_shop_registered", map[string]any{"old_store_id": oldStore, "store_id": status.StoreID})
			requestOperatorCheckin(d, operatorCheckinWindow) // ADR-0148 §2
			fmt.Fprintf(w, `<span role="status" tabindex="-1">✅ %s %s</span>`,
				html.EscapeString(httpx.T(locale, "settings.till_registration.new_shop_ok")),
				html.EscapeString(httpx.T(locale, "settings.till_registration.new_shop_key_later")))
			return
		}
		if err != nil {
			// Refused, busy, offline or answered with a failure: the till is
			// unchanged, so nothing is reported as reset or audited as reset.
			logging.L().Warnf("enrol new shop failed, nothing changed: %v", err)
			fmt.Fprintf(w, `<span class="error" tabindex="-1">❌ %s</span>`, reconnectResultHTML(locale, err))
			return
		}
		clearAuthLockout()
		settingsAudit(r, posRepo, elev, "enrollment", status.StoreID, "new_shop_registered", map[string]any{"old_store_id": oldStore, "store_id": status.StoreID})
		requestOperatorCheckin(d, operatorCheckinWindow) // ADR-0148 §2
		fmt.Fprintf(w, `<span role="status" tabindex="-1">✅ %s</span>`, html.EscapeString(httpx.T(locale, "settings.till_registration.new_shop_ok")))
	})

	// ut-docs#4792: a till that registered before the terms step (or through
	// a plugin install) accepts the cloud terms here, or re-sends an
	// acceptance the cloud has not received. Same always-200 HTMX shape as
	// POST /api/enrol/now; offline it only shows a message - the acceptance
	// stays on the till and the button retries. Never touches checkout.
	mux.HandleFunc("POST /api/enrol/terms", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		status := enroll.CurrentStatus()
		if !status.Registered {
			// A replica registered through its main till has no store token
			// of its own, so there is nothing for it to send.
			fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, "settings.enrol.not_registered")))
			return
		}
		// Validated BEFORE checkOrElevate, like /api/enrol/now: a request
		// that would be refused must not burn an approver's PIN.
		ticked, done := termsBox(w, r, d, locale)
		if done {
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/enrol/terms", "#terms-msg",
				httpx.T(locale, "elevation.summary.enrol_terms"),
				[]elevationHiddenField{{Name: "accept_terms", Value: r.Form.Get("accept_terms")}, {Name: "dpa_version", Value: r.Form.Get("dpa_version")}}, elev)
			return
		}
		if ticked {
			if err := takeTermsBox(r.Context(), d, elev, locale); err != nil {
				logging.L().Errorf("enrol terms: record terms acceptance: %v", err)
				fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, "settings.error.save_failed")))
				return
			}
		}
		if err := enroll.SendTermsAcceptance(r.Context(), d.Cfg, d.Settings); err != nil {
			// The raw reason (the cloud's English JSON or a transport error
			// naming the endpoint) is logged, never rendered (ut-docs#3861).
			logging.L().Warnf("enrol terms send failed: %v", err)
			key := "settings.enrol.terms.send_failed"
			switch {
			case errors.Is(err, enroll.ErrTermsChanged):
				key = "settings.enrol.terms.changed"
				requestOperatorCheckin(d, operatorCheckinWindow) // asks again with the new version
			case enroll.IsServiceRefused(err):
				key = "settings.enrol.service_unavailable"
			case errors.Is(err, enroll.ErrTillNotRegistered):
				key = "settings.enrol.not_registered"
			}
			fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, key)))
			return
		}
		settingsAudit(r, posRepo, elev, "enrollment", status.StoreID, "terms_accepted", map[string]any{"terms_version": enroll.TermsVersion})
		line, _ := termsView(r.Context(), d, locale)["line"].(string)
		// The out-of-band swap removes the accept box and button now that
		// there is nothing left to do.
		fmt.Fprintf(w, `<span>✅ %s</span><div id="terms-block" hx-swap-oob="true" hidden></div>`, html.EscapeString(line))
	})

	// "Check for a paid plan" (ADR-0148 §2, ut-docs#3615): only a paid store
	// checks in periodically, so an unpaid till learns that the shop moved
	// to a paid plan only when an operator asks. This opens the short
	// operator check-in window and kicks the loop; the check-in caches the
	// cloud's entitlement block, and a paid answer turns the periodic loop
	// on. Same always-200 HTMX shape and elevation gate as POST
	// /api/enrol/now.
	mux.HandleFunc("POST /api/enrol/check-plan", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/enrol/check-plan", "#check-plan-msg",
				httpx.T(locale, "elevation.summary.enrol_check_plan"), nil, elev)
			return
		}
		// A till that cannot check in itself — not registered, or a
		// replica registered through its main till (no store token of its
		// own) — says so instead of "Checking…" for a check-in that never
		// runs (tick needs the same three fields).
		if !enroll.HasCredentials(d.Cfg) {
			key := "settings.enrol.not_registered"
			if enroll.CurrentStatus().ViaMainTill {
				key = "settings.enrol.registered_via_main"
			}
			fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, key)))
			return
		}
		requestOperatorCheckin(d, operatorCheckinWindow)
		settingsAudit(r, posRepo, elev, "enrollment", "-", "check_plan_requested", nil)
		fmt.Fprintf(w, `<span>✅ %s</span>`, html.EscapeString(httpx.T(locale, "settings.enrol.check_plan_sent")))
	})

	// "Pair with a shop" (ADR-0116 D5/D6, ut-docs#3523): the owner mints a
	// pairing code in their cloud account; this till clears its own cloud
	// identity, takes a fresh device id and pairs with that shop. Same
	// always-200 HTMX shape and elevation gate as POST /api/enrol/now. The
	// code is a credential: never logged or audited (the audit row carries
	// the store id only).
	mux.HandleFunc("POST /api/enrol/pair", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = r.ParseForm()
		code := strings.TrimSpace(r.Form.Get("code"))
		// Refusals Pair makes before touching the identity come first, so
		// neither the confirmation nor a manager PIN is spent on a request
		// that will be refused (ut-docs#3557).
		if err := enroll.PairPrecheck(r.Context(), d.Cfg, d.Settings, code); err != nil {
			writePairError(w, locale, err)
			return
		}
		// ADR-0248: only the rejoin confirmation's button sends confirm_rejoin=1
		// with the device id the cloud named; a stale field alone does nothing.
		rejoinID := ""
		rejoinConfirmed := r.Form.Get("confirm_rejoin") == "1"
		if rejoinConfirmed {
			rejoinID = strings.TrimSpace(r.Form.Get("rejoin_device_id"))
			if rejoinID == "" || len(rejoinID) > maxReplaceTargetLen {
				writePairError(w, locale, errors.New("rejoin target missing"))
				return
			}
		}
		confirmed := r.Form.Get("confirm_replace") == "1" || rejoinConfirmed
		// ut-docs#3557: Pair clears this till's identity before the cloud
		// judges the code, so on a till with a working connection a wrong
		// code leaves it disconnected. Ask first (confirm, then elevate:
		// like POST /api/settings/display-mode). The gate is re-read on
		// every POST; confirm_replace never skips elevation.
		if !confirmed && pairReplacesWorkingConnection(r, d) {
			shop := kioskShopName(r.Context(), d)
			if shop == "" || config.IsPlaceholderStoreName(shop) {
				shop = enroll.CurrentStatus().StoreID
			}
			// ut-docs#5127 UT-1b: where the cloud moves tills, pairing asks
			// to MOVE this till (with its history) into the code's shop
			// rather than replacing its connection; say that instead.
			titleKey, bodyKey, confirmKey := "settings.enrol.pair_replace_title", "settings.enrol.pair_replace_body", "settings.enrol.pair_replace_confirm"
			if enroll.PairWouldMove(r.Context(), d.Cfg, d.Settings) {
				titleKey, bodyKey, confirmKey = "settings.move.confirm_title", "settings.move.confirm_body", "settings.move.confirm_btn"
			}
			// FSI..PDI keep the shop name and the code in their own
			// direction inside an RTL (or LTR) sentence, so the typo check
			// the dialog exists for reads true.
			renderConfirmPrompt(w, r, confirmPrompt{
				Action:   "/api/enrol/pair",
				HxTarget: "#pair-msg",
				Title:    httpx.T(locale, titleKey),
				Body: fmt.Sprintf(httpx.T(locale, bodyKey),
					bidiIsolate(stripBidiControls(shop)), bidiIsolate(unbreakableCode(stripBidiControls(code)))),
				Confirm:   httpx.T(locale, confirmKey),
				HelpTopic: "claim",
				Danger:    true,
				Hidden: []elevationHiddenField{
					{Name: "code", Value: code},
					{Name: "confirm_replace", Value: "1"},
				},
			})
			return
		}
		elev := checkOrElevate(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			// The dialog's form is the retry, so it carries the code (and
			// the confirmation, when it was given).
			hidden := []elevationHiddenField{{Name: "code", Value: code}}
			if r.Form.Get("confirm_replace") == "1" {
				hidden = append(hidden, elevationHiddenField{Name: "confirm_replace", Value: "1"})
			}
			if rejoinConfirmed {
				hidden = append(hidden, elevationHiddenField{Name: "confirm_rejoin", Value: "1"}, elevationHiddenField{Name: "rejoin_device_id", Value: rejoinID})
			}
			renderElevationPrompt(w, r, "/api/enrol/pair", "#pair-msg",
				httpx.T(locale, "elevation.summary.enrol_pair"), hidden, elev)
			return
		}
		var status enroll.Status
		var err error
		if rejoinID != "" {
			status, err = enroll.PairRejoin(r.Context(), d.Cfg, d.Settings, code, rejoinID)
		} else {
			status, err = enroll.Pair(r.Context(), d.Cfg, d.Settings, code)
		}
		var rjConfirm *enroll.RejoinConfirmError
		if errors.As(err, &rjConfirm) {
			if rejoinID != "" || enroll.IsReplicaTill(r.Context(), d.Settings) {
				// Confirmed but the cloud answered "confirm" again, or a replica
				// cannot take a main identity: never loop on the prompt.
				key := "setup.cloud.error.rejoin_unsupported"
				if rejoinID == "" {
					key = "tills.pair.rejoin.error_replica"
				}
				fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, key)))
				return
			}
			renderRejoinSettingsConfirm(w, r, d, locale, code, rjConfirm)
			return
		}
		var pendingMove *enroll.MovePendingError
		if errors.As(err, &pendingMove) {
			// ut-docs#5127 UT-1b: the cloud recorded the move; it waits for
			// a fresh manager/admin PIN on the approval page. The till is
			// still in its shop, selling as before.
			id := pendingMove.Move.MoveID
			settingsAudit(r, posRepo, elev, "enrollment", id, "move_requested", map[string]any{"target_store": pendingMove.Move.TargetStore})
			w.Header().Set("HX-Redirect", "/settings/cloud/move/"+id)
			fmt.Fprintf(w, `<span>%s <a href="/settings/cloud/move/%s">%s</a></span>`,
				html.EscapeString(httpx.T(locale, "settings.move.pending_msg")), html.EscapeString(id),
				html.EscapeString(httpx.T(locale, "settings.move.notice_review")))
			return
		}
		if err != nil {
			writePairError(w, locale, err)
			return
		}
		if !status.Registered {
			fmt.Fprintf(w, `<span class="error">❌ %s: %s</span>`,
				html.EscapeString(httpx.T(locale, "settings.enrol.pair_failed")),
				html.EscapeString(httpx.T(locale, "settings.enrol.not_registered")))
			return
		}
		if rejoinID != "" {
			// ADR-0248: audited by device and store only, never the code.
			settingsAudit(r, posRepo, elev, "enrollment", rejoinID, "rejoined", map[string]any{"store_id": status.StoreID, "device_id": rejoinID})
			promoteDeferredNextSteps(r.Context(), d)
			requestOperatorCheckin(d, operatorCheckinWindow)
			fmt.Fprintf(w, `<span>✅ %s</span>`, html.EscapeString(fmt.Sprintf(httpx.T(locale, "tills.pair.rejoin.done"), enroll.DeviceName(r.Context(), d.Settings))))
			return
		}
		settingsAudit(r, posRepo, elev, "enrollment", status.StoreID, "paired", map[string]any{"store_id": status.StoreID})
		// No new Next steps card here (ut-docs#5333, design-5058 N5): a till with
		// its own history keeps its staff/PINs, devices, stock and products, so
		// every line would be false. Only a card the wizard deferred (its cloud
		// commit failed on a brand-new till) is promoted.
		promoteDeferredNextSteps(r.Context(), d)
		requestOperatorCheckin(d, operatorCheckinWindow) // ADR-0148 §2
		fmt.Fprintf(w, `<span>✅ %s <code>%s</code></span>`,
			html.EscapeString(httpx.T(locale, "settings.enrol.pair_success")), html.EscapeString(status.StoreID))
	})

	// The store's fleet: every till registered under this store. Lazy-loaded
	// (a marketplace call) so it never blocks the settings page; failure just
	// shows "unavailable" — offline-first.
	mux.HandleFunc("GET /api/enrol/devices", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if !canPerform(d, r, "settings") {
			fmt.Fprintf(w, `<span class="muted">%s</span>`, httpx.T(locale, "settings.enrol.forbidden"))
			return
		}
		devices, err := enroll.Fleet(r.Context(), d.Cfg)
		if err != nil {
			fmt.Fprintf(w, `<span class="muted">%s</span>`, httpx.T(locale, "settings.enrol.fleet_unavailable"))
			return
		}
		if len(devices) == 0 {
			fmt.Fprintf(w, `<span class="muted">%s</span>`, httpx.T(locale, "settings.enrol.fleet_empty"))
			return
		}
		var b strings.Builder
		fmt.Fprintf(&b, `<p class="muted">%s (%d)</p><ul style="margin:.2rem 0; padding-inline-start:1.1rem">`,
			httpx.T(locale, "settings.enrol.fleet_title"), len(devices))
		for _, dev := range devices {
			name := dev.Name
			if name == "" {
				name = dev.DeviceID
			}
			fmt.Fprintf(&b, `<li>%s <code class="muted">%s</code></li>`,
				html.EscapeString(name), html.EscapeString(shortDeviceID(dev.DeviceID)))
		}
		b.WriteString(`</ul>`)
		_, _ = w.Write([]byte(b.String()))
	})

	mux.HandleFunc("POST /api/settings/power-pin", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			http.Error(w, "manager only", http.StatusForbidden)
			return
		}
		_ = r.ParseForm()
		value := strings.TrimSpace(r.Form.Get("value"))
		if value != "" && value != "on" && value != "off" {
			http.Error(w, "value must be empty, on or off", http.StatusBadRequest)
			return
		}
		if err := d.Settings.Set(r.Context(), "security.power_pin", value); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		settingsAudit(r, posRepo, elevationCheck{Outcome: allowed, ActorID: settingsActorID(r)}, "settings", "security.power_pin", "power_pin_setting_changed", map[string]any{"value": value})
		w.WriteHeader(http.StatusNoContent)
	})

	// Idle auto-lock window (docs: pos-auth.md). Manager/admin only — an
	// unattended till's security posture is not a cashier decision.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796) — range
	// validation runs BEFORE elevation (established convention: a value that
	// would be rejected anyway must not burn an approver's live PIN entry).
	mux.HandleFunc("POST /api/settings/idle-lock", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		n, err := strconv.Atoi(strings.TrimSpace(r.Form.Get("minutes")))
		if err != nil || n < 0 || n > 480 {
			http.Error(w, "minutes must be between 0 and 480", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			label := httpx.T(locale, "settings.idle_lock.off")
			if n != 0 {
				label = fmt.Sprintf("%d %s", n, httpx.T(locale, "settings.idle_lock.minutes"))
			}
			renderElevationPrompt(w, r, "/api/settings/idle-lock", "#idle-lock-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.idle_lock"), label),
				[]elevationHiddenField{{Name: "minutes", Value: r.Form.Get("minutes")}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.IdleLockMinutes = n
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		d.AuthSvc.SetIdleLockMinutes(n)
		if !auth.Disabled(os.Getenv("UT_AUTH")) {
			httpx.InitIdleLock(n)
		}
		settingsAudit(r, posRepo, elev, "settings", common.KeyIdleLock, "idle_lock_changed", map[string]any{"minutes": n})
		settingsRespondSaved(w, r, elev)
	})

	// Self-order kiosk idle-reset window (ADR-0020): distinct from the
	// idle-lock above — the kiosk route is auth-exempt (no session to
	// revoke), so this is purely a client-side "reload to the start
	// screen" timer, read at render time. Manager/admin only.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796), same
	// validation-before-elevation ordering as idle-lock above.
	mux.HandleFunc("POST /api/settings/kiosk-idle-reset", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		n, err := strconv.Atoi(strings.TrimSpace(r.Form.Get("seconds")))
		if err != nil || n < 0 || n > 600 {
			http.Error(w, "seconds must be between 0 and 600", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			label := httpx.T(locale, "settings.kiosk_idle_reset.off")
			if n != 0 {
				label = fmt.Sprintf("%d %s", n, httpx.T(locale, "settings.kiosk_idle_reset.seconds"))
			}
			renderElevationPrompt(w, r, "/api/settings/kiosk-idle-reset", "#kiosk-idle-reset-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.kiosk_idle_reset"), label),
				[]elevationHiddenField{{Name: "seconds", Value: r.Form.Get("seconds")}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.KioskIdleResetSeconds = n
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyKioskIdleReset, "kiosk_idle_reset_changed", map[string]any{"seconds": n})
		settingsRespondSaved(w, r, elev)
	})

	// Self-order kiosk payment mode (ut-docs#582): "kiosk" (default --
	// ADR-0020's card/contactless payment picker) or "counter" ("pay at
	// counter" -- the kiosk takes the order and sends it to the kitchen but
	// never charges anything; a human takes payment at the till
	// afterwards, so counter-mode checkout creates no sale/payment row at
	// all -- see internal/data/kiosk_counter_orders_repo.go). Manager/admin
	// only, same elevation gate as every other kiosk setting on this page.
	// ut-docs#865: checkOrElevate/InsertAuditElevated, same validation-
	// before-elevation ordering as kiosk-idle-reset just above.
	mux.HandleFunc("POST /api/settings/kiosk-payment-mode", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		switch mode {
		case common.KioskPaymentModeKiosk, common.KioskPaymentModeCounter:
		default:
			http.Error(w, "mode must be kiosk or counter", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/kiosk-payment-mode", "#kiosk-payment-mode-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.kiosk_payment_mode"), httpx.T(locale, "settings.kiosk.payment_mode."+mode)),
				[]elevationHiddenField{{Name: "mode", Value: mode}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.KioskPaymentMode = mode
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyKioskPaymentMode, "kiosk_payment_mode_changed", map[string]any{"mode": mode})
		settingsRespondSaved(w, r, elev)
	})

	// Window mode (ut-docs#608 scaffold, #883 for the Pi kiosk path): stores
	// the till's window/process display mode AND applies it via WindowCtl.
	// Real OS effect today: the Pi headless kiosk (#883, immediately, no
	// restart) and the Linux desktop shell (immediately, in attach AND
	// spawn mode, over the shell's polled control channel — ADR-0064,
	// ut-docs#1039; ut-docs#882's env-handed channel survives as the
	// spawn-mode fallback for a shell too old to poll, and #611's
	// next-launch apply still covers a shell that isn't running at all).
	// Still scaffolding-only on macOS (#609) and Windows (#610): their
	// shells have no real applyWindowMode, so they never claim control=live
	// and GET /api/window-mode serves them "normal" for the chrome-hiding
	// modes (the ADR-0064 fail-closed downgrade) — a toggle there is
	// accepted (204) and persists, but the window deliberately stays
	// normal, never a fullscreen it can't leave.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796),
	// validation before elevation as elsewhere in this file.
	mux.HandleFunc("POST /api/settings/window-mode", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		switch mode {
		case "fullscreen", "kiosk", "maximized", "normal":
		default:
			http.Error(w, "mode must be one of fullscreen, kiosk, maximized, normal", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/window-mode", "#window-mode-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.window_mode"), httpx.T(locale, "settings.display.window_mode_"+mode)),
				[]elevationHiddenField{{Name: "mode", Value: mode}}, elev)
			return
		}
		// ut-docs#883: apply BEFORE persisting — on the Pi kiosk path this is
		// what actually flips unitill-kiosk.service; if it fails (e.g. a
		// pre-#883 Pi upgraded without the sudoers grant), the operator sees
		// a clear error and the stored preference never lies about what the
		// OS actually did. That guarantee is real for KioskSystemdWindowController
		// (a synchronous systemctl call that genuinely fails or succeeds) but
		// deliberately not for common.ShellPollWindowController (ADR-0064,
		// the desktop-shell default): its ApplyMode publishes the new live
		// mode and always returns nil — persisting a preference while no
		// shell is attached is legitimate (configure now, launch the shell
		// later), and the window-state endpoint's fail-closed downgrade
		// guarantees a saved-but-unapplied chrome-hiding mode can never
		// become a trap. WindowCtl is set in pages.Init; nil-checked here
		// so bare-Deps tests/helpers that predate ut-docs#608 stay valid,
		// same convention as the exit-to-os handler below.
		wc := d.WindowCtl
		if wc == nil {
			wc = common.NoopWindowController{}
		}
		if err := wc.ApplyMode(mode); err != nil {
			logging.L().Errorf("window mode apply %s: %v", mode, err)
			http.Error(w, "could not apply window mode", http.StatusInternalServerError)
			return
		}
		base := d.CurrentState()
		st := base
		st.WindowMode = mode
		st.WindowModeChanged = true // ut-docs#1555: this save DOES mean to change it
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyWindowMode, "window_mode_changed", map[string]any{"mode": mode})
		settingsRespondSaved(w, r, elev)
	})

	// Launch-on-startup (ut-docs#608 scaffold): stores/surfaces the till's
	// autostart-on-boot preference. OS-level application (ut-docs#611) is
	// deliberately NOT done here: this handler runs inside unitill-pos, a
	// separate OS process from the desktop shell (unitill-desktop) that
	// owns the actual window/autostart mechanism and — critically — is the
	// process actually running as the interactive desktop user (on a .deb
	// install, unitill-pos runs as the unprivileged system user `pos`,
	// which has no meaningful XDG autostart directory of its own). The
	// shell reads this persisted value itself via GET /api/window-mode and
	// reconciles its own autostart entry at its own next launch — the same
	// next-launch semantics window-mode already uses, and for the same
	// reason (#549 explicitly allows either). See GET /api/window-mode
	// (window_state_api.go) and cmd/unitill-desktop/autostart_linux.go.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796). Two
	// separate summary keys (on/off) rather than a %s placeholder — no
	// generic "on"/"off" i18n key exists yet (mirrors eod_settings_enabled/
	// eod_settings_disabled's precedent pair in eod_api.go).
	mux.HandleFunc("POST /api/settings/launch-on-startup", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.launch_on_startup_off"
			if b {
				summaryKey = "elevation.summary.launch_on_startup_on"
			}
			renderElevationPrompt(w, r, "/api/settings/launch-on-startup", "#launch-on-startup-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.LaunchOnStartup = b
		st.LaunchOnStartupChanged = true // ut-docs#1555: this save DOES mean to change it
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyLaunchOnStartup, "launch_on_startup_changed", map[string]any{"enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// ut-docs#1356: whether a fresh catalog-import preview's "derive a
	// barcode from SKU" checkbox (ut-docs#1224, import_page.go) starts
	// pre-ticked for this shop. Same manager-gated, elevation-wired,
	// persist-a-bool shape as launch-on-startup above — this key is read
	// only to choose that checkbox's initial state, never to change what an
	// import/backfill actually does (the operator's own explicit submit
	// always decides that).
	mux.HandleFunc("POST /api/settings/catalog-import-barcode-default", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.catalog_import_barcode_default_off"
			if b {
				summaryKey = "elevation.summary.catalog_import_barcode_default_on"
			}
			renderElevationPrompt(w, r, "/api/settings/catalog-import-barcode-default", "#catalog-import-barcode-default-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}}, elev)
			return
		}
		val := "0"
		if b {
			val = "1"
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.CatalogImportBarcodeFromSKUDefaultKey: val}); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.CatalogImportBarcodeFromSKUDefaultKey, "catalog_import_barcode_default_changed", map[string]any{"enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// ut-docs#3391: whether a pre-packed item's shelf label shows its unit
	// price (per kg / per litre / per item) from its net quantity — Price
	// Marking Order 2004, opt-in because shops of 280 m² or less are exempt.
	// Same manager-gated, elevation-wired, persist-a-bool shape as
	// catalog-import-barcode-default above. Read only by POST
	// /api/print/labels; a weighed item's per-kg line never consults it.
	mux.HandleFunc("POST /api/settings/catalog-pre-pack-unit-price", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.catalog_pre_pack_unit_price_off"
			if b {
				summaryKey = "elevation.summary.catalog_pre_pack_unit_price_on"
			}
			renderElevationPrompt(w, r, "/api/settings/catalog-pre-pack-unit-price", "#catalog-pre-pack-unit-price-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}}, elev)
			return
		}
		val := "0"
		if b {
			val = "1"
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.CatalogPrePackUnitPriceEnabledKey: val}); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.CatalogPrePackUnitPriceEnabledKey, "catalog_pre_pack_unit_price_changed", map[string]any{"enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// ut-docs#7639: shop-wide opt-in for the optional street address on each
	// stock location (read by the Locations page, ut-docs#7469). Same shape as
	// catalog-pre-pack-unit-price above, but stores exactly "true"/"false"
	// because the reader compares against "true".
	mux.HandleFunc("POST /api/settings/locations-address", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.locations_address_off"
			if b {
				summaryKey = "elevation.summary.locations_address_on"
			}
			renderElevationPrompt(w, r, "/api/settings/locations-address", "#locations-address-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}}, elev)
			return
		}
		val := "false"
		if b {
			val = "true"
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{data.LocationsAddressEnabledKey: val}); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.LocationsAddressEnabledKey, "locations_address_changed", map[string]any{"enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// "Sell items without tracking stock" (ut-docs#1843). Same manager-
	// gated, elevation-wired, persist-a-bool shape as launch-on-startup
	// above, but this one changes what the till DOES, not just what it
	// remembers: CompleteSale's stock guard rejects any line whose item
	// has no inventory row (a missing row reads as quantity 0, so 0-1 < 0),
	// and the German pilot merchant's 116-item imported catalogue has no
	// inventory rows at all because his source system says "Track
	// inventory? No" for every one of them. The capability was complete on
	// the server and reachable only by hand-editing the settings table —
	// the same "backend done, no UI" shape as the voucher screens in
	// ut-docs#1832.
	//
	// SaveState-then-SetState (not UpdateState) on purpose, per
	// ut-docs#157: a failed persist must never become the in-memory state
	// and ride along on the next unrelated successful save.
	mux.HandleFunc("POST /api/settings/allow-negative-inventory", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.allow_negative_inventory_off"
			if b {
				summaryKey = "elevation.summary.allow_negative_inventory_on"
			}
			renderElevationPrompt(w, r, "/api/settings/allow-negative-inventory", "#allow-negative-inventory-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "enabled", Value: r.Form.Get("enabled")}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.AllowNegativeInventory = b
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyAllowNegativeInventory, "allow_negative_inventory_changed", map[string]any{"enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// Sell-screen browsing mode (ut-docs#2499): sale.browsing_mode, a
	// closed enum — category_tabs (a grid of category tiles, each opening a
	// popup of that category's every active item with its own search),
	// all_filter_chips (the All grid with category filter chips above it)
	// or strip_overflow (the quick-button category strip with the
	// ut-docs#2307 "…" overflow). Same manager-gated, elevation-wired,
	// 400-on-bad-value, SaveState-then-SetState shape as window-mode above,
	// minus its WindowCtl apply step: internal/ui's ButtonsHTTP.List reads
	// the live RuntimeState on every /ui/buttons render, so the sell
	// screen's next paint picks the new mode up with no restart. This one
	// handler replaced BOTH POST /api/settings/show-all-tab (ut-docs#2294)
	// and POST /api/settings/categories-tab (ut-docs#2283) — their keys are
	// retired outright (see common.KeyBrowsingMode), not kept live beside
	// this.
	mux.HandleFunc("POST /api/settings/browsing-mode", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		switch mode {
		case common.BrowsingModeCategoryTabs, common.BrowsingModeAllFilterChips, common.BrowsingModeStripOverflow:
		default:
			http.Error(w, "mode must be one of category_tabs, all_filter_chips, strip_overflow", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/browsing-mode", "#browsing-mode-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.browsing_mode"), httpx.T(locale, "settings.sell_screen.browsing_mode_"+mode)),
				[]elevationHiddenField{{Name: "mode", Value: mode}}, elev)
			return
		}
		base := d.CurrentState()
		st := base
		st.BrowsingMode = mode
		if err := saveStateThrough(r.Context(), d, elev, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		settingsAudit(r, posRepo, elev, "settings", common.KeyBrowsingMode, "browsing_mode_changed", map[string]any{"mode": mode})
		settingsRespondSaved(w, r, elev)
	})

	// Barcode symbology checklist (ADR-0059 Decision §2, ut-docs#935): one
	// checkbox per catimport/barcode registry entry, persisted immediately
	// via SettingsRepo.SetBarcodeSymbologyEnabled (through the main till on
	// an additional till, ut-docs#2979) — same manager-gated,
	// audit-writing, elevation-wired shape as launch-on-startup above.
	mux.HandleFunc("POST /api/settings/barcode-symbology", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		id := strings.TrimSpace(r.Form.Get("id"))
		sym, ok := barcode.Default().Lookup(id)
		if !ok {
			http.Error(w, "unknown barcode symbology", http.StatusBadRequest)
			return
		}
		b, err := strconv.ParseBool(strings.TrimSpace(r.Form.Get("enabled")))
		if err != nil {
			http.Error(w, "enabled must be a boolean", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			// The elevation summary names the symbology by its localized
			// display name (via the registry's own NameKey, ut-docs#935
			// review finding MINOR 5 — not a hand-rebuilt "barcode.symbology."+id
			// string, which would silently diverge if a future entry's
			// NameKey ever doesn't follow that convention) — the raw id
			// (e.g. "EAN13_WEIGHT_PREFIX2X") is meaningless to an approving
			// manager, the display name is exactly what the checklist
			// itself shows them.
			summaryKey := "elevation.summary.barcode_symbology_off"
			if b {
				summaryKey = "elevation.summary.barcode_symbology_on"
			}
			renderElevationPrompt(w, r, "/api/settings/barcode-symbology", "#barcode-symbologies-msg",
				fmt.Sprintf(httpx.T(locale, summaryKey), httpx.T(locale, sym.NameKey)),
				[]elevationHiddenField{
					{Name: "id", Value: id},
					{Name: "enabled", Value: r.Form.Get("enabled")},
				}, elev)
			return
		}
		settingsRepo := data.NewSettingsRepo(d.Db)
		if tillFollowsMain(r.Context(), d) {
			// ut-docs#2979: the set is shop-wide. On a till that follows a
			// main till the next set is computed here (the last-one refusal
			// below still answers without a call) and sent through the main
			// till as one value; nothing is written locally on a refusal.
			// The mirror's SetMany drops the cached set.
			var ids []string
			if ids, err = settingsRepo.NextBarcodeSymbologySet(r.Context(), id, b); err == nil {
				raw, _ := json.Marshal(ids)
				err = saveShopSettings(r.Context(), d, elev, map[string]string{data.BarcodeEnabledSymbologiesKey: string(raw)})
			}
		} else {
			// settings-write:allow main till: the atomic read-modify-write toggle (tillFollowsMain branch above sends it through the main till)
			_, err = settingsRepo.SetBarcodeSymbologyEnabled(r.Context(), id, b)
		}
		if err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			if errors.Is(err, data.ErrEmptyBarcodeSymbologySet) {
				// ut-docs#935 review finding MAJOR 3: unticking the last
				// enabled symbology would leave every scan and every
				// untyped AddBarcode call matching nothing — refused
				// server-side, the only place that can actually guarantee
				// it (the client can't be the gate: the ten checkboxes are
				// independent, so no client-side "last one" check can see
				// concurrent state from another tab/till reliably).
				http.Error(w, "at least one barcode type must stay enabled", http.StatusBadRequest)
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		settingsAudit(r, posRepo, elev, "settings", data.BarcodeEnabledSymbologiesKey, "barcode_symbology_changed", map[string]any{"id": id, "enabled": b})
		settingsRespondSaved(w, r, elev)
	})

	// Exit to OS window (ut-docs#608 scaffold): a manager-session cookie
	// alone is NOT enough here (per the product owner's #549 comment thread
	// — "need someone with a right role... need pin") — this requires a LIVE
	// PIN, checked the same way as shifts_api.go's cash-adjustment/payout
	// handlers, INCLUDING that its PIN check stays live under UT_AUTH=off —
	// deliberately NOT mirroring those handlers' `auth.Disabled(...)` bypass.
	// The whole point of this endpoint is the live-PIN gate itself (there's
	// no "positive amount, no PIN needed" case here to bypass toward), and
	// the product owner's requirement was for a PIN check that can't be
	// switched off. The hook has real effect on Linux since ut-docs#882 (was
	// a no-op stub before that), but this means the action can't be
	// exercised under this repo's UT_AUTH=off dev/e2e convention until a
	// real manager PIN is seeded — expected, not a bug. A blank manager_pin
	// is rejected BEFORE calling AuthorizeManager,
	// which would otherwise burn a failed-attempt count shared device-wide
	// with keypad login (5 failures = 30s lockout) — the exact blank-PIN
	// lockout burn bug fixed there (see
	// TestExitToOSBlankPINRejectedWithoutBurningLockoutBudget below).
	mux.HandleFunc("POST /api/settings/exit-to-os", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		pin := strings.TrimSpace(r.Form.Get("manager_pin"))
		if pin == "" {
			http.Error(w, "manager PIN required", http.StatusForbidden)
			return
		}
		approver, err := d.AuthSvc.AuthorizeManager(r.Context(), pin)
		if err != nil {
			status := http.StatusForbidden
			if errors.Is(err, auth.ErrLockedOut) {
				status = http.StatusTooManyRequests
			}
			http.Error(w, "manager PIN required", status)
			return
		}
		// WindowCtl is set in pages.Init (common.NoopWindowController until
		// #609/#610/#611 wire a real one); nil-checked here so bare-Deps
		// tests/helpers that predate this field stay valid, same convention
		// as Deps.OrderStatus.
		wc := d.WindowCtl
		if wc == nil {
			wc = common.NoopWindowController{}
		}
		if err := wc.ExitToOS(); err != nil {
			logging.L().Errorf("exit to OS: %v", err)
			// ADR-0064 (ut-docs#1039): nothing can act on the window, or
			// the attached shell never acknowledged applying "normal" —
			// unavailability, not an internal fault: 503, with a marker
			// token in the body the settings page maps to the honest,
			// case-specific operator message (three distinct truths, one
			// status code):
			//
			//   kiosk_appliance — this till is a Pi kiosk appliance; there
			//       is no OS desktop, the window-mode toggle is the way
			//       out. Nothing changed; no audit row.
			//   not_confirmed — a shell was attached and the exit WAS
			//       signalled (the live mode is now "normal", which the
			//       shell will pick up from state on its next poll), but
			//       no applied=normal acknowledgement came back in time.
			//       The lockdown break did happen under a verified manager
			//       PIN, so it IS audited (review of ut-docs#1039,
			//       finding 3 — the old single "nothing changed" message
			//       was false here, and the real exit went unaudited).
			//   no_shell — no desktop shell attached, no fallback channel:
			//       genuinely nothing changed; no audit row (only a real
			//       exit is audited, the ut-docs#616 reasoning below).
			//
			// Order matters only for clarity — the three sentinels are
			// distinct, none wraps another.
			switch {
			case errors.Is(err, common.ErrNoOSDesktop):
				http.Error(w, "window control unavailable: kiosk_appliance", http.StatusServiceUnavailable)
			case errors.Is(err, common.ErrExitNotConfirmed):
				if aerr := posRepo.InsertAudit(r.Context(), nil, approver.ID, "settings", "-", "exit_to_os",
					map[string]any{"confirmed": false}, time.Now().UTC().Format(time.RFC3339), ""); aerr != nil {
					logging.L().Errorf("exit-to-os audit (unconfirmed): %v", aerr)
				}
				http.Error(w, "window control unavailable: not_confirmed", http.StatusServiceUnavailable)
			case errors.Is(err, common.ErrNoWindowControl):
				http.Error(w, "window control unavailable: no_shell", http.StatusServiceUnavailable)
			default:
				http.Error(w, "could not exit to OS", http.StatusInternalServerError)
			}
			return
		}
		// ut-docs#616: record who authorized breaking kiosk lockdown, now that
		// #611/#882 give this a real effect on Linux (harmless no-op prior to
		// that, but no accountability trail once it actually does something).
		// Only on success — a failed/blank/wrong PIN attempt above already
		// returned before reaching here, mirroring how other manager-gated
		// actions in this codebase don't audit-log the failure itself. Best-
		// effort like settingsAudit's own posture: the OS-exit already
		// happened, so a failed audit insert must not fail this response, but
		// it is logged rather than silently swallowed.
		if err := posRepo.InsertAudit(r.Context(), nil, approver.ID, "settings", "-", "exit_to_os", nil, time.Now().UTC().Format(time.RFC3339), ""); err != nil {
			logging.L().Errorf("exit-to-os audit: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	// Plugin telemetry opt-in (FR-013): off by default, manager-only —
	// gates internal/plugins.TelemetryClient.ReportNow's scheduler tick.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796). Two
	// summary keys (on/off), same reasoning as launch-on-startup above.
	mux.HandleFunc("POST /api/settings/telemetry", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		optIn := "false"
		if r.Form.Get("optIn") == "on" || r.Form.Get("optIn") == "1" {
			optIn = "true"
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			summaryKey := "elevation.summary.telemetry_off"
			if optIn == "true" {
				summaryKey = "elevation.summary.telemetry_on"
			}
			renderElevationPrompt(w, r, "/api/settings/telemetry", "#telemetry-msg",
				httpx.T(locale, summaryKey),
				[]elevationHiddenField{{Name: "optIn", Value: r.Form.Get("optIn")}}, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{"marketplace.telemetry_opt_in": optIn}); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings_telemetry", err)
			return
		}
		settingsAudit(r, posRepo, elev, "settings", "marketplace.telemetry_opt_in", "telemetry_opt_in_changed", map[string]any{"opt_in": optIn})
		settingsRespondSaved(w, r, elev)
	})

	// ADR-0200: the Privacy card's Send usage facts switch.
	registerRegistrationStop(mux, d, posRepo)
	registerPrivacyNoticeShown(mux, d)
	registerCloudStaffBreakdownSetting(mux, d, posRepo) // ut-docs#2557

	// ADR-0119: this till's visual effects level, beside the interface scale.
	registerEffectsLevel(mux, d.Settings)

	// Interface scale for this till's screen; saved and applied immediately.
	mux.HandleFunc("POST /api/settings/ui-scale", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f, err := strconv.ParseFloat(strings.TrimSpace(r.Form.Get("scale")), 64)
		if err != nil || f < 0.5 || f > 2.0 {
			http.Error(w, "scale must be between 0.5 and 2.0", http.StatusBadRequest)
			return
		}
		base := d.CurrentState()
		st := base
		st.UIScale = f
		if err := saveStateThrough(r.Context(), d, elevationCheck{}, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		httpx.InitUIScale(f)
		w.WriteHeader(http.StatusNoContent)
	})

	// Sell-screen basket/products divider width for this till's screen
	// (ut-docs#2308): dragging the divider between the basket and the
	// product grid resizes both panes live, then saves ONCE on pointer
	// release via a plain fetch() POST — not htmx, and no
	// hx-on::after-request reload like every sibling control in this file
	// (ui-scale/osk above) — an operator mid-drag mid-sale must never lose
	// their in-progress basket to a page reload. width_rem omitted, empty,
	// or "0" resets to the built-in default (app.css's own split); this is
	// the same request shape the divider's own double-tap/double-click
	// reset AND the Settings -> Display "Reset" button (settings.html) both
	// send — see common.RuntimeState.BasketPanelWidthRemChanged's own doc
	// comment for why a plain `>0` guard (UIScale's own shape) can't
	// support that reset affordance by itself.
	mux.HandleFunc("POST /api/settings/basket-panel-width", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		raw := strings.TrimSpace(r.Form.Get("width_rem"))
		base := d.CurrentState()
		st := base
		if raw == "" || raw == "0" {
			st.BasketPanelWidthRem = 0
			st.BasketPanelWidthRemChanged = true
		} else {
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil || f < common.MinBasketPanelWidthRem || f > common.MaxBasketPanelWidthRem {
				http.Error(w, fmt.Sprintf("width_rem must be between %g and %g, or 0 to reset", common.MinBasketPanelWidthRem, common.MaxBasketPanelWidthRem), http.StatusBadRequest)
				return
			}
			st.BasketPanelWidthRem = f
			st.BasketPanelWidthRemChanged = false
		}
		if err := saveStateThrough(r.Context(), d, elevationCheck{}, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		w.WriteHeader(http.StatusNoContent)
	})

	// On-screen keyboard mode for this till's screen (auto|on|off).
	mux.HandleFunc("POST /api/settings/osk", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		if mode != "auto" && mode != "on" && mode != "off" {
			http.Error(w, "mode must be auto, on or off", http.StatusBadRequest)
			return
		}
		base := d.CurrentState()
		st := base
		st.OSKMode = mode
		if err := saveStateThrough(r.Context(), d, elevationCheck{}, base, st, nil); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		httpx.InitOSKMode(mode)
		w.WriteHeader(http.StatusNoContent)
	})

	// Device profile (ADR-0018/ADR-0020): register (default), back-office
	// manager station, or self-order kiosk — "/" becomes the reports page
	// (backoffice) or the locked customer-facing self-order flow
	// (self_order). Per-till (display.* never LAN-syncs), so one shop can
	// mix registers, a back-office device, and one or more kiosks.
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796), validation
	// before elevation as elsewhere in this file. The display label is
	// resolved BEFORE the "register" -> "" collapse below, since "" has no
	// settings.display.mode_* translation of its own — used for the
	// approver-facing summary ONLY. The audit payload records rawMode (the
	// actual persisted value, matching every sibling handler's convention —
	// e.g. window-mode audits {"mode": mode}, not a localized label) —
	// review finding F2: auditing modeLabel made the trail locale-dependent
	// (the same action wrote a different string per operator UI language)
	// and, for "register", recorded a label for a value that isn't what
	// actually gets persisted (mode collapses to "").
	mux.HandleFunc("POST /api/settings/display-mode", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		mode := strings.TrimSpace(r.Form.Get("mode"))
		if mode != "register" && mode != "backoffice" && mode != "self_order" {
			httpx.RefuseText(w, httpx.T(locale, "settings.display.err_invalid_mode"), http.StatusBadRequest)
			return
		}
		rawMode := mode
		modeLabel := httpx.T(locale, "settings.display.mode_"+mode)
		// ut-docs#2781: the device profile follows this till's role
		// (till_role.go), checked like validation — before the elevation
		// gate, so a refusal never costs an approver's PIN. A satellite
		// can't be a register or back office: a specific 400 that
		// settings.html shows beside the form (text-response), not the
		// generic save-failed bubble. An additional till turning into a
		// kiosk is allowed, but it means becoming a satellite, so ask first;
		// confirm_satellite=1 is the dialog's own confirmed retry.
		// ADR-0251 (modeAnyRoleSetting on): the mode is independent of the
		// role, so neither the refusal nor the dialog below applies.
		role := ownTillRole(r.Context(), d)
		anyRole := modeAnyRole(r.Context(), d)
		if !anyRole && role == data.TillRoleSatellite && rawMode != "self_order" {
			httpx.RefuseText(w, httpx.T(locale, "settings.display.satellite_mode_blocked"), http.StatusBadRequest)
			return
		}
		makeSatellite := !anyRole && role == data.TillRoleAdditional && rawMode == "self_order"
		if makeSatellite && r.Form.Get("confirm_satellite") != "1" {
			renderConfirmPrompt(w, r, confirmPrompt{
				Action:    "/api/settings/display-mode",
				HxTarget:  "#display-mode-msg",
				Title:     httpx.T(locale, "confirm.make_satellite_title"),
				Body:      httpx.T(locale, "confirm.make_satellite_body"),
				Confirm:   httpx.T(locale, "confirm.make_satellite_confirm"),
				HelpTopic: "multitill",
				Hidden: []elevationHiddenField{
					{Name: "mode", Value: mode},
					{Name: "confirm_satellite", Value: "1"},
				},
			})
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			hidden := []elevationHiddenField{{Name: "mode", Value: mode}}
			if makeSatellite {
				hidden = append(hidden, elevationHiddenField{Name: "confirm_satellite", Value: "1"})
			}
			renderElevationPrompt(w, r, "/api/settings/display-mode", "#display-mode-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.display_mode"), modeLabel),
				hidden, elev)
			return
		}
		if makeSatellite {
			// The main till's roster holds the role: tell it first, and
			// change nothing here if it can't be told — otherwise the next
			// admin pull would quietly make this an additional till again.
			// 200 + X-UT-Response "refused" so the message swaps into
			// #display-mode-msg and the confirm dialog closes over it.
			if err := reportOwnRoleToMain(r.Context(), d, data.TillRoleSatellite); err != nil {
				logging.L().Infof("till role: make satellite refused, main till not told: %v", err)
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("X-UT-Response", "refused")
				fmt.Fprintf(w, `<span class="error" role="alert">%s</span>`,
					html.EscapeString(httpx.T(locale, "settings.error.main_till_unreachable")))
				return
			}
			// Here too: this till's own role, its row in the synced roster
			// (when the snapshot brought one) and the same role_changed
			// audit row the Tills page writes, attributed to whoever
			// confirmed (the approver, once elevated).
			_ = rememberOwnTillRole(r.Context(), d, data.TillRoleSatellite)
			actor := elev.ActorID
			if elev.Outcome == elevated {
				actor = elev.ApproverID
			}
			if actor == "" {
				actor = "system" // UT_AUTH=off: no session to attribute
			}
			tillID, _, _ := d.Settings.Get(r.Context(), "sync.till_id")
			tillID = strings.TrimSpace(tillID)
			if _, _, err := data.NewTillsRepo(d.Db).SetRole(r.Context(), tillID, data.TillRoleSatellite); err != nil {
				logging.L().Errorf("till role: local roster row: %v", err)
			}
			auditRoleChange(r.Context(), posRepo, actor, tillID, role, data.TillRoleSatellite)
		}
		if err := applyDisplayMode(r.Context(), d, rawMode); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		// ut-docs#1259: self_order is customer-facing and auth-exempt
		// (/self-order, /api/self-order/*) — the browser that just made this
		// switch must not keep a live session past it, or anyone with
		// physical/URL access to that same browser (no chrome-less kiosk
		// lockdown, or a desktop till's OS chrome) reaches an authenticated
		// page directly with zero PIN, same door #1253 closed for the
		// tap-through kiosk UI but not for this one. Revoke the acting
		// session server-side and clear the cookie, mirroring
		// POST /api/auth/logout. register/backoffice never revoke — the
		// operator making that switch needs to stay signed in.
		//
		// ut-docs#1301 (review finding NB-2, decided): this revokes ONLY the
		// acting session — deliberately, not an oversight, and kept as (a)
		// against #1301's own grooming recommendation for (b) (revoke every
		// session on the till), per the concrete-technical-reason escape
		// hatch that recommendation itself defined (see the issue comment).
		// Two verifiable reasons this switch creates no new exposure for a
		// session on a DIFFERENT device:
		//   1. auth.Middleware's /self-order, /api/self-order/* exemption is
		//      unconditional, not gated on display.mode — an anonymous LAN
		//      client could always reach that surface, self_order mode or
		//      not. The switch changes what a walk-up customer is routed to
		//      from "/", not what's reachable; it grants no attacker
		//      anything against a session elsewhere that a request to
		//      /self-order didn't already grant.
		//   2. A forgotten session anywhere is already time-bounded by the
		//      idle-lock default (common.DefaultIdleLockMinutes = 10),
		//      enforced server-side on every Resolve — independent of this
		//      till's display mode.
		// The threat #1259 closed is specific to the ACTING screen going
		// customer-facing while still one navigation away from an
		// authenticated /settings; neither of the above changes for a
		// session on a different device before vs. after this switch. See
		// TestSelfOrderMode_DoesNotRevokeOtherSessionsOnTheTill and
		// docs/code-reviews/2026-08-30-self-order-mode-revoke-session.md.
		if rawMode == "self_order" {
			if c, err := r.Cookie(auth.CookieName); err == nil && d.AuthSvc != nil {
				d.AuthSvc.Logout(r.Context(), c.Value)
				// ut-docs#1303 (ut-docs#1259 follow-up): the revoke itself is a
				// distinct auditable event, not just a side effect of
				// display_mode_changed — same reasoning as POST /api/auth/logout's
				// own dedicated "logout" entry. Written only when a session
				// actually existed to revoke (same gate as the Logout call above),
				// attributed to the acting session user via the same elev used
				// below, so dual-attribution (approver vs. blocked actor) matches.
				settingsAudit(r, posRepo, elev, "user", elev.ActorID, "self_order_session_revoked", nil)
			}
			setSessionCookie(w, "", -1)
		}
		settingsAudit(r, posRepo, elev, "settings", "display.mode", "display_mode_changed", map[string]any{"mode": rawMode})
		if makeSatellite {
			// ut-docs#2781: this answer goes to the confirm dialog's own form,
			// not the settings form whose after-request navigates home — so
			// navigate from here, as that form would have.
			w.Header().Set("HX-Redirect", "/")
		}
		settingsRespondSaved(w, r, elev)
	})

	// Shop type (ut-docs#539, taxonomy per ADR-0026): pick, preview,
	// PIN-confirm and 7 day undo (ADR-0190, S7) live in shop_type_change.go.
	registerShopTypeChange(mux, d, posRepo)

	// Shop name (ut-docs#3115): store.name, editable after the setup
	// wizard. Shop-wide, so an additional till forwards it to the main till
	// (saveShopSettings). A rename from my. reaches the main till as a
	// set_setting directive instead. Receipts, reports and registration
	// read store.name live.
	mux.HandleFunc("POST /api/settings/store-name", func(w http.ResponseWriter, r *http.Request) {
		// Validate BEFORE the elevation gate (ut-docs#557 convention).
		_ = r.ParseForm()
		// RequestLocale, not ResolveLocale: a refused POST must not set the
		// ?lang= cookie.
		locale := httpx.RequestLocale(r)
		name, err := config.CheckStoreName(r.Form.Get("store_name"))
		if err != nil {
			// A text/html fragment, not http.Error's text/plain: app.js
			// (ut-docs#916) swaps a non-empty HTML 4xx into the card's own
			// #store-name-msg instead of raising the page-wide "something
			// went wrong" banner over a plain validation refusal.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(httpx.T(locale, storeNameErrorKey(err))))
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/store-name", "#store-name-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.store_name"), name),
				[]elevationHiddenField{{Name: "store_name", Value: name}}, elev)
			return
		}
		if err := applyStoreName(r, d, posRepo, elev, name); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		settingsRespondSaved(w, r, elev)
	})

	// Languages shown to staff (ut-docs#3086): which installed languages
	// the ☰ Menu's language row offers. Shop-wide, so it travels to the
	// main till like the other store.* keys. The shop's default language
	// can't be left out and at least one language must stay selected —
	// refused here, not only by the card's disabled checkbox.
	mux.HandleFunc("POST /api/settings/staff-languages", func(w http.ResponseWriter, r *http.Request) {
		// Validate BEFORE the elevation gate (ut-docs#557 convention).
		_ = r.ParseForm()
		// RequestLocale, not ResolveLocale: a refused POST must not set the
		// ?lang= cookie.
		locale := httpx.RequestLocale(r)
		available := httpx.AvailableLocales()
		picked := map[string]bool{}
		var download []string // catalog languages not installed yet: downloaded after the save
		for _, v := range r.Form["staff_locales"] {
			// Same matching as the read side (StaffLocalesFor): "DE" or
			// "de-DE" mean the installed "de".
			m := httpx.MatchLocale(v, available)
			// Not installed as this exact tag: a catalog pack of it is
			// downloaded, not replaced by its installed base language.
			if own := localetag.Normalize(strings.TrimSpace(v)); own != localetag.Normalize(m) && offeredLocaleSet(r.Context(), d)[own] {
				download = append(download, own)
				continue
			}
			if m == "" { // neither installed nor offered by the catalog
				httpx.RefuseText(w, httpx.T(locale, "settings.staff_languages.error_unknown"), http.StatusBadRequest)
				return
			}
			picked[m] = true
		}
		if len(picked) == 0 && len(download) == 0 {
			httpx.RefuseText(w, httpx.T(locale, "settings.staff_languages.error_empty"), http.StatusBadRequest)
			return
		}
		if def := httpx.DefaultStaffLocale(); def != "" && !picked[def] {
			httpx.RefuseText(w, httpx.T(locale, "settings.staff_languages.error_default"), http.StatusBadRequest)
			return
		}
		ordered := make([]string, 0, len(picked))
		for _, a := range available {
			if picked[a] {
				ordered = append(ordered, a)
			}
		}
		slices.Sort(download)
		ordered = append(ordered, download...) // the effective list drops them until installed
		value := strings.Join(ordered, ",")
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			names := make([]string, 0, len(ordered))
			hidden := make([]elevationHiddenField, 0, len(ordered))
			for _, c := range ordered {
				names = append(names, httpx.NativeLanguageName(c))
				hidden = append(hidden, elevationHiddenField{Name: "staff_locales", Value: c})
			}
			renderElevationPrompt(w, r, "/api/settings/staff-languages", "#staff-languages-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.staff_languages"), strings.Join(names, ", ")),
				hidden, elev)
			return
		}
		if err := saveShopSettings(r.Context(), d, elev, map[string]string{common.KeyStaffLocales: value}); err != nil {
			if !respondSettingsSyncError(w, r, err) {
				http.Error(w, "could not save", http.StatusInternalServerError)
			}
			return
		}
		for _, b := range download {
			queueLanguageDownload(r.Context(), d, b)
		}
		settingsAudit(r, posRepo, elev, "settings", common.KeyStaffLocales, "staff_languages_changed",
			map[string]any{"staff_locales": value})
		settingsRespondSaved(w, r, elev)
	})

	// Remove all opt-in sample data (ut-docs#539, extended to customers/
	// promo codes by ut-docs#567): the catalogue AND the 3 demo customers
	// AND the 3 demo promo codes together, so the button's copy matches
	// what it actually removes. Only untouched rows go in each category
	// (never sold/stock-adjusted for items; never sold-to or targeted by a
	// promotion for customers; never targeted at a customer for promo
	// codes — see remove_demo_customers_promos.sql's header for why that
	// last rule differs from the other two). The response reports combined
	// removed vs kept. Answers 200 with the outcome in the fragment — it's
	// an hx-swap target, and HTMX drops non-2xx bodies (see the enrol
	// handlers above).
	mux.HandleFunc("POST /api/settings/remove-demo-catalogue", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		// ut-docs#633: a demo item/customer LIVE in the current (not yet
		// held) basket has no held_sales row for remove_demo*.sql's own
		// safety check to catch — block removal here instead of letting a
		// later tender FK-fail with no clear recovery. Checks both baskets
		// (ADR-0020 kiosk isolation: read-only here, so no guard conflict).
		// Read-only rejecting VALIDATION, not authorization — checked
		// BEFORE the elevation gate below (ut-docs#796 review finding #3),
		// same reasoning as payments-fee's range check: an approver
		// shouldn't burn a live PIN entry on a request the live basket was
		// always going to refuse.
		//
		// ut-docs#746: this check and the DELETE below aren't atomic — a
		// cashier could add a demo item to either basket in the gap between
		// this read and the removal running. Accepted un-fixed: single-till,
		// offline, low-value target (worst case is the same FK-fail this
		// guard exists to avoid in the first place, not data loss), and the
		// window is one HTTP request wide.
		if match := demoDataInLiveBasket(d.Engine, d.KioskEngine); match != noBasketMatch {
			key := "settings.data.demo_in_basket_cashier"
			if match == kioskBasketMatch {
				key = "settings.data.demo_in_basket_kiosk"
			}
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, key))
			return
		}
		// Mutating, IRREVERSIBLE, and audit-writing (ut-docs#796): a denied
		// session gets an in-place PIN re-auth instead of the flat
		// forbidden span. ParseForm only reads override_pin — this handler
		// takes no other input.
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/remove-demo-catalogue", "#demo-remove-msg",
				httpx.T(locale, "elevation.summary.remove_demo_data"), nil, elev)
			return
		}
		seedRepo := data.NewDemoSeedRepo(d.Db)
		removedItems, keptItems, err := seedRepo.RemoveDemoCatalogue(r.Context())
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		removedCustPromo, keptCustomers, keptPromos, err := seedRepo.RemoveDemoCustomersPromos(r.Context())
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		removed := removedItems + removedCustPromo
		// The single highest-value audit site in ut-docs#796 slice 1 — an
		// irreversible bulk deletion — so the payload records both the
		// per-category and the combined removed/kept counts the response
		// itself reports. ut-docs#1840: kept ITEMS are individually
		// named+reasoned (keptItems). ut-docs#1858: kept CUSTOMERS/PROMOS now
		// are too (keptCustomers/keptPromos), instead of a bare combined
		// count — the same audit-trail improvement, extended to the other
		// two kept lists.
		keptItemPayload := make([]map[string]any, len(keptItems))
		for i, it := range keptItems {
			keptItemPayload[i] = map[string]any{"id": it.ID, "reason": it.Reason}
		}
		keptCustomerPayload := make([]map[string]any, len(keptCustomers))
		for i, c := range keptCustomers {
			keptCustomerPayload[i] = map[string]any{"id": c.ID, "reason": c.Reason}
		}
		keptPromoPayload := make([]map[string]any, len(keptPromos))
		for i, p := range keptPromos {
			keptPromoPayload[i] = map[string]any{"code": p.Code, "reason": p.Reason}
		}
		settingsAudit(r, posRepo, elev, "demo_data", "-", "demo_data_removed", map[string]any{
			"removed":                  removed,
			"kept":                     len(keptItems) + len(keptCustomers) + len(keptPromos),
			"removed_items":            removedItems,
			"kept_items":               keptItemPayload,
			"removed_customers_promos": removedCustPromo,
			"kept_customers":           keptCustomerPayload,
			"kept_promos":              keptPromoPayload,
		})
		var b strings.Builder
		fmt.Fprintf(&b, `<span>✓ %s</span>`, html.EscapeString(fmt.Sprintf(httpx.T(locale, "settings.data.demo_removed"), removed)))
		writeKeptDemoItemsHTML(&b, locale, keptItems)
		writeKeptDemoCustomersHTML(&b, locale, keptCustomers)
		writeKeptDemoPromosHTML(&b, locale, keptPromos)
		w.Write([]byte(b.String()))
	})

	// ut-docs#1840 AC3: per-item resolution for a demo item kept only
	// because it was edited (data.KeptReasonEdited) — "remove anyway". Safe
	// by construction (that reason means every trading-history/held-basket
	// check already passed), but RemoveDemoItem re-checks server-side rather
	// than trusting the client's last-rendered reason, since the item could
	// have been sold or parked in a basket since. Same elevation/audit
	// pattern as remove-demo-catalogue above, scoped to one item — the
	// dedicated #demo-item-msg-<id> span is BOTH the button's own hx-target
	// AND the elevation prompt's hxTarget (unlike dismiss-pending-base-
	// plugin's #chip-row/#chip-row-msg split above), so a first-time
	// elevation hint can never wipe out the row's own retry target
	// (ut-docs#865 finding F1: a retry target the button's own swap
	// removes leaves the elevation dialog nowhere to retry into).
	//
	// ut-docs#1840 review findings F2/F3, both fixed here:
	//   - F3: the id is checked against IsSampleItem BEFORE checkOrElevate
	//     (same convention as dismiss-pending-base-plugin's own `matched`
	//     check above) — an unknown/already-gone id never burns an
	//     approver's PIN entry, and the hxTarget uses the attribute-selector
	//     form (demoItemMsgSelector) rather than a bare "#"+id, since id is
	//     never validated against CSS-identifier syntax.
	//   - F2: does NOT set X-UT-Response: ok on the elevated success path.
	//     That header (see dismiss-pending-base-plugin below) tells
	//     elevation_prompt.html's retry form to window.location.reload() —
	//     exactly wrong here, since a reload would wipe out the OTHER kept
	//     rows the merchant hasn't resolved yet. Leaving it unset matches
	//     remove-demo-catalogue's own bulk handler above, which never sets
	//     it either.
	mux.HandleFunc("POST /api/settings/demo-item/{id}/remove", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		id := r.PathValue("id")
		isSample, err := data.NewDemoSeedRepo(d.Db).IsSampleItem(r.Context(), id)
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		if !isSample {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_item_not_found"))
			return
		}
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/demo-item/"+id+"/remove",
				demoItemMsgSelector(id),
				fmt.Sprintf(httpx.T(locale, "elevation.summary.remove_demo_item"), id), nil, elev)
			return
		}
		if err := data.NewDemoSeedRepo(d.Db).RemoveDemoItem(r.Context(), id); err != nil {
			switch {
			case errors.Is(err, data.ErrDemoItemNotFound):
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_item_not_found"))
			case errors.Is(err, data.ErrDemoItemHasHistory):
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_item_has_history"))
			default:
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "demo_data", id, "demo_item_removed", nil)
		fmt.Fprintf(w, `<span>✓ %s</span>%s`, httpx.T(locale, "settings.data.demo_item_removed"), disableDemoRowButtonsScript(".demo-kept-item"))
	})

	// ut-docs#1840 AC3's other resolution: "keep as my own item" — clears
	// is_sample_data so this item becomes a permanent catalog item, never
	// offered for removal again. No trading-history re-check needed (this
	// action doesn't delete anything), but still elevation/audit-gated like
	// every other mutating Settings→Data action on this page. Same F2/F3
	// fixes as the remove endpoint above.
	mux.HandleFunc("POST /api/settings/demo-item/{id}/keep", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		id := r.PathValue("id")
		isSample, err := data.NewDemoSeedRepo(d.Db).IsSampleItem(r.Context(), id)
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		if !isSample {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_item_not_found"))
			return
		}
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/demo-item/"+id+"/keep",
				demoItemMsgSelector(id),
				fmt.Sprintf(httpx.T(locale, "elevation.summary.keep_demo_item"), id), nil, elev)
			return
		}
		if err := data.NewDemoSeedRepo(d.Db).KeepDemoItemAsOwn(r.Context(), id); err != nil {
			if errors.Is(err, data.ErrDemoItemNotFound) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_item_not_found"))
				return
			}
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		settingsAudit(r, posRepo, elev, "demo_data", id, "demo_item_kept_as_own", nil)
		fmt.Fprintf(w, `<span>✓ %s</span>%s`, httpx.T(locale, "settings.data.demo_item_kept"), disableDemoRowButtonsScript(".demo-kept-item"))
	})

	// ut-docs#1858: per-promo resolution mirroring the per-item one above
	// exactly — "remove anyway" for a demo promo kept only because it was
	// edited (data.KeptReasonEdited). Safe by construction (that reason
	// means the targeting check already passed), but RemoveDemoPromo
	// re-checks server-side rather than trusting the client's last-rendered
	// reason, since the promo could have been targeted at a customer since
	// the page last rendered. Same elevation/audit pattern, same F2/F3-style
	// fixes (pre-elevation existence check, attribute-selector hxTarget, no
	// X-UT-Response: ok on the elevated path — see the item handler's own
	// comment for why).
	mux.HandleFunc("POST /api/settings/demo-promo/{code}/remove", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		code := r.PathValue("code")
		isSample, err := data.NewDemoSeedRepo(d.Db).IsSamplePromo(r.Context(), code)
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		if !isSample {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_promo_not_found"))
			return
		}
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/demo-promo/"+code+"/remove",
				demoPromoMsgSelector(code),
				fmt.Sprintf(httpx.T(locale, "elevation.summary.remove_demo_promo"), code), nil, elev)
			return
		}
		if err := data.NewDemoSeedRepo(d.Db).RemoveDemoPromo(r.Context(), code); err != nil {
			switch {
			case errors.Is(err, data.ErrDemoPromoNotFound):
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_promo_not_found"))
			case errors.Is(err, data.ErrDemoPromoTargeted):
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_promo_targeted"))
			default:
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			}
			return
		}
		settingsAudit(r, posRepo, elev, "demo_data", code, "demo_promo_removed", nil)
		fmt.Fprintf(w, `<span>✓ %s</span>%s`, httpx.T(locale, "settings.data.demo_promo_removed"), disableDemoRowButtonsScript(".demo-kept-promo"))
	})

	// ut-docs#1858's other resolution: "keep as my own" — clears
	// is_sample_data so this promo becomes a permanent code, never offered
	// for removal again. No targeting re-check needed (this action doesn't
	// delete anything), but still elevation/audit-gated like every other
	// mutating Settings→Data action on this page. Mirrors KeepDemoItemAsOwn's
	// handler exactly.
	mux.HandleFunc("POST /api/settings/demo-promo/{code}/keep", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		code := r.PathValue("code")
		isSample, err := data.NewDemoSeedRepo(d.Db).IsSamplePromo(r.Context(), code)
		if err != nil {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		if !isSample {
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_promo_not_found"))
			return
		}
		_ = r.ParseForm()
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/demo-promo/"+code+"/keep",
				demoPromoMsgSelector(code),
				fmt.Sprintf(httpx.T(locale, "elevation.summary.keep_demo_promo"), code), nil, elev)
			return
		}
		if err := data.NewDemoSeedRepo(d.Db).KeepDemoPromoAsOwn(r.Context(), code); err != nil {
			if errors.Is(err, data.ErrDemoPromoNotFound) {
				fmt.Fprintf(w, `<span class="error">✗ %s</span>`, httpx.T(locale, "settings.data.demo_promo_not_found"))
				return
			}
			fmt.Fprintf(w, `<span class="error">✗ %s</span>`, html.EscapeString(err.Error()))
			return
		}
		settingsAudit(r, posRepo, elev, "demo_data", code, "demo_promo_kept_as_own", nil)
		fmt.Fprintf(w, `<span>✓ %s</span>%s`, httpx.T(locale, "settings.data.demo_promo_kept"), disableDemoRowButtonsScript(".demo-kept-promo"))
	})

	// Dismiss one still-pending country base-plugin auto-install
	// (ut-docs#591) without installing it — "a merchant can decline/remove
	// anything auto-installed" for the not-yet-installed case. hx-swap
	// "outerHTML" on the chip itself: an empty 200 body removes just that
	// chip (204 wouldn't swap).
	// ut-docs#865: checkOrElevate/InsertAuditElevated (#557/#796). hxTarget
	// is this chip's own dedicated #pending-plugin-msg-<canonical_type>
	// span (review finding F1 — don't point the retry at a node the
	// button's own outerHTML removal can make vanish), NOT the chip-row itself, via a CSS
	// attribute selector rather than "#id" since canonical_type could
	// contain characters a bare #id selector would need escaping for (the
	// shipped catalogue only ever produces "language" today —
	// setup_base_plugins.go). X-UT-Response: ok on the elevated path makes
	// the dialog's own script reload the page instead of leaving a stale msg
	// span (the same fix #796's review made for till-name/till-register/save).
	// ut-docs#868: canonical_type/locale are now validated against the
	// currently-pending list BEFORE checkOrElevate (this file's own
	// established convention — till-register/payments-fee): previously
	// neither was checked at all, so a mismatched pair broke the retry's
	// `[id="pending-plugin-msg-%s"]` selector (a value containing `"` or
	// `]`) and polluted the audit trail's entity_id with an arbitrary
	// string. Rejecting here also means a request that was always going
	// to be a no-op doesn't burn an approver's live PIN entry.
	mux.HandleFunc("POST /api/settings/dismiss-pending-base-plugin", func(w http.ResponseWriter, r *http.Request) {
		locale := httpx.ResolveLocale(w, r)
		_ = r.ParseForm()
		canonicalType := strings.TrimSpace(r.Form.Get("canonical_type"))
		localeVal := strings.TrimSpace(r.Form.Get("locale"))
		marketVal := strings.TrimSpace(r.Form.Get("market"))
		pending, err := loadPendingBasePlugins(r.Context(), d)
		if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		matched := false
		var matchedSpec basePluginSpec
		for _, spec := range pending {
			if spec.CanonicalType == canonicalType && spec.Locale == localeVal && spec.Market == marketVal {
				matched, matchedSpec = true, spec
				break
			}
		}
		if !matched {
			http.Error(w, "unknown pending base plugin", http.StatusBadRequest)
			return
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			renderElevationPrompt(w, r, "/api/settings/dismiss-pending-base-plugin",
				fmt.Sprintf(`[id="pending-plugin-msg-%s"]`, canonicalType),
				fmt.Sprintf(httpx.T(locale, "elevation.summary.dismiss_pending_base_plugin"), canonicalType),
				[]elevationHiddenField{{Name: "canonical_type", Value: canonicalType}, {Name: "locale", Value: localeVal}, {Name: "market", Value: marketVal}}, elev)
			return
		}
		if err := dismissPendingBasePluginSpec(r.Context(), d, matchedSpec); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		// ADR-0172 §5: dismissing the automatic tax install is declining it,
		// so nothing queues it again.
		if isAutoTaxSpec(matchedSpec) {
			declineTaxAutoInstall(r.Context(), d, "")
		}
		settingsAudit(r, posRepo, elev, "settings", canonicalType, "pending_base_plugin_dismissed", map[string]any{"canonical_type": canonicalType, "locale": localeVal, "market": marketVal})
		if elev.Outcome == elevated {
			w.Header().Set("X-UT-Response", "ok")
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})

	// Dismiss the TSE provisioning status chip (ADR-0053, ut-docs#802)
	// without provisioning — e.g. a shop that decided against the managed
	// service after a subscription_inactive rejection. Clears the whole
	// lifecycle state (a later re-run of provisioning re-creates it); same
	// hx-swap "outerHTML"/empty-200-body convention as the two dismisses
	// above. Deliberately does NOT touch fiscal.signing_device_configured or any stored
	// credential — this dismisses a status chip, not a configured TSE.
	//
	// ut-docs#1174: no longer unconditional — a hard-gated market's
	// UNRESOLVED failure (tseProvisioningDismissBlocked) answers 409 and
	// keeps the state: with sales hard-blocked until a TSE works, dismissing
	// the only explanation would hide the exact thing the operator must fix.
	// The template already omits the dismiss button in that case; this is
	// the defense-in-depth server half.
	mux.HandleFunc("POST /api/settings/dismiss-tse-provisioning", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			http.Error(w, "manager or admin required", http.StatusForbidden)
			return
		}
		st, err := loadTSEProvisioningState(r.Context(), d)
		if err != nil {
			http.Error(w, "could not load state", http.StatusInternalServerError)
			return
		}
		if tseProvisioningDismissBlocked(st) {
			locale := httpx.ResolveLocale(w, r)
			httpx.RefuseText(w, httpx.T(locale, "settings.tse.dismiss_blocked"), http.StatusConflict)
			return
		}
		if err := saveTSEProvisioningState(r.Context(), d, nil); errors.Is(err, errTSENotMainTill) {
			locale := httpx.ResolveLocale(w, r)
			httpx.RefuseText(w, httpx.T(locale, "settings.error.change_on_main_till"), http.StatusConflict)
			return
		} else if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		if st != nil { // a no-op dismiss of nothing isn't a state change
			now := time.Now().UTC().Format(time.RFC3339)
			if err := posRepo.InsertAudit(r.Context(), nil, settingsActorID(r), "fiscal", "tse", "tse_provisioning_dismissed",
				map[string]any{"status": st.Status, "error_code": st.ErrorCode}, now, ""); err != nil {
				logging.L().Errorf("settings: audit TSE provisioning dismiss: %v", err)
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	})

	// Manual TSE provisioning retry (ut-docs#1174 item A): a manager
	// re-attempts a definitively rejected kickoff or a failed credential
	// fetch — e.g. right after activating the subscription the cloud said
	// was missing — and gets an immediate answer: the block re-renders with
	// the post-attempt state (htmx swaps it in place, same outerHTML target
	// as dismiss). Same manager gate as dismiss.
	mux.HandleFunc("POST /api/settings/retry-tse-provisioning", func(w http.ResponseWriter, r *http.Request) {
		if !canPerform(d, r, "settings") {
			http.Error(w, "manager or admin required", http.StatusForbidden)
			return
		}
		var entered *tseBusinessIdentity
		if r.PostFormValue("tse_identity_form") == "1" {
			cur, lerr := loadTSEProvisioningState(r.Context(), d)
			if lerr != nil {
				http.Error(w, "could not load state", http.StatusInternalServerError)
				return
			}
			// The form is only for a record that still needs the identity
			// (credential_missing); otherwise fall through to Retry's own
			// answer (409 nothing_to_retry), never a 422 for a form the
			// block no longer shows.
			if tseNeedsIdentity(cur) {
				country := tseProvisionCountry
				if cur.Country != "" {
					country = cur.Country
				}
				id, errKey := parseTSEIdentityForm(country, r.PostFormValue)
				if errKey == "" && !id.isComplete() {
					errKey = "setup.error.tse_identity_incomplete" // all-blank is "skip" in the wizard, not here
				}
				if errKey != "" {
					renderTSEProvisioningBlockStatus(w, r, cur, http.StatusUnprocessableEntity, errKey, id)
					return
				}
				entered = &id
			}
		}
		st, err := retryTSEProvisioning(r.Context(), d, settingsActorID(r), entered)
		if errors.Is(err, errNoTSERetry) {
			locale := httpx.ResolveLocale(w, r)
			httpx.RefuseText(w, httpx.T(locale, "settings.tse.nothing_to_retry"), http.StatusConflict)
			return
		}
		if errors.Is(err, errTSENotMainTill) {
			locale := httpx.ResolveLocale(w, r)
			httpx.RefuseText(w, httpx.T(locale, "settings.error.change_on_main_till"), http.StatusConflict)
			return
		}
		if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		renderTSEProvisioningBlock(w, r, st)
	})

	// This till's own display name (ut-docs#396), shown in Settings and
	// reported to the cloud (enroll.DeviceName). The main till's /tills page
	// shows it for the main till only; a joined till's row there keeps its
	// pairing-time name until ut-docs#3294. A name another till in the shop
	// uses is refused (ut-docs#3308).
	mux.HandleFunc("POST /api/settings/till-name", func(w http.ResponseWriter, r *http.Request) {
		// Two refusals (invalid characters, a taken name) come before the
		// elevation gate (ut-docs#557 convention: a value refused anyway
		// must not burn an approver's PIN entry); ParseForm sits up here
		// to make override_pin readable (ut-docs#796).
		_ = r.ParseForm()
		// Mirrors the field's own maxlength server-side (maxTillNameRunes,
		// shared with the cloud rename_till hook, which refuses instead).
		name := truncateTillName(r.Form.Get("name"))
		// ut-docs#5862: one line, no hidden formatting characters (the #5858
		// rule); refused, never stripped. 422 + RefuseText is the shape the
		// name_taken refusal below uses (inline in #till-name-msg).
		if name != "" {
			if _, err := data.CheckSingleLineName(name); err != nil {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), keyNameInvalidCharacters), http.StatusUnprocessableEntity)
				return
			}
		}
		// ut-docs#3308: a name another till in the shop already uses is
		// refused, before the elevation gate (ut-docs#557 convention: a
		// value refused anyway must not burn an approver's PIN entry).
		// 422, the status the form shows inline (#till-name-msg).
		if name != "" {
			taken, err := tillNameTaken(r.Context(), d, name)
			if err != nil {
				http.Error(w, "could not save", http.StatusInternalServerError)
				return
			}
			if taken {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), "sync.error.name_taken"), http.StatusUnprocessableEntity)
				return
			}
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/settings/till-name", "#till-name-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.till_name"), name),
				[]elevationHiddenField{{Name: "name", Value: name}}, elev)
			return
		}
		if name != "" {
			if err := applyOwnTillName(r, d, posRepo, elev, name); err != nil {
				if !respondSettingsSyncError(w, r, err) {
					http.Error(w, "could not save", http.StatusInternalServerError)
				}
				return
			}
		}
		settingsRespondSaved(w, r, elev)
	})

	// This till's own register identity (ut-docs#268) — the register a
	// shift-scoped WRITE (e.g. a Pfandrückgabe payout) resolves against,
	// persisted under till.register_id via pos.ResolveTillRegisterID's
	// settings key. An id that isn't an active register is rejected rather
	// than persisted: garbage here would silently misroute payouts later.
	mux.HandleFunc("POST /api/settings/till-register", func(w http.ResponseWriter, r *http.Request) {
		// Required-field + real-register validation BEFORE the elevation
		// gate (ut-docs#557 convention): a register id that would be
		// rejected anyway must not burn an approver's live PIN entry.
		_ = r.ParseForm()
		id := strings.TrimSpace(r.Form.Get("register_id"))
		if id == "" {
			http.Error(w, "register_id required", http.StatusBadRequest)
			return
		}
		regs, err := posRepo.ListRegisters(r.Context())
		if err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		regName := ""
		valid := false
		for _, reg := range regs {
			if reg.ID == id {
				valid = true
				regName = reg.Name
				break
			}
		}
		if !valid {
			http.Error(w, "unknown register", http.StatusBadRequest)
			return
		}
		// Mutating + audit-writing (ut-docs#796): a wrong register here
		// silently misroutes payouts later, so the approver sees the
		// register's display name in the summary, not just its id.
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/settings/till-register", "#till-register-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.till_register"), regName),
				[]elevationHiddenField{{Name: "register_id", Value: id}}, elev)
			return
		}
		if err := d.Settings.Set(r.Context(), pos.SettingsKeyTillRegisterID, id); err != nil {
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		if d.LinkClient != nil {
			d.LinkClient.Redial() // tell the main till now, not at the next check
		}
		settingsAudit(r, posRepo, elev, "settings", pos.SettingsKeyTillRegisterID, "till_register_changed",
			map[string]any{"register_id": id, "register_name": regName})
		settingsRespondSaved(w, r, elev)
	})

	mux.HandleFunc("/api/settings/theme", func(w http.ResponseWriter, r *http.Request) {
		// ut-docs#3079 review: the only settings write with no gate at all.
		if !canPerform(d, r, "settings") {
			common.LocalizedError(w, r, http.StatusForbidden, "common.error.manager_or_admin_required")
			return
		}
		_ = r.ParseForm()
		if v := strings.TrimSpace(r.Form.Get("theme")); v != "" {
			base := d.CurrentState()
			st := base
			st.Theme = v
			if err := saveStateThrough(r.Context(), d, elevationCheck{}, base, st, nil); err != nil {
				if respondSettingsSyncError(w, r, err) {
					return
				}
				http.Error(w, "could not save", http.StatusInternalServerError)
				return
			}
			d.SetState(st)
			// ut-docs#2362: live-republish, same shape as httpx.InitCurrency
			// after the currency card's own d.SetState below — without it
			// RenderError keeps rendering the PREVIOUS theme (or none) on
			// this till until its next restart.
			httpx.InitTheme(st.Theme)
		}
		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("POST /api/settings/save", func(w http.ResponseWriter, r *http.Request) {
		// No rejecting validation on this handler (empty fields are simply
		// skipped, a bad taxRatePct is ignored), so the gate stays first —
		// ParseForm only moved up to make override_pin readable
		// (ut-docs#796).
		_ = r.ParseForm()
		// ut-docs#5410: a bad display mode is a 400 (never clamped), refused
		// before an approver's PIN is asked for. Empty is skipped like every
		// other field of this handler.
		currencyDisplay := strings.TrimSpace(r.Form.Get("currency_display"))
		if currencyDisplay != "" && !httpx.IsCurrencyDisplayMode(currencyDisplay) {
			http.Error(w, "currency_display must be one of auto, symbol, code", http.StatusBadRequest)
			return
		}
		// A currency the pickers do not offer (a fund, a
		// typo) is a 400 before any PIN is asked for: stored, it would be
		// written with a guessed two decimals.
		currencyCode := strings.ToUpper(strings.TrimSpace(r.Form.Get("currency")))
		if currencyCode != "" && !httpx.IsKnownCurrency(currencyCode) {
			http.Error(w, "currency must be a currency code this till offers", http.StatusBadRequest)
			return
		}
		// Saving the SAME currency again on a shop that keeps its earlier
		// decimals would make every stored amount read a hundred times
		// different: refused, before any PIN is asked for.
		if currencyCode != "" && currencyCode == d.CurrentState().Currency && currencyKeepsEarlierDecimals(r.Context(), d.Settings, currencyCode) {
			http.Error(w, fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "settings.currency.error.keeps_earlier_decimals"), currencyCode), http.StatusConflict)
			return
		}
		// The shop's own currency symbol (the form sends currency_symbol_set
		// so an empty text means "clear it"). A text that cannot be a symbol
		// or a bad position is a 400 before any PIN is asked for.
		ownSymbolSet := r.Form.Get("currency_symbol_set") != ""
		ownSymbolRecord := ""
		if ownSymbolSet {
			position := strings.TrimSpace(r.Form.Get("currency_symbol_position"))
			if position == "" {
				position = httpx.CurrencySymbolBefore
			}
			if position != httpx.CurrencySymbolBefore && position != httpx.CurrencySymbolAfter {
				http.Error(w, "currency_symbol_position must be one of before, after", http.StatusBadRequest)
				return
			}
			if text := strings.TrimSpace(r.Form.Get("currency_symbol")); text != "" {
				forCode := currencyCode
				if forCode == "" {
					forCode = d.CurrentState().Currency
				}
				rec, err := httpx.CurrencyOwnSymbolRecord(forCode, text, position == httpx.CurrencySymbolAfter)
				if err != nil {
					http.Error(w, httpx.T(httpx.ResolveLocale(w, r), "settings.currency_symbol.error.invalid"), http.StatusBadRequest)
					return
				}
				ownSymbolRecord = rec
			}
		}
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			hidden := []elevationHiddenField{
				{Name: "currency", Value: r.Form.Get("currency")},
				{Name: "currency_display", Value: r.Form.Get("currency_display")},
				{Name: "country", Value: r.Form.Get("country")},
				{Name: "region", Value: r.Form.Get("region")},
				{Name: "taxRatePct", Value: r.Form.Get("taxRatePct")},
				{Name: "locale", Value: r.Form.Get("locale")},
			}
			// The prompt posts back only what it carries. The symbol fields
			// travel only when this save is a symbol save: the marker on
			// another field's prompt would clear the symbol on approval.
			if ownSymbolSet {
				hidden = append(hidden,
					elevationHiddenField{Name: "currency_symbol_set", Value: "1"},
					elevationHiddenField{Name: "currency_symbol", Value: strings.TrimSpace(r.Form.Get("currency_symbol"))},
					elevationHiddenField{Name: "currency_symbol_position", Value: r.Form.Get("currency_symbol_position")},
				)
			}
			renderElevationPrompt(w, r, "/api/settings/save", "#settings-save-msg",
				httpx.T(locale, "elevation.summary.store_save"), hidden, elev)
			return
		}
		auditPayload := map[string]any{}
		base := d.CurrentState()
		st := base
		// ut-docs#2948: keys this save implies travel in the same batch as
		// the state (saveStateThrough), so an additional till's main till
		// applies them together; on a main till they are written after it.
		extra := map[string]string{}
		follows := tillFollowsMain(r.Context(), d)
		if !follows {
			// Before a country in the same save resets anything.
			if err := shopCurrencyRefused(r.Context(), d, currencyCode); err != nil {
				if respondCurrencyRefusal(w, r, err) {
					return
				}
				common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings", err) // page-error:allow /api/ route
				return
			}
			r = r.WithContext(withTillsAsked(r.Context()))
		}
		if v := currencyCode; v != "" {
			st.Currency = v
			auditPayload["currency"] = v
			// ut-docs#970 review (F2): this is the handler the shipped
			// Settings currency card actually posts to (settings.html's
			// `hx-post="/api/settings/save"`) — the earlier attempt to mark
			// this in POST /api/settings/upsert's generic key/value switch
			// was the WRONG handler (that one backs the advanced raw
			// key/value table, not the currency picker), so an operator
			// using the shipped UI was still gated on their next import.
			// Left the upsert-handler marking in place too (harmless, and
			// correct for a caller that does use the raw table), but this
			// is the one that actually matters for the real UI.
			extra[common.KeyCurrencyConfirmed] = "true"
			// Chosen in the currency card: the data file's decimals from
			// now on, in the same batch so a main till applies it too.
			extra[common.KeyCurrencyDecimalsInForce] = currencyDecimalsRecord(v, httpx.CurrencyDecimalsOnFile(v))
		}
		if currencyDisplay != "" {
			st.CurrencyDisplay = currencyDisplay
			auditPayload["currency_display"] = currencyDisplay
		}
		if ownSymbolSet {
			st.CurrencyOwnSymbol = ownSymbolRecord
			auditPayload["currency_own_symbol"] = ownSymbolRecord
		} else if code, _, _, ok := httpx.ParseCurrencyOwnSymbol(st.CurrencyOwnSymbol); ok && code != st.Currency {
			// Another currency was chosen: the old currency's symbol goes.
			st.CurrencyOwnSymbol = ""
			auditPayload["currency_own_symbol"] = ""
		}
		countryChanged := false
		if v := strings.TrimSpace(r.Form.Get("country")); v != "" {
			// ut-docs#1750: the second writer of store.country. A reviewer
			// reproduced a manager-only bypass through THIS handler after
			// the first fix guarded only /api/settings/upsert.
			if !requireFiscalAuthorityForCountryChange(w, r, d, v) {
				return
			}
			// ut-docs#2980: on an additional till the country travels to
			// the main till with the save below, and the main till resets
			// ITS posture and decides the owner check with its own roles;
			// this till's fiscal state changes only through its next pull.
			if !follows {
				if err := clearFiscalStateForCountryChange(r.Context(), d, actorIDFor(r), v); err != nil {
					common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings", err) // page-error:allow /api/ route
					return
				}
			}
			countryChanged = countryChanging(d, v)
			st.Country = v
			auditPayload["country"] = v
			// ut-docs#1027: re-derive locale from the new country when the
			// operator didn't explicitly post one in the same request —
			// "changing country afterwards re-derives the locale... never
			// silently leaves a mismatched pair." See localeSafeToPreset's
			// own doc comment for why this is gated at all (RTL/digit
			// rendering, not just translated text) and why a non-RTL
			// locale doesn't need its pack installed first. If the
			// country's default isn't safe yet, locale is left exactly as
			// it was — a partial, not full, answer to "never mismatched,"
			// but the safe one.
			//
			// ut-docs#1074: also never re-derive once the operator has
			// EXPLICITLY chosen a locale via Settings' Language card
			// (common.KeyLocaleConfirmed) — a country change is not that
			// choice, and silently overriding it here would be the exact
			// clobber this same card exists to prevent, just from a
			// different call site.
			if strings.TrimSpace(r.Form.Get("locale")) == "" {
				localeConfirmed, _, lcErr := d.Settings.Get(r.Context(), common.KeyLocaleConfirmed)
				if lcErr != nil {
					logging.L().Warnf("settings: read %s: %v", common.KeyLocaleConfirmed, lcErr)
				}
				if localeConfirmed != "true" {
					if cs, ok, csErr := data.NewCountrySettingsRepo(d.Db).Get(r.Context(), v); csErr == nil && ok &&
						cs.DefaultLocale != st.Locale && localeSafeToPreset(cs.DefaultLocale) {
						st.Locale = cs.DefaultLocale
						auditPayload["locale"] = cs.DefaultLocale
					}
				}
			}
		}
		if v := strings.TrimSpace(r.Form.Get("region")); v != "" {
			st.Region = v
			auditPayload["region"] = v
		}
		// Whether this request carried an ACCEPTED explicit locale — the
		// Language card's own field. Drives the ut-docs#2135 cookie clear
		// below; a rejected value must not clear anything.
		localeChosen := false
		installLocale := ""
		if v := strings.TrimSpace(r.Form.Get("locale")); v != "" {
			// Reject silently rather than 400 (ut-docs#861) — matches this
			// handler's existing lenient contract (see the comment at its
			// top: "empty fields are simply skipped, a bad taxRatePct is
			// ignored"). An unrecognized locale isn't just cosmetically
			// wrong the way an unknown currency code is (that falls back to
			// a plain "CODE 1.23" format): it would make T() fall back to
			// raw keys sitewide for anything with no request to resolve a
			// per-browser preference from — notification email in
			// particular, the exact case this card exists to fix.
			if httpx.InstalledLocale(v) {
				// ut-docs#5751: a bare pick of the shop's own language keeps
				// its region (en-US stays en-US), so date order survives.
				stored := resolveShopLocalePick(r.Context(), d, v, st.Country)
				st.Locale = stored
				auditPayload["locale"] = stored
				localeChosen = true
				// ut-docs#1074: this form field is the one genuine
				// operator-explicit locale choice (Settings' Language
				// card) — mark it confirmed so no later derivation
				// (ut-docs#1027's country-change re-derive, or this
				// card's own base-plugin-install catch-up) ever
				// silently overrides it.
				extra[common.KeyLocaleConfirmed] = "true"
			} else {
				// ut-docs#4477: maybe a catalog language that isn't
				// installed yet; queued below, once the save has succeeded.
				installLocale = v
			}
		}
		// ut-docs#2948: on an additional till the ut-docs#2135 generation
		// bump below must reach the main till in the same batch -- a local
		// bump would be reverted by the next pull.
		localeGeneration := int64(-1)
		// A failed read skips the bump rather than sending 1, which could move
		// the shop's generation backwards (#2948 review finding 2).
		if localeChosen && follows {
			if cur, _, err := d.Settings.Get(r.Context(), common.KeyLocaleGeneration); err != nil {
				logging.L().Errorf("settings: read %s: %v", common.KeyLocaleGeneration, err)
			} else {
				n, _ := strconv.ParseInt(cur, 10, 64)
				localeGeneration = n + 1
				extra[common.KeyLocaleGeneration] = strconv.FormatInt(localeGeneration, 10)
			}
		}
		// TaxInclusive/AllowNegativeInventory are deliberately NOT set here:
		// the only caller (the currency card) never posts them, and an
		// unconditional write silently zeroed both on every currency change
		// (ut-docs#178). They're settable via /api/settings/upsert instead
		// (store.tax_inclusive / pos.allow_negative_inventory).
		// taxRatePct keeps its guard below though no shipped UI posts it
		// here either — not dead code, exercised by TestDisplayAndStoreSettings.
		// Same percent grammar as every other store.tax_rate writer:
		// 0–100, fractional allowed (ut-docs#3259).
		if v := r.Form.Get("taxRatePct"); v != "" {
			if bp, ok := taxrate.ParsePercent(v); ok {
				st.TaxRateBP = bp
				auditPayload["tax_rate_pct"] = taxrate.FormatPercent(bp)
			}
		}
		if err := saveStateThrough(r.Context(), d, elev, base, st, extra); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			http.Error(w, "could not save", http.StatusInternalServerError)
			return
		}
		d.SetState(st)
		// ut-docs#2980: on an additional till the main till queues them.
		// The queue itself is per-till (ut-docs#2998); this till gets the
		// packs through the plugin-set sync once the main till has
		// installed them (ut-docs#460, syncPullPlugins).
		if countryChanged && !follows {
			// ut-docs#1068: the new country's base plugins, as the wizard queues them.
			queueBasePluginsForCountryChange(r.Context(), d, st.Country)
			startCustomerPhoneE164BackfillForCountryChange(d) // ut-docs#3992
		}
		common.InitCurrencyFromState(st)
		if currencyCode != "" {
			// Chosen in the currency card: the data file's decimals from now on.
			markCurrencyChosen(r.Context(), d.Settings, st.Currency)
		}
		// Live-apply, no restart (ut-docs#861) — st.Locale is always the
		// current-or-just-changed value (CurrentState() seeds it when the
		// "locale" field wasn't posted this call), same unconditional-call
		// shape as InitCurrency above. SetDefaultLocale is itself a no-op on
		// an empty value, so a till whose Locale has genuinely never been
		// set (fresh boot, before LoadState's cfg.Locales.Locale fallback
		// even applies) can't accidentally blank the wired translator.
		httpx.SetDefaultLocale(st.Locale)
		if localeChosen {
			// ut-docs#2135: setting the shop default is not enough — a
			// ut_lang cookie from an earlier ?lang= link (clicking through
			// /setup in English is the common way to acquire one) overrides
			// it on every page, for a year. Retire every such override
			// shop-wide. This is what makes re-applying the language the
			// shop is ALREADY set to do something, which is precisely what
			// an operator does when the screen shows the wrong language and
			// Settings already says the right one — and what lets that fix
			// reach a till the manager is not standing at.
			if localeGeneration >= 0 {
				// Already written through with the save (ut-docs#2948).
				httpx.SetLocaleGeneration(localeGeneration)
			} else if !follows {
				// On a till that follows one, a failed generation read
				// skipped the bump: a local one would only be reverted by
				// the next pull (ut-docs#2999).
				retireLocaleOverrides(r.Context(), d.Settings)
			}
		}
		// In place: replacing the engine would empty a basket in progress.
		// Both engines: the kiosk's separate instance (ut-docs#449) must see
		// the same tax config or it would silently charge stale rates.
		applyEngineConfig(r.Context(), d)
		if localeChosen {
			// ut-docs#4477: an explicit language save, the chip's own apply
			// included, settles any language still waiting on its pack.
			clearLanguageSwitchPending(r.Context(), d)
		} else if installLocale != "" && queueSettingsLanguageInstall(r.Context(), d, installLocale) {
			// ut-docs#4477: queued for a background download; the Language
			// card's chip applies it through this handler once it has
			// arrived. st.Locale stays as it is until then.
			auditPayload["locale_install"] = localetag.Normalize(installLocale)
		}
		settingsAudit(r, posRepo, elev, "settings", "-", "store_settings_saved", auditPayload)
		settingsRespondSaved(w, r, elev)
	})

	// generic key/value upsert
	mux.HandleFunc("POST /api/settings/upsert", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		key := strings.TrimSpace(r.Form.Get("key"))
		value := strings.TrimSpace(r.Form.Get("value"))
		// Key-independent validation BEFORE the elevation gate (ut-docs#557
		// convention — a request that was always going to 400 must not burn
		// an approver's live PIN entry). The fiscal.* key gates below are
		// deliberately NOT moved: they are ADR-0048's own separate
		// authorization layer, out of scope for ut-docs#796.
		if key == "" {
			http.Error(w, "key required", http.StatusBadRequest)
			return
		}
		if credentialSettingKey(key) {
			http.Error(w, "this setting cannot be edited here", http.StatusForbidden)
			return
		}
		// ADR-0147 §1 (ut-docs#574): the retention mode decides when local
		// legal records are deleted, so it changes only through
		// POST /api/settings/report-retention — its validation, the
		// cloud_backup gate, elevation and audit. A raw upsert would skip all
		// four.
		if key == common.KeyReportRetentionMode {
			common.LocalizedError(w, r, http.StatusForbidden, "settings.retention.err_use_retention_card")
			return
		}
		// ut-docs#6179: the gift voucher slip text takes the designer's rule
		// here too, and the normalised text is what is stored.
		if key == keyReceiptVoucherSlipText {
			norm, err := normalizeVoucherSlipText(value)
			if err != nil {
				httpx.RefuseText(w, voucherSlipTextTooLongMsg(httpx.ResolveLocale(w, r)), http.StatusUnprocessableEntity)
				return
			}
			value = norm
		}
		// ut-docs#5862 (review finding): this till's name keys take the
		// Till name card's single-line rule here too, before the elevation
		// gate, so the raw editor cannot store a name that card refuses.
		if key == "till.name" || key == "sync.till_name" {
			if _, err := data.CheckSingleLineName(value); err != nil {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), keyNameInvalidCharacters), http.StatusBadRequest)
				return
			}
		}
		// ut-docs#5874, ut-docs#5894: the shop name takes the one shared
		// shop-name check (config.CheckStoreName: the Shop name card's rule
		// plus the single-line rule) here too, before the elevation gate,
		// and the normalised name is what is stored - the raw editor cannot
		// do what the card refuses.
		if key == common.KeyStoreName {
			norm, err := config.CheckStoreName(value)
			if err != nil {
				msgKey := keyNameInvalidCharacters
				if !errors.Is(err, config.ErrStoreNameInvalidChars) {
					msgKey = storeNameErrorKey(err)
				}
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), msgKey), http.StatusBadRequest)
				return
			}
			value = norm
		}
		// ut-docs#244: validate before persisting, not just before reflecting
		// into RuntimeState — the old code let an unparsable value through to
		// d.Settings.Set unchanged (silently no-op'ing only the in-memory
		// reflection below), so the DB and the live state disagreed with no
		// operator feedback at all.
		if key == common.KeyServiceChargeRate {
			// ut-docs#9013: folded before it is parsed AND stored, so the row
			// (and sync) holds 0-9. The parser itself also reads stored values.
			value = numtext.Latin(value, '.')
			bp, ok := common.ParseServiceChargeRateBasisPoints(value)
			if !ok {
				// Localized since ut-docs#962: this body is now actually
				// RENDERED to the operator (settings.html's All-settings
				// card surfaces a refused upsert), so an English-only
				// literal would show through in every locale.
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), "settings.service_charge.invalid_rate"), http.StatusBadRequest)
				return
			}
			// ut-docs#962: a service-charge/cover line on a bill has been
			// illegal in Turkey since the 2026-01-30 Fiyat Etiketi
			// Yönetmeliği amendment (₺3,973 per receipt under Law 6502
			// art. 77) — the setting is not the merchant's to enable, so
			// this is refused here rather than silently accepted and
			// zeroed out later at the tender path (common.
			// EffectiveServiceChargeRateBP is the fail-closed backstop for
			// whatever reaches there regardless, e.g. a rate saved before
			// the shop's country was set to TR).
			if bp > 0 && common.ServiceChargeForbidden(d.CurrentState().Country) {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), "settings.service_charge.tr_forbidden"), http.StatusBadRequest)
				return
			}
		}
		// ut-docs#3255: same validate-before-persisting reasoning — a
		// percent 0–100 with at most two decimals ('.' or ','; fractional
		// since ut-docs#3259, e.g. Switzerland's 8.1), stored normalised so
		// "025" is kept as "25" and "8,10" as "8.1".
		if key == common.KeyTaxRate {
			bp, ok := taxrate.ParsePercent(value)
			if !ok {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), "taxcodes.err.invalid_rate"), http.StatusBadRequest)
				return
			}
			value = taxrate.FormatPercent(bp)
		}
		// ut-docs#5410: a display mode outside auto|symbol|code is refused,
		// never clamped, so the stored row is what the screen renders.
		if key == common.KeyCurrencyDisplay && !httpx.IsCurrencyDisplayMode(value) {
			http.Error(w, "mode must be one of auto, symbol, code", http.StatusBadRequest)
			return
		}
		// The shop's own currency symbol: empty (none) or a well-formed
		// record; anything else is refused, never stored.
		if key == common.KeyCurrencyOwnSymbol && value != "" {
			if _, _, _, ok := httpx.ParseCurrencyOwnSymbol(value); !ok {
				http.Error(w, "value must be empty or CODE:before:TEXT or CODE:after:TEXT", http.StatusBadRequest)
				return
			}
		}
		// The raw table is a second door to store.currency: the same rule as
		// the currency card (a code the pickers do not offer is refused).
		if key == common.KeyCurrency {
			value = strings.ToUpper(strings.TrimSpace(value))
			if !httpx.IsKnownCurrency(value) {
				http.Error(w, "currency must be a currency code this till offers", http.StatusBadRequest)
				return
			}
			if value == d.CurrentState().Currency && currencyKeepsEarlierDecimals(r.Context(), d.Settings, value) {
				http.Error(w, fmt.Sprintf(httpx.T(httpx.ResolveLocale(w, r), "settings.currency.error.keeps_earlier_decimals"), value), http.StatusConflict)
				return
			}
		}
		// ut-docs#2499: same validate-before-persisting reasoning as the
		// service-charge rate above. An out-of-enum browsing mode would be
		// clamped to the default on the very next LoadState, so the DB row
		// and what the sell screen actually renders would silently disagree
		// — refuse it with the same message the dedicated handler gives.
		if key == common.KeyBrowsingMode && common.ClampBrowsingMode(value) != value {
			http.Error(w, "mode must be one of category_tabs, all_filter_chips, strip_overflow", http.StatusBadRequest)
			return
		}
		// ut-docs#2781: no side door around the dedicated display-mode
		// handler's satellite gate.
		// ut-docs#4263: nor around its additional-till confirm (an additional
		// till becoming a kiosk must ask first and tell the main till).
		// ut-docs#4295: and only a real device profile, as that handler's
		// err_invalid_mode (an unknown value would leave the till in no mode).
		// ADR-0251 switch: only "", "0" or "1" (a "true" would read as off).
		if key == modeAnyRoleSetting && !validModeAnyRoleValue(value) {
			http.Error(w, modeAnyRoleSetting+" must be 0 or 1", http.StatusBadRequest)
			return
		}
		if key == "display.mode" {
			if !validDisplayMode(value) {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), "settings.display.err_invalid_mode"), http.StatusBadRequest)
				return
			}
			if refusal := displayModeRoleRefusal(r.Context(), d, ownTillRole(r.Context(), d), value); refusal != "" {
				httpx.RefuseText(w, httpx.T(httpx.ResolveLocale(w, r), refusal), http.StatusBadRequest)
				return
			}
		}
		// ADR-0083 (ut-docs#1767): the two signing-device posture keys are
		// stored per country, but the form field / cloud directive still
		// sends their flat logical names. Resolve once, up front: every
		// fiscal gate below switches on logicalKey, and every read/write
		// goes to storageKey. For any other key both are simply key.
		logicalKey, storageKey := resolveFiscalPostureKey(d, key)
		// ADR-0226 / ADR-0229 (ut-docs#7349): the signing provider and the
		// card's till-local state are written only by the provider page, the
		// setup wizard and the service. A free-text edit here could select a
		// provider without the clean-boundary check or forge "configured".
		if tillOwnedFiscalKey(key) {
			http.Error(w, key+" is not settable via this endpoint", http.StatusBadRequest)
			return
		}
		// ADR-0048 rejecting VALIDATION (not authorization) — applies
		// regardless of who's asking, so hoisted above the elevation gate
		// below (ut-docs#796 review finding #2): without this, a manager
		// posting one of these two always-400 cases got walked through a
		// live PIN entry for a request that was always going to fail,
		// exactly the cost the key/service-charge checks above already
		// avoid. The actual AUTHORIZATION checks (canPerform on
		// "fiscal_tse_override") stay below, after the elevation gate,
		// unchanged — they depend on the SESSION user, not on whether
		// "settings" got elevated (see the comment there).
		switch logicalKey {
		case fiscal.KeyOverrideUntil, fiscal.KeyOverrideReason, fiscal.KeyOverrideActor:
			// Fabricating a non-empty override here is refused for
			// everyone — real validation, not a role check. Clearing
			// (empty value) is allowed past this point; its actual
			// authorization (owner-only) is the canPerform check below.
			if value != "" {
				http.Error(w, "fiscal override state is managed via POST /api/fiscal/signing-override", http.StatusBadRequest)
				return
			}
		case wireKeySigningDeviceFailingSince:
			// ADR-0048 Decision 1: "Not operator-settable in this card" —
			// no UI control ships for this key at all, set or clear, by
			// design (a fake "mark as failing"/"mark as fixed" toggle would
			// let an operator manufacture or erase the very state the
			// override exists to gate). Written only by tests directly, or
			// by a future real fiscal.sign.ask failure callback (#675) —
			// never through this generic editor, for anyone. Always 400,
			// for anyone — no role can ever make this key settable here.
			http.Error(w, "fiscal.signing_device_failing_since is not settable via this endpoint", http.StatusBadRequest)
			return
		case tseCredentialHeldKey:
			// ut-docs#7050: bookkeeping written only by TSE provisioning and
			// the boot check, and cleared as a side effect of a manual
			// configured write below; a free-text edit could forge or erase
			// the very record the restore check reads.
			http.Error(w, tseCredentialHeldKey+" is not settable via this endpoint", http.StatusBadRequest)
			return
		}
		// Mutating + audit-writing (ut-docs#796): this replaces ONLY the
		// old flat `if !canPerform(d, r, "settings") { 403 }` outer gate —
		// the interior fiscal_tse_override gates below still check the
		// SESSION user, exactly as before (ADR-0048); an elevated
		// "settings" approval never grants "fiscal_tse_override".
		elev := settingsChangeCheck(d, r, "settings", r.Form.Get("override_pin"))
		if elev.Outcome == needsElevation {
			locale := httpx.ResolveLocale(w, r)
			renderElevationPrompt(w, r, "/api/settings/upsert", "#settings-upsert-msg",
				fmt.Sprintf(httpx.T(locale, "elevation.summary.setting_upsert"), key, value),
				[]elevationHiddenField{
					{Name: "key", Value: key},
					{Name: "value", Value: value},
				}, elev)
			return
		}
		// ADR-0048: this generic editor must not be a side door around the
		// fiscal gate. The override window/metadata is written only by
		// POST /api/fiscal/signing-override (typed acknowledgement, duration
		// cap, audit) — fabricating one here is refused for everyone
		// (validated above); clearing (empty value = revoking an override
		// early) stays possible for an owner, checked here. The fiscal.*
		// flags themselves are owner(admin)-only, not manager-level like
		// the rest of this page — this authorization check reads the
		// SESSION user (canPerform, not the elevation's approver), so an
		// elevated "settings" approval alone can never satisfy it.
		switch logicalKey {
		case fiscal.KeyOverrideUntil, fiscal.KeyOverrideReason, fiscal.KeyOverrideActor:
			if !canPerform(d, r, "fiscal_tse_override") {
				httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
				return
			}
		case fiscal.KeySystemOfRecord, wireKeySigningDeviceConfigured:
			if !canPerform(d, r, "fiscal_tse_override") {
				httpx.RenderError(w, r, http.StatusForbidden, "fiscaldevice.error.owner_required", nil)
				return
			}
		}
		if err := rejectRealSalesOn(r.Context(), d, logicalKey, value); errors.Is(err, errRealSalesNotAllowed) {
			httpx.RenderError(w, r, http.StatusConflict, "fiscaldevice.error.real_signing_off", nil)
			return
		} else if errors.Is(err, errShopDetailsMissing) {
			httpx.RenderError(w, r, http.StatusConflict, "fiscaldevice.error.shop_details_missing", nil)
			return
		} else if err != nil {
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings", err) // page-error:allow /api/ route
			return
		}
		realSalesOffBy, ok := realSalesOffApprover(w, r, d, key, logicalKey, storageKey, value)
		if !ok {
			return
		}
		// ut-docs#1750: a country edit goes through the shared invariant
		// every writer of store.country uses (fiscal_country_change.go) —
		// before the value is persisted, so a failure can never leave the
		// country moved with the old country's posture still set. Since
		// ADR-0083 the posture rows are per country, so this is
		// shop-configuration hygiene plus an owner check on changing a
		// live shop's tax jurisdiction, no longer a shared-key guard.
		countryChanged := false
		// ut-docs#5779: the locale the country implies, decided BEFORE the
		// write so it persists with the country (one SetMany) and not only
		// in memory.
		var derivedLocale string
		if key == common.KeyCountry {
			if !requireFiscalAuthorityForCountryChange(w, r, d, value) {
				return
			}
			// ut-docs#1068: decided before the write -- a rederive reloading
			// state from the DB afterwards would hide the change.
			countryChanged = countryChanging(d, value)
			// ut-docs#2980: on an additional till the country goes through
			// the main till (saveShopSettings below), which resets ITS
			// posture and decides the owner check with its own roles; this
			// till's fiscal state changes only through its next pull.
			if !tillFollowsMain(r.Context(), d) {
				if err := clearFiscalStateForCountryChange(r.Context(), d, actorIDFor(r), value); err != nil {
					common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings", err) // page-error:allow /api/ route
					return
				}
				// ut-docs#1027 / #1074 / #5779: the same rule the main till
				// applies (confirmed guard, safe-to-preset, no-op when
				// equal). A lookup error derives nothing; the country save
				// itself stays lenient.
				loc, lerr := derivedLocaleForCountry(r.Context(), d, value)
				if lerr != nil {
					logging.L().Warnf("settings: derive locale for country: %v", lerr)
				} else {
					derivedLocale = loc
				}
			}
		}
		// Read the prior value first so the fiscal-toggle audit below can
		// record the actual transition, not just the new value.
		fiscalToggleAction := ""
		switch logicalKey {
		case fiscal.KeySystemOfRecord:
			fiscalToggleAction = "system_of_record_changed"
		case wireKeySigningDeviceConfigured:
			fiscalToggleAction = "tse_configured_changed"
		}
		prevFiscalValue := ""
		if fiscalToggleAction != "" {
			prevFiscalValue, _, _ = d.Settings.Get(r.Context(), storageKey)
		}
		// ut-docs#2791: a shop-wide key goes through the main till on an
		// additional till; a refusal writes nothing and skips every side
		// effect below.
		kv := map[string]string{storageKey: value}
		// ut-docs#7050: a manual configured write means the shop's signing
		// device is no longer (only) the cloud-provisioned one (a real change of
		// the flag only, not a no-op re-save), so the
		// "credential must be on disk" marker is stale. An additional till
		// never writes it (its main till does, in sync_settings.go).
		if logicalKey == wireKeySigningDeviceConfigured && prevFiscalValue != value && !tillFollowsMain(r.Context(), d) {
			kv[tseCredentialHeldKey] = "false"
		}
		// ut-docs#2791 review: keys this write implies travel in the SAME
		// batch, so the main till applies them in one transaction -- a
		// second round-trip could land the currency without its
		// confirmation, and a locally bumped store.locale_generation would
		// be reverted by the next pull.
		if key == common.KeyCurrency {
			// An explicit Settings write is exactly the "operator chose
			// this" signal ut-docs#970's import gate needs -- mark it
			// confirmed so a catalogue import never re-asks after this.
			kv[common.KeyCurrencyConfirmed] = "true"
		}
		if derivedLocale != "" {
			// Not KeyLocaleConfirmed/KeyLocaleGeneration: a derivation is
			// not an operator choice (common/state.go).
			kv[common.KeyLocale] = derivedLocale
		}
		localeGeneration := int64(-1)
		if key == common.KeyLocale && httpx.InstalledLocale(value) && tillFollowsMain(r.Context(), d) {
			cur, _, _ := d.Settings.Get(r.Context(), common.KeyLocaleGeneration)
			n, _ := strconv.ParseInt(cur, 10, 64)
			localeGeneration = n + 1
			kv[common.KeyLocaleGeneration] = strconv.FormatInt(localeGeneration, 10)
		}
		if err := saveShopSettings(r.Context(), d, elev, kv); err != nil {
			if respondSettingsSyncError(w, r, err) {
				return
			}
			common.LogAndLocalizedError(w, r, http.StatusInternalServerError, "settings.error.save_failed", "settings_fiscal", err)
			return
		}
		// ut-docs#5779: an additional till derives nothing itself -- main
		// does -- so its memory follows the store.locale row main's answer
		// mirrored (main's confirmed guard wins; a failed mirror leaves the
		// old row and so the old memory).
		if key == common.KeyCountry && tillFollowsMain(r.Context(), d) {
			if v, _, _ := d.Settings.Get(r.Context(), common.KeyLocale); localeSafeToPreset(v) {
				derivedLocale = v
			}
		}
		// Every write to the fiscal posture toggles is itself audit-logged
		// (ADR-0048 Decision 1): the shop's own trail honestly records when
		// it declared itself in- or out-of-scope. The setting write itself
		// already succeeded by this point, so a failed audit insert doesn't
		// fail the request (the toggle did take effect) — but it must not
		// be silently swallowed either, since a lost audit entry here is
		// exactly the gap ADR-0048 added this logging to close.
		if fiscalToggleAction != "" && prevFiscalValue != value {
			// Recorded against the row actually written (the per-country
			// storage key, ADR-0083), so the trail names the market whose
			// posture changed rather than the flat logical name.
			payload := map[string]any{"actor": getSessionUserID(r), "from": prevFiscalValue, "to": value}
			if realSalesOffBy != "" {
				payload["approved_by"] = realSalesOffBy
			}
			if auditErr := data.NewPOSRepo(d.Db).InsertAudit(r.Context(), nil, getSessionUserID(r),
				"fiscal_settings", storageKey, fiscalToggleAction, payload,
				time.Now().UTC().Format(time.RFC3339), ""); auditErr != nil {
				logging.L().Errorf("fiscal settings: audit log for %s (%s -> %s) failed: %v", storageKey, prevFiscalValue, value, auditErr)
			}
		}
		// General upsert audit (ut-docs#796), mutually exclusive BY KEY with
		// the ADR-0048 fiscal-toggle audit above: for the two fiscal posture
		// toggles that block is the authoritative record (it captures the
		// actual from→to transition, and skips no-op re-saves on purpose) —
		// double-logging the same single write as a generic
		// "setting_upserted" row too would make the trail ambiguous (two
		// rows, one write). Every other key gets the generic entry here,
		// including an early override-clear (fiscal.override_* set to ""),
		// which previously left no trace at all.
		if fiscalToggleAction == "" {
			settingsAudit(r, posRepo, elev, "settings", key, "setting_upserted",
				map[string]any{"key": key, "value": value})
		}
		// reflect into state for known keys
		truthy := func(v string) bool { return strings.ToLower(v) == "true" || v == "1" || v == "on" }
		// ut-docs#1027 / #5779: this raw key/value table is the shipped UI
		// path that changes store.country after setup, so the derived locale
		// (decided and persisted with the write above) is persisted and
		// live-applied here.
		st := d.UpdateState(func(s *common.RuntimeState) {
			switch key {
			case common.KeyTheme:
				s.Theme = value
			case common.KeyCurrency:
				s.Currency = value
			case common.KeyCurrencyDisplay:
				s.CurrencyDisplay = value // validated above
			case common.KeyCurrencyOwnSymbol:
				s.CurrencyOwnSymbol = value // validated above
			case common.KeyCountry:
				s.Country = value
				if derivedLocale != "" && derivedLocale != s.Locale {
					s.Locale = derivedLocale
				}
			case common.KeyRegion:
				s.Region = value
			case common.KeyLocale:
				// ut-docs#861 review finding F2: without this case,
				// SaveState's now-unconditional KeyLocale write (added by
				// this same card) meant an operator editing store.locale
				// via this raw table saw it silently reverted on the very
				// next /api/settings/save from any OTHER card (that
				// handler always writes back CurrentState().Locale, which
				// this switch never updated) — the exact ut-docs#178 class
				// of bug its own comment two cases up warns about. Same
				// validation as the shipped Language card, not the bare
				// unvalidated pass-through Currency/Country get above: an
				// invalid locale here breaks T() rendering sitewide
				// immediately (worse blast radius than an unknown currency
				// code, which just falls back to a plain "CODE 1.23"
				// format), so this is closer in kind to the
				// KeyServiceChargeRate validation below than to Currency.
				if httpx.InstalledLocale(value) {
					s.Locale = value
				}
			case common.KeyTaxInclusive:
				s.TaxInclusive = truthy(value)
			case common.KeyTaxRate:
				// Already validated and normalised above (ut-docs#3259).
				if bp, ok := taxrate.ParsePercent(value); ok {
					s.TaxRateBP = bp
				}
			case common.KeyServiceChargeRate:
				// Already validated above; guard kept for defensive safety.
				if bp, ok := common.ParseServiceChargeRateBasisPoints(value); ok {
					s.ServiceChargeRateBasisPoints = bp
				}
			case common.KeyAllowNegativeInventory:
				s.AllowNegativeInventory = truthy(value)
			case common.KeyBrowsingMode:
				// Already validated above (a bad value is a 400, never a
				// silent clamp); the clamp here is defensive only.
				s.BrowsingMode = common.ClampBrowsingMode(value)
			}
		})
		switch key {
		case common.KeyCurrency, common.KeyCurrencyDisplay, common.KeyCurrencyOwnSymbol:
			common.InitCurrencyFromState(st)
			if key == common.KeyCurrency {
				markCurrencyChosen(r.Context(), d.Settings, st.Currency)
			}
			// store.currency_confirmed was saved with the currency above.
		case common.KeyTheme:
			// ut-docs#2362, same class of gap as ut-docs#2121's display.mode
			// case below: this generic key/value door set s.Theme above but
			// never republished it to httpx, so RenderError kept the PREVIOUS
			// theme (or none) until restart when a theme was changed through
			// this table instead of the dedicated /api/settings/theme handler.
			httpx.InitTheme(st.Theme)
		case common.KeyLocale:
			// Live-apply here too (ut-docs#861 review F2) — same
			// unconditional-on-current-value shape as InitCurrency above;
			// SetDefaultLocale's own empty-guard makes this safe even when
			// the switch above left s.Locale untouched (invalid value).
			httpx.SetDefaultLocale(st.Locale)
			// Same reasoning as the Language card (ut-docs#2135): editing
			// store.locale by hand here is just as explicit a shop choice,
			// so it must not be silently outvoted by a stale per-browser
			// cookie either. Guarded on the value actually having been
			// ACCEPTED above — a rejected locale changes nothing, so it
			// must not throw away anyone's override.
			if localeGeneration >= 0 {
				// Already bumped through the main till with the locale.
				httpx.SetLocaleGeneration(localeGeneration)
			} else if httpx.InstalledLocale(value) {
				retireLocaleOverrides(r.Context(), d.Settings)
			}
		case common.KeyTaxInclusive, common.KeyTaxRate, common.KeyServiceChargeRate, common.KeyCountry:
			// In place: replacing the engine would empty a basket in progress.
			// Both engines — see the currency-card handler above (ut-docs#449).
			//
			// KeyCountry is in this list because the effective service-charge
			// rate is country-derived (ut-docs#962): a shop that switches to
			// TR with a rate still configured would otherwise keep quoting an
			// illegal service-charge line on the basket and the customer
			// display until the process restarted — while the tender path
			// already recomputes it as 0, so the screen and the recorded sale
			// would disagree as well. Leaving TR restores the still-stored
			// rate by the same path (the suppression never erases it).
			// ut-docs#1027: live-apply a country-derived locale change too
			// (harmless no-op via SetDefaultLocale's own empty-guard when
			// derivedLocale above didn't fire) — same reasoning as the
			// KeyLocale case just above.
			httpx.SetDefaultLocale(st.Locale)
			// ut-docs#2980: on an additional till the main till queues them.
			if countryChanged && !tillFollowsMain(r.Context(), d) {
				// ut-docs#1068: the new country's base plugins, as the wizard queues them.
				queueBasePluginsForCountryChange(r.Context(), d, value)
				startCustomerPhoneE164BackfillForCountryChange(d) // ut-docs#3992
			}
			applyEngineConfig(r.Context(), d)
		case "display.mode":
			// ut-docs#2121: this generic key/value door didn't get the same
			// side effects as the dedicated POST /api/settings/display-mode
			// handler above — same class of bug ut-docs#2099's review found
			// in newRederiveSettings. Keep httpx's live display mode
			// in step with what was just persisted, exactly as the
			// dedicated handler does right after its own d.Settings.Set —
			// without this it stays stale until restart.
			httpx.InitDisplayMode(value) // ut-docs#2154
			// ut-docs#1259 (pre-existing gap, not introduced by #2099): the
			// dedicated handler revokes the acting session before entering
			// self_order, since that mode is customer-facing and auth-exempt
			// (/self-order, /api/self-order/*) — without this, this generic
			// path left the acting browser signed in one navigation away
			// from an authenticated /settings, the exact door #1259 closed
			// for the other handler. Mirrored here verbatim: revoke only the
			// acting session (ut-docs#1301 finding NB-2's decided scope),
			// clear its cookie, and audit the revoke as its own event.
			if value == "self_order" {
				if c, err := r.Cookie(auth.CookieName); err == nil && d.AuthSvc != nil {
					d.AuthSvc.Logout(r.Context(), c.Value)
					settingsAudit(r, posRepo, elev, "user", elev.ActorID, "self_order_session_revoked", nil)
				}
				setSessionCookie(w, "", -1)
			}
		case data.OrderTypePromptModeKey:
			// ut-docs#2282, same ut-docs#2121 class of gap as display.mode
			// just above: this generic key/value door needs the identical
			// live-republish the dedicated POST /api/settings/order-type-
			// prompt handler does right after its own d.Settings.Set, or the
			// sale screen's data-order-type-prompt-mode attribute (and so
			// the intercept behaviour it drives) stays stale on THIS till
			// until it restarts. InitOrderTypePromptMode already falls back
			// to "top" for anything not one of the four valid values, so no
			// extra validation is needed here.
			httpx.InitOrderTypePromptMode(value)
		case fxlevel.KeyZoomExtended:
			// ut-docs#7449: the extended-zoom switch takes effect live, the
			// same republish the effects level does (base.html data-zoom-ext).
			httpx.InitZoomExtended(value == "true")
		}
		settingsRespondSaved(w, r, elev)
	})
}

// Wire-level names of the two per-country signing-device posture keys
// (ADR-0083, ut-docs#1767). These are the LOGICAL identifiers the settings
// form and the cloud set_setting directive still send — deliberately
// unchanged, so no template, i18n string or directive contract moved with
// the split — and NOT storage keys: the row actually read and written is
// fiscal.SigningDeviceConfiguredKey(country) /
// fiscal.SigningDeviceFailingSinceKey(country) for the shop's current
// country, resolved by resolveFiscalPostureKey. Nothing outside the upsert
// handler should name these; every other reader/writer goes through the
// fiscal package's key functions directly.
const (
	wireKeySigningDeviceConfigured   = "fiscal.signing_device_configured"
	wireKeySigningDeviceFailingSince = "fiscal.signing_device_failing_since"
)

// resolveFiscalPostureKey maps an incoming /api/settings/upsert key onto
// (logical, storage): logical is the wire-level name every fiscal-posture
// gate in the upsert handler switches on, storage is the row that is
// actually read and written. Three shapes reach here:
//
//   - the flat logical name ("fiscal.signing_device_configured"): resolved
//     to the CURRENT country's row, so the UI/directive contract is
//     unchanged by the split (ADR-0083 point 4);
//   - an explicit per-country row ("fiscal.signing_device_configured.de"),
//     which the All-settings card's free-text key input can post: stored
//     under the normalised per-country name, but classified as the SAME
//     logical key so it gets the same owner-only permission check, the same
//     fiscal-toggle audit and — for failing_since — the same unconditional
//     400. Without this the split would have opened a manager-level side
//     door onto the very rows the flat name is guarded for;
//   - anything else: passed through untouched, both values equal to key.
func resolveFiscalPostureKey(d *common.Deps, key string) (logical, storage string) {
	for _, w := range []struct {
		wire    string
		resolve func(string) string
	}{
		{wireKeySigningDeviceConfigured, fiscal.SigningDeviceConfiguredKey},
		{wireKeySigningDeviceFailingSince, fiscal.SigningDeviceFailingSinceKey},
	} {
		if key == w.wire {
			return w.wire, w.resolve(d.CurrentState().Country)
		}
		if strings.HasPrefix(key, w.wire+".") {
			return w.wire, w.resolve(strings.TrimPrefix(key, w.wire+"."))
		}
	}
	return key, key
}

// writePairError renders a refused or failed Pair as the card's error span.
// The refusals an operator can act on get their own translated message;
// everything else is the generic failure (the raw reason is only logged).
func writePairError(w http.ResponseWriter, locale string, err error) {
	var rj *enroll.RegisterHTTPError
	switch {
	case errors.Is(err, enroll.ErrRejoinNoKey):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, "tills.pair.rejoin.error_no_key")))
		return
	case errors.Is(err, enroll.ErrRejoinReplica):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, "tills.pair.rejoin.error_replica")))
		return
	case errors.As(err, &rj) && rj.Status == http.StatusConflict && rejoinRefusalKey(rj.Code) != "":
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(httpx.T(locale, rejoinRefusalKey(rj.Code))))
		return
	}
	switch {
	case errors.Is(err, enroll.ErrPairStoreMismatch):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`,
			html.EscapeString(httpx.T(locale, "settings.enrol.pair_store_mismatch")))
		return
	case errors.Is(err, enroll.ErrPairIdentityPinned):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`,
			html.EscapeString(httpx.T(locale, "settings.enrol.pair_identity_pinned")))
		return
	case errors.Is(err, enroll.ErrPairReplicaNoStore):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`,
			html.EscapeString(httpx.T(locale, "settings.enrol.pair_replica_no_store")))
		return
	case errors.Is(err, enroll.ErrMoveSourceLost):
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`,
			html.EscapeString(httpx.T(locale, "settings.move.source_lost")))
		return
	}
	var refused *enroll.MoveRefusedError
	if errors.As(err, &refused) {
		// A refused move changed nothing on this till (ut-docs#5127).
		logging.L().Warnf("enrol pair (move) refused: %v", err)
		fmt.Fprintf(w, `<span class="error">❌ %s</span>`,
			html.EscapeString(httpx.T(locale, moveRefusalKey(refused.Code))))
		return
	}
	// The raw reason is logged, never rendered: it is English-only
	// and can carry the cloud's body or the endpoint (ut-docs#4058;
	// the error never contains the pairing code or token).
	logging.L().Warnf("enrol pair failed: %v", err)
	msg := httpx.T(locale, "settings.enrol.pair_failed")
	if key := enrolFailureKey(err); key != "" {
		msg = httpx.T(locale, key)
	}
	fmt.Fprintf(w, `<span class="error">❌ %s</span>`, html.EscapeString(msg))
}

// rejoinRefusalKey names the text for a cloud refusal of an owner rejoin
// (ADR-0248), or "": the same wording as the setup wizard's.
func rejoinRefusalKey(code string) string {
	switch code {
	case "rejoin_target_changed", "rejoin_till_online", "rejoin_role_conflict", "rejoin_needs_key", "rejoin_needs_owner":
		return "setup.cloud.error." + code
	}
	return ""
}

// renderRejoinSettingsConfirm is the Settings > Tills & devices confirmation
// of an owner rejoin code (ADR-0248 §4.3): it names the identity this till
// gives up and the one it takes. No manager PIN is spent before it; its
// button posts confirm_rejoin=1 and the elevation prompt follows.
func renderRejoinSettingsConfirm(w http.ResponseWriter, r *http.Request, d *common.Deps, locale, code string, rc *enroll.RejoinConfirmError) {
	curName := enroll.DeviceName(r.Context(), d.Settings)
	curShop := kioskShopName(r.Context(), d)
	if curShop == "" || config.IsPlaceholderStoreName(curShop) {
		curShop = enroll.CurrentStatus().StoreID
	}
	shop := ""
	if rc.Store != nil {
		shop = strings.TrimSpace(rc.Store.Name)
	}
	if shop == "" {
		shop = httpx.T(locale, "setup.cloud.rejoin.shop_unnamed")
	}
	iso := func(s string) string { return bidiIsolate(stripBidiControls(s)) }
	name := iso(cloudTillName(locale, rc.Till.Name))
	renderConfirmPrompt(w, r, confirmPrompt{
		Action:   "/api/enrol/pair",
		HxTarget: "#pair-msg",
		Title:    fmt.Sprintf(httpx.T(locale, "tills.pair.rejoin.title"), name),
		Body: fmt.Sprintf(httpx.T(locale, "tills.pair.rejoin.body_enrolled"),
			name, rejoinRoleText(locale, rc.Till), iso(shop), iso(cloudTillName(locale, curName)), iso(curShop)),
		Confirm:   fmt.Sprintf(httpx.T(locale, "tills.pair.rejoin.confirm_btn"), name),
		HelpTopic: "claim",
		Danger:    true,
		Hidden: []elevationHiddenField{
			{Name: "code", Value: code},
			{Name: "confirm_rejoin", Value: "1"},
			{Name: "rejoin_device_id", Value: rc.Till.DeviceID},
		},
	})
}

// pairReplacesWorkingConnection (ut-docs#3557): this till has a working
// cloud connection of its own, so a wrong pairing code would cost the shop
// an owner-minted code to recover. A joined till with no credential of its
// own (ViaMainTill) re-registers through its main till, and a till the
// cloud has locked out (revoked, retired, unauthorized, replaced) has
// nothing working to lose. A lock-out counter that is still zero after a
// reboot only means one extra confirmation, never a lock-out.
func pairReplacesWorkingConnection(r *http.Request, d *common.Deps) bool {
	if !enroll.CurrentStatus().Registered {
		return false
	}
	if cloudAuthChipStatus().Show {
		return false
	}
	if _, replaced := tillReplaced(r, d); replaced {
		return false
	}
	return true
}

// enrolFailureKey names the message for an explicit operator registration, "Claim this
// store" or "Pair with a shop" failure that is not a network problem
// (ut-docs#3861, #3990, #4058), or "" for the generic text. A replica's refusal arrives typed
// from its main till, so IsServiceRefused covers both.
func enrolFailureKey(err error) string {
	switch {
	case enroll.IsServiceRefused(err):
		return "settings.enrol.service_unavailable"
	case errors.Is(err, enroll.ErrNotConfigured):
		return "settings.enrol.not_configured"
	case errors.Is(err, enroll.ErrAttemptBusy):
		return "settings.enrol.busy"
	case errors.Is(err, enroll.ErrStoreUnnamed):
		return "settings.enrol.name_required"
	}
	// ut-docs#5058: a replace code pairs only a new main till in the setup
	// wizard; say so instead of the generic failure.
	var he *enroll.RegisterHTTPError
	if errors.As(err, &he) && he.Status == http.StatusConflict && he.Code == "replace_code_main_till_only" {
		return "setup.cloud.error.replace_main_till_only"
	}
	return ""
}
