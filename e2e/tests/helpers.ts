import { APIRequestContext, Locator, Page, expect, test } from '@playwright/test';

// Every till GET page the sweeps walk. Shared by phone-layout-sweep-3297 and
// touch-target-floor-5989; add every new GET page here.
export const TILL_GET_ROUTES = ['/', '/admin', '/audit', '/backoffice', '/bluetooth-devices', '/catalog', '/catalog/option-sets',
  '/catalog/tax-codes', '/categories', '/country-settings', '/designer', '/fiscal-device', '/fiscal-register',
  '/help', '/import', '/inventory', '/items', '/journal', '/kitchen-stations', '/locations', '/menu',
  '/modifiers', '/my-reports', '/open-orders', '/orders', '/plugins', '/plugins/store', '/promotions',
  '/receipt-designer', '/registers', '/report-issue', '/reports', '/settings', '/settings/menu', '/shifts',
  '/settings#settings-tills-add', '/settings#settings-tills-others', '/settings#settings-tills-readers',
  '/settings#settings-tills-shop', '/settings#settings-tills-this', '/tables', '/translations', '/users', '/users/permissions'];

// Turn motion on and wait until the PRODUCT agrees. WebKit applies emulated
// media asynchronously: until matchMedia flips, UT.motionOff() is still true,
// base.html cancels the boosted transition / zoomPane skips the animation and
// the test records nothing (ut-docs#7680, ut-docs#8138). Waiting on a fresh
// matchMedia() alone is not enough: the MediaQueryList ut-motion.js cached at
// load can lag it in WebKit, so wait on UT.motionOff() itself. At effects
// level light motionOff() stays true by design (the Light tests still run
// there), so at light only the media query is waited on.
export async function motionOn(page: Page) {
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.waitForFunction(() => {
    const UT = (window as unknown as { UT: { fxLevel: string; motionOff: () => boolean } }).UT;
    return !window.matchMedia('(prefers-reduced-motion: reduce)').matches && (UT.fxLevel === 'light' || !UT.motionOff());
  });
}

// ---------------------------------------------------------------------------
// Form-layout geometry (ut-docs#300). Shared because the two surfaces that had
// the inline-label defect live in different e2e projects: the payout dialog is
// on the default (auth-off) till, and the change-PIN page needs a real
// authenticated operator, which only the auth project's login flow ever has.
// ---------------------------------------------------------------------------

export type FieldGeometry = {
  name: string;
  /** The wrapping <label>'s own class list, so a caller can select the rows it
   *  means (e.g. `.set-row`) rather than guessing from the control's name. */
  labelClass: string;
  text: { top: number; bottom: number; left: number; right: number; width: number };
  control: { top: number; bottom: number; left: number; right: number; width: number; height: number };
  label: { left: number; right: number; width: number };
  hit: boolean;
};

// Measures, for every <label> under `selector` that wraps a control: the rect
// of the label's OWN text (a Range over its text nodes, so the wrapped
// control's box is excluded), the control's rect, and whether the control is
// the real hit-test target at its own centre.
export async function fieldGeometry(page: Page, selector: string): Promise<FieldGeometry[]> {
  return page.evaluate((sel) => {
    const root = document.querySelector(sel);
    if (!root) throw new Error(`no element matched ${sel}`);
    return Array.from(root.querySelectorAll('label'))
      .map((l) => {
        const control = l.querySelector('input, select, textarea') as HTMLElement | null;
        if (!control) return null;
        const textNodes = Array.from(l.childNodes).filter(
          (n) => n.nodeType === Node.TEXT_NODE && (n.textContent || '').trim() !== '',
        );
        if (textNodes.length === 0) return null;
        const range = document.createRange();
        range.setStart(textNodes[0], 0);
        const last = textNodes[textNodes.length - 1];
        range.setEnd(last, (last.textContent || '').length);
        const t = range.getBoundingClientRect();
        const c = control.getBoundingClientRect();
        const lr = l.getBoundingClientRect();
        const at = document.elementFromPoint(c.left + c.width / 2, c.top + c.height / 2);
        return {
          name: control.getAttribute('id') || control.getAttribute('name') || control.tagName,
          labelClass: l.className,
          text: { top: t.top, bottom: t.bottom, left: t.left, right: t.right, width: t.width },
          control: { top: c.top, bottom: c.bottom, left: c.left, right: c.right, width: c.width, height: c.height },
          label: { left: lr.left, right: lr.right, width: lr.width },
          hit: !!at && (at === control || control.contains(at)),
        };
      })
      .filter((f): f is FieldGeometry => f !== null);
  }, selector);
}

// The three properties that together mean "this reads as a labelled field",
// asserted per field rather than on the form as a whole.
export function expectStacked(fields: FieldGeometry[], where: string) {
  // Without this, the whole helper is two loops over an empty array and
  // asserts NOTHING. fieldGeometry() drops any label with no direct text node
  // or no wrapped control, so a refactor to `<label for=x>…</label><input id=x>`
  // would silently empty it — the same silent-false-pass shape ut-docs#301 is
  // about, which is the one failure mode this spec must not have itself.
  expect(fields.length, `${where}: no wrapped-control fields found to check`).toBeGreaterThan(0);
  for (const f of fields) {
    expect(
      f.control.top,
      `${where}: "${f.name}" must start BELOW its own label text, not beside it`,
    ).toBeGreaterThanOrEqual(f.text.bottom - 1);
    expect(
      f.control.width,
      `${where}: "${f.name}" must span its field's full width`,
    ).toBeGreaterThanOrEqual(f.label.width - 2);
    expect(f.hit, `${where}: "${f.name}" must be a real hit-test target`).toBe(true);
    // Height explicitly: every relationship above is satisfiable by a control
    // collapsed to nothing, which is the tender-panel-reachable failure mode.
    expect(
      f.control.height,
      `${where}: "${f.name}" must be a real, tappable height, not collapsed`,
    ).toBeGreaterThan(20);
  }
  for (let i = 1; i < fields.length; i++) {
    expect(
      fields[i].control.top,
      `${where}: "${fields[i].name}" must not share a line with "${fields[i - 1].name}"`,
    ).toBeGreaterThanOrEqual(fields[i - 1].control.bottom);
  }
}

