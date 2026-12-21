# Operator notifications — the one pattern (ut-docs#213, ut-docs#238)

The sale screen has exactly ONE way to tell the operator something:
the **`.pos-notice`** component. Do not invent another (before this
pattern there were five competing ones — a fixed center-screen toast, a
hand-built `#toast-error` string, a dead Tailwind partial, ad-hoc
`aria-live` spans, and static banners).

ut-docs#238 started extending the same component off the sale screen:
the catalog page's five message spots (`#export-msg`, `#autofill-msg`,
`#item-form-msg`, `#labels-msg`, `#keypad-log`) now render notices too.
It is the pattern for any admin page's message spot from here on — see
"Out of scope" below for what has NOT been migrated yet.

## The component

```html
<div class="pos-notice error|success|info" role="alert|status">
  <span class="notice-text">…</span>
  <button type="button" class="notice-dismiss" aria-label="{{ T "notice.dismiss" }}">✕</button>
</div>
```

- **In-flow, never an overlay** — it must not occlude the pay buttons
  mid-sale (offline-first rule: status surfaces, never modal blockers).
- **`error`**: `role="alert"`, persists until the operator dismisses it.
- **`info` / `success`**: `role="status"`, auto-expire after ~2.5 s
  (`scheduleToastDismiss` in `web/public/app.js`).
