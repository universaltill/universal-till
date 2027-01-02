import { defineConfig } from '@playwright/test';
import { TILL_SHUTDOWN } from './till-webserver';
import { existsSync } from 'fs';

// Sandboxed pipeline runners pre-install one Chromium at a fixed path
// (PLAYWRIGHT_SKIP_BROWSER_DOWNLOAD=1, no per-version browser cache), so
// the version-suffixed executable `npx playwright install` would resolve
// doesn't exist there. Point at the pre-installed binary when present;
// everywhere else (CI, dev machines) this is a no-op and the normal
// per-version cache resolution applies.
const PREINSTALLED_CHROMIUM = '/opt/pw-browsers/chromium';
const launchOptions = existsSync(PREINSTALLED_CHROMIUM) ? { executablePath: PREINSTALLED_CHROMIUM } : {};

// Tills under test:
//  - the DEFAULT project: auth off, demo catalog seeded by run-till.sh
//    (go run ./e2e/seed_demo — the migrations stopped seeding it, #539)
//    — every spec except the *_ONLY_SPECS sets below drives this
//    one directly.
//  - the AUTH project: auth ON, a genuinely fresh install — only
//    AUTH_ONLY_SPECS drives this one, since it needs the real first-boot
//    wizard / PIN login flow the default project deliberately bypasses.
// Each boots a REAL server; Chromium drives the layer our Go tests
// can't see (htmx swaps, Alpine, the OSK, JS errors).
//
// Every project here is Chromium. The phone-layout specs also run under
// WebKit (iOS WKWebView, Pi WebKitGTK) from a SEPARATE config,
// playwright.webkit.config.ts (ut-docs#3734) — a separate file because
// `webServer` is top level and would otherwise boot all the static tills
// for that lane too. It imports EXCLUSIVE_SPECS and WorkerOptions from here.

// Specs that need a real manager session the default (auth-off) till can
// never provide: login.spec.ts (the wizard/PIN flow itself). Prior to
// ut-docs#901/#902, this also had to include tables-keyboard-reposition-826
// .spec.ts and any spec driving country-settings/kitchen-stations/
// promotions/translations, because those pages' requireManager gates had no
// UT_AUTH=off bypass (the same gap tests-docs/docs-shots.spec.ts's own
// AUTH_TILL_TOPICS works around for the screenshot harness) — #901 fixed
// locations/registers, #902 fixed the remaining five, so every admin page
// is reachable on the default project now.
//
// phone-lock-over-scrim-6118.spec.ts (ut-docs#6118) needs a real session too:
// Lock only renders with one. So does record-dialog-lock-status-reachable-6125
// .spec.ts (the catalogue/inventory dialogs' Lock + status); it is named
// record-… so it sorts AFTER login.spec.ts (a name before it would complete
// the first-boot wizard first).
//
// nav-rail-lock-reachable-1346.spec.ts (ut-docs#1346) is a different class
// of gap #901/#902 didn't touch: GET /settings itself is reachable on the
// default project, but its `#session-chip` fragment (web/ui/partials/
// session_chip.html — the 3 manager admin links + operator name + Lock
// button this spec measures) is rendered from `auth.FromContext(r.Context())`
// (auth_page.go's `GET /ui/session-chip`), which is only ever populated by
// `auth.Middleware` resolving a real session cookie — a middleware that is
// never installed at all when UT_AUTH=off (internal/pages/init.go), so the
// chip renders empty on the default project regardless of canPerform()'s
// bypass. Confirmed live: the default project's `.session-admin-link`
// count is 0, not 3. Needs the auth project's real PIN-login session, same
// as login.spec.ts — this spec runs AFTER login.spec.ts in file-sort order
// (verified: `playwright test --project=auth --list`), so it always finds
// the wizard-created admin operator already in place and never races
// login.spec.ts's own "brand-new till" first assertion.
// tile-sheet-locked-cashier-2312.spec.ts (ut-docs#2312) needs the same real
// PIN-login session as the others here: it creates and logs in as a SECOND
// (cashier) operator on top of the wizard-created admin, which the default
// (auth-off) project has no session model for at all.
// sell-all-grid-jiggle-locked-cashier-2534.spec.ts (ut-docs#2534) likewise
// logs in as its own cashier to prove the All grid never arms for one.
// sale-screen-guided-tour-3710.spec.ts (ut-docs#3710) does too: the
// sale-screen tour is remembered per signed-in user, and auth-off never
// auto-starts it. It must sort after login.spec.ts (first-boot wizard).
// ut-docs#5288: the manager-PIN dialog's in-flight Cancel/Escape spec raises the
// real prompt for a cashier, so it needs a real session (it sorts after login).
// ut-docs#5417's line-reduction hint spec likewise: named prompt-… so it sorts
// after login.spec.ts (a name before it completes the first-boot wizard first).
// ut-docs#5066's cloud-restore cashier spec is named restore-… for the same reason.
export const AUTH_ONLY_SPECS =
  /(login|nav-rail-lock-reachable-1346|nav-rail-svg-icons-lock-1423|session-expiry-redirect-2144|session-expiry-redirect-admin-2157|sell-tile-jiggle-mode-locked-cashier-2312|session-idle-lock-loop-3005|sale-only-cashier-3079|sell-all-grid-jiggle-locked-cashier-2534|phone-drawer-admin-3297|phone-drawer-admin-links-3358|phone-drawer-lock-align-3407|phone-lock-over-scrim-6118|phone-record-dialog-confirm-lock-6131|record-dialog-lock-status-reachable-6125|session-display-board-idle-2935|session-kiosk-pin-mode-3136|sale-screen-guided-tour-3710|step-up-same-origin-5156|prompt-inflight-pin-5288|prompt-inflight-fetch-5291|prompt-timeout-pin-5335|pin-dialog-above-osk-5304|prompt-status-row-8130|notices-cashier-5366|prompt-line-reduction-hint-5417|new-sale-approved-closes-payment-overlay-5416|restore-cloud-cashier-5066|template-cashier-6332|power-panel-8118)\.spec\.ts$/;