// Fail any spec that triggers a JS error — the class of bug our server-side
// tests can never see (the PIN-in-header regression, dead buttons, …).
//
// Exempts the generic "Failed to load resource: …404…" network message: every
// catalog row renders an unconditional `<img src=".../thumb.png">` with
// `onerror="this.style.visibility='hidden'"` (web/ui/partials/catalog_table.html)
// for items that never had a photo uploaded — a real, pre-existing, already
// gracefully-handled miss, not a JS bug (see universaltill/ut-docs#319, filed
// when this went from latent to visible: the seeded demo items all ship real
// thumb.png files, but any item created afterwards — by hand or by import —
// won't, and the shared e2e till server carries that state across every spec
// in the run, not just the one that created it). Chromium's console API
// doesn't expose which resource 404'd, so this can't be scoped tighter than
// the message text itself; it still fails on every other console error,
// including real image-decode failures, which log a distinct message.
//
// `extraExempt` (ut-docs#916): an additional per-test exemption, for a spec
// that deliberately drives a handler into a real non-2xx response (e.g. the
// print/test 502 a disabled printer always returns) — Chromium logs its own
// "Failed to load resource: …" console error for every non-2xx XHR/fetch
// regardless of how the page's own JS handles it, so a test proving the
// rendered error DOES surface in the DOM would otherwise fail on this
// unrelated, expected browser-level log line. Scoped to just that test, not
// a blanket exemption — every other console error still fails it.
export function watchConsole(page: Page, extraExempt?: RegExp): () => void {
  const errors: string[] = [];
  // An XHR (the status bar's 5 s polls) still in flight when the page
  // navigates is aborted by the browser; WebKit reports that as a failed
  // XHR and htmx logs its own afterRequest/sendError lines. That is the old
  // page being torn down, not a page bug, and which spec hits it depends
  // only on timing against the poll tick. Ignore exactly those three
  // messages for a short window after a document navigation starts.
  let lastNavAt = 0;
  let navRequests = 0;
  page.on('request', (r) => {
    if (r.isNavigationRequest() && r.frame() === page.mainFrame()) {
      navRequests++;
      lastNavAt = Date.now();
    }
  });
  // WebKit aborts the old page's XHRs as soon as page.goto starts, some ms
  // before the navigation request is reported, so the window starts at the
  // call. A goto that leaves no page (same document) or fails gives the
  // window back: a request that fails on a page that stays must still fail.
  const goto = page.goto.bind(page);
  page.goto = async (...args: Parameters<Page['goto']>) => {
    const [before, seen] = [lastNavAt, navRequests];
    lastNavAt = Date.now();
    try {
      const res = await goto(...args);
      if (navRequests === seen) lastNavAt = before;
      return res;
    } catch (e) {
      lastNavAt = before;
      throw e;
    }
  };
  const htmxAbort = /^(htmx:afterRequest|htmx:sendError)$/;
  // The browser's abort line is only ignored for a same-origin URL: a real
  // cross-origin CORS failure also says "access control checks" and must fail.
  const xhrAbort = /^XMLHttpRequest cannot load (\S+?):? ?(\/\/)?(\S*) due to access control checks\.$/;
  const isNavAbort = (text: string): boolean => {
    if (htmxAbort.test(text)) return true;
    const m = xhrAbort.exec(text);
    if (!m) return false;
    // WebKit has been seen to print "http: /127.0.0.1:9092/..." (slashes
    // mangled); normalise to scheme://host before comparing origins.
    const url = text.replace(/^XMLHttpRequest cannot load /, '').replace(/ due to access control checks\.$/, '').replace(/^(https?:) ?\/+/, '$1//');
    try {
      return new URL(url).origin === new URL(page.url()).origin;
    } catch {
      return false;
    }
  };
  page.on('pageerror', (e) => errors.push(String(e)));
  page.on('console', (m) => {
    if (m.type() !== 'error') return;
    if (Date.now() - lastNavAt < 3000 && isNavAbort(m.text())) return;
    if (/^Failed to load resource:.*404/.test(m.text())) return;
    if (extraExempt && extraExempt.test(m.text())) return;
    errors.push(m.text());
  });
  return () => expect(errors, 'page produced console errors').toEqual([]);
}

// ut-docs#320: wait until every element matching `selector` stops
// moving/resizing across consecutive animation frames, before measuring
// any of them. General-purpose — pass EVERY element whose geometry the
// caller is about to read, not just the ones that look like they move.
// sale-screen-213.spec.ts's own flaky-test investigation is the concrete
// case this exists for: `.basket-scroll` is `flex: 1` inside a flex
// column, and its resolved height lagged a fresh row swap by one frame
// while the rows inside it were already final — so watching only the
// rows (which never moved) missed the actual unsettled element. Include
// the container AND its children in the selector, not just the children.
//
// Polls real frames (not a blind sleep) so this waits only as long as the
// browser is actually still settling. Throws rather than silently
// returning when `selector` matches nothing (a typo'd/renamed selector
// must not degrade into "wait one frame and hope") or when nothing
// stabilizes within `maxFrames` (a genuine layout regression must fail
// loudly with a diagnosable message, not look identical to success).
export async function waitForStableLayout(page: Page, selector: string, maxFrames = 10) {
  await page.evaluate(
    ({ selector, maxFrames }) => {
      const frame = () => new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
      const snapshot = () => {
        const els = Array.from(document.querySelectorAll(selector));
        if (els.length === 0) throw new Error(`waitForStableLayout: selector "${selector}" matched no elements`);
        return els
          .map((el) => {
            const r = el.getBoundingClientRect();
            return `${r.top},${r.bottom},${r.left},${r.right}`;
          })
          .join('|');
      };
      return (async () => {
        let prev = snapshot();
        for (let i = 0; i < maxFrames; i++) {
          await frame();
          const next = snapshot();
          if (next === prev) return;
          prev = next;
        }
        throw new Error(
          `waitForStableLayout: "${selector}" did not stop moving/resizing within ${maxFrames} frames`,
        );
      })();
    },
    { selector, maxFrames },
  );
}

// The OSK mode is a SERVER-side setting shared by every spec on this server
// — callers must restore 'auto' in an afterEach even when the test body
// fails, or a failed run leaks e.g. osk=on into unrelated later specs.
export async function setOskMode(page: Page, mode: string) {
  // ut-docs#1375: an afterEach commonly calls this right after the test
  // body's last action (e.g. a shift-close/form submit) triggers its own
  // client-side navigation — that navigation can still be in flight, or
  // about to start, here. A single upfront `waitForLoadState('load')`
  // isn't enough on its own: when the prior navigation hasn't actually
  // begun yet at that check, it reports "already loaded" and this
  // helper's own goto below starts, only for the prior navigation to
  // then fire and abort it mid-flight (`net::ERR_ABORTED`) — confirmed
  // by hitting exactly that once even with the upfront wait in place.
  // So: wait for load first (handles the common case cheaply), then
  // retry the goto itself a couple of times on the two error shapes this
  // race actually produces ("interrupted by another navigation" and
  // "net::ERR_ABORTED"), which is robust regardless of *when* the
  // trailing navigation happens to fire.
  await page.waitForLoadState('load').catch(() => {});
  for (let attempt = 1; ; attempt++) {
    try {
      // ut-docs#1960: Settings is two-pane now — the OSK select lives in
      // the Display section, which the deep link selects on arrival.
      await page.goto('/settings#settings-display');
      break;
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      const isNavigationRace = /interrupted by another navigation|ERR_ABORTED/.test(message);
      if (!isNavigationRace || attempt >= 3) throw err;
      await page.waitForLoadState('load').catch(() => {});
    }
  }
  const osk = page.locator('form[hx-post="/api/settings/osk"] select');
  await osk.selectOption(mode);
  // The form's hx-on::after-request does `window.location.reload()` on
  // success (settings.html), so a fresh `load` always follows the 204 —
  // but it must be awaited from BEFORE the click, in the same Promise.all
  // as the response. Registering `waitForEvent('load')` only after the
  // response resolved left a gap the reload's `load` could land in first,
  // and then the wait never returned (ut-docs#2345: seen as a 30s hang in
  // osk-central-guard once 4 parallel workers loaded the event loop —
  // trace showed the POST answering in 18ms and the wait starting after).
  await Promise.all([
    page.waitForEvent('load'),
    page.waitForResponse((r) => r.url().includes('/api/settings/osk')),
    osk.locator('..').locator('button[type=submit]').click(),
  ]);
}

