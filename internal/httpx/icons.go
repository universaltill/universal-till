package httpx

import (
	"fmt"
	"html/template"
	"sort"
)

// Rail icons as inline SVG (ut-docs#1423).
//
// The sale-screen nav rail used emoji glyphs (🧾 ☰ 📦 🛎️ 🐞 👥 🏷️ 🌐 👤 🔒)
// until 2026-09-02. Two rounds of per-glyph font-size tuning (#1332 second
// pass, #1348 — the `.ico-boost` class) were each verified on desktop
// Chromium and each still left 🔒 and 🐞 visibly smaller on the real
// tablet: an emoji is a glyph from whatever colour-emoji font the platform
// ships (Apple Color Emoji on macOS, Noto Color Emoji on Android and the
// Linux CI box), and every font pads every glyph differently inside its
// em-square, so a size bump tuned on one platform does not carry to the
// next. Vector icons at one box size render identically everywhere, which
// is the only thing that actually fixes it.
//
// Paths are from Lucide (https://lucide.dev, ISC licence), 24×24 grid,
// 2px stroke, currentColor — so the icon takes the rail's text colour and
// sizes purely by CSS (`.nav-toggle-ico svg` in app.css). Every entry MUST
// keep the same viewBox/stroke attributes: iconHTML wraps the bare paths in
// one shared <svg> element precisely so no icon can drift on its own again.
var railIcons = map[string]string{
	// Receipt document glyph — the fiscal-device menu tile. Was also the
	// sale-screen nav rail's "nav.till" icon until ut-docs#1896 swapped that
	// one spot to "shopping-cart" (see below): a receipt reads as a place
	// ("the till"), a cart reads as the action ("sell"), and the product
	// owner's comparison against another POS app on the pilot tablet asked for
	// the latter.
	"receipt": `<path d="M4 2v20l2-1 2 1 2-1 2 1 2-1 2 1 2-1 2 1V2l-2 1-2-1-2 1-2-1-2 1-2-1-2 1Z"/><path d="M14 8H8"/><path d="M16 12H8"/><path d="M13 16H8"/>`,
	// Menu (nav.menu)
	"menu": `<line x1="4" x2="20" y1="12" y2="12"/><line x1="4" x2="20" y1="6" y2="6"/><line x1="4" x2="20" y1="18" y2="18"/>`,
	// Inventory (kiosk.inventory)
	"package": `<path d="m7.5 4.27 9 5.15"/><path d="M21 8a2 2 0 0 0-1-1.73l-7-4a2 2 0 0 0-2 0l-7 4A2 2 0 0 0 3 8v8a2 2 0 0 0 1 1.73l7 4a2 2 0 0 0 2 0l7-4A2 2 0 0 0 21 16Z"/><path d="m3.3 7 8.7 5 8.7-5"/><path d="M12 22V12"/>`,
	// Orders (nav.orders) — concierge bell
	"bell": `<path d="M3 20a1 1 0 0 1-1-1v-1a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v1a1 1 0 0 1-1 1Z"/><path d="M20 16a8 8 0 1 0-16 0"/><path d="M12 4v4"/><path d="M10 4h4"/>`,
	// Help (help.open)
	"help": `<circle cx="12" cy="12" r="10"/><path d="M9.09 9a3 3 0 0 1 5.83 1c0 2-3 3-3 3"/><path d="M12 17h.01"/>`,
	// Activity/pulse glyph — the diagnostic-mode nav chip (ADR-0092 §7,
	// ut-docs#2169): "this till is streaming technical events to support".
	"pulse": `<path d="M22 12h-2.48a2 2 0 0 0-1.93 1.46l-2.35 8.36a.25.25 0 0 1-.48 0L9.24 2.18a.25.25 0 0 0-.48 0l-2.35 8.36A2 2 0 0 1 4.49 12H2"/>`,
	// Bug report (issuereport.nav_label)
	"bug": `<path d="m8 2 1.88 1.88"/><path d="M14.12 3.88 16 2"/><path d="M9 7.13v-1a3.003 3.003 0 1 1 6 0v1"/><path d="M12 20c-3.3 0-6-2.7-6-6v-3a4 4 0 0 1 4-4h4a4 4 0 0 1 4 4v3c0 3.3-2.7 6-6 6"/><path d="M12 20v-9"/><path d="M6.53 9C4.6 8.8 3 7.1 3 5"/><path d="M6 13H2"/><path d="M3 21c0-2.1 1.7-3.9 3.8-4"/><path d="M20.97 5c0 2.1-1.6 3.8-3.5 4"/><path d="M22 13h-4"/><path d="M17.2 17c2.1.1 3.8 1.9 3.8 4"/>`,
	// Users admin (users.title)
	"users": `<path d="M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2"/><circle cx="9" cy="7" r="4"/><path d="M22 21v-2a4 4 0 0 0-3-3.87"/><path d="M16 3.13a4 4 0 0 1 0 7.75"/>`,
	// Items (nav.items, uislot.CoreMenu) — a price-tag glyph for the
	// catalog/inventory area. This comment used to (wrongly) say
	// "Promotions" — session_chip.html's Promotions link reused this same
	// name until ut-docs#1958 found the two destinations rendering an
	// identical icon, one reachable from the Menu launcher and the other
	// from the manager session-chip dropdown, both visible on the same
	// pilot tablet. Promotions now has its own "percent" glyph below.
	"tag": `<path d="M12.586 2.586A2 2 0 0 0 11.172 2H4a2 2 0 0 0-2 2v7.172a2 2 0 0 0 .586 1.414l8.704 8.704a2.426 2.426 0 0 0 3.42 0l6.58-6.58a2.426 2.426 0 0 0 0-3.42z"/><circle cx="7.5" cy="7.5" r=".5" fill="currentColor"/>`,
	// Promotions (promotions.title, session_chip.html) — ut-docs#1958: was
	// "tag" above, which collided with Items' price-tag glyph. A percent
	// sign is the discount/promo convention this doesn't share with any
	// other entry. Lucide's "percent" path, unmodified.
	"percent": `<line x1="19" x2="5" y1="5" y2="19"/><circle cx="6.5" cy="6.5" r="2.5"/><circle cx="17.5" cy="17.5" r="2.5"/>`,
	// Translations (translations.title)
	"globe": `<circle cx="12" cy="12" r="10"/><path d="M12 2a14.5 14.5 0 0 0 0 20 14.5 14.5 0 0 0 0-20"/><path d="M2 12h20"/>`,
	// Operator / change PIN (auth.change_pin)
	// ut-docs#7941: Settings > Staff (who did it); distinct from Users/PIN glyphs.
	"contact": `<path d="M16 2v2"/><path d="M17.915 22a6 6 0 0 0-12 0"/><path d="M8 2v2"/><circle cx="12" cy="12" r="4"/><rect x="3" y="4" width="18" height="18" rx="2"/>`,
	"user":    `<path d="M19 21v-2a4 4 0 0 0-4-4H9a4 4 0 0 0-4 4v2"/><circle cx="12" cy="7" r="4"/>`,
	// ut-docs#7946: the Customers tile; Lucide "user-round", a person with a
	// round head and shoulders, distinct from "user" (the PIN chip) and "users".
	"user-round": `<circle cx="12" cy="8" r="5"/><path d="M20 21a8 8 0 0 0-16 0"/>`,
	// Lock (auth.lock)
	// Lucide "key", unmodified: the backup-key question chip (ut-docs#5066)
	// needs its own glyph apart from the backup-settings hard-drive.
	"key":  `<path d="m15.5 7.5 2.3 2.3a1 1 0 0 0 1.4 0l2.1-2.1a1 1 0 0 0 0-1.4L19 4"/><path d="m21 2-9.6 9.6"/><circle cx="7.5" cy="15.5" r="5.5"/>`,
	"lock": `<rect width="18" height="11" x="3" y="11" rx="2" ry="2"/><path d="M7 11V7a5 5 0 0 1 10 0v4"/>`,
	// Sync chip / tills (sync.chip_tills_title, ut-docs#1539) — the one
	// rail item ut-docs#1423 missed, still a bare "⇅" emoji + tinted pill
	// until now. Two-way arrows, same visual idea as the emoji it replaces.
	"sync": `<path d="m21 16-4 4-4-4"/><path d="M17 20V4"/><path d="m3 8 4-4 4 4"/><path d="M7 4v16"/>`,
	// Fiscal chip (fiscal.chip_ok_title, ut-docs#1539) — was plain ✓/⚠ text
	// with no icon and no link at all. A shield mirrors the "signed and
	// verifiable" idea the ✓ glyph stood in for.
	"fiscal": `<path d="M20 13c0 5-3.5 7.5-7.35 8.95a1 1 0 0 1-.6-.01C8.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.79 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/>`,
	// Bluetooth devices (bluetoothdevices.title, ut-docs#1720) — the Menu
	// tile carried 📶 (ANTENNA BARS), the mobile-reception glyph, which
	// reads as signal strength rather than Bluetooth. Unlike every other
	// entry here this one could never have been an emoji: Unicode has no
	// Bluetooth codepoint at all, and the runic approximation (U+16D2)
	// depends on font coverage Android WebView does not reliably have — so
	// the standard mark is only ever a drawn glyph. First icon used outside
	// the nav rail (menu_page.go's tiles); see iconSVGFor there.
	"bluetooth": `<path d="m7 7 10 10-5 5V2l5 5L7 17"/>`,
	// Generic menu-tile fallback (ut-docs#1722) — replaces the "▪️" no-icon
	// square for any menu tile (core or plugin-contributed) with no mapped
	// icon. A plugin route can never get a specific icon here: core cannot
	// enumerate routes a plugin brings with it, so the map in menu_page.go
	// can only ever cover core routes. "▪️" read as a rendering failure
	// (reported as exactly that, ut-docs#1371) rather than a deliberate
	// generic icon; a puzzle piece reads as "extension/plugin", the actual
	// reason no specific icon exists, and is a drawn glyph so it carries no
	// per-platform emoji-metrics risk (ut-docs#1423). Lucide's "puzzle"
	// path, unmodified.
	"puzzle": `<path d="M15.39 4.39a1 1 0 0 0 1.68-.474 2.5 2.5 0 1 1 3.014 3.015 1 1 0 0 0-.474 1.68l1.683 1.682a2.414 2.414 0 0 1 0 3.414L19.61 15.39a1 1 0 0 1-1.68-.474 2.5 2.5 0 1 0-3.014 3.015 1 1 0 0 1 .474 1.68l-1.683 1.682a2.414 2.414 0 0 1-3.414 0L8.61 19.61a1 1 0 0 0-1.68.474 2.5 2.5 0 1 1-3.014-3.015 1 1 0 0 0 .474-1.68l-1.683-1.682a2.414 2.414 0 0 1 0-3.414L4.39 8.61a1 1 0 0 1 1.68.474 2.5 2.5 0 1 0 3.014-3.015 1 1 0 0 1-.474-1.68l1.683-1.682a2.414 2.414 0 0 1 3.414 0z"/>`,
	// Printer (Lucide, unmodified) — the service/salon Hardware tile.
	"printer": `<path d="M6 18H4a2 2 0 0 1-2-2v-5a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v5a2 2 0 0 1-2 2h-2"/><path d="M6 9V3a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v6"/><rect x="6" y="14" width="12" height="8" rx="1"/>`,
	// Scissors — a services/salon tile (the service template re-icons
	// /items with it, ADR-0088 Decision H: a `layout` plugin names an icon
	// from THIS set, never a file). Lucide's "scissors" path, unmodified.
	"scissors": `<circle cx="6" cy="6" r="3"/><path d="M8.12 8.12 12 12"/><path d="M20 4 8.12 15.88"/><circle cx="6" cy="18" r="3"/><path d="M14.8 14.8 20 20"/>`,
	// The remaining entries below (ut-docs#1845) replace the Menu launcher's
	// per-tile emoji (menu_page.go's old `iconFor`) with the rest of this
	// same Lucide set, so every core menu tile — not just Bluetooth — now
	// draws instead of relying on the platform's colour-emoji font. Paths
	// are unmodified from https://lucide.dev (ISC licence, no attribution
	// required in-UI — same clearance already established for the entries
	// above).
	"palette":      `<path d="M12 22a1 1 0 0 1 0-20 10 9 0 0 1 10 9 5 5 0 0 1-5 5h-2.25a1.75 1.75 0 0 0-1.4 2.8l.3.4a1.75 1.75 0 0 1-1.4 2.8z"/><circle cx="13.5" cy="6.5" r=".5" fill="currentColor"/><circle cx="17.5" cy="10.5" r=".5" fill="currentColor"/><circle cx="6.5" cy="12.5" r=".5" fill="currentColor"/><circle cx="8.5" cy="7.5" r=".5" fill="currentColor"/>`,
	"clock":        `<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>`,
	"calendar":     `<rect x="3" y="4" width="18" height="18" rx="2"/><path d="M16 2v4M8 2v4M3 10h18"/>`,
	"book-open":    `<path d="M12 5v16"/><path d="M20.001 19A2 2 0 0022 17V5a2 2 0 00-1.999-2L16 3.002A5 5 0 0012 5a5 5 0 00-4-2H4a2 2 0 00-2 2v12a2 2 0 001.999 2H8a5 5 0 014 2 5 5 0 014-2z"/>`,
	"chart-column": `<path d="M3 3v16a2 2 0 0 0 2 2h16"/><path d="M18 17V9"/><path d="M13 17V5"/><path d="M8 17v-3"/>`,
	"settings":     `<path d="M9.671 4.136a2.34 2.34 0 0 1 4.659 0 2.34 2.34 0 0 0 3.319 1.915 2.34 2.34 0 0 1 2.33 4.033 2.34 2.34 0 0 0 0 3.831 2.34 2.34 0 0 1-2.33 4.033 2.34 2.34 0 0 0-3.319 1.915 2.34 2.34 0 0 1-4.659 0 2.34 2.34 0 0 0-3.32-1.915 2.34 2.34 0 0 1-2.33-4.033 2.34 2.34 0 0 0 0-3.831A2.34 2.34 0 0 1 6.35 6.051a2.34 2.34 0 0 0 3.319-1.915"/><circle cx="12" cy="12" r="3"/>`,
	"map-pin":      `<path d="M20 10c0 4.993-5.539 10.193-7.399 11.799a1 1 0 0 1-1.202 0C9.539 20.193 4 14.993 4 10a8 8 0 0 1 16 0"/><circle cx="12" cy="10" r="3"/>`,
	"calculator":   `<rect width="16" height="20" x="4" y="2" rx="2"/><line x1="8" x2="16" y1="6" y2="6"/><line x1="16" x2="16" y1="14" y2="18"/><path d="M16 10h.01"/><path d="M12 10h.01"/><path d="M8 10h.01"/><path d="M12 14h.01"/><path d="M8 14h.01"/><path d="M12 18h.01"/><path d="M8 18h.01"/>`,
	"chef-hat":     `<path d="M17 21a1 1 0 0 0 1-1v-5.35c0-.457.316-.844.727-1.041a4 4 0 0 0-2.134-7.589 5 5 0 0 0-9.186 0 4 4 0 0 0-2.134 7.588c.411.198.727.585.727 1.041V20a1 1 0 0 0 1 1Z"/><path d="M6 17h12"/>`,
	// Tables & floor plan (tables.title) — NOT Lucide's "table" (a data-grid
	// icon: rows/columns, meant for spreadsheets). Independent review of
	// ut-docs#1845 caught that mismatch before merge: /tables is dining
	// tables and seating (web/help/en/tables.md), the exact "technically
	// drawn but reads wrong" failure ut-docs#1720 already fixed once for
	// Bluetooth. Crossed fork+knife is the icon this ecosystem's own
	// competitor comparison uses for a restaurant tables/
	// floor-plan surface.
	"utensils-crossed": `<path d="m16 2-2.3 2.3a3 3 0 0 0 0 4.2l1.8 1.8a3 3 0 0 0 4.2 0L22 8"/><path d="M15 15 3.3 3.3a4.2 4.2 0 0 0 0 6l7.3 7.3c.7.7 2 .7 2.8 0L15 15Zm0 0 7 7"/><path d="m2.1 21.8 6.4-6.3"/><path d="m19 5-7 7"/>`,
	"flag":             `<path d="M4 22V4a1 1 0 0 1 .4-.8A6 6 0 0 1 8 2c3 0 5 2 7.333 2q2 0 3.067-.8A1 1 0 0 1 20 4v10a1 1 0 0 1-.4.8A6 6 0 0 1 16 16c-3 0-5-2-8-2a6 6 0 0 0-4 1.528"/>`,
	"monitor":          `<rect width="20" height="14" x="2" y="3" rx="2"/><line x1="8" x2="16" y1="21" y2="21"/><line x1="12" x2="12" y1="17" y2="21"/>`,
	"clipboard-list":   `<rect width="8" height="4" x="8" y="2" rx="1" ry="1"/><path d="M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2"/><path d="M12 11h4"/><path d="M12 16h4"/><path d="M8 11h.01"/><path d="M8 16h.01"/>`,
	// Pfand-refund tile (menu.html) and the tender quick-pay row (index.html
	// phone-fallback) — see those templates' own comments.
	"recycle": `<path d="M7 19H4.815a1.83 1.83 0 0 1-1.57-.881 1.785 1.785 0 0 1-.004-1.784L7.196 9.5"/><path d="M11 19h8.203a1.83 1.83 0 0 0 1.556-.89 1.784 1.784 0 0 0 0-1.775l-1.226-2.12"/><path d="m14 16-3 3 3 3"/><path d="M8.293 13.596 7.196 9.5 3.1 10.598"/><path d="m9.344 5.811 1.093-1.892A1.83 1.83 0 0 1 11.985 3a1.784 1.784 0 0 1 1.546.888l3.943 6.843"/><path d="m13.378 9.633 4.096 1.098 1.097-4.096"/>`,
	// Also the sale-screen nav rail's "nav.till" icon and both "back to
	// sale" buttons (menu.html, error_page.html) since ut-docs#1896 — every
	// entry point back to selling now draws the same cart glyph.
	"shopping-cart": `<path d="m2.05 2.05 1.099-.028a1 1 0 0 1 1.008.815l2.69 14.347A1 1 0 0 0 7.83 18H18"/><path d="M4.563 5h16.435a1 1 0 0 1 .981 1.204l-1.026 6.226A2 2 0 0 1 18.962 14H6.25"/><circle cx="18" cy="20" r="2"/><circle cx="8" cy="20" r="2"/>`,
	// Delete/deactivate (catalog.delete, ut-docs#1956) — the item form's
	// icon-only delete in its pinned action bar. Lucide's "trash-2" path,
	// unmodified. The action behind it is a soft deactivate (the row's own
	// ✕ endpoint), so the glyph says "remove from here", not "destroy".
	"trash-2": `<path d="M3 6h18"/><path d="M19 6v14c0 1-1 2-2 2H7c-1 0-2-1-2-2V6"/><path d="M8 6V4c0-1 1-2 2-2h4c1 0 2 1 2 2v2"/><line x1="10" x2="10" y1="11" y2="17"/><line x1="14" x2="14" y1="11" y2="17"/>`,
	// ut-docs#2010 — the app-wide list/edit standard's icon vocabulary
	// (ut-docs/reference/list-and-dialog-pattern.md). Icon-only by the
	// product owner's explicit instruction, so every use site pairs the
	// glyph with aria-label + title. Lucide paths, unmodified.
	// New / add — the list header's New button (list_header.html).
	"plus": `<path d="M5 12h14"/><path d="M12 5v14"/>`,
	// Edit — the explicit per-row edit affordance beside tap-to-edit; the
	// keyboard path to the dialog (a focusable real control, ut-docs#826).
	"pencil": `<path d="M21.174 6.812a1 1 0 0 0-3.986-3.987L3.842 16.174a2 2 0 0 0-.5.83l-1.321 4.352a.5.5 0 0 0 .623.622l4.353-1.32a2 2 0 0 0 .83-.497z"/><path d="m15 5 4 4"/>`,
	// Close — the record dialog's close button (record_dialog.html), and
	// (ut-docs#2000) the item form's own pinned Close button, which goes
	// icon-only at phone width same as "trash-2" above.
	"x": `<path d="M18 6 6 18"/><path d="m6 6 12 12"/>`,
	// Power (power.open) — the rail's Power button next to Lock (Lucide "power").
	"power": `<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.8 0"/>`,
	// ut-docs#2702 — the sale screen's compact tender row: Hold (park the
	// sale) and the scan row's on-screen-keyboard toggle (was a ⌨️ emoji,
	// the same emoji-font risk ut-docs#1859 removed elsewhere). Icon-only,
	// so each use site pairs the glyph with a visually-hidden label + title.
	// Lucide's "pause" and "keyboard" paths, unmodified.
	"pause":    `<rect x="14" y="3" width="5" height="18" rx="1"/><rect x="5" y="3" width="5" height="18" rx="1"/>`,
	"keyboard": `<path d="M10 8h.01"/><path d="M12 12h.01"/><path d="M14 8h.01"/><path d="M16 12h.01"/><path d="M18 8h.01"/><path d="M6 8h.01"/><path d="M7 16h10"/><path d="M8 12h.01"/><rect width="20" height="16" x="2" y="4" rx="2"/>`,
	// Search — the list header's search-field adornment.
	"search": `<path d="m21 21-4.34-4.34"/><circle cx="11" cy="11" r="8"/>`,
	// Reorder move-up / move-down (categories.html; replaces the ▲/▼ text
	// glyphs, which were emoji-font-metric dependent like ut-docs#1423's).
	"chevron-up":   `<path d="m18 15-6-6-6 6"/>`,
	"chevron-down": `<path d="m6 9 6 6 6-6"/>`,
	// Save — (ut-docs#2000) the item form's pinned Save button, icon-only
	// at phone width same as Close/Delete. Lucide's "check" path, unmodified.
	"check": `<path d="M20 6 9 17l-5-5"/>`,
	// Camera (ut-docs#1859) — replaces the 📷 emoji on the sale screen's
	// AI-identify/barcode-scan-camera button, the catalog variant-image
	// upload label, and the bug-report panel's screenshot-capture button.
	// Lucide's "camera" path, unmodified.
	"camera": `<path d="M13.997 4a2 2 0 0 1 1.76 1.05l.486.9A2 2 0 0 0 18.003 7H20a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2V9a2 2 0 0 1 2-2h1.997a2 2 0 0 0 1.759-1.048l.489-.904A2 2 0 0 1 10.004 4z"/><circle cx="12" cy="13" r="3"/>`,
	// Update available (ut-docs#1859) — replaces the ⬆ emoji on the
	// statusbar's self-update/plugin-update chips (base.html). Lucide's
	// "arrow-up" path, unmodified.
	"arrow-up": `<path d="m5 12 7-7 7 7"/><path d="M12 19V5"/>`,
	// Register/enrol this till (ut-docs#1859) — replaces the ✦ emoji on the
	// statusbar's "register this till" chip (base.html .sb-enrol). Lucide's
	// "sparkles" path, unmodified.
	"sparkles": `<path d="M11.017 2.814a1 1 0 0 1 1.966 0l1.051 5.558a2 2 0 0 0 1.594 1.594l5.558 1.051a1 1 0 0 1 0 1.966l-5.558 1.051a2 2 0 0 0-1.594 1.594l-1.051 5.558a1 1 0 0 1-1.966 0l-1.051-5.558a2 2 0 0 0-1.594-1.594l-5.558-1.051a1 1 0 0 1 0-1.966l5.558-1.051a2 2 0 0 0 1.594-1.594z"/><path d="M20 2v4"/><path d="M22 4h-4"/><circle cx="4" cy="20" r="2"/>`,
	// ut-docs#2092 — catalog top action row's icon-only buttons, replacing
	// the row's remaining full-width text buttons. Lucide paths, unmodified.
	// Import.
	"upload": `<path d="M12 3v12"/><path d="m17 8-5-5-5 5"/><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/>`,
	// Export.
	"download": `<path d="M12 15V3"/><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><path d="m7 10 5 5 5-5"/>`,
	// Tax codes — Lucide's "landmark" (a government/civic-building glyph,
	// this ecosystem's nearest fit for "tax"; no dedicated tax icon exists
	// in the set and "percent"/"receipt" are already claimed by Promotions
	// and the fiscal-signing chip respectively, ut-docs#1958).
	"landmark": `<path d="M10 18v-7"/><path d="M11.119 2.205a2 2 0 0 1 1.762 0l7.84 3.846A.5.5 0 0 1 20.5 7h-17a.5.5 0 0 1-.22-.949z"/><path d="M14 18v-7"/><path d="M18 18v-7"/><path d="M3 22h18"/><path d="M6 18v-7"/>`,
	// Barcode backfill.
	"scan-barcode": `<path d="M3 7V5a2 2 0 0 1 2-2h2"/><path d="M17 3h2a2 2 0 0 1 2 2v2"/><path d="M21 17v2a2 2 0 0 1-2 2h-2"/><path d="M7 21H5a2 2 0 0 1-2-2v-2"/><path d="M8 7v10"/><path d="M12 7v10"/><path d="M17 7v10"/>`,
	// Exit to OS (ut-docs#2099's record-dialog status row) — "monitor" was
	// this affordance's first choice, but ut-docs#1918 landed first and
	// claimed "monitor" for /open-orders, so TestNoTwoNavDestinationsShareAnIcon
	// would flag two destinations sharing a glyph the moment both merged.
	// A door with an outward arrow is Lucide's own "log-out" convention —
	// reads as "leave this app", distinct from "lock" (stay in-app, screen
	// locked) and "monitor" (the open-orders board). Lucide's "log-out"
	// path, unmodified.
	"log-out": `<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><polyline points="16 17 21 12 16 7"/><line x1="21" x2="9" y1="12" y2="12"/>`,
	// Category-filter trigger (ut-docs#2165) — the collapsed filter-icon
	// button that opens /catalog's and /inventory's category popover,
	// replacing the always-visible chip row. Lucide's "filter" (funnel)
	// path, unmodified — no dedicated filter glyph existed in this set
	// before; the shared drawn-icon set is meant to grow the same way
	// "landmark"/"scan-barcode"/"log-out" above already did, not to be
	// treated as closed.
	"filter": `<polygon points="22 3 2 3 10 12.46 10 19 14 21 14 12.46 22 3"/>`,
	// Back (ut-docs#2173) — the sale-screen category strip's search-mode
	// back control, restoring the tab-bar view. The first direction-
	// dependent icon in this registry: every other glyph above reads the
	// same in LTR and RTL, but an arrow pointing "back" must point start-
	// ward, so app.css mirrors this one under `html[dir="rtl"]` instead of
	// drawing a second path. Lucide's "arrow-left" path, unmodified.
	"arrow-left": `<path d="m12 19-7-7 7-7"/><path d="M19 12H5"/>`,
	// Move earlier / move later (ut-docs#2285) — added for the sell-screen
	// tile's long-press sheet, which ut-docs#2339 retired in favour of the
	// drag-to-reorder jiggle edit mode; kept in the registry (an unused
	// entry costs nothing and a future side-by-side ◀ ▶ pair will want
	// them) but no template renders them today, so the html[dir="rtl"]
	// mirroring rule app.css carried for them went with the sheet. A
	// second direction-dependent pair, same "app.css mirrors it under
	// html[dir="rtl"]" treatment "arrow-left" above already established
	// (this is a genuinely different pair of glyphs). No chevron-left/
	// chevron-right existed in this registry before — following this set's
	// own growth precedent ("filter"/"landmark"/"scan-barcode" above), not
	// substituting a same-direction glyph (e.g. reusing "arrow-left" twice)
	// that would render both buttons identically. Lucide's chevron-left/
	// chevron-right paths, unmodified — same rotation of "chevron-up"/
	// "chevron-down" already in this set.
	"chevron-left":  `<path d="m15 18-6-6 6-6"/>`,
	"chevron-right": `<path d="m9 18 6-6-6-6"/>`,
	// ut-docs#7101: the picture gallery viewer's Previous / Next
	// (item_gallery.html) render this pair, mirrored under RTL by the
	// viewer's own .ig-glyph rule, its "Open larger" is Lucide's
	// "maximize" and the status chip's glyph Lucide's "image", unmodified.
	"image":    `<rect width="18" height="18" x="3" y="3" rx="2" ry="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-3.086-3.086a2 2 0 0 0-2.828 0L6 21"/>`,
	"maximize": `<path d="M8 3H5a2 2 0 0 0-2 2v3"/><path d="M21 8V5a2 2 0 0 0-2-2h-3"/><path d="M3 16v3a2 2 0 0 0 2 2h3"/><path d="M16 21h3a2 2 0 0 0 2-2v-3"/>`,
	// Restore defaults (ut-docs#2187) — /country-settings' record-dialog
	// destructive slot, the builtin-country branch of
	// countrysettings.reset ("Restore defaults"). "trash-2" (never-erase,
	// #1956) reads wrong here: restoring a builtin country to its shipped
	// values is not a delete (that country's row never goes away, and the
	// delete branch shown for a CUSTOM country already owns "trash-2" for
	// the genuine "this row can be removed" case). A counter-clockwise
	// arrow is Lucide's own "undo/restore to a previous state" convention.
	// Lucide's "rotate-ccw" path, unmodified.
	"rotate-ccw": `<path d="M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/>`,
	// View (ut-docs#2186) — the fiscal-register row's tap-to-open affordance,
	// where "pencil"/Edit (this registry's existing per-row edit glyph) is
	// actively wrong: the dialog it opens is read-only (no update endpoint
	// exists for these fields), so labelling it "Edit" told a screen-reader
	// user and a sighted operator alike that they could change something
	// they can't. Distinct from "pencil" for exactly one reason: a row that
	// opens a genuinely read-only dialog needs its own accessible name and
	// glyph, growing this registry the same way "filter"/"landmark"/
	// "scan-barcode" already did. Lucide's "eye" path, unmodified.
	"eye": `<path d="M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"/><circle cx="12" cy="12" r="3"/>`,
	// ut-docs#3440: the session chip's "My display" link -- half-filled
	// circle, unique among nav destinations. Lucide's "contrast" path,
	// unmodified.
	"contrast": `<circle cx="12" cy="12" r="10"/><path d="M12 18a6 6 0 0 0 0-12v12z"/>`,
	// ut-docs#2541: the jiggle edit mode's Hide badge (product-tile,
	// buttons.html) -- "eye" (immediately above) already reads as "view",
	// not "take off the sell screen", and this registry's own "trash-2"
	// (never-erase, #1956) is now spoken for by the same tile's Delete
	// badge, which genuinely deactivates the item -- Hide needed its own,
	// distinct glyph, the same "growing this registry" precedent
	// "filter"/"landmark"/"eye" above already established. Lucide's
	// "eye-off" path, unmodified.
	"eye-off": `<path d="M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"/><path d="M14.084 14.158a3 3 0 0 1-4.242-4.242"/><path d="M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"/><path d="m2 2 20 20"/>`,
	// ut-docs#2307: the sale-screen category strip's trailing "more
	// categories" button — three dots, the standard "overflow menu"
	// affordance (same read as the product owner's own "…" request on the
	// card). Lucide's "ellipsis" path, unmodified.
	"ellipsis": `<circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/><circle cx="5" cy="12" r="1"/>`,
	// Settings landing grid (ut-docs#3090): the "My shop" and "Payments"
	// category tiles. Lucide store / credit-card.
	"store":       `<path d="m2 7 4.41-4.41A2 2 0 0 1 7.83 2h8.34a2 2 0 0 1 1.42.59L22 7"/><path d="M4 12v8a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-8"/><path d="M15 22v-4a2 2 0 0 0-2-2h-2a2 2 0 0 0-2 2v4"/><path d="M2 7h20"/><path d="M22 7v3a2 2 0 0 1-2 2a2.7 2.7 0 0 1-1.59-.63.7.7 0 0 0-.82 0A2.7 2.7 0 0 1 16 12a2.7 2.7 0 0 1-1.59-.63.7.7 0 0 0-.82 0A2.7 2.7 0 0 1 12 12a2.7 2.7 0 0 1-1.59-.63.7.7 0 0 0-.82 0A2.7 2.7 0 0 1 8 12a2.7 2.7 0 0 1-1.59-.63.7.7 0 0 0-.82 0A2.7 2.7 0 0 1 4 12a2 2 0 0 1-2-2V7"/>`,
	"credit-card": `<rect width="20" height="14" x="2" y="5" rx="2"/><line x1="2" x2="22" y1="10" y2="10"/>`,
	// Move a quick button into another category (ut-docs#2465): the jiggle-
	// mode Move to category badge (buttons.html's tile-badges). Lucide
	// folder-input -- an arrow going into a folder.
	"folder-input": `<path d="M2 9V5a2 2 0 0 1 2-2h3.9a2 2 0 0 1 1.69.9l.81 1.2a2 2 0 0 0 1.67.9H20a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H4a2 2 0 0 1-2-2v-1"/><path d="M2 13h10"/><path d="m9 16 3-3-3-3"/>`,
	// Low-disk status chip (ut-docs#3121, disk_space_chip.html). Lucide
	// hard-drive.
	"hard-drive": `<line x1="22" x2="2" y1="12" y2="12"/><path d="M5.45 5.11 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.45-6.89A2 2 0 0 0 16.76 4H7.24a2 2 0 0 0-1.79 1.11z"/><line x1="6" x2="6.01" y1="16" y2="16"/><line x1="10" x2="10.01" y1="16" y2="16"/>`,
	// Gift vouchers menu tile (ut-docs#4251). Lucide gift, the same
	// lucide-static v1.48.0 paths as the item-icon library's "gift"
	// (internal/catimport/iconsrc/lucide/gift.svg).
	"gift": `<path d="M12 7v14"/><path d="M20 11v8a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2v-8"/><path d="M7.5 7a1 1 0 0 1 0-5A4.8 8 0 0 1 12 7a4.8 8 0 0 1 4.5-5 1 1 0 0 1 0 5"/><rect x="3" y="7" width="18" height="4" rx="1"/>`,
	// Notices (ut-docs#5366, ADR-0176). notice-bell is Lucide bell (the
	// "bell" entry above is the Orders concierge bell). The three severity
	// glyphs differ in SHAPE, not only colour: circle (info), triangle
	// (important), octagon (critical).
	"notice-bell":      `<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/>`,
	"notice-empty":     `<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/><path d="m9 11.5 2 2 4-4"/>`,
	"notice-info":      `<circle cx="12" cy="12" r="9.5"/><path d="M12 11v6"/><path d="M12 7.5v.01"/>`,
	"notice-important": `<path d="M12 3 22 20H2z"/><path d="M12 10v5"/><path d="M12 17.5v.01"/>`,
	"notice-critical":  `<path d="M8 2h8l6 6v8l-6 6H8l-6-6V8z"/><path d="M12 7v6"/><path d="M12 16v.01"/>`,
	"notice-building":  `<path d="M4 21V5l8-2v18"/><path d="M12 9h8v12"/><path d="M7 8v.01"/><path d="M7 12v.01"/><path d="M7 16v.01"/><path d="M16 13v.01"/><path d="M16 17v.01"/>`,
	"notice-ut":        `<rect x="2" y="2" width="20" height="20" rx="5"/><path d="M7 7v6a5 5 0 0 0 10 0V7"/>`,
	// Settings tree row icons (ut-docs#7646): every /settings tree entry
	// draws one line icon; these are the rows no existing glyph fitted.
	// Lucide (lucide-static v0.468.0, ISC), unmodified.
	"banknote":  `<rect width="20" height="12" x="2" y="6" rx="2"/><circle cx="12" cy="12" r="2"/><path d="M6 12h.01M18 12h.01"/>`,
	"languages": `<path d="m5 8 6 6"/><path d="m4 14 6-6 2-3"/><path d="M2 5h12"/><path d="M7 2h1"/><path d="m22 22-5-10-5 10"/><path d="M14 18h6"/>`,
	"shapes":    `<path d="M8.3 10a.7.7 0 0 1-.626-1.079L11.4 3a.7.7 0 0 1 1.198-.043L16.3 8.9a.7.7 0 0 1-.572 1.1Z"/><rect x="3" y="14" width="7" height="7" rx="1"/><circle cx="17.5" cy="17.5" r="3.5"/>`,
	"hash":      `<line x1="4" x2="20" y1="9" y2="9"/><line x1="4" x2="20" y1="15" y2="15"/><line x1="10" x2="8" y1="3" y2="21"/><line x1="16" x2="14" y1="3" y2="21"/>`,
	"shield":    `<path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/>`,
	"network":   `<rect x="16" y="16" width="6" height="6" rx="1"/><rect x="2" y="16" width="6" height="6" rx="1"/><rect x="9" y="2" width="6" height="6" rx="1"/><path d="M5 16v-3a1 1 0 0 1 1-1h12a1 1 0 0 1 1 1v3"/><path d="M12 12V8"/>`,
	"nfc":       `<path d="M6 8.32a7.43 7.43 0 0 1 0 7.36"/><path d="M9.46 6.21a11.76 11.76 0 0 1 0 11.58"/><path d="M12.91 4.1a15.91 15.91 0 0 1 .01 15.8"/><path d="M16.37 2a20.16 20.16 0 0 1 0 20"/>`,
	"tablet":    `<rect width="16" height="20" x="4" y="2" rx="2" ry="2"/><line x1="12" x2="12.01" y1="18" y2="18"/>`,
	"database":  `<ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M3 5V19A9 3 0 0 0 21 19V5"/><path d="M3 12A9 3 0 0 0 21 12"/>`,
	"archive":   `<rect width="20" height="5" x="2" y="3" rx="1"/><path d="M4 8v11a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8"/><path d="M10 12h4"/>`,
}