// ut-docs#1904 / ADR-0088 / ADR-0190: the service-layout spec drives a till
// whose shop type is service in legacy template mode, which HIDES /tables
// and /kitchen-stations and re-labels /items (the layout the retired salon
// plugin used to supply). Doing that to the shared default till would move
// the ground under every other menu/nav assertion in the suite, so it gets
// its own server + project.
export const LAYOUT_ONLY_SPECS = /template-menu-service-legacy-6332\.spec\.ts$/;

// ut-docs#7101 (ADR-0218): the gallery spec drives a till whose demo item
// itm001 carries a four-picture gallery (e2e/seed_docs_gallery via
// run-till-gallery.sh); the shared default till stays gallery-free.
export const GALLERY_ONLY_SPECS = /item-gallery-7101\.spec\.ts$/;
export const GALLERY_PORT = Number(process.env.UT_E2E_GALLERY_PORT) || 8110;
// Same seed with sign-in ON (run-till-gallery-auth.sh): a real cashier session.
export const GALLERY_AUTH_ONLY_SPECS = /item-gallery-cashier-7101\.spec\.ts$/;
export const GALLERY_AUTH_PORT = Number(process.env.UT_E2E_GALLERY_AUTH_PORT) || 8111;

// ut-docs#6332 / ADR-0190: the shop-type template matrix changes the shop
// type of its till many times (and starts as a shop that predates templates),
// which re-shapes the Menu and Settings for every spec on a shared till, so it
// gets its own server + project. The satellite spec needs a till that follows
// a main till (type locked), so it gets another. Ports are overridable for
// local runs beside other sessions: UT_E2E_TEMPLATES_PORT (satellite = +1).
export const TEMPLATES_ONLY_SPECS = /template-matrix(-flows|-ui)?-6332\.spec\.ts$/;
export const TEMPLATES_SATELLITE_ONLY_SPECS = /template-satellite-6332\.spec\.ts$/;
// ut-docs#7429 (ADR-0190 amendment 6): the Items row demotion ships dark
// behind shop.items_demotion. Its spec needs a till with the switch ON
// (seeded, never set by the product), so it gets its own server on
// TEMPLATES_ITEMS_PORT; the two template tills above keep it off. Not
// TEMPLATES_PORT + 2: that is 8108, the delivery till's port.
export const TEMPLATES_ITEMS_ONLY_SPECS = /template-items-6332\.spec\.ts$/;
export const TEMPLATES_PORT = Number(process.env.UT_E2E_TEMPLATES_PORT) || 8106;
export const TEMPLATES_ITEMS_PORT = Number(process.env.UT_E2E_TEMPLATES_ITEMS_PORT) || 8109;