// ut-docs#2282: the dine-in/takeaway prompt-placement setting is a SERVER-
// side setting shared by every spec on this server, same as OSK mode above
// -- callers must restore 'top' (the default) in an afterEach even when the
// test body fails, or a failed run leaks e.g. before_item/at_pay into
// unrelated later specs (this file's own settings-display.png topic among
// them, whose screenshot stages nothing that would notice a stray modal,
// but a later sell-screen spec very much would). Same real-select-via-the-
// real-form shape as setOskMode, not a raw page.request.post: this drives
// the actual Settings UI once per call site so a regression in the form
// itself (wrong hx-post path, a select option renamed) fails an e2e spec
// instead of only the Go-side unit tests.
// ut-docs#2427: an htmx-boosted form's HX-Redirect often lands a page on a
// URL a moment before its own client-side settling (htmx:afterSwap
// rebinding, reapplyFilters, …) is actually done — a plain page.goto()
// issued right after can race that in-flight work and get rejected with
// `net::ERR_ABORTED` or "Navigation … is interrupted by another navigation
// to the same URL", intermittently, under load (e.g. e2e.yml's UI E2E run,
// which drives 4 parallel workers each with their own server — more
// runner-CPU contention than the PR-gating `e2e` job's single worker, so
// the settle window is wider and the race is easier to hit there).
// setOrderTypePromptMode already retried its own goto for exactly this
// class of race; this generalizes that pattern so any caller chaining a
// navigation onto another htmx-driven one gets the same resilience,
// instead of every spec re-inventing it (or, worse, going unprotected).
export async function gotoSettled(page: Page, url: string, attempts = 3): Promise<void> {
  await page.waitForLoadState('load').catch(() => {});
  for (let attempt = 1; ; attempt++) {
    try {
      await page.goto(url);
      return;
    } catch (err) {
      const message = err instanceof Error ? err.message : String(err);
      const isNavigationRace = /interrupted by another navigation|ERR_ABORTED/.test(message);
      if (!isNavigationRace || attempt >= attempts) throw err;
      await page.waitForLoadState('load').catch(() => {});
    }
  }
}

export async function setOrderTypePromptMode(page: Page, mode: 'top' | 'before_item' | 'at_pay' | 'off') {
  await gotoSettled(page, '/settings#settings-order-type-prompt');
  const select = page.locator('form[hx-post="/api/settings/order-type-prompt"] select');
  await select.selectOption(mode);
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/settings/order-type-prompt')),
    select.locator('..').locator('button[type=submit]').click(),
  ]);
}

// ut-docs#2499: the sell screen's browsing mode (Settings → Sell screen).
// Persisted till state, not per-test state — a spec that switches it must
// switch it back (worker-till.ts boots every worker till in strip_overflow,
// the shape every pre-#2499 sell-screen spec was written against, since the
// setting's real default — category_tabs — shows category tiles, not
// product tiles, on /). Plain API call rather than driving the <select>:
// UT_AUTH=off on the worker tills, so no elevation prompt; the settings
// page's own control is covered by sell-screen-browsing-mode-2499.spec.ts.
export type BrowsingMode = 'category_tabs' | 'all_filter_chips' | 'strip_overflow';
export async function setBrowsingMode(page: Page, mode: BrowsingMode) {
  const resp = await page.request.post('/api/settings/browsing-mode', { form: { mode } });
  expect(resp.ok(), `set browsing mode=${mode} (status ${resp.status()})`).toBe(true);
}

// ut-docs#4272: a till registers with the cloud only once its shop has a real
// name (a fresh till is still on migration 001's "My Store"), so a spec that
// needs a registered till names the shop first. Plain API call, same as
// setBrowsingMode: UT_AUTH=off, so no elevation prompt.
export async function nameShop(page: Page, name = 'E2E Test Shop') {
  const resp = await page.request.post('/api/settings/store-name', { form: { store_name: name } });
  expect(resp.ok(), `name the shop (status ${resp.status()})`).toBe(true);
}

// ADR-0200 (ut-docs#6559): there is no Register button; a named till registers
// itself in the background. Names the shop, opens Settings (rendering the
// Privacy card shows the notice and wakes the registration loop) and waits until the card
// says registered. ONLY the diagnostics till (run-till-diagnostics.sh) can do
// this: it sets UT_E2E_AUTO_REGISTER=1, a test-only seam the till honours on a
// source build whose marketplace endpoint is loopback (its fake cloud); every
// other e2e till keeps UT_NEVER_REGISTER=1 and never registers.
export async function ensureRegisteredAutomatically(page: Page) {
  // A till registers only once its setup is finished (ADR-0200 guard), so the
  // helper finishes the wizard through the same POST the Finish button sends.
  const setup = await page.request.post('/api/setup', {
    form: { store_name: 'E2E Test Shop', till_name: 'Till 1', country: 'GB', city: 'Leeds', pin: '482913', pin_confirm: '482913' },
    maxRedirects: 0,
  });
  expect([200, 204, 302, 303], `finish setup (status ${setup.status()})`).toContain(setup.status());
  await nameShop(page);
  const card = page.locator('#registration');
  await expect(async () => {
    await page.goto('/settings#settings-tills-shop');
    await page.reload();
    await expect(card).toContainText('This till is registered', { timeout: 1000 });
  }).toPass({ timeout: 30_000 });
}

// ut-docs#7173: removing a till (Revoke, Remove old entry) asks for the manager
// PIN, and the server checks it. The default project's till is auth-off and
// fresh, so it has no manager PIN until something sets one: a spec that
// removes a till calls this first. Same POST the wizard's Finish button sends;
// ADMIN_PIN is the value every other spec uses, so setting it again is
// harmless.
export async function ensureManagerPin(page: Page) {
  const setup = await page.request.post('/api/setup', {
    form: { store_name: 'E2E Test Shop', till_name: 'Till 1', country: 'GB', city: 'Leeds', pin: ADMIN_PIN, pin_confirm: ADMIN_PIN },
    maxRedirects: 0,
  });
  expect([200, 204, 302, 303, 409], `set the manager PIN (status ${setup.status()})`).toContain(setup.status());
}

