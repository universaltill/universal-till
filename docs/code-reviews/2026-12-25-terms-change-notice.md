# Review: the till tells a manager about a new version of our terms (ADR-0289)

- Date: 2026-12-25
- Scope: branch `feat/terms-change-notice`: `internal/termsnotice` (the pure rules), `internal/cloudsync/terms_notice.go`
  (pull and receipts, hooked into the check-in loop), `internal/pages/terms_notice.go` and `terms_notice_gate.go`
  (the page, the two POSTs, the gate), `web/ui/pages/terms_notice.html`, the notification kind `terms.notice` and
  target `terms.notice` (`internal/notify`), the demo deny list, `web/help/en/terms-notice.md`, `terms.notice.*`
  and `notifications.kind.terms_notice.*` in `en.json` with their metadata (review: legal), CHANGELOG.
- Decision: ADR-0289 in the docs repo (Proposed).
- Paired: the cloud, my. and admin branches of the same name (private repos, not pushed).
- **Independent review: done 2026-12-25**, findings fixed (last section); the fixes themselves have no second reader yet.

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
  `internal/pages` was then run alone with `-timeout 40m`: green (700 s). `internal/plugins` is not
  touched by this change and was not rerun.
- Guards run locally: i18n, i18n-meta, help-topics, fixed-dates, mail-addresses, core-neutral, rtl-logical-css,
  no-showmodal, data-access, deadcode-baseline, notification-footer-chips, private-repo-links: green.
  `guard-sdk-hostfns.sh` is red against the same out-of-date sibling docs checkout.
- Not run: a browser run of the page; the Android and desktop builds.

## Changes after the legal second read (2026-12-25, "approve with changes")

New commits on the same branch; the code review that runs on the earlier head must read these too.

- **Day told.** `termsnotice.ToldAt` now takes the cloud's day when there is one, and this till's own showing
  only until then (before: the earlier of the two). The page names a day the cloud has not confirmed as
  provisional (`terms.notice.provisional`). The cloud takes its own receive time, so a till clock that is behind
  cannot shorten a shop's 30 days.
- **First showing.** `termsnotice.Shown` takes a `ShownInput` and stores, the first time only: local user, role,
  language, till release, `TextHash` (SHA-256 of title, a NUL byte, body; the same value as the cloud's
  `terms.NoticeTextHash`, one vector pinned in both repositories) and whether the notice came with the build.
  The page writes the audit row `terms_notice_shown` with the local user. The receipt to the cloud carries
  `text_sha256`, `from_build`, `stopped`, and the role, language and release of the first showing; never the user.
- **After three times Later.** `termsnotice.Stopped`; the page still opens by itself once in the last seven days
  before the last day and once from the first day after it (`extraDue`; one page after the last day settles
  both; never over a sale). A fixed row at the top of Settings (`settings-terms-notice`) links to the notice
  while it is unread, with the notification centre on or off. The stopped state is reported to the cloud once.
- **Confirmations.** `MarkReported` never moves a record back and marks "read" only for the press it was sent
  for; the merge condition in `cloudsync` that could resend a report for ever is gone.
- **Build notices.** `termsnotice.ForBuild`: only for a till that accepted the Merchant Terms before the
  version's publication day (the till stores when it accepted, not which agreement version). `Merge` lets the
  cloud's entry of the same id replace the build's. `Bundled()` is still empty and stays so until the notice
  text is final.
- **Texts.** Labels "Published on" and "Applies to your shop after"; "The dates above do not depend on which
  button you press."; the effect line adds "The version applies, and the dates run, whether or not it is
  pressed."; how to end names the shop and, for a shop with an account, my. (the till has no action that removes
  a shop's tills from our cloud; `tills_cloud_remove.go` only drops a ghost entry and is off by default).

Failing first (messages seen before the code existed): `undefined: ShownInput`, `undefined: TextHash`,
`undefined: ForBuild`, `undefined: Stopped`, `too many arguments in call to termsnotice.Shown`; page tests:
`no audit row for the first showing`, `page lacks "Published on"`, `Settings has no terms notice row while a
notice is unread`.

Independent review of these commits: pending.

## After the legal re-read (2026-12-25, "approve", one correction)