// ut-docs#2169 / ADR-0092: the diagnostic-mode spec REGISTERS its till
// against an in-process fake ut-cloud (run-till-diagnostics.sh points
// UT_MARKETPLACE_ENDPOINT_URL at the port the spec listens on). Doing that
// to the shared default till would flip its Registration card — and what
// every cloudsync tick does — for every later spec in the run, so it gets
// its own server + project, same reasoning as the layout project above.
// ut-docs#4285: the paid-till registration-card spec registers against its
// own fake cloud on the same port, so it shares this project and till.
// ut-docs#4286: the Renew / Choose-a-plan panel spec too (a lapsed fake cloud).
// ut-docs#4494: the cloud-catalogue bootstrap spec registers against its own
// fake cloud (catalog_master "cloud" + the catalogue feed) on the same port.
// ut-docs#4477: the Settings → Language download spec lists a language pack
// from its own fake catalog on the same port (it never registers); its name
// sorts it first in this project (see the spec's header).
// ut-docs#4228: the plugin store detail-page click spec lists two plugins from its
// own fake catalog on the same port (it never registers; downloads are intercepted).
// Its name sorts it before the specs that register this till, so the cloud-terms
// box it asserts is still shown.
// ut-docs#5275: the pair-with-a-shop confirm's Escape/Cancel spec registers this
// till against its own in-process fake cloud (see the spec's header). ut-docs#5288:
// the same file also covers Cancel/Escape while the confirmed pair POST is in flight.
export const DIAGNOSTICS_ONLY_SPECS = /(diagnostic-mode-indicator-2169|registration-card-paid-4285|subscription-panel-4286|cloud-catalog-bootstrap-4494|catalog-language-download-4477|catalog-store-detail-actions-4228|pair-confirm-escape-5275)\.spec\.ts$/;

// ut-docs#3091: the release-notes spec needs a till stamped with a released
// version and seeded as "just updated" (run-till-release-notes.sh), so the
// one-time what's-new chip shows — never in the shared default till.
export const RELEASE_NOTES_ONLY_SPECS = /release-notes-3091\.spec\.ts$/;

// ut-docs#3940: the incoming-release-notes spec needs a till that sees an
// update on offer — pointed at a local fake releases API
// (run-till-incoming-notes.sh, fake-release-server.mjs on 8100) — never the
// shared default till, whose status bar would then show an update chip.
export const INCOMING_NOTES_ONLY_SPECS = /incoming-release-notes-3940\.spec\.ts$/;

// ut-docs#2913: the report-only CSP spec drives a till started with
// UT_CSP_REPORT_ONLY=1 (run-till-csp.sh). With the flag on, every page logs
// its report-only violations as console errors by design, which would trip
// watchConsole in every other spec — so it gets its own server + project,
// and the shared default till never sets the flag.
export const CSP_ONLY_SPECS = /csp-report-only-2913\.spec\.ts$/;

// ut-docs#3127: the "Remove background" spec drives a till with background
// removal configured against a local fake rembg (run-till-cutout.sh,
// fake-rembg-server.mjs on 8102). The shared default till must keep the
// pickers as a shop with no rembg service sees them — the built-in engine
// (photo-cutout-builtin-4137.spec.ts runs there), so it gets its own
// server + project.
export const CUTOUT_ONLY_SPECS = /photo-cutout-3127\.spec\.ts$/;

// ut-docs#5366 / ADR-0176: the notices spec drives a till registered with a fake
// cloud (run-till-notices.sh, fake-notices-cloud.mjs on 8104, the till on 8103)
// that checks in every second and pulls notices through the real cloudsync
// path. That would change what every tick does on the shared default till, so
// it gets its own server + project.
export const NOTICES_ONLY_SPECS = /notices-5366\.spec\.ts$/;