// ut-docs#7173: Tills & devices is a set of sections in the Settings tree, not
// a page. Opens `section` (an id suffix of #settings-tills-<section>), with an
// optional query such as '?need=join' or '?lang=de' (leading '?', before the
// hash), and waits until the section's lazy fragment has landed, so a spec can
// count rows straight away. GET /ui/tills/section/* runs only once the card is
// shown (tills-tree.js sets data-loaded after the swap).
export type TillsSection = 'this' | 'shop' | 'others' | 'old' | 'add' | 'readers';
export async function gotoTillsSection(page: Page, section: TillsSection, query = ''): Promise<void> {
  await page.goto(`/settings${query}#settings-tills-${section}`);
  const card = page.locator(`#settings-tills-${section}`);
  await expect(card).toBeVisible();
  await expect(card.locator('[data-tills-body]').first()).toHaveAttribute('data-loaded', '1');
}

// Same PIN tests-docs/docs-shots.spec.ts sets during its own first-boot
// wizard completion, so a shared AUTH-project server (8092) already set up
// by one spec file in this run still logs in for another.
export const ADMIN_PIN = '482913';

// The AUTH project's server (playwright.config.ts) is a genuinely fresh
// install: some manager-gated pages (e.g. /tables — internal/pages/
// tables_page.go's requireManager has no UT_AUTH=off bypass, same gap
// tests-docs/docs-shots.spec.ts's own AUTH_TILL_TOPICS works around) 403 on
// the default (auth-off) till and can only be driven here. Completes the
// first-boot wizard if it appears (fresh server), or PIN-logs in (server
// reused across spec files in the same run, already set up) — mirrors
// login.spec.ts and docs-shots.spec.ts's own ensureOperator.
export async function ensureOperator(page: Page) {
  await page.goto('/');
  if (page.url().includes('/setup')) {
    const step = (n: number) => page.locator(`[data-step="${n}"]`);
    await step(1).locator('.setup-nav button', { hasText: 'Next' }).click(); // language
    // ut-docs#1095: country is a tile picker now, not a <select> — reveal
    // the full list if only the detected tile is showing, then tap GB.
    // isVisible() doesn't auto-wait — wait for the step's own heading
    // first, or this races Alpine's x-show and always reads false
    // (verified against a country-detecting till: reproduced 5/5, fixed by
    // this wait 9/9 — see login.spec.ts's own note on the same fix).
    await step(2).locator('h1').waitFor();
    const showAllBtn = step(2).locator('button', { hasText: 'Show all countries' });
    if (await showAllBtn.isVisible()) await showAllBtn.click();
    await step(2).locator('button.picker-tile[value="GB"]').click();
    await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
    await step(2).locator('.setup-nav button', { hasText: 'Next' }).click(); // country
    await page.locator('input[name=store_name]').fill('Demo Shop');
    await page.locator('input[name=till_name]').fill('Front till'); // required, no default (ut-docs#4146)
    // Step numbers from here on: data-step="3" is the Germany-only business-
    // identity step (ADR-0053/ut-docs#802) — this flow picks GB, so the
    // wizard jumps 2 -> 4. Since ut-docs#3709 the wizard has seven steps:
    // 4 shop name, 5 shop type, 6 admin PIN, 7 done (no sample-data
    // control, no restore step), and finishing lands on
    // /import?welcome=1.
    await step(4).locator('.setup-nav button', { hasText: 'Next' }).click(); // shop name
    await step(5).locator('.setup-nav button', { hasText: 'Skip for now' }).click(); // shop type: Next is disabled until a pick (ut-docs#6332), so skip
    await step(6).locator('input[name=pin]').fill(ADMIN_PIN);
    await step(6).locator('input[name=pin_confirm]').fill(ADMIN_PIN);
    await step(6).locator('.setup-nav button', { hasText: 'Next' }).click(); // PIN
    await step(9).locator('.setup-nav button', { hasText: 'Skip for now' }).click(); // ut-docs#7720: optional shop details
    await step(11).getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud
    await Promise.all([
      page.waitForURL((u) => !u.pathname.includes('/setup')),
      step(7).locator('button[type=submit]', { hasText: 'Start selling' }).click(),
    ]);
    // The wizard now lands on /import?welcome=1 (ut-docs#3709); callers
    // have always been handed the sale screen, so keep doing that.
    await page.goto('/');
  } else if (page.url().includes('/login')) {
    for (const d of ADMIN_PIN.split('')) {
      await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
    }
    await page.locator('button[type=submit].pin-key').click();
    await page.waitForURL((u) => !u.pathname.includes('/login'));
  }
  await markTourDone(page);
}

// ut-docs#3710: the sale screen starts a guided tour (web/public/tour.js) the
// first time each signed-in operator opens "/". Specs that aren't about the
// tour mark it done for the session's user right after logging in, so no
// balloon covers a control or takes focus from the scan field. Records only
// this session's user (POST /api/tour/done); a no-op 401 on the default
// (UT_AUTH=off) till, which never auto-starts the tour anyway. If the page
// already open is a sale screen that was going to run it, it is reloaded
// without — the tour may still be waiting for the page to settle.
// sale-screen-guided-tour-3710.spec.ts is the one spec that wants the tour.
export async function markTourDone(page: Page) {
  await page.request.post('/api/tour/done');
  let u: URL;
  try { u = new URL(page.url()); } catch { return; }
  if (u.pathname !== '/') return;
  if (await page.locator('#ut-tour-steps[data-start="1"]').count()) {
    u.searchParams.delete('tour');
    await page.goto(u.pathname + u.search);
  }
}

// /tables floor-plan test hygiene (ut-docs#826/#1025/#1170/#1173): every one
// of these specs assumes theirs is the ONLY active table on the plan (so
// `.table-node` / a `.users-list` row unambiguously means "the one this test
// just created"), regardless of run order or a reused server across spec
// files (playwright.config.ts's reuseExistingServer) — deactivating
// whatever an earlier test left behind makes that true. Was duplicated
// verbatim across four spec files before this extraction (ut-docs#1173
// review finding); consolidated here rather than fixed a fifth time.
// ut-docs#4458: every pass must deactivate one table. A refused Deactivate
// redirects to `/tables?err=<key>` and leaves its button in place, so the
// loop throws on the first pass that makes no progress (naming that key),
// or that lands anywhere but /tables, instead of spinning until the test
// timeout or returning with tables still active.
export async function deactivateAllTables(page: Page) {
  await ensureOperator(page); // fresh Playwright context per test -> log in each time
  await page.goto('/tables');
  // ut-docs#7496: the Deactivate control moved into the table's record
  // dialog (behind a confirm), so a row's active state is read off its
  // data-field-active and the deactivation is a plain non-htmx form POST made
  // from the page: same 303 navigation (and the same page.route interception
  // point) as the per-row form it replaces.
  const active = page.locator('tr.table-row[data-field-active="1"]');
  let before = await active.count();
  while (before > 0) {
    const id = await active.first().getAttribute('data-id');
    await clickThenReload(page, () =>
      page.evaluate((tableId) => {
        const f = document.createElement('form');
        f.method = 'post';
        f.action = '/api/tables/' + encodeURIComponent(tableId as string) + '/active';
        const i = document.createElement('input');
        i.type = 'hidden'; i.name = 'active'; i.value = '0';
        f.appendChild(i);
        document.body.appendChild(f);
        f.submit();
      }, id),
    );
    const url = new URL(page.url());
    if (url.pathname !== '/tables') {
      throw new Error(`deactivateAllTables: Deactivate landed on ${url.pathname}, not /tables`);
    }
    const after = await active.count();
    if (after >= before) {
      const err = url.searchParams.get('err') ?? '(no ?err= in the URL)';
      throw new Error(`deactivateAllTables: Deactivate made no progress (${after} still active): ${err}`);
    }
    before = after;
  }
}

