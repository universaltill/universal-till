# UI / E2E suite (Playwright)

Real-browser tests against a REAL till: `playwright.config.ts` splits
specs across projects, each against its own server(s):
- **default** (`UT_AUTH=off`) — throwaway data dir, demo catalog, auth
  bypassed so specs drive the operator UI directly. Every spec except the
  ones the other projects claim. Since ut-docs#2345 this project runs its
  ~134 files in PARALLEL, and **every worker boots its OWN till** on port
  `9091 + parallelIndex` (`tests/worker-till.ts`, driven by the
  `workerServerURL` fixture in `tests/fixtures.ts`; the binary is built
  once per run by `global-setup.ts` into the gitignored `e2e/.bin/`).
  ut-docs#4629: CI clones `ut-translations`, builds a flat German overlay with
  `scripts/ci/build-locale-overlay.sh` and passes that dir as `UT_E2E_I18N_OVERLAY_DIR` (mapped to the till's
  `UT_TEST_I18N_OVERLAY_DIR`, default-project worker tills ONLY), so
  `?lang=de` is real German and `portrait-no-clip-sweep-3060` /
  `settings-tablet-portrait-4628` assert it. Locally:
  `bash scripts/ci/build-locale-overlay.sh --locale de --out /tmp/ov && UT_E2E_I18N_OVERLAY_DIR=/tmp/ov npx playwright test --project=default`
  (from the repo root; needs `../ut-translations` or `--translations <dir>`);
  without it they only annotate. Locally an already-healthy till on a worker
  port is reused (started without the overlay it would fail the assertion):
  stop stray tills or set `UT_E2E_WORKER_PORT_BASE`. CI never reuses one.
  There is no `webServer` entry and no fixed port for it any more — a
  spec that needs its own URL takes the `baseURL` fixture, never a
  literal.
  `startWorkerTill(idx, { auth: true })` boots an auth-ON till on worker
  port + 150 (`AUTH_PORT_OFFSET`); first boot goes through
  `POST /api/auth/setup` with the admin PIN, the returned till exposes
  `adminPin`, and a spec signs in through `/login`. Used by
  `plugin-confirm-5466.spec.ts` (the plugin-view `confirm` component needs a
  signed-in operator, ut-docs#5466).
- **auth** (`run-till-auth.sh`, port 8092, auth ON) — a genuinely fresh
  install with no operator PINs set yet, so `login.spec.ts` and its 4
  sibling specs (nav-rail lock/icons, session-expiry x2) can drive the
  real first-boot wizard and PIN login/lockout instead of bypassing auth.
- **layout** (8094), **diagnostics** (8095) — one
  static server each, 1 spec file each; see `playwright.config.ts`.
- **cutout** (`run-till-cutout.sh`, port 8101) — a till whose background
  removal points at `fake-rembg-server.mjs` (port 8102), a stand-in for the
  shop's `rembg s`, for `photo-cutout-3127.spec.ts` (ut-docs#3127).
- **plugins** (`run-till-plugins.sh`, port 8107, docs-shots only) — a till with
  a seeded offline catalogue snapshot for the plugins topic's store shots
  (ut-docs#335).
- **partner-notice** (`run-till-partner-notice.sh`, port 8113) — a till built
  from `partner_notice_till` with the support partner notice of the report
  panel on, for `bugreport-partner-notice-8757.spec.ts` (ut-docs#8757) and
  `bugreport-partner-notice-covered-8773.spec.ts` (ut-docs#8773); the
  shipped build has it compiled off.
- **terms** (`run-till-terms.sh`, port 8119) — a till with the question about
  the terms waiting (ADR-0289), for `terms-sign-*.spec.ts`.
- **terms-window** (`run-till-terms-window.sh`, port 8121) — the same till with
  sign-in, for `terms-window.spec.ts` (ut-docs#9081).
- **terms-locked** (`run-till-terms-locked.sh`, port 8120) — the same till once
  the cloud service of its shop is locked, for `terms-locked.spec.ts`.
- **signing** (`run-till-signing.sh`, port 8122, fake cloud on 8123) — a German
  shop with sign-in, a test cloud signer and a cloud that offers the easy
  connection, for `fiscal-easy-connect.spec.ts` (ADR-0298).
- **delivery** (`run-till-delivery.sh`, port 8108) — a till with seeded
  delivery orders for `delivery-board-geometry-6988.spec.ts` (ut-docs#6988);
  the delivery strip shows on every screen of that till, so it gets its own
  server.

**docs-shots font prerequisite (ut-docs#4407).** The app ships no webfont
(`web/public/app.css` uses a system-font stack), so screenshots depend on the
generating machine's fonts. `playwright.docs.config.ts` runs Chromium with
`fontconfig/fonts.conf` (the system config plus aliases mapping the stack to
Inter — no change to `/etc/fonts` needed), and the harness fails before the
first shot unless Latin text really resolves to Inter, Arabic-script text
to DejaVu Sans, `monospace` text (codes, chips, plugin ids — the config
aliases `ui-monospace` and `monospace`) to DejaVu Sans Mono, and emoji (menu
and status icons) to Noto Color Emoji (ut-docs#4425). Install `fonts-inter`,
`fonts-dejavu-core` and `fonts-noto-color-emoji` (Debian/Ubuntu).
macOS/Windows resolve the stack to their own OS font first and cannot match:
run `make docs-shots` in a Linux container or the cloud lane. Still not
checked: symbol glyphs Inter lacks (e.g. ☰) come from the system's fallback —
DejaVu Sans on the reference machine. To check the alias by hand, escape the
hyphen: `fc-match 'ui\-monospace'` (unescaped, fontconfig reads it as a size).

`run-till.sh` (port 8091) is what the docs-shots harness
(`playwright.docs.config.ts`) still boots; the per-worker till reproduces
the same steps in-process. Every one of these builds the binary and runs
it FROM INSIDE the fresh temp data dir, not the repo root — see the comment
in `run-till.sh` for why: `go run` ties the process's CWD to the module
root, and the app's one-time
legacy-data migration looks for `./data/unitill-pos.db` relative to CWD.
Running from the repo root silently copies a real local dev database
(with real operator PINs already set) into what's supposed to be a
throwaway till, defeating test isolation. Confirmed live 2026-07-29: a
from-scratch install test landed on a login screen with a real operator's
PIN already set, and separately, `sale.spec.ts`'s hardcoded price
assertion (`1.44`, tax-exclusive) turned out to only ever have passed
because it was riding on that leaked developer's tax settings — the
actual default config is tax-INCLUSIVE (`UT_TAX_INCLUSIVE=true`), so a
genuinely fresh till shows `1.20`, not `1.44`. Fixed both the isolation
bug and the now-exposed test.

    cd e2e && npm ci && npx playwright install chromium
    npx playwright test                    # headless, every project in playwright.config.ts (Chromium; WebKit is separate)
    npx playwright test --headed           # watch it
    npx playwright test --project=default  # skip the auth/setup specs
    npx playwright test --project=auth     # just login.spec.ts and its siblings

### Touch targets (ut-docs#5989)

`tests/touch-target-floor-5989.spec.ts` walks every till GET page
(`TILL_GET_ROUTES` in `tests/helpers.ts`, plus `/self-order`) at phone
440x956 and till 1024x600 and fails on any visible interactive element under
44x44 CSS px (both dimensions; it fails below 43.5, as in
`settings-checkbox-touch-row-5738`).

- Scanned: links, buttons, summaries, form controls, ARIA widgets and elements with a click handler or `hx-*`
  click trigger. A checkbox/radio/switch is measured through its label. Inline links inside prose are exempt (WCAG 2.5.8).
  Not scanned: hidden/`aria-hidden`/closed-dialog content, dialogs and overlays opened later, auth-session chips.
- Reviewed exception: `data-touch-ok="<reason>"` on the element or an ancestor (an empty reason does not count).
- `scripts/ci/touch-target-baseline.txt` holds the misses that predate the spec. It is shrink-only: a fixed target
  must be deleted from it (the spec fails on a stale line); new UI never goes in it.
- Regenerate locally, never under `CI`:
  `TOUCH_BASELINE_WRITE=1 npx playwright test touch-target-floor-5989 --project=default --workers=1`.
- Keep "phone" out of the file name: `/phone/` specs also run in the WebKit lane.

### WebKit phone lane (ut-docs#3734)

The iOS app (WKWebView) and the Pi shell (WebKitGTK) render in WebKit, so the
specs whose purpose is phone width also run under Playwright WebKit, from a
separate config (`playwright.webkit.config.ts`) so the Chromium run and dev
machines never need WebKit and no static tills are booted for it.

- Covers every spec with `phone` in its file name, minus the `*_ONLY_SPECS`
  sets (the auth-project `phone-drawer-*` specs are not in the lane).
- Locally: `npx playwright install webkit && npx playwright test -c playwright.webkit.config.ts`
  (or `npm run test:webkit`); `--list` needs no browser.
- CI: the `webkit-phone` job in `.github/workflows/e2e.yml`, parallel to the
  Chromium job; on a PR it runs only if the diff touches `web/**`, `e2e/**` or `e2e.yml`,
  always on push to main.
- A spec that cannot run in WebKit is skipped per test with
  `test.skip(browserName === 'webkit', '<reason> ut-docs#N')`, never blanket.

Rules learned the hard way:
- **One till per worker, never one till shared by two workers** — a
  till's basket/settings state is SERVER-side, shared by every spec that
  drives it, so two workers on one server race each other (which is why
  this suite ran at `workers: 1` until ut-docs#2345). `workers` is now
  `4` on CI / `2` locally, and it is safe only because each
  `default`-project worker has its own server. The other projects
  still share ONE static server each — found live on the first 4-worker
  run: `auth` has 5 spec files, and without a cap Playwright spread them
  across several workers against the same shared till, so a nav-rail spec
  could complete the first-boot wizard while `login.spec.ts` (elsewhere,
  file-sort order matters — see its own header comment) was still
  expecting a never-set-up install. Each static-server project therefore
  carries its own `workers: 1` (`STATIC_SERVER_WORKERS` in
  `playwright.config.ts`), which keeps its files sequential in one worker
  exactly as the whole suite used to be — this is NOT "too few files to
  ever be split," it's the cap actively preventing the split. If you add
  a project, give it either its own `e2eWorkerServer: true` (parallel,
  per-worker server) or keep it capped at `workers: 1` like the other
  four — never a shared static server with no cap.
- Locally, a till already listening on a worker's port (9091, 9092, …)
  is REUSED, same as `reuseExistingServer` for the static servers — handy
  for a single-spec loop, but kill it if a spec starts failing on state
  it didn't create. On CI a busy port is an error instead.
- A spec that adds basket items must COMPLETE its sale (or explicitly
  remove the line, like `catalog-image-to-till.spec.ts` does); one that
  flips a server setting (OSK) must restore it.
- **Import `test`/`expect` from `./fixtures`, not `'@playwright/test'`
  directly** (ut-docs#1315; `scripts/ci/guard-e2e-fixtures-import.sh`
  enforces this). `fixtures.ts` wraps `test` with an auto fixture that
  resets the shared till's basket once per spec FILE, before that file's
  first test — the backstop for the rule above when a spec forgets it
  (ut-docs#1310: `settings-osk.spec.ts` cancelling its hold-sale dialog
  left a basket item that broke `split-tender-i18n-925.spec.ts`'s fa/RTL
  test, on a completely unrelated later run, purely from alphabetical
  file ordering). It only resets *between* files — a file's own tests
  still see each other's basket state exactly as before, e.g.
  `tender-panel-reachable.spec.ts` holding several sales in a row within
  one test. `login.spec.ts` is the one exception: it drives the separate
  `auth` project against a genuinely fresh, never-set-up till, where a
  basket reset is meaningless and the guard exempts it explicitly.
  **Ordering caveat:** the reset fires before a file's first *test body*
  but *after* a `test.beforeAll` in that same file, if it has one — don't
  seed basket state meant to survive the whole file in `beforeAll`, it
  will be silently wiped.
- `watchConsole(page)` fails a spec on any JS/console error — keep it in
  every spec; it's the layer Go tests can't see.
- Within `login.spec.ts`, the whole flow is ONE `test.describe.serial`
  block sharing a single `page` (via `beforeAll`/`afterAll`), not one
  `page` per `test()` — Playwright gives every `test()` a fresh, cookie-
  less browser context by default, which would make a later step look
  logged-out again even though the server-side session is still valid.
- `login.spec.ts`'s first test expects a genuinely fresh, never-set-up
  till (`/` → `/setup`). Locally, `reuseExistingServer: !CI` means if a
  `run-till-auth.sh` from an earlier session is still listening on 8092
  (already past setup), the test fails against that stale server instead
  of a fresh one — kill it first if this test starts failing for no
  obvious reason (`pkill -f run-till-auth`).

## Temp data dirs are removed on every exit (ut-docs#7177)

Each `run-till*.sh` launcher boots its till from a `mktemp -d` data dir
(~100 MB: DB, plugins, TLS and a copy of the binary) removed by an `EXIT`
trap. Serve through `ut_e2e_serve "$BIN"` from `run-till-lib.sh` — never
`exec "$BIN"`, which drops the trap — and give every `webServer` entry
`gracefulShutdown: TILL_SHUTDOWN` (`till-webserver.ts`), because Playwright's
default stop is SIGKILL. `scripts/ci/guard-e2e-till-cleanup.sh` enforces both.