- `terms.notice.provisional` promised that the dates "can then only be later, never earlier". That is false when
  another till or my. showed the notice earlier, or when this till's clock runs ahead. New wording, as given by
  the reader: "These dates are counted on this till and are not final. They are confirmed when the till next
  reaches our cloud. If your shop was shown this notice earlier on another till or on my.universaltill.com, the
  dates count from that earlier day." Help topic follows. Failing first: `the provisional line must be the
  approved wording`.
- Checked, no code change: the acceptance time the build-notice rule reads (`marketplace.terms_accepted_at`) is
  overwritten at every acceptance (`enroll.RecordTermsAcceptance`), so it is the latest one. Now pinned by
  `TestTheStoredAcceptanceTimeIsTheLatestOne`.

## After the code review (2026-12-25)

An independent review of the feature found four medium points, some low ones and three test gaps. Fixed here, each
with a test that failed first (the cloud, my. and admin parts are in their own records):

- **M1, the pull repeated.** Only 200 and 404 counted as an answer, so on 401, 403 or 500 the till asked again at
  every check-in and logged each time. Now any HTTP answer waits 24 hours. A receipt that got no answer, 408, 429 or
  5xx is kept and sent again after one hour; one that is refused waits 24 hours. Red: `answer 401: 3 pulls in three
  check-ins, want 1`; `answer 500: after 1h0m0s the receipt was not sent`.
- **M2, order work.** `/channel-orders`, `/channel-orders/{id}` and `/journal` joined the exemption list. The list is
  shared, so the shop-name prompt and the notice-read prompt no longer open there either. Red: `GET /journal = 303`.
- **M3, told without a page.** "Later" and "I have read this" are refused (400, nothing stored, no audit row) when
  no showing is stored. Red: `POST /api/terms-notice/read before a showing = 200, want 400`.
- **D1, a shop that only sells.** `termsNoticeAfterSignIn`: right after a manager's PIN sign-in the till opens the
  notice, then goes on to the sale screen. Same cadence as the gate (`termsnotice.Due`): one page a day in total, the
  same "Later" rules. Not for a cashier, with a basket line or a pending tender, in the demo, on a self-order till, or
  when a manager leaves the kiosk. `/terms-notice` is exempt from the other two admin prompts, so none opens in front
  of it. Red: `a manager signs in: "/", want "/terms-notice?prompt=1..."`. With `UT_AUTH=off` there is no sign-in.
- **Provisional day.** The cloud's answer to a receipt carries the shop's stored days; the till keeps them in its
  record (`cloud_told_at`, `cloud_read_at`) and the page is no longer provisional for up to a day.
- **Publication day.** A notice in the build is now also shown to a till that accepted ON the publication day, unless
  it recorded this very Merchant Terms version. A till that accepted the new version that day sees one page too many.
- **Link.** The path of the link is plain ASCII without percent escapes, so no control or text direction character.
- **Test gaps.** Pending tender without a basket line, the hash of the first showing, the role "owner" in the receipt:
  each mutant was applied again and now fails.
- **Manual picture.** The topic had none, so the screenshot guard failed. `make docs-shots` ran in the Linux container
  on the merged tree: 280 passed. Only the four `terms-notice` pictures and the manifest are committed. The page shows
  "There is no notice waiting", which is what this release shows.

## After the second review (2026-12-25)

Each with a test that failed first. ADR-0289 decisions 4, 5, 6 and 12 are updated.

- **Busy means busy.** The notice looked at priced lines and a pending tender only, so it could open over a resumed
  pay-at-counter order whose lines are all "add by hand". It now uses the selling part of the restart check
  (`tillSaleBlocker`, taken out of `tillRestartBlocker`): a running payment, a basket, a resumed order, a kiosk or
  table order, a shift being closed; plus a pending tender. A parked order is not live there and not here. Red: `a
  resumed order with only add-by-hand lines: sign-in opened the notice`.
- **Another shop.** Both stored values now name their shop (`{"store_id", "notices"}`) and are not used for another
  one; pairing with another shop clears them (`termsnotice.LeaveShop`, called from every pairing route). The same shop
  keeps its record. A record made before the till had a shop goes with it to its first shop. The new shop's cloud is
  asked at the next check-in, not up to a day later. Red: `shop B uses shop A's record`; `paired with st_new: ...
  kept = true, want false`; `1 pulls for two shops, want 2`.
- **A final refusal.** On 400, 410 or 422 the till stores the refusal and stops sending that report, also after a
  restart. A later press is a new report and is sent once. When the cloud starts to serve the notice, the showing is
  reported again. 401, 403 and 404 still wait a day. Red: `3 POSTs in three days after a final refusal, want 1`.
- **Role.** The till has no owner role (admin, super_admin, manager, cashier). The receipt always says `manager`; the
  earlier test and the help topic said otherwise. Red: `role "owner": receipts [... actor_role:owner`.
- **One clock for both days.** "First shown on" was the till's local day, the last day a UK day. Both are UK days now.
  Red (a till in Sydney): `told on 10/01/2025, last day 08/02/2025; want 9 January and 8 February`.
- **Zone data.** The build carries `time/tzdata`: 393 KB more on Linux arm64 (99.94 to 100.34 MB, stripped).
  Side effect: on a system with `TZ` set but no zone files (this repo's own Docker image) Go could not read `TZ` and
  used UTC. Local dates now follow `TZ` there, so the business day moves once, at the update. Systems with zone files,
  or without `TZ`, see no change.
- **Write race.** Every change of the record goes through `termsnotice.Update`: read, change and save under one lock.
  A failed read is an error and writes nothing; before, it would have saved an empty record.
- **Test gaps.** "The same day" and the last day counted in UTC: both mutants survived, both fail now. The race in the
  test's own request counter is gone (`go test -race`).