// ut-docs#2128: held sales are persistent DB state (hold_api.go), not
// per-test/per-context like the live sale `/api/pos/reset` clears -- a spec
// that asserts an exact held-sales count needs a clean slate first, and
// there is no bulk-clear endpoint. clearAllHeldSales below cancels whatever
// is left, one at a time (ut-docs#3582).
// ut-docs#2702: the sale screen's held-sales strip is gone, so the ids come
// from the parked-orders popup's own fragment (GET /ui/parked-orders, one
// data-held-id per parked order) -- read over HTTP, no DOM timing involved.
export async function listHeldSaleIds(page: Page): Promise<string[]> {
  const res = await page.request.get('/ui/parked-orders');
  if (!res.ok()) throw new Error(`listHeldSaleIds: GET /ui/parked-orders = ${res.status()}`);
  const body = await res.text();
  return [...body.matchAll(/data-held-id="([^"]+)"/g)].map((m) => m[1]);
}

export async function clearAllHeldSales(page: Page) {
  // ut-docs#3582: delegates to drainParkedOrders, which cancels each order
  // through POST /api/pos/held/cancel. The old resume-then-reset loop
  // stopped draining anything once New Sale started re-parking a resumed
  // order instead of discarding it.
  await drainParkedOrders(page.request);
}

// ut-docs#7496: the single create path is the record dialog (#table-dialog),
// opened by the list header's + (#tables-new); its Save answers HX-Redirect,
// a real navigation back to /tables. Expects /tables to be loaded.
export async function createTable(page: Page, label: string) {
  await page.locator('#tables-new').click();
  await expect(page.locator('#table-dialog')).toHaveAttribute('open', '');
  await page.locator('#table-form input[name="label"]').fill(label);
  await clickThenReload(page, () => page.locator('#table-dialog .record-dialog-save').click());
}

// ut-docs#1901: the catalog add/edit-item form moved from an always-visible
// 360px sticky side panel into a <dialog> (#item-form-modal) that starts
// closed — every existing catalog spec that filled #item-name straight
// after page.goto('/catalog') (the pre-#1901 shape, when the panel was
// always on screen) now hangs forever waiting for a hidden input to become
// visible. Editing an EXISTING item still opens the dialog on its own (the
// row-click handler calls openModal()/.show()) — this helper is only for
// the NEW-item path, which now needs an explicit trigger click first. Kept
// here rather than duplicated inline across every catalog spec, same
// reasoning as ensureOperator/createTable above.
export async function openNewItemForm(page: Page) {
  await page.locator('#item-form-add-btn').click();
  await expect(page.locator('#item-form-modal')).toBeVisible();
}

// ut-docs#1929: ut-docs#1901's own save-success handler auto-closes
// #item-form-modal ~1.5s after the success notice appears (so the dialog
// never strands the operator over the toast) — a call site that instead
// waits for that same notice and then clicks #item-form-close-btn is
// racing that timer. Playwright is normally far inside the 1.5s window, so
// this hasn't actually flaked, but under real CI load the timer could win
// first, closing the dialog before the click lands and leaving
// #item-form-close-btn `display:none` (.item-form-modal:not([open])) —
// timing out the click. Calling .close() directly is idempotent regardless
// of which side won the race (native <dialog>.close() on an already-closed
// dialog is a documented no-op), so this asserts the END state rather than
// racing a specific path to it. Not a replacement for exercising the real
// button — keep at least one call site (catalog-active-checkbox-1367.spec.ts)
// on the literal click, so #item-form-close-btn itself still gets covered.
export async function closeItemForm(page: Page) {
  await page.locator('#item-form-modal').evaluate((el: HTMLDialogElement) => el.close());
  await expect(page.locator('#item-form-modal')).toBeHidden();
}