// ut-docs#6988 (Tester D1): the delivery board geometry spec needs a till with
// delivery orders (run-till-delivery.sh, port 8108). Those show the delivery
// strip on every screen of that till, so it gets its own server + project.
export const DELIVERY_ONLY_SPECS = /delivery-board-geometry-6988\.spec\.ts$/;

// Owner 2026-12-16 (two keyboards during first-run setup on an Android
// tablet): the first-run keyboard spec walks the setup wizard of a till that
// must stay at first boot (run-till-firstrun.sh). The `auth` till does not:
// login.spec.ts completes its wizard. Port overridable for local runs.
export const FIRSTRUN_OSK_ONLY_SPECS = /(osk-first-run-system-keyboard|android-night-update-setup-9054|terms-setup-bar)\.spec\.ts$/;
export const FIRSTRUN_OSK_PORT = Number(process.env.UT_E2E_FIRSTRUN_PORT) || 8112;

// ut-docs#8757: the support partner notice of the report panel is compiled off
// in the shipped build; this spec drives a till built with it on
// (run-till-partner-notice.sh, port 8113).
export const PARTNER_NOTICE_ONLY_SPECS = /bugreport-partner-notice-(8757|covered-8773|tick-8773|reach-8773)\.spec\.ts$/;

// ut-docs#8701: the Power panel with an update on offer needs sign-in AND a
// newer version (run-till-power.sh on 8114, fake-release-server.mjs on 8115).
export const POWER_UPDATE_ONLY_SPECS = /power-panel-update-8701\.spec\.ts$/;

// ADR-0289: the opening page with the question about the terms. While it waits
// every admin page leads there, so it needs its own till (run-till-terms.sh).
export const TERMS_ONLY_SPECS = /terms-sign-(bar|direction)\.spec\.ts$/;
export const TERMS_PORT = Number(process.env.UT_E2E_TERMS_PORT) || 8119;
// The same page once the cloud service of the shop is locked (run-till-terms-locked.sh).
export const TERMS_LOCKED_ONLY_SPECS = /terms-locked\.spec\.ts$/;
export const TERMS_LOCKED_PORT = Number(process.env.UT_E2E_TERMS_LOCKED_PORT) || 8120;
// The window itself, with sign-in, answered again and again (run-till-terms-window.sh).
export const TERMS_WINDOW_ONLY_SPECS = /terms-window\.spec\.ts$/;
export const TERMS_WINDOW_PORT = Number(process.env.UT_E2E_TERMS_WINDOW_PORT) || 8121;

// ADR-0298: the easy connection needs a German shop with a cloud signer and a
// fake cloud that offers it (run-till-signing.sh, the cloud on port + 1).
export const SIGNING_ONLY_SPECS = /fiscal-easy-connect\.spec\.ts$/;
export const SIGNING_PORT = Number(process.env.UT_E2E_SIGNING_PORT) || 8122;

// Every spec set that needs its own till; the `default` project ignores all
// of them (and playwright.webkit.config.ts reuses the list). Order is the
// order the project used before it was extracted.
export const EXCLUSIVE_SPECS = [AUTH_ONLY_SPECS, LAYOUT_ONLY_SPECS, GALLERY_ONLY_SPECS, GALLERY_AUTH_ONLY_SPECS, TEMPLATES_ONLY_SPECS, TEMPLATES_SATELLITE_ONLY_SPECS, TEMPLATES_ITEMS_ONLY_SPECS, DIAGNOSTICS_ONLY_SPECS, RELEASE_NOTES_ONLY_SPECS, INCOMING_NOTES_ONLY_SPECS, CSP_ONLY_SPECS, CUTOUT_ONLY_SPECS, NOTICES_ONLY_SPECS, DELIVERY_ONLY_SPECS, FIRSTRUN_OSK_ONLY_SPECS, PARTNER_NOTICE_ONLY_SPECS, POWER_UPDATE_ONLY_SPECS, TERMS_ONLY_SPECS, TERMS_LOCKED_ONLY_SPECS, TERMS_WINDOW_ONLY_SPECS, SIGNING_ONLY_SPECS];

