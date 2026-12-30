package httpx

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/universaltill/universal-till/internal/buildinfo"
)

// HeadAssets is every asset base.html's <head> loads with `?v={{ assetv … }}`
// — the persistent shell (ADR-0098) is exactly these files plus the theme
// stylesheet, so their versions are what the shell signature covers. A Go
// guard in internal/pages keeps this list equal to base.html's real tags.
var HeadAssets = []string{
	"public/app.css",
	"public/ut-motion.js", // ut-docs#2972: the shared motion code, loaded first
	"public/vendor/htmx.min.js",
	"public/vendor/alpine.min.js",
	"public/qr-scan.js",        // ut-docs#3428: shared QR/barcode detector + pairing-QR parser, loaded before app.js
	"public/time-grid-math.js", // plugin-view time grid drag maths, loaded before app.js
	"public/app.js",
	"public/join-scan.js",          // ut-docs#3428: Scan QR code button on the join screens
	"public/card-reader-picker.js", // ut-docs#6566: the "Which reader?" picker behaviour
	"public/till-confirm.js",       // ut-docs#5524: the in-page hx-confirm dialog
	"public/osk-layouts.js",        // owner 2026-12-16: keyboard language layouts (data), loaded before osk.js
	"public/osk.js",
	"public/cursor.js",
	"public/autofill.js",
	"public/input-heartbeat.js",
	"public/window-toggle.js",
	"public/record-dialog.js",
	"public/office-nav.js",
	"public/list-reorder.js", // ut-docs#2699: long-press drag reorder for admin lists
	"public/table-cards.js",  // ut-docs#3359: tables become card lists at the phone tier
	"public/category-filter.js",
	"public/item-tags.js",          // ut-docs#7870: item tag editor and list filter
	"public/icon-picker-filter.js", // ut-docs#2506: built-in icon picker search
	"public/photo-cutout.js",       // ut-docs#3127: "Remove background" in the photo pickers
	"public/radiogroup.js",         // ut-docs#5553: radiogroup arrow keys
	"public/bugreport-draft.js",    // ut-docs#2342: the bug-report draft store
	"public/sell-screen-watch.js",  // ut-docs#2765: open sale screen live catalog refresh
	"public/tour.js",               // ut-docs#3710: sale-screen guided tour
	"public/customer-search.js",    // owner 2026-12-16: shared customer search (sale picker + plugin customer field)
	"public/customer-field.js",     // owner 2026-12-16: the plugin views' customer field (delegated, must outlive page swaps)
	"public/reader.css",            // ut-docs#7093: on-reader app layout (channel reader only)
	"public/reader.js",             // ut-docs#7093: on-reader app behaviour (channel reader only)
	"public/android-update.js",     // ut-docs#4312: the shared Android in-app update flow
	"public/inline-actions.js",     // ut-docs#3325: delegated data-action/data-* hooks (no inline handlers, CSP)
	"public/translate-mode.js",     // ut-docs#4370: translate mode only (the shell signature also marks the mode)
	"public/pairing-stream.js",     // ut-docs#2743: pairing-queue push (one EventSource, opened by a server-rendered marker)
	"public/item-gallery.js",       // ut-docs#7101: the item/variant picture viewer
	"public/delivery.js",           // ut-docs#7486: delivery strip/board countdown, chime and panels
	"public/update-progress.js",    // owner 2026-12-29: the update box (step and bar over the blocked page)
	"public/working.js",            // owner 2026-12-29: the shared "in progress" window
	"public/power-panel.js",        // ut-docs#8118: the rail's Power panel (restart/close/turn off)
}

// headAssetVersion is assetVersion, indirected so a test can prove the
// signature follows an asset version change without touching mtimes.
var headAssetVersion = assetVersion

// ShellSignature identifies what a base.html page's <head> and <html>
// attributes would render for this locale and theme: the app version,
// every head asset's version, the theme stylesheet's version, the locale
// and its text direction. Rendered as <meta name="ut-shell"> and compared
// by the boosted-navigation client code before it swaps a response into
// the live document (ut-docs#2224, ADR-0098): equal → swap the page region
// only; different or absent → full document load, which is what makes the
// first navigation after a self-update, a theme change or a language change
// safe, and keeps pages outside base.html (login, setup, self-order) on
// full loads.
func ShellSignature(locale, theme string) string {
	var b strings.Builder
	b.WriteString(buildinfo.Version)
	for _, rel := range HeadAssets {
		b.WriteByte('|')
		b.WriteString(headAssetVersion(rel))
	}
	if theme == "" {
		theme = "default"
	}
	b.WriteString("|theme=")
	b.WriteString(theme)
	b.WriteByte('|')
	b.WriteString(headAssetVersion("public/themes/" + theme + ".css"))
	// Shell-level settings that base.html renders outside the swapped
	// region or that a shell script reads once at boot (osk.js reads
	// data-osk, app.js data-idle-lock, <html style> carries --ui-scale):
	// a change forces the next navigation to be a full load.
	b.WriteString("|uiscale=")
	b.WriteString(uiScaleCSS())
	b.WriteString("|osk=")
	b.WriteString(oskModeVal())
	// ADR-0119 §2: the fx-<level> class on <html> and the @view-transition
	// opt-in in <head> both follow the effects level.
	b.WriteString("|fx=")
	b.WriteString(effectsLevelVal())
	// ut-docs#7449: <html data-zoom-ext> follows the switch; appended only
	// while on so the signature is unchanged while it is off.
	if zoomExtended.Load() {
		b.WriteString("|zx=1")
	}
	b.WriteString("|idle=")
	b.WriteString(strconv.FormatInt(idleLockSecs.Load(), 10))
	b.WriteString("|lang=")
	b.WriteString(strings.ToLower(locale))
	if IsRTL(locale) {
		b.WriteString("|rtl")
	} else {
		b.WriteString("|ltr")
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}