// ut-docs#2137: drain every parked (held) order, so a test can assert on an
// empty held state.
//
// Held orders are DB rows, and `POST /api/pos/reset` only clears the
// in-memory basket engine -- so a plain reset does NOT remove them, and a
// parked order outlives the spec file that made it. Any test asserting
// "nothing is parked" is therefore making a claim about GLOBAL state: with
// `workers: 1` and servers shared across spec files, an earlier file that
// parked a sale without resuming it has already falsified it. That failure
// is CI-only and order-dependent -- it passes on its own locally, which
// reads as flakiness and is not.
//
// Since ut-docs#2141, fixtures.ts's own `resetPosOncePerFile` auto-fixture
// calls this once per file, so this is no longer something each spec file
// has to remember to call for itself just to avoid inheriting an earlier
// file's leak -- it's still exported/callable directly for a test (like
// parked-orders-popup-2137.spec.ts's own) that specifically wants a drained
// state mid-file, not just at the file's first test.
//
// ut-docs#3582: draining CANCELS each order through the product's own
// explicit Cancel order (POST /api/pos/held/cancel, view=page -- answered
// with an HX-Redirect, no fragment to parse). It used to resume each order
// and rely on New Sale (/api/pos/reset) discarding it, but New Sale now
// re-parks a resumed order with items, so that loop put every order straight
// back. Cancel is gated on void_comp_waste: the e2e operator session (or
// UT_AUTH=off) has it; a session that would get the PIN prompt instead is
// reported by name rather than looping to the round cap.
//
// Fails fast on a row cancel cannot clear: the same id coming back after a
// cancel means the till refused it, and the redirect target says why.
//
// Takes an APIRequestContext (e.g. `page.request`, or the top-level `request`
// fixture) rather than a Page -- every call this makes is a plain HTTP
// request with no need for a browser page, and e2e/tests/fixtures.ts's own
// resetPosOncePerFile auto-fixture (ut-docs#2141) only ever has `request`,
// not `page`, available to it.
export async function drainParkedOrders(request: APIRequestContext) {
  const cancelled = new Set<string>();
  const openedLegacy = new Set<string>();
  for (let round = 0; round < 50; round++) {
    // Clears the live basket; a resumed order still in it is re-parked by
    // this (ut-docs#3582) and so drained on a later round like any other.
    await request.post('/api/pos/reset').catch(() => {});
    // ut-docs#2703 (reopened): the popup has two tabs (On hold / Pay at the
    // counter) and renders one at a time, so both are read.
    const listing = await request.get('/ui/parked-orders?tab=hold');
    const counterListing = await request.get('/ui/parked-orders?tab=counter');
    // An independent review caught this: a non-2xx here (500 on a repo read
    // failure -- internal/pages/open_orders_page.go -- or an auth-project
    // caller with no session getting redirected to /login) parses no
    // `data-held-id` either, and would otherwise be silently read as
    // "nothing parked". Since ut-docs#2141 this runs on every spec file via
    // fixtures.ts's own auto-fixture, so a swallowed failure here would
    // reintroduce exactly the silent, order-dependent leak this function
    // exists to close -- fail loudly instead.
    if (!listing.ok() || !counterListing.ok()) {
      throw new Error(`drainParkedOrders: GET /ui/parked-orders returned ${listing.status()}/${counterListing.status()}, expected 2xx`);
    }
    const body = (await listing.text()) + (await counterListing.text());
    const id = body.match(/data-held-id="([^"]+)"/)?.[1];
    if (!id) {
      // A legacy pay-at-counter order (placed before such orders were held
      // sales) is not a held sale and has no Cancel: opening it converts it
      // into one and resumes it into the basket; the next round's reset
      // re-parks it as a held sale, which is then cancelled.
      const legacy = body.match(/data-counter-id="([^"]+)"/)?.[1];
      if (!legacy) return;
      if (openedLegacy.has(legacy)) {
        throw new Error(`drainParkedOrders: legacy counter order ${legacy} survived being opened`);
      }
      openedLegacy.add(legacy);
      await request.post('/open-orders/counter/open', { form: { id: legacy }, maxRedirects: 0 });
      continue;
    }
    if (cancelled.has(id)) {
      throw new Error(`drainParkedOrders: held order ${id} survived being cancelled, so it can never be drained`);
    }
    cancelled.add(id);
    // form-encoded: the handler reads r.ParseForm()/r.Form.Get (hold_api.go).
    const res = await request.post('/api/pos/held/cancel', { form: { id, view: 'page', tab: 'hold' } });
    if (res.headers()['x-ut-response'] === 'elevation-prompt') {
      throw new Error(
        `drainParkedOrders: cancelling held order ${id} asked for a manager PIN -- ` +
          `this session lacks void_comp_waste, so it cannot drain parked orders`,
      );
    }
    const redirect = res.headers()['hx-redirect'] ?? '';
    if (!res.ok() || !redirect.includes('msg=open_orders.cancel.done')) {
      throw new Error(`drainParkedOrders: cancel of held order ${id} answered ${res.status()} (HX-Redirect: ${redirect || 'none'})`);
    }
  }
  throw new Error('drainParkedOrders: more than 50 parked orders; refusing to loop further');
}

// app.js's wedge-scanner buffer resets on any keydown-to-keydown gap over
// this many ms (`if (now - last > 100) buf = ""`) — keep in sync.
const SCAN_GAP_MS = 100;

// Emulating a wedge scanner means EVERY keystroke, Enter included, has to
// land inside app.js's fast-typing window above. `keyboard.type({ delay: 5
// })` asks for that, but each key is its own CDP round trip, and on a
// loaded host (ut-docs#2345: parallel e2e workers) a single gap can exceed
// 100ms — at which point the app, correctly, treats the keystrokes as a
// human typing: the buffer resets, Enter carries no (or a partial) code,
// and the test fails on a harness artefact rather than on the product
// (seen live, ut-docs#423: qty submitted as `3` + the barcode; ut-docs#548:
// a scan silently dropped after a camera-overlay cycle). So the keydown
// gaps the page ACTUALLY saw are measured, and an attempt that never
// reached scanner speed is discarded and redone from a clean basket —
// bounded, and never asserting an outcome the input didn't earn. `setup`
// puts the page back in the exact pre-scan state (fresh `/`, focus where
// the scenario wants it) before each attempt.
export async function scanAtScannerSpeed(page: Page, barcode: string, setup: () => Promise<void>): Promise<void> {
  const ATTEMPTS = 3;
  for (let attempt = 1; ; attempt++) {
    await setup();
    await page.evaluate(() => {
      const w = window as unknown as { __kdGaps: number[]; __kdListener: () => void };
      let last = 0;
      w.__kdGaps = [];
      w.__kdListener = () => {
        const now = Date.now();
        if (last) w.__kdGaps.push(now - last);
        last = now;
      };
      window.addEventListener('keydown', w.__kdListener);
    });
    // Registered before Enter so it can't miss the response, but only
    // awaited once the attempt is known to have been scanner-speed: a
    // reset buffer means Enter hits the scan-row form's own `required`
    // code input's validation and no request is made at all.
    const scanResponse = page.waitForResponse((r) => r.url().includes('/api/pos/scan')).catch(() => null);
    await page.keyboard.type(`${barcode}\n`, { delay: 5 }); // "\n" presses Enter
    const maxGap = await page.evaluate(() => {
      const w = window as unknown as { __kdGaps: number[]; __kdListener: () => void };
      window.removeEventListener('keydown', w.__kdListener);
      return w.__kdGaps.reduce((m, g) => Math.max(m, g), 0);
    });
    if (maxGap <= SCAN_GAP_MS) {
      await scanResponse;
      return;
    }
    if (attempt >= ATTEMPTS) {
      throw new Error(
        `keystrokes never reached wedge-scanner speed in ${ATTEMPTS} attempts (slowest gap ${maxGap}ms > ${SCAN_GAP_MS}ms) — host too loaded to emulate a scanner`,
      );
    }
    await page.request.post('/api/pos/reset');
  }
}

// ut-docs#2541: every active item is a sell-screen tile by default, so any
// uncategorized item another spec left behind on the shared per-worker
// till now forms a synthetic "uncategorized" tab. Specs that assert an
// exact category-tab count call this first to take those strays off the
// sell screen. ut-docs#2698: REMOVED from the quick buttons, not hidden — a
// hidden tile now stays in the rendered grid (greyed in edit mode, its tab
// kept for that), which would still count here. The items stay in the
// catalog, so a later spec looking them up by name still finds them.
export async function hideUncategorizedStrays(page: Page): Promise<void> {
  await page.goto('/catalog');
  const ids = await page
    .locator('.catalog-row')
    .evaluateAll((rows) =>
      rows.filter((r) => !(r.getAttribute('data-category') || '').trim()).map((r) => r.getAttribute('data-id') || ''),
    );
  for (const id of ids.filter(Boolean)) {
    await page.request.post('/api/buttons/remove-from-grid', { form: { itemId: id } });
  }
}

// ut-docs#3059: at <= 480px the basket lines, totals and the tender panel
// (scan row, Pay, New Sale) live in a sheet the bottom bar opens. Phone
// specs written for the old stacked layout open it first; a no-op on wider
// viewports, where the bar is hidden.
export async function openPhoneSheet(page: Page) {
  const bar = page.locator('.basket-phonebar');
  if (await bar.isVisible()) {
    await bar.click();
    await expect(page.locator('body')).toHaveClass(/pos-sheet-open/);
  }
}

