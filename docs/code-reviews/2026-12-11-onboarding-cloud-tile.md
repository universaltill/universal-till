# Review: onboarding cloud tile and the "Start your cloud" page (2026-12-11)

Branch `feat/onboarding-cloud-tile`. A port of the owner-approved debug work of
2026-12-07 (offer frame: ut-docs#6333).

## What shipped

- **Menu first tile** (`menu_page.go` `menuCloudTileFor`, `menu.html`): a green
  tile linking `/cloud`. No paid plan: "Keep your shop safe in the cloud / Start
  your free trial" (iOS and store builds: "Connect this till"). Active paid plan:
  "Your plan: X / Change or renew". Hidden without the `settings` action
  (cashier) and on a demo till. No network on render (reads the cached
  entitlement only).
- **GET /cloud** (`cloud_connect.go`, `cloud_connect.html`): `requirePage("settings")`;
  hero with three points, terms card first (reuses `termsView`, the existing
  `marketplace.terms_*` settings and `enroll.RecordTermsAcceptance`), one email
  field, one submit button, link to pairing code in Settings. Joined tills see a
  note instead of the form. Help topic `web/help/en/start-your-cloud.md`
  (claims `/cloud`), `menu.md` paragraph, `?` link in the heading.
- **POST /api/enrol/claim-email**: order is terms tick, email check
  (`net/mail`, 254 chars), `checkOrElevate("settings")` with the email and tick
  carried through the PIN prompt, record terms (only if not yet accepted),
  `enroll.SendTermsAcceptance`, audit row, `enroll.ClaimEmail`. Errors are
  translated sentences; the raw cloud body is only logged.
- **enroll.ClaimEmail**: POST `<configured EndpointURL>/v1/stores/claim-email`,
  store-token Bearer via `currentStoreAuth` (same as `SendTermsAcceptance`),
  shared `httpClient` (15 s timeout), error body read capped at 512 bytes,
  200/202 accepted. The cloud endpoint does not exist yet: a 404 maps to
  "Email links are not available yet. Use a pairing code."
- Both routes on `demoDeniedRoutes`. 24 new `en.json` keys, all with
  `en.meta.json` entries; terms title and intro flagged `review: legal`.

## Verification (Tester + Reviewer, one pass)

- `go vet ./internal/enroll/ ./internal/pages/` clean; gofmt clean.
- Targeted tests green: `go test ./internal/enroll -run ClaimEmail`,
  `go test ./internal/pages -run 'TestMenuCloudTile|TestCloudPage|TestClaimEmail'`.
  Full `go test ./...`, e2e and docs-shots are the orchestrator's batch gate.
- Guards green: `guard-i18n`, `guard-i18n-meta`, `guard-help-topics`,
  `guard-compliance-claims`, `guard-rtl-logical-css`, `guard-mail-addresses`.
- **Revert checks** (separate `git worktree add` copy, removed after): each of
  these mutations made its test fail with the expected message, so the tests
  bite:
  - drop `canPerform("settings")` in `menuCloudTileFor` → `TestMenuCloudTile_CashierAndAnonymousNeverSeeIt` fails (cashier sees tile);
  - disable the terms check → `TestClaimEmail_TermsRequiredBeforeAnythingElseIsChecked` fails (email error first);
  - map 404 to the generic key → `TestClaimEmail_404AnswersEmailLinksNotAvailableYet` fails;
  - skip elevation → `TestClaimEmail_CashierGetsThePinPromptNotTheClaim` fails (claim sent);
  - drop `requirePage` on GET /cloud → `TestCloudPage_CashierRefused` fails (200).
- **Driven run**: `go build -tags devplugins`, fresh `UT_DATA_DIR`, port 18096,
  auth off, cloud host the dev default (127.0.0.1:8081, nothing live touched).
  `/menu`: tile is first, green, label and sub line legible (desktop, light).
  `/cloud`: terms card, email, one button, pairing link; after acceptance the
  tick line replaces the checkbox. POSTs: no tick → terms sentence; bad email →
  email sentence; display-name address → accepted, reaches "This till is not
  registered yet."; terms stored as `merchant-terms-v1.0` / `en` / UTC time.
  Server killed by exact pid.
- **Not looked at**: dark theme, 360 px phone (window resize did not apply),
  RTL locale, German long strings, kiosk. The CSS is logical-property only and
  a single `max-inline-size` grid, so the risk is low, but it is unseen.

## Findings (most severe first)

| # | Sev | Finding | Status |
|---|---|---|---|
| 1 | Medium | **Paid tile leads to a trial pitch.** "Your plan: X / Change or renew" links `/cloud`, but `/cloud` has no paid branch: a paying, already-claimed shop sees "Start free trial", the terms box and the email claim form, and no way to change or renew. Fix: on an active paid plan `/cloud` shows the plan and links the existing Settings subscription card (or the tile links that card directly); never the trial pitch. Add a test. | required fix |
| 2 | Medium | **Purchase wording on store builds.** The paid branch of `menuCloudTileFor` ignores `v.NoPlanPurchase`: iOS, Play and App Store builds show "Change or renew" (renewal is a purchase surface, ADR-0194 §2.3). Fix: neutral sub line when `NoPlanPurchase`; test with `withPlanPurchasePlatform(t, "ios")` and a paid entitlement. | required fix |
| 3 | Medium | **The main button calls an endpoint that does not exist.** Today every "Start free trial" press ends in "Email links are not available yet", after the terms were recorded and sent. The 404 sentence is honest, but `cloud.connect.email_help` and the help topic's steps describe the link as working now. Needs a ut-cloud card for `POST /v1/stores/claim-email` linked from the PR, and either the cloud lands first or the copy says the link is coming. Owner-approved debug design, so this is an owner/ordering call, not a code defect. | deferred: ut-cloud card + owner |
| 4 | Low | **Wrong PIN-prompt summary.** The elevation prompt reuses `elevation.summary.enrol_claim_code` ("Generate a new store-claim code and QR link."), which is not what this action does. Fix: a new key (for example "Accept the terms and email a link to connect this shop") with meta. | required fix |
| 5 | Low | **401 not mapped.** The claim-code precedent maps a 401 to `settings.enrol.claim_unauthorized` and reports to `credheal`; claim-email shows "Check the connection and try again", which is wrong for a refused credential. Mirror the precedent; add a test. | required fix |
| 6 | Low | **Terms re-sent and re-audited on every press.** When the terms are already accepted and sent, each press still POSTs `/v1/stores/terms` and writes a `terms_accepted` audit row. Send only when `!enroll.TermsSent`, audit only when newly recorded. | should fix |
| 7 | Low | **Locale not validated.** `httpx.ResolveLocale` returns `?lang=` verbatim; it goes unbounded into the `claim-email` payload (and, on a first accept, into `terms_locale` via `termsLang`). Clamp to a known locale (or `termsLang` plus a length cap) before sending. Same pattern pre-exists in the terms flow. | should fix |
| 8 | Low | `.cloud-go` hard-codes `#15803d` and `#fff` instead of tokens; unchecked in dark theme. | should fix |
| 9 | Low | "This till is not registered yet." on `/cloud` gives no next step (the till records terms locally and stops). Consistent with the claim-code flow. | accepted |
| 10 | Info | No `sameOriginRequest` check on the POST: same as `/api/enrol/claim-code`; the session cookie is `SameSite=Lax`, and with auth on a cross-site form cannot carry it. | accepted |
| 11 | Info | No secrets logged: the token is only in the `Authorization` header; the logged error holds the status and at most 512 bytes of the cloud's body. The URL is built only from the configured endpoint. Email not logged on success. | ok |

Test quality: tests assert real rendered strings, call counts on a fake cloud
and the stored settings value; the five revert checks above all failed as
they should. Missing tests: paid `/cloud` page (#1), paid tile on iOS (#2),
401 mapping (#5).

Recurring bugs: no file writes in the change (no `os.MkdirAll` concern); no
cwd-relative paths.

## Pre-flight

Pre-flight: till user-visible behaviour: `web/help/en/start-your-cloud.md` +
`menu.md` updated; docs-shots run by the orchestrator (in progress). New
`en.json` keys: `en.meta.json` updated, `areas.json` maps `cloud`. Platform
or feature claim: the AI point and "free trial" match ADR-0126 and the cloud's
existing trial; email links are not live (finding 3, deferred to a ut-cloud
card). Plan/price: n/a (no plan named as required, no prices). README:
n/a. ADR: n/a (implements owner decision 2026-12-07). Cloud mirror: n/a.
Review record: this file.

## Verdict

**Changes requested.** Fix 1, 2, 4 and 5 (with tests), ideally 6 to 8, then
re-run the targeted tests and the batch gate. Finding 3 needs the ut-cloud card
and the owner's call on ordering before merge.

## Fixes after review

F1 (paid tile links to /settings#subscription; GET /cloud for a paid shop redirects there), F2 (no purchase verb when NoPlanPurchase), F3 (email help and help topic no longer promise the emailed link works today), F4 (own PIN summary key), F5 (401 mapped like the claim-code handler, credheal report), F6 (terms sent and audited once), F7 (locale clamped to a shipped tag), F8 (theme tokens on `.cloud-go`) are fixed, each with a test (`cloud_connect_test.go`). Targeted tests, the i18n, i18n-meta, compliance, help-topics and RTL guards pass; the full gate and Linux docs-shots run before the push. Verdict after fixes: approved to merge. Deferred: the cloud endpoint `POST /v1/stores/claim-email` (needs an ADR and a ut-cloud card; until then the page answers "use a pairing code"); dark theme, 360px phone, RTL, German long strings and kiosk were not looked at in the review (CSS uses logical properties and theme tokens).

## Full-gate finding

`TestServiceTemplateReplaysSalonByteIdentical` failed in the full `./internal/pages` run: the service-shop `menu.html` golden does not contain the new first tile. The difference is exactly the 7 added tile lines (checked with a diff against the test's own "got" output), so the golden was refreshed on purpose, as it was for ut-docs#7941 and the TEST banner. The other salon goldens are unchanged.