// ut-docs#2345: the `default` project's till is NOT in the `webServer`
// list below. Its ~134 spec files run in parallel, and `internal/pos.Engine`
// is a server-side singleton, so one shared server would let workers race
// each other's basket/settings state — instead every worker boots its OWN
// server (tests/worker-till.ts, via the `workerServerURL` fixture in
// tests/fixtures.ts) on port 9091 + parallelIndex, with its own throwaway
// data dir, torn down when the worker ends. `e2eWorkerServer: true` in the
// project's `use:` is what switches that on. The other four projects keep
// a single static server each (they have 1-2 spec files, nothing to
// parallelise) and are deliberately untouched by this.
export type WorkerOptions = { e2eWorkerServer: boolean };

// ut-docs#2345: per-project worker cap for every project that still drives
// ONE static server. Found live on the first 4-worker run: the `auth`
// project has FIVE spec files, and with the global cap alone Playwright
// spread them over several workers against the same 8092 till — a
// nav-rail spec completed the first-boot wizard while login.spec.ts was
// still expecting a never-set-up install (`/setup` answered 303 → /login),
// which is exactly the cross-file ordering the file-sort comment above
// AUTH_ONLY_SPECS relies on. `workers: 1` on the project keeps those files
// sequential in one worker, as the whole suite used to be. The three
// single-file projects can't be split today, but carrying the same cap
// means adding a second file to one of them stays safe by construction.
const STATIC_SERVER_WORKERS = 1;