// ut-docs#3059: at <= 480px the nav links and chips live in the ☰ drawer.
export async function openPhoneDrawer(page: Page) {
  const toggle = page.locator('.nav-drawer-toggle');
  if (await toggle.isVisible()) {
    await toggle.click();
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    // Wait out the .2s slide-in, so a test measures a link where it rests.
    await expect.poll(() => page.locator('#nav-drawer').evaluate((el) => getComputedStyle(el).transform)).toBe('none');
  }
}

// ut-docs#3247: the state of the page-wide #pos-alert banner as it stood
// right after the request to `pathFragment` finished (htmx:afterRequest).
// Asserting on the live element is racy: app.js's self-heal hides the
// banner on the next unrelated 2xx (status poll), so a banner the card
// wrongly left up can vanish before the assertion polls. Call BEFORE
// page.goto; returns a getter for `{ hidden }` (null until the request ran).
export async function recordAlertAfterRequest(page: Page, pathFragment: string) {
  await page.addInitScript((frag) => {
    document.addEventListener('DOMContentLoaded', () => {
      document.body.addEventListener('htmx:afterRequest', (ev: any) => {
        const p = (ev.detail && ev.detail.pathInfo && (ev.detail.pathInfo.finalRequestPath || ev.detail.pathInfo.requestPath)) || '';
        if (p.indexOf(frag) === -1) return;
        // Read synchronously: inline-actions.js runs data-after-request in
        // the capture phase on document, so it has already finished here,
        // and no later 2xx can have self-healed the banner yet.
        const box = document.getElementById('pos-alert');
        (window as any).__alertAfter = { hidden: !box || box.hidden };
      });
    });
  }, pathFragment);
  return async (): Promise<boolean> => {
    await page.waitForFunction(() => (window as any).__alertAfter !== undefined);
    return page.evaluate(() => (window as any).__alertAfter.hidden);
  };
}

// Click something whose server reply is `HX-Redirect` back to the SAME URL the
// page is already at (every SUCCESSFUL record-dialog mutation), or a plain form
// POST whose 303 lands on that same URL (/tables, /promotions — ut-docs#4440),
// and wait for the fresh document. `page.waitForURL(<same url>)` resolves at once against
// the OLD document, so the next click can land in the new document before the
// deferred web/public/record-dialog.js has bound its click listener and is
// silently dropped (ut-docs#2345, ut-docs#4427). The `load` listener is
// registered BEFORE the click so the event cannot be missed. Only for clicks
// that really navigate: a refused (4xx) mutation or a dismissed confirm never
// fires `load`, so this would wait out the whole test timeout instead of
// failing fast — assert those directly.
export async function clickThenReload(page: Page, click: () => Promise<void>) {
  await Promise.all([page.waitForEvent('load'), click()]);
}

// ut-docs#4629: true when the run was given the German locale overlay
// (UT_E2E_I18N_OVERLAY_DIR, always set in CI; or a developer's own
// UT_TEST_I18N_OVERLAY_DIR). Keyed on the env, never on CI: the pipeline
// sandbox sets CI=1 without the overlay and must still pass.
export function germanOverlayExpected(): boolean {
  return !!(process.env.UT_E2E_I18N_OVERLAY_DIR || process.env.UT_TEST_I18N_OVERLAY_DIR);
}

// On a `?lang=de` page: record whether real German rendered (annotation
// `de-pack`, once per test) and, when the pack is configured, ASSERT it.
export async function expectGermanIfOverlayLoaded(page: Page): Promise<void> {
  const info = test.info();
  if (info.annotations.some((a) => a.type === 'de-overlay')) return;
  // Case-insensitive: innerText honours text-transform, and the sale page's
  // cart heading renders as WARENKORB, and the phone sale page shows only
  // 'Vor Ort / Zum Mitnehmen / Artikel zum Bezahlen hinzufügen'.
  const german = await page.evaluate(() => /Einstellungen|Zahlung|Warenkorb|Berichte|Katalog|Bezahlen|Vor Ort|Zum Mitnehmen/i.test(document.body.innerText));
  info.annotations.push({ type: 'de-overlay', description: german
    ? 'German overlay loaded: real German strings'
    : 'German overlay not loaded (UT_E2E_I18N_OVERLAY_DIR unset): ?lang=de rendered English' });
  if (germanOverlayExpected()) {
    expect(german, 'German overlay configured (UT_E2E_I18N_OVERLAY_DIR) but ?lang=de rendered English').toBe(true);
  }
}

// ut-docs#5309/#5334: the non-modal dialogs that sit above the OSK.
export type Dlg = { id: string; open: (page: Page) => Promise<void>; field: string };

export const DIALOGS: Dlg[] = [
  {
    id: 'hold-modal',
    field: '#hold-label-input',
    open: async (page) => {
      await page.request.post('/api/pos/reset');
      await page.goto('/');
      await page.waitForSelector('.pos-container');
      await page.getByRole('textbox').first().fill('5000000000012');
      await Promise.all([
        page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
        page.locator('.scan-row button[type=submit]').click(),
      ]);
      await expect(page.locator('#basket')).toContainText('Coca-Cola');
      await page.getByTestId('payment-open').click();
      await page.getByTestId('payment-overlay-hold').click();
      await expect(page.locator('#hold-modal')).toBeVisible();
    },
  },
  {
    id: 'pfand-modal',
    field: '#pfand-amount',
    open: async (page) => {
      await page.goto('/menu');
      await page.waitForSelector('.menu-grid');
      await page.locator('[data-testid="menu-pfand-open"]').click();
      await expect(page.locator('#pfand-modal')).toBeVisible();
    },
  },
  {
    // The auth-off till never raises a real elevation prompt (that needs the
    // auth project, see pin-dialog-above-osk-5304.spec.ts), so mount a copy of
    // the elevation_prompt.html dialog body (same classes/fields/actions) into
    // the base.html #elevation-modal placeholder and .show() it like app.js does.
    id: 'elevation-modal',
    field: '#elevation-modal input[name="override_pin"]',
    open: async (page) => {
      await page.goto('/');
      await page.waitForSelector('.pos-container');
      await page.evaluate(() => {
        const dlg = document.getElementById('elevation-modal') as HTMLDialogElement;
        dlg.className = 'modifier-modal elevation-dialog';
        dlg.innerHTML = '<form><h3>Manager PIN</h3><p class="muted">Enter a manager PIN to continue.</p>'
          + '<label>PIN <input type="password" name="override_pin" inputmode="numeric" maxlength="8"></label>'
          + '<div class="modifier-actions"><button type="button" class="btn secondary">Cancel</button>'
          + '<button type="submit" class="btn">Confirm</button></div></form>';
        dlg.show();
      });
      await expect(page.locator('#elevation-modal')).toHaveJSProperty('open', true);
    },
  },
];