// iconSVGOpen is the one shared wrapper every rail icon renders inside.
// Decorative: the accessible name lives in the sibling .nav-toggle-label
// (visually hidden in the rail, visible in the ≤480px top bar), exactly as
// it did with the emoji, so aria-hidden here is correct and unchanged.
const iconSVGOpen = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false" data-icon="%s">`

// iconHTML renders {{ icon "lock" }}. An unknown name renders nothing
// rather than a broken glyph; TestRailIconsReferencedByTemplatesExist keeps
// the templates honest so that path is never taken in a shipped build.
func iconHTML(name string) template.HTML {
	body, ok := railIcons[name]
	if !ok {
		return ""
	}
	return template.HTML(fmt.Sprintf(iconSVGOpen, template.HTMLEscapeString(name)) + body + `</svg>`) //nolint:gosec // body is a compile-time constant from railIcons; name is escaped
}

// Icon is iconHTML for Go code that builds a view model directly instead of
// naming its icon in a template (menu_page.go's tiles, ut-docs#1720). Same
// contract, deliberately: an unknown — or empty — name renders nothing, so a
// caller can look a name up in a sparse map and pass the miss straight
// through. Because such a call site is invisible to icons_test.go's
// template scanner, each one owns a test that its names resolve.
func Icon(name string) template.HTML { return iconHTML(name) }

// IconNames lists the available rail icons, sorted — for tests and tooling.
func IconNames() []string {
	names := make([]string, 0, len(railIcons))
	for n := range railIcons {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