- **`data-persist`** (ut-docs#8142): page state, not a toast (a banner or
  notice describing the page's current condition, e.g. the shadow-documents
  banner, the refund screen's open-refund notices). `scheduleToastDismiss`
  skips it; its dismiss button, if any, removes it like any notice. Not
  `data-reusable`, which is a hidden slot that later actions show again (its
  dismiss hides rather than removes). Template notices under
  `web/ui` are classified in `TestPageStateNotices_CarryDataPersist_8142`
  (a hidden notice must be `data-reusable` or `data-persist`), Go-rendered
  `class="pos-notice` literals under `internal/` in
  `TestGoRenderedNotices_Classified_8142`. Notices built in JS are not
  scanned: pass `persist=true` as the 4th argument of `renderNotice` (app.js
  and the catalog page's local copy) for page state.
- The dismiss button is wired by a delegated listener in `app.js` — it
  survives every `#basket` outerHTML swap, nothing to rebind.
- `scheduleToastDismiss` scans **every `.pos-notice` in the document**
  (ut-docs#238; it used to look up the single `#toast-message` id) and
  tracks each one's "already scheduled" state on that element's own
  dataset. So a notice anywhere on any page auto-expires by the same
  rules, and a page that inserts one itself should call
  `scheduleToastDismiss()` after inserting — otherwise the new notice is
  only picked up on the next `htmx:afterSwap`.

## Three slots, one surface

1. **Server-rendered** (the normal path): set `ToastMessage` +
   `ToastLevel` (`"info"`|`"success"`|`"error"`) on `pos.Basket` and
   render the basket; `web/ui/partials/basket.html` places the notice at
   the top of the basket panel. Every basket mutation swaps `#basket`
   wholesale, so the notice rides along for free. **Messages must go
   through `httpx.T(locale, key)`** — never a Go string literal (the
   i18n guard cannot see `ToastMessage` assignments; ut-docs#237 tracks
   closing that blind spot).
2. **Client-side** (`#pos-alert` in `web/ui/pages/index.html`): filled by
   `app.js` on `htmx:responseError` / `htmx:sendError` with localized
   strings carried on `data-msg-*` attributes (JS stays locale-free).
   A network failure of a PIN/confirm prompt's form (`data-after-request`
   `elevation-done`) shows `data-msg-outcome-unknown` instead (ut-docs#5298:
   the action may or may not have run). It is sticky: the self-heal does not
   hide it and a later generic network alert does not overwrite it; only ✕,
   a server error or an explicit new message clears it.
   Prompt forms and, since ut-docs#5404, every user-initiated htmx request
   (click/submit/change/input/key events) get a client timeout, except on the never-timed paths below
   (`utRequestTimeoutMs()`, 30 s, alias `utPromptTimeoutMs()`, set on
   `htmx:configRequest`); `htmx:timeout` on a GET shows the network text, on
   any other verb (or a prompt) the sticky timeout text
   `data-msg-outcome-timeout` (ut-docs#5463: "The till did not reply in time, so
   this may or may not have been done"; the till was slow, the connection was
   fine, falling back to the outcome-unknown text if a page lacks the
   attribute). `htmx:sendError` on a prompt and the `utPostWithElevation`
   fetch path keep `data-msg-outcome-unknown`. Never timed:
   `load`/`every`/custom-event refreshes, `htmx.ajax`, boosted navigation,
   multipart uploads, the backup/import/update/pairing-restart paths, the
   tender/refund/kiosk-checkout paths (the server bounds them; its
   payment-gate deadline is a 30 s floor) and the till-join paths, and
   anything under `data-ut-no-timeout` (put it on a new long-running action).
   A new long-running POST route goes in `UT_UNBOUNDED_PATHS` and in
   `unboundedRoutes` (`internal/pages/unbounded_routes_test.go`), which
   `TestUnboundedRoutesMatchAppJS` keeps paired.
   `htmx.config.timeout` stays 0.
   Re-sync (ut-docs#5458): when that sticky outcome text follows a
   non-GET, non-prompt request under `/api/pos/` on the sale screen, the
   action may have applied, so `utBasketResync()` re-fetches `GET /ui/basket`
   into `#basket` (a background refresh: untimed, `X-UT-Resync` header). Its
   xhr is issued with `source: #basket`, so a newer `hx-sync="#basket:replace"`
   tap aborts it and the newer result wins (a generation counter in
   `htmx:beforeSwap` covers a non-synced mutation). It fails silently (no
   second alert, the sticky text stays) and never clears the alert. The
   `ut-basket-resync` event (ut-docs#5411) uses the same helper. A tapped
   `.btn-tile` whose request is still pending gets `aria-busy="true"` after
   300 ms (cleared on afterRequest/abort/timeout/error); `app.css` draws it as
   an inset outline (no text, no layout shift, static under reduced motion and
   `fx-light`).
   `utPostWithElevation` aborts each leg the same way after the same time,
   except on those listed paths (ut-docs#5454).
   Before #213 a failed request surfaced nothing at all.
3. **A response fragment that IS a notice** (ut-docs#238):
   `httpx.RenderNotice(w, locale, level, key, extra...)` writes the markup
   above for a handler whose whole `hx-target="#some-msg"` response is the
   message — catalog's export-save and labels-print handlers. It takes a
   locale KEY, never a Go string literal, and HTML-escapes the translated
   message (nothing else here goes through `html/template`, and a locale
   can come from a third-party language-pack plugin). Its variadic `extra`
   is appended raw as markup (`<code>/path</code>`, `(3)`) — a caller that
   interpolates anything user-controlled there must escape it itself.

4. **Client-JS-built** (ut-docs#238, extracted to a shared helper by
   ut-docs#918): a page's own inline `<script>` calls `renderNotice(el,
   level, text)` — `web/public/app.js` (shared, since #918; catalog.html
   still carries its own pre-#918 local copy, functionally identical, not
   yet consolidated) — instead of assigning `.textContent`/`.innerHTML`
   directly. `text` comes from a page-local `T`-lookup object populated by
   `{{ T "..." }}` at template render time (app.js is a static,
   non-templated asset, so it can't call `{{ T }}` itself). The dismiss
   button's aria-label reads `<body data-notice-dismiss>` (set by
   `base.html`), the same data-attribute convention `data-currency-*`/
   `data-conn-online`/`data-conn-offline` already use for the same reason.

A page that builds a notice in its own JS (the shared `renderNotice` in
`app.js`, or catalog.html's own pre-#918 local copy) builds it with
`document.createElement` + `textContent`, never an innerHTML string: the
text is routinely a scanned barcode, an item name, or a raw
`xhr.responseText`.

A 400 response whose body is a rendered basket fragment (contains
`id="basket"`) is swapped in and NOT treated as an htmx error — the
specific server-rendered notice wins over the generic alert
(`htmx:beforeSwap` handler in `app.js`).

## Notification centre (ADR-0193, ut-docs#6382, behind `notifications.enabled`)

One page, `/notifications`, replaces the `/notices` slice when the per-till
setting `notifications.enabled` is on (default off: the till is then exactly
as before; `POST /api/settings/notifications` is the switch). The bell,
strip and toast mounts become `#notifications-bell`, `#notifications-strip`
and `#notifications-toast`; they are the same `.pos-notice` components and
the same placement, never an overlay. The bell carries a change token
(`data-g`, sent back as `?g=`): an unchanged store answers 204 and nothing is
swapped. Rows come from the `notifications` table (cloud notices plus local
producers: update available, release notes); a row's button opens only a
registered target (`internal/notify/targets.go`), a dismiss shows an inline
8 second undo bar, and a cashier (no `notifications.view`) gets no bell, no
Menu tile and a 403 on every route. The release-notes chip is not rendered
while the centre is on. Help: `web/help/en/notifications.md`.

## Notices from Universal Till and partners (ADR-0176, ut-docs#5366)

A fifth and sixth slot, same component, fed from the local notifications table (rows with source `cloud_notice`;
never the network, never the sale path). Off unless the per-till
setting `notices.enabled` is on; all of it needs the permission
`notifications.view` except the critical strip.

- **Two new modifiers:** `.pos-notice.important` (warning tint) and
  `.pos-notice.critical` (danger tint, 2 px border). Severity is also a glyph
  shape (circle info, triangle important, octagon critical), never colour alone.
- **Important toast** (`#notices-toast`, first child of `.products`, in flow,
  `GET /notices/toast`): at most one, once per notice id+revision, 10 s
  (`data-dismiss-ms`; `scheduleToastDismiss` honours it and pauses while the
  toast is hovered, focused or touched), two-line body, Open + dismiss. It is
  **never rendered while `#payment-overlay` is open**: app.js cancels the
  poll, the server only marks a toast shown when it renders, so the notice
  stays queued and appears once the overlay closes. Dismissing leaves the
  notice in the inbox. Info notices never toast.
- **Critical strip** (`#notices-strip`, `GET /notices/strip`, every page,
  outside `<main>`): one line, sticky until a manager or admin presses
  Acknowledge (`acked_at`, reported to the cloud; the notice stays unread until
  opened). `.critical` is excluded from auto-expiry. A cashier without
  `notifications.view` sees the strip read-only ("A manager has been told. You can
  keep selling."): no link, no button, no history. A partner can never send a
  critical, and the till refuses one.
- **Live region:** the two mounts are persistent `aria-live="polite"`
  regions; never `role="alert"`, never focus-stealing.
- **Bell** (`#notices-bell`, rail status group above Help; on a phone a row of
  the burger drawer): unread count capped at "9+", a square badge with a
  triangle when a critical is unread, and a count-aware label on the burger.
- **Inbox** (`GET /notices`): Unread / All tabs, rows expand in place (opening
  marks read), sender chip rendered by the server (partner = dashed outline),
  Dismiss, Acknowledge on critical rows.
- **Safe rendering:** titles and sender names go through `html/template`
  escaping; bodies through `cloudnotice.RenderBody` (escape first, then bold,
  italic, https links to `universaltill.com` hosts, line breaks); a link action
  is re-validated at render (`cloudnotice.ParseLink`), `https` opens with
  `rel="noopener noreferrer"`, no remote content.
- **Nothing blocks a sale:** no overlay, no `showModal`, no sound; a failed
  render is an empty fragment.

## Out of scope

Still on their own pattern, all of it tracked under ut-docs#238 — don't
migrate one without taking that card:

- Self-order screens use the legacy `.toast` overlay CSS (kept in
  `app.css` under "Toasts (legacy overlay)"; tracked as ut-docs#920).
- settings.html's ~9 ad-hoc client-JS `.textContent` message spans are
  migrated (ut-docs#918); its ~11 elevation-dialog-retry `hx-target`s
  (`retention-msg`, `printer-settings-msg`, `till-name-msg`, etc.) were
  never ad-hoc notices to begin with — nothing to migrate there — and its
  server-rendered ad-hoc `fmt.Fprintf` fragments (`backup_api.go`,
  `update_api.go`, the enrol flow in `settings_page.go`) are split out to
  ut-docs#956. The other ~14 admin pages (import.html,
  journal_detail.html, permissions.html, plugins*.html,
  receipt_designer.html, refund.html, reports.html, setup.html,
  shifts.html, tax_codes.html, tills.html, users.html,
  bugreport_panel.html, reports_tab_eod.html) still have per-feature
  `aria-live` spans (ut-docs#919), and catalog's own `#image-msg` was
  left behind with the rest (its strings are hardcoded under the
  ut-docs#205 inline-JS i18n follow-up).
- Two sale-screen widgets keep their own scoped inline status lines
  (`#split-tender-status`, `#plugin-identify-status`).

Known, filed separately, NOT fixed by the catalog migration:

- **ut-docs#916** — `POST /api/print/labels` answers failures with real
  404/400/502 statuses, and htmx does not swap a non-2xx response by
  default, so `#labels-msg`'s error notice is rendered server-side and
  never reaches the screen. Pre-dates #238.
- **ut-docs#917** — catalog's item form renders its "Saved" notice and
  then, for a new item, calls `clearForm()`, which wipes the same slot
  before the browser paints it. Pre-dates #238.