export async function openOsk(page: Page, d: Dlg) {
  await page.locator(d.field).tap();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  await expect(page.locator('body')).toHaveClass(/osk-padded/);
}


// ut-docs#5334: the field's rect must not intersect the sticky .modifier-actions
// row, must sit inside the dialog and above the OSK (when open).
export type Clearance = { ok: boolean; why?: string; f?: number[]; a?: number[]; dlg?: number[]; oskTop?: number };
export function rectsClear(id: string, fieldSel: string | null, el?: Element): Clearance {
  const dlg = document.getElementById(id)!;
  const f = (el ?? dlg.querySelector(fieldSel!)!).getBoundingClientRect();
  const a = dlg.querySelector('.modifier-actions')!.getBoundingClientRect();
  const d = dlg.getBoundingClientRect();
  const osk = document.getElementById('osk');
  const oskTop = osk && osk.getBoundingClientRect().height > 0 ? osk.getBoundingClientRect().top : Infinity;
  const why: string[] = [];
  if (!(a.top >= f.bottom || a.bottom <= f.top)) why.push('field intersects action row');
  if (!(f.top >= d.top)) why.push('field above dialog top');
  if (!(f.bottom <= oskTop)) why.push('field under OSK');
  return { ok: why.length === 0, why: why.join('; ') || undefined, f: [f.top, f.bottom], a: [a.top, a.bottom], dlg: [d.top, d.bottom], oskTop } as Clearance;
}
export async function actionsClearance(page: Page, id: string, fieldSel: string) {
  const r = await page.evaluate(({ id, fieldSel, fn }) => (new Function('return ' + fn)())(id, fieldSel), { id, fieldSel, fn: rectsClear.toString() });
  return r.ok ? { ok: true } : r;
}

// ---------------------------------------------------------------------------
// ut-docs#5524: hx-confirm opens the till's own in-page dialog
// (web/public/till-confirm.js, #ut-confirm), not the browser's window.confirm.
// ---------------------------------------------------------------------------

// Records every native 'dialog' event (and dismisses it so nothing hangs).
// The returned function asserts none fired -- call it at the end of a test
// that must never see the browser's own confirm.
export function noNativeDialogs(page: Page): () => void {
  const seen: string[] = [];
  page.on('dialog', (d) => {
    seen.push(`${d.type()}: ${d.message()}`);
    void d.dismiss().catch(() => {});
  });
  return () => expect(seen, 'a native browser dialog opened').toEqual([]);
}

// Answers the open till confirm. 'confirm' waits for the Confirm button to be
// armed (it ignores taps for ~350 ms so a double-tap on the opener cannot
// land on it). Returns the question text so a caller can assert on it more.
export async function answerTillConfirm(
  page: Page,
  answer: 'confirm' | 'cancel' | 'escape',
  expectText?: string | RegExp,
): Promise<string> {
  const dlg = page.getByTestId('till-confirm');
  await expect(dlg).toBeVisible();
  const msg = (await dlg.locator('#ut-confirm-msg').textContent()) || '';
  if (expectText !== undefined) {
    if (typeof expectText === 'string') expect(msg).toContain(expectText);
    else expect(msg).toMatch(expectText);
  }
  if (answer === 'confirm') {
    await expect(dlg).toHaveAttribute('data-armed', '');
    await page.getByTestId('till-confirm-ok').click();
  } else if (answer === 'cancel') {
    await page.getByTestId('till-confirm-cancel').click();
  } else {
    await page.keyboard.press('Escape');
  }
  await expect(dlg).toBeHidden();
  return msg;
}

// ut-docs#7096: a cashier's New sale on a priced basket needs a manager PIN,
// and the PIN only counts with the prompt's single-use approval. Ask first,
// then replay the prompt's hidden fields with the PIN.
export async function resetBasketWithPIN(request: APIRequestContext, pin: string) {
  const headers = { 'HX-Request': 'true' };
  const first = await request.post('/api/pos/reset', { headers });
  if (!first.ok()) throw new Error(`resetBasketWithPIN: New sale answered ${first.status()}`);
  if (first.headers()['x-ut-response'] !== 'elevation-prompt') return; // nothing priced, or allowed
  const html = await first.text();
  const unescape = (v: string) =>
    v.replace(/&#34;|&quot;/g, '"').replace(/&#39;|&#x27;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
  const form: Record<string, string> = {};
  for (const m of html.matchAll(/<input[^>]*type="hidden"[^>]*>/g)) {
    const name = m[0].match(/name="([^"]+)"/)?.[1];
    const value = m[0].match(/value="([^"]*)"/)?.[1] ?? '';
    if (name) form[name] = unescape(value);
  }
  form.override_pin = pin;
  const res = await request.post('/api/pos/reset', { headers, form });
  if (!res.ok()) throw new Error(`resetBasketWithPIN: approved New sale answered ${res.status()}`);
  if (res.headers()['x-ut-response'] === 'elevation-prompt') {
    throw new Error('resetBasketWithPIN: approved New sale re-prompted');
  }
}

/**
 * Answer the inline manager-PIN panel of a removal (ut-docs#7173): the panel
 * opens right under the clicked button, never as a dialog. Types the PIN and
 * presses the panel's own confirm button.
 */
export async function answerPinPanel(scope: Locator | Page, pin: string = ADMIN_PIN): Promise<void> {
  const panel = scope.locator('[data-pin-panel]:visible').first();
  await expect(panel).toBeVisible();
  await panel.locator('input[name="override_pin"]').fill(pin);
  await panel.locator('[data-pin-confirm]').click();
}

// ut-docs#7495: the Users screen no longer renders per-row PIN forms (they
// moved into the record dialog), so a spec that needs a user's id reads the
// server-rendered data-id off the user's row. Expects /users to be loaded.
export async function userIdByUsername(page: Page, username: string): Promise<string> {
  const row = page.locator('#users-table tr.user-row', { hasText: username });
  await expect(row, `row for ${username} on /users`).toHaveCount(1);
  const id = await row.getAttribute('data-id');
  if (!id) throw new Error(`userIdByUsername: no data-id on the row for ${username}`);
  return id;
}

// ut-docs#7309: the payout worker select (`select[name="cashier_id"]`) lists
// only active non-built-in users and payout-only payees, so a fresh e2e till
// (system + kiosk only) has nothing to pick. Create a payee through the API the
// page itself uses (POST /api/reports/tips-payees; a repeated label returns the
// same row) and return its id for `selectOption(id)`. Playwright's request
// sends no Origin header, which sameOriginRequest accepts; page.request shares
// the page's session cookies.
export async function ensureTipsPayee(page: Page, label: string): Promise<string> {
  const res = await page.request.post('/api/reports/tips-payees', { form: { label } });
  expect(res.status(), `POST /api/reports/tips-payees for ${label}`).toBe(200);
  const body = await res.json();
  const id = body?.data?.id;
  if (!id) throw new Error(`ensureTipsPayee: no id in response for ${label}`);
  return String(id);
}
