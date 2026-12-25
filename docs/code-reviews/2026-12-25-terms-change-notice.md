# Review: the till tells a manager about a new version of our terms (ADR-0289)

- Date: 2026-12-25
- Scope: branch `feat/terms-change-notice`: `internal/termsnotice` (the pure rules), `internal/cloudsync/terms_notice.go`
  (pull and receipts, hooked into the check-in loop), `internal/pages/terms_notice.go` and `terms_notice_gate.go`
  (the page, the two POSTs, the gate), `web/ui/pages/terms_notice.html`, the notification kind `terms.notice` and
  target `terms.notice` (`internal/notify`), the demo deny list, `web/help/en/terms-notice.md`, `terms.notice.*`
  and `notifications.kind.terms_notice.*` in `en.json` with their metadata (review: legal), CHANGELOG.
- Decision: ADR-0289 in the docs repo (Proposed).
- Paired: the cloud, my. and admin branches of the same name (private repos, not pushed).
- **Independent review: pending.** Written with Fable; no second reader has read this diff yet.

## The change

- After a check-in that reached the cloud, the till asks which new versions of the Merchant Terms or of the Data
  Processing Agreement its shop must be told about: once per start, then at most once in 24 hours. The answer
  is re-validated and kept in the per-till setting `marketplace.terms_notice_pulled`. A cloud that answers 404
  (older, or its switch is off) clears it; any other failure keeps what the till holds.
- A build may also carry notices (`termsnotice.Bundled()`), for a till that never reaches the cloud. This
  release carries none.
- The page `/terms-notice`: our text for that version (plain text, English if there is none in the till's
  language), the three dates, the right to end within 30 days, the address and a QR code. Buttons
  **I have read this** (elevation as on the existing notice screen; audit `terms_notice_read`) and **Later**.
- The gate sends a manager there at the first admin page of a session, at most once a day, not after three times
  Later, never on a sale surface and never while a basket holds a line or a tender is pending. A cashier is
  never redirected and sees nothing. Demo: nothing.
- The record (`marketplace.terms_notice_state`, per till): shown at, read at, read by, role, locale, app version.
  The cloud gets notice id, the two times, the role, the locale and the app version, never the user id.
- No migration and no settings-registry change: both keys sit under the existing per-till prefix
  `marketplace.terms_`, which is never copied to a joining till.

## Changed during the work

- The first draft added two status-bar items (a link for a manager, a line for a cashier). The footer-chip
  guard refused them (ADR-0193 decision 11: an event notice is a notification-centre row). They are gone; the
  notice is now the kind `terms.notice` (managers only, not dismissible, resolved when read). With the centre
  off (its default) the gate alone tells the manager, and a cashier is told nothing.

## Failing first

- `internal/termsnotice`: `undefined: Notice`, `undefined: DocDPA`, `undefined: KindNotice`, `undefined: Text`.
- `internal/cloudsync`: `undefined: resetTermsNoticeSync`, `undefined: syncTermsNotices`.
- `internal/pages`: `undefined: notify.KindTermsNotice`; then "after reading: [...] want no row" until the rows
  were resolved without the key lister.
- Mutation: with the busy check returning false, `TestTermsNoticeGate_NotWhileABasketIsOpen` fails with
  "with an open basket the gate redirected: 303".

## Known limits (for the reviewer)

1. The bundled path has no runtime switch: its switch is the empty list in the release. A release that carries
   a notice shows it on every till that installs it.
2. A shop that stopped contact (ADR-0200), or whose tills are all older than this release, is not reached by the
   cloud path. The cloud counts it as "not yet told".
3. After three times Later with the notification centre off, the page is reachable only by its address
   (the help topic says so). A permanent entry in Settings is a small follow-up.
4. The receipt's role is always sent as "manager": the press needs the settings grant (own or by PIN).
5. The page tests cover the gate, the page, both POSTs and the centre row; no browser run was done.

## Checks

- `go build ./...`. `golangci-lint` on the changed packages: 0 issues.
- `go test ./...` once: 166 packages green. Red: `internal/channelactions` and `internal/cloudsync`, one test
  each, both compare a vendored schema with a sibling docs checkout that is not at the same commit on this
  machine (`TestVendoredSchemaIsCurrent`, `TestChannelOrderVendoredSchemaIsCurrent`); and `internal/pages` and
  `internal/plugins` hit go's default 10-minute limit on a loaded machine (CI gives them 20 to 60 minutes).
  `internal/pages` was then run alone with `-timeout 40m`; see the PR for the result. `internal/plugins` is not
  touched by this change and was not rerun.
- Guards run locally: i18n, i18n-meta, help-topics, fixed-dates, mail-addresses, core-neutral, rtl-logical-css,
  no-showmodal, data-access, deadcode-baseline, notification-footer-chips, private-repo-links: green.
  `guard-sdk-hostfns.sh` is red against the same out-of-date sibling docs checkout.
- Not run: a browser run of the page; the Android and desktop builds.