export default defineConfig<{}, WorkerOptions>({
  testDir: './tests',
  // ut-docs#2427 (independent review): a 10s expect timeout leaves only
  // 3x headroom under the 30s test timeout below -- two assertions each
  // genuinely near-maxing their poll window in the same test would blow
  // the test timeout too, trading a specific, diagnostic assertion
  // failure for a vaguer "Test timeout exceeded". Raised alongside the
  // expect timeout for the same contention headroom, not because any
  // single test is anywhere near 45s today (slowest observed locally:
  // ~7.3s).
  timeout: 45_000,
  // ut-docs#2427: the default assertion-poll timeout (Playwright's own
  // 5s default) had no headroom for the runner-CPU contention this
  // project's own 4-worker CI run creates -- each worker boots and drives
  // its own full till server (see the `default` project/e2eWorkerServer
  // comment below), so a transient scheduling hiccup on a shared GitHub
  // Actions runner can occasionally push a real, correct render past 5s
  // with nothing actually wrong. Matches tests/e2e/playwright.config.ts's
  // own already-more-generous 10s expect timeout.
  expect: { timeout: 10_000 },
  // ut-docs#2427: repro'd this run's exact failure shape directly (real
  // browser, real till, 4 CI-matching workers) -- a handful of tests still
  // occasionally miss even the 10s expect timeout above under genuine
  // 4-way CPU contention, not a deterministic bug (the same suite passes
  // clean the large majority of runs). One retry already existed; matches
  // tests/e2e/playwright.config.ts's own already-higher 2 retries so a
  // second transient hiccup on the same test doesn't also fail the run.
  retries: process.env.CI ? 2 : 0,
  // Builds the till binary once per run for the per-worker servers.
  globalSetup: require.resolve('./global-setup'),
  // Parallel since ut-docs#2345: each `default`-project worker drives its
  // own till (see the comment above), so cross-worker state races are
  // gone; within a worker, files still run sequentially against that one
  // server, exactly as the whole suite did at `workers: 1`. The other four
  // projects still have ONE static server each, so each of them carries
  // its own per-project `workers: 1` below — see STATIC_SERVER_WORKERS.
  workers: process.env.CI ? 4 : 2,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  // ut-docs#2223: the suite runs as a reduced-motion user -- see the `page`
  // fixture in tests/fixtures.ts for why, and why it is NOT a
  // `use: { reducedMotion }` here (Playwright 1.61 silently drops that
  // option from `use`/`test.use`; `page.emulateMedia` works).
  webServer: [
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-auth.sh',
      url: 'http://127.0.0.1:8092/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-layout.sh',
      url: 'http://127.0.0.1:8094/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-gallery-auth.sh',
      url: `http://127.0.0.1:${GALLERY_AUTH_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-gallery.sh',
      url: `http://127.0.0.1:${GALLERY_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: `bash ./run-till-templates.sh ${TEMPLATES_PORT} retail`,
      url: `http://127.0.0.1:${TEMPLATES_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: `bash ./run-till-templates.sh ${TEMPLATES_PORT + 1} cafe http://127.0.0.1:1`,
      url: `http://127.0.0.1:${TEMPLATES_PORT + 1}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: `bash ./run-till-templates.sh ${TEMPLATES_ITEMS_PORT} retail`,
      url: `http://127.0.0.1:${TEMPLATES_ITEMS_PORT}/healthz`,
      env: { UT_E2E_ITEMS_DEMOTION: '1' },
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-diagnostics.sh',
      url: 'http://127.0.0.1:8095/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-release-notes.sh',
      url: 'http://127.0.0.1:8097/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-incoming-notes.sh',
      url: 'http://127.0.0.1:8099/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-firstrun.sh',
      url: `http://127.0.0.1:${FIRSTRUN_OSK_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-terms.sh',
      url: `http://127.0.0.1:${TERMS_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-terms-window.sh',
      url: `http://127.0.0.1:${TERMS_WINDOW_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-terms-locked.sh',
      url: `http://127.0.0.1:${TERMS_LOCKED_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-partner-notice.sh',
      url: 'http://127.0.0.1:8113/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-power.sh',
      url: 'http://127.0.0.1:8114/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-csp.sh',
      url: 'http://127.0.0.1:8098/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-cutout.sh',
      url: 'http://127.0.0.1:8101/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-notices.sh',
      url: 'http://127.0.0.1:8103/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-delivery.sh',
      url: 'http://127.0.0.1:8108/healthz',
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
    {
      gracefulShutdown: TILL_SHUTDOWN,
      command: 'bash ./run-till-signing.sh',
      url: `http://127.0.0.1:${SIGNING_PORT}/healthz`,
      timeout: 120_000,
      reuseExistingServer: !process.env.CI,
    },
  ],
  projects: [
    {
      name: 'default',
      testIgnore: EXCLUSIVE_SPECS,
      use: {
        // No static baseURL: the `workerServerURL` fixture supplies this
        // worker's own server (9091 + parallelIndex) — see the note above
        // the `workers` setting.
        e2eWorkerServer: true,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'auth',
      testMatch: AUTH_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8092',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'gallery',
      testMatch: GALLERY_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${GALLERY_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'gallery-auth',
      testMatch: GALLERY_AUTH_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${GALLERY_AUTH_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'layout',
      testMatch: LAYOUT_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8094',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'templates',
      testMatch: TEMPLATES_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TEMPLATES_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'templates-satellite',
      testMatch: TEMPLATES_SATELLITE_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TEMPLATES_PORT + 1}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'templates-items',
      testMatch: TEMPLATES_ITEMS_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TEMPLATES_ITEMS_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'diagnostics',
      testMatch: DIAGNOSTICS_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8095',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'release-notes',
      testMatch: RELEASE_NOTES_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8097',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'incoming-notes',
      testMatch: INCOMING_NOTES_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8099',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'firstrun-osk',
      testMatch: FIRSTRUN_OSK_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${FIRSTRUN_OSK_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'terms',
      testMatch: TERMS_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TERMS_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'terms-window',
      testMatch: TERMS_WINDOW_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TERMS_WINDOW_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'terms-locked',
      testMatch: TERMS_LOCKED_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${TERMS_LOCKED_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'partner-notice',
      testMatch: PARTNER_NOTICE_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8113',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'power-update',
      testMatch: POWER_UPDATE_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8114',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'csp',
      testMatch: CSP_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8098',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'cutout',
      testMatch: CUTOUT_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8101',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'notices',
      testMatch: NOTICES_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8103',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'signing',
      testMatch: SIGNING_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: `http://127.0.0.1:${SIGNING_PORT}`,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
    {
      name: 'delivery',
      testMatch: DELIVERY_ONLY_SPECS,
      workers: STATIC_SERVER_WORKERS,
      use: {
        baseURL: 'http://127.0.0.1:8108',
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        launchOptions,
      },
    },
  ],
});
