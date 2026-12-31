import { test, expect, Page } from '@playwright/test';
import * as fs from 'fs';
import * as path from 'path';

// The manual's screenshot harness (`make docs-shots`, ut-docs#327): for every
// help topic that declares a routes: front-matter field, capture its FIRST
// route at the reference kiosk viewport (1024×600, set in
// playwright.docs.config.ts) in every shipped locale, into
// web/help/img/<locale>/<id>.png — the repo checkout, at build time; these
// are committed assets, embedded into the binary by web/embed.go's
// `//go:embed help`. Route-less topics are skipped on purpose (follow-up
// card). Screens are captured against the same throwaway till servers as the
// e2e suite: fresh DB, demo catalog seeded deterministically by
// e2e/run-till.sh (go run ./e2e/seed_demo) — the migrations stopped seeding
// it in ut-docs#539. The AUTH till (8092) gets no sample data: the wizard
// below never loads any (ut-docs#3709).
const { repoRoot, LOCALES, routedTopics, extraShotsByTopic, PINNED_FONTS, probePlatformFonts, fontPinProblem } = require('./lib');

const imgRoot = path.join(repoRoot, 'web', 'help', 'img');

// The users topic's first route (/users) requires a real manager session —
// with UT_AUTH=off there is no operator in the request context, so the
// auth-off till 403s it. It is the one topic captured against the AUTH
// server (8092) after the same wizard/PIN flow login.spec.ts drives; every
// other topic uses the default auth-off till (8091, the config's baseURL).
const AUTH_BASE = 'http://127.0.0.1:8092';
const ADMIN_PIN = '482913'; // same PIN login.spec.ts sets, so a reused local auth server still logs in

// Extra query params pinned per topic so no screenshot depends on when it was
// taken. The docs till carries three sales and two invoices at FIXED
// December-2025 dates (ut-docs#359, e2e/seed_docs_sales), and both screens
// default to a window anchored on the wall clock (/reports: the last 14 days;
// /invoices: the current calendar month — neither reads internal/clock), so
// each topic addresses the seeded month explicitly instead. Keep these in
// step with the dates in seed_docs_sales/main.go.
// ut-docs#6157: the vouchers topic pictures a voucher's DETAIL page (with the
// "no receipt printer" hint above Print slip), not the empty list. Keep
// DOCS_VOUCHER_ID equal to docsVoucherID in e2e/seed_docs_sales/main.go.
const DOCS_VOUCHER_ID = 'DOCS-GV-0001';
const routeOverride: Record<string, string> = { vouchers: '/vouchers/' + DOCS_VOUCHER_ID };
// Selector that must be visible before the shot, so a regression (404, hint
// gone because a printer is configured) fails the capture, not the picture.
// ut-docs#6566: the card-readers topic pictures the manager page WITH its seeded
// readers (e2e/seed_card_readers), never the empty state.
const mustShow: Record<string, string> = {
  vouchers: '[data-testid="voucher-slip-browser-hint"]',
  'card-readers': '#card-reader-list-settings [data-testid="card-reader-row"]:first-child',
};

const pinnedQuery: Record<string, string> = {
  reports: 'period=month&anchor=2025-12-15',
  invoices: 'from=2025-12-01&to=2025-12-31',
};

// DIALOG-OPEN SHOTS (ut-docs#5581). The manual keeps ONE header image per topic
// (internal/manual/manual.go injects web/help/img/<locale>/<id>.png after the
// topic's <h1>; further inline shots are `extraShots` below), so a topic either shows its resting page (the default) or,
// if it has a row in `dialogShots`, the same page with a record dialog OPEN on
// a seeded row. Record dialogs are non-modal (.show(), the no-showModal rule),
// so nothing blocks the status bar. At the 1024x600 reference viewport the
// dialog fills the screen and covers the page (and its status bar), so the
// image shows the dialog INSTEAD of the list; adopting a topic is a choice to
// show the dialog in place of the resting page. To adopt it for another topic: seed a row idempotently and WITHOUT
// dates (every locale re-runs the seed on the shared till; fixed dates trip
// guard-fixed-dates), add a row below naming the clickable cell (`open`), the
// `<dialog>` (`dialog`), a selector visible only once the prefill is done
// (`ready`) and optionally a field proving the right record loaded
// (`prefilled`), then run `make docs-shots`. Missing row/dialog fails the
// test: a dialog shot must never silently ship as a resting one. Topics not
// listed here follow the unchanged code path in capture().
type DialogShot = {
  seed?: (page: Page) => Promise<void>; // runs in capture() before goto, on the topic's own till/session
  open: string; // selector clicked once the page settles (a data-record-open row's cell)
  dialog: string; // the <dialog> that must end up [open] and visible
  ready: string; // selector visible only once the prefill for THIS record is done
  prefilled?: { selector: string; value: string }; // a field whose value proves the right row loaded
};

const DOCS_PROMO_CODE = 'WEEKEND10';

// Creates the sample promotion and deactivates it, through the till's own API
// (the logged-in page.request carries the manager session). Idempotent: the
// auth till is shared by the four locale runs, so a repeat create is refused
// as a duplicate. Without an HX-Request header every refusal is a 303 to
// /promotions?err=<key> (never a 400), so the Location header is what tells
// success from failure. No dates, no customer.
async function ensureInactivePromotion(page: Page) {
  const created = await page.request.post('/api/promotions', {
    maxRedirects: 0,
    form: {
      code: DOCS_PROMO_CODE,
      type: 'percent',
      value_percent: '10',
      description: 'Weekend 10% off hot drinks',
      starts_at: '',
      ends_at: '',
      customer_id: '',
    },
  });
  const createdTo = created.headers()['location'] ?? '';
  expect(created.status(), `creating the sample promotion: expected 303, got ${created.status()} (Location ${createdTo})`).toBe(303);
  expect(
    createdTo === '/promotions' || createdTo.includes('err=promotions.error.code_exists'),
    `creating the sample promotion failed: Location ${createdTo}`,
  ).toBe(true);
  const off = await page.request.post(`/api/promotions/${DOCS_PROMO_CODE}/active`, {
    maxRedirects: 0,
    form: { active: '0' },
  });
  const offTo = off.headers()['location'] ?? '';
  expect(off.status(), `deactivating the sample promotion: expected 303, got ${off.status()} (Location ${offTo})`).toBe(303);
  expect(offTo, `deactivating the sample promotion failed: Location ${offTo}`).toBe('/promotions');
}

const dialogShots: Record<string, DialogShot> = {
  promotions: {
    seed: ensureInactivePromotion,
    open: `#promotions-table tr.promotion-row[data-id="${DOCS_PROMO_CODE}"][data-field-active="0"] td:first-child`,
    dialog: '#promotion-dialog',
    ready: '#promotion-dialog form[data-record-when="active=0"] button[type="submit"]', // Activate
    prefilled: { selector: '#promotion-form input[name="code"]', value: DOCS_PROMO_CODE },
  },
};

// EXTRA SHOTS (ut-docs#2615): further screenshots a topic shows INLINE, beside
// the text they illustrate, next to its header image <id>.png. The English
// markdown is the declaration: `![alt](img/<id>-<part>.png)` in
// web/help/en/<id>.md declares the shot `<id>-<part>` (lib.js
// extraShotsByTopic, internal/manual and guard-docs-shots.sh all read it from
// there; every locale gets its own PNG, captured below).
//
// HOW TO ADD AN EXTRA SHOT:
//   1. reference `![alt](img/<id>-<part>.png)` in web/help/en/<id>.md (the
//      topic may be route-less: ut-docs#337; the recipe's route must then be
//      some routed topic's routes[0], or the shot could go stale unnoticed);
//   2. add a recipe here under the stem `<id>-<part>`: the `route` to visit,
//      an optional `setup` that puts the shared till into the shown state
//      through the till's own endpoints, a `teardown` that RESTORES it (it
//      always runs, in a finally - later shots share this till), and `ready`,
//      which asserts the frame really shows the intended state, so a shot can
//      never silently ship as the wrong picture;
//      Optional `interact` runs on the loaded page after the htmx settle and
//      before the screenshot, for client-only state (e.g. opening a kiosk dialog);
//      it must leave no focus ring, hover or running animation (ut-docs#338);
//   3. `make docs-shots`, commit the new PNGs and manifest.json.
// A declared stem with no recipe, or a recipe no markdown references, throws
// at load, before anything is captured or the manifest written. Extras run on
// the default auth-off till (8091), except the plugins topic's (plugins till, ut-docs#335) and
// the power topic's (power till, ut-docs#8701).
type ExtraShot = {
  route: string;
  setup?: (page: Page) => Promise<void>;
  teardown?: (page: Page) => Promise<void>;
  // Runs on the loaded page, after the htmx settle and before the screenshot, to
  // put client-only state in frame (e.g. open a kiosk dialog); must leave no
  // focus ring, hover or running animation.
  interact?: (page: Page) => Promise<void>;
  ready: (page: Page) => Promise<void>;
};

const POWER_BASE = 'http://127.0.0.1:8114';
const POWER_FAKE = 'http://127.0.0.1:8115';
const POWER_TILL_TOPICS = ['power'];

const DEFAULT_BROWSING_MODE = 'category_tabs';

// Sets sale.browsing_mode through the till's own endpoint (never the DB).
async function setBrowsingMode(page: Page, mode: string) {
  const res = await page.request.post('/api/settings/browsing-mode', { form: { mode } });
  expect(res.status(), `setting browsing mode ${mode} failed`).toBe(204);
}

// One settings card, shown on its own (ut-docs#337).
function settingsCardShot(cardId: string): ExtraShot {
  return {
    route: '/settings',
    interact: async (page) => {
      await page.evaluate((id) => { location.hash = id; }, cardId);
      await expect(page.locator(`#${cardId}`)).toBeVisible();
      await page.locator(`#${cardId}`).evaluate((el) => el.scrollIntoView({ block: 'start' }));
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    },
    ready: async (page) => {
      await expect(page.locator(`#${cardId}`)).toBeVisible();
    },
  };
}

// The sale screen with the shared two-line basket staged, in one browsing mode.
function browseShot(mode: string, ready: (page: Page) => Promise<void>): ExtraShot {
  return {
    route: '/',
    setup: async (page) => {
      await ensureBasketLines(page);
      await setBrowsingMode(page, mode);
    },
    teardown: (page) => setBrowsingMode(page, DEFAULT_BROWSING_MODE),
    ready,
  };
}

// The Power panel (ut-docs#8701), captured on the power till: signed in, with a
// fake release server that says whether v1.1.0 exists. `buttons` scrolls the
// panel to its update buttons.
function powerPanelShot(mode: 'current' | 'ok', state: string, buttons: boolean): ExtraShot {
  return {
    route: '/settings',
    setup: async (page) => {
      // Else the till may start to fetch the version by itself (state "getting").
      expect((await page.request.post('/api/settings/update-schedule')).ok()).toBe(true);
      expect((await page.request.post(`${POWER_FAKE}/_mode?m=${mode}`)).ok()).toBe(true);
      expect((await page.request.post('/api/update/check')).ok()).toBe(true);
    },
    interact: async (page) => {
      await page.getByTestId('nav-power').click();
      await expect(page.getByTestId('power-update-line')).toHaveAttribute('data-update-state', state);
      if (buttons) await page.getByTestId('power-update-line').evaluate((el) => el.scrollIntoView({ block: 'start' }));
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.mouse.move(0, 0);
    },
    ready: async (page) => {
      await expect(page.getByTestId('power-update-line')).toHaveAttribute('data-update-state', state);
    },
  };
}

// Category tiles: the category-tile grid IS the view; no strip, no chips.
async function assertTilesLayout(page: Page) {
  expect(await page.locator('#browsing-category-tiles .category-tile').count(), 'no category tiles').toBeGreaterThan(0);
  await expect(page.locator('#browsing-category-chips')).toHaveCount(0);
  await expect(page.locator('.tab-bar [data-cat-tab]')).toHaveCount(0);
}

// All items with filters: one item grid under a chip row whose All chip is on.
async function assertFiltersLayout(page: Page) {
  const all = page.locator('#browsing-category-chips .chip-all');
  await expect(all).toBeVisible();
  await expect(all).toHaveAttribute('aria-pressed', 'true');
  await expect(page.locator('#browsing-category-tiles')).toHaveCount(0);
  expect(await page.locator('#buttons-grid-all .tile-cell').count(), 'no item tiles in the All grid').toBeGreaterThan(0);
}

// Category strip: category tabs (no All tab), first one selected, quick-button
// tiles in its panel - never the "no quick buttons yet" note.
async function assertStripLayout(page: Page) {
  const tabs = page.locator('.tab-bar [data-cat-tab]');
  expect(await tabs.count(), 'the strip needs at least two category tabs').toBeGreaterThanOrEqual(2);
  await expect(tabs.first()).toHaveAttribute('aria-selected', 'true');
  await expect(page.locator('.chip-all')).toHaveCount(0);
  await expect(page.locator('#browsing-category-tiles')).toHaveCount(0);
  expect(await page.locator('.products-tab-panel:visible .tile-cell').count(), 'first tab shows no tiles').toBeGreaterThan(0);
  await expect(page.locator('[data-testid=category-empty-state]:visible')).toHaveCount(0);
}

// Walk-up GET /self-order Reset()s the shared KioskEngine and clears the
// kiosk language cookie (self_order_page.go). No ?table= -> never a session.
async function resetKiosk(page: Page) {
  const res = await page.request.get('/self-order');
  expect(res.status(), 'resetting the kiosk basket failed').toBe(200);
}

// POST /api/settings/kiosk-payment-mode: no PIN under UT_AUTH=off, so 204.
async function setKioskPaymentMode(page: Page, mode: 'kiosk' | 'counter') {
  const res = await page.request.post('/api/settings/kiosk-payment-mode', { form: { mode } });
  expect(res.status(), `setting kiosk payment mode ${mode} failed`).toBe(204);
}

// Two lines, one at qty 2: Coca-Cola x2, Pepsi x1 (variant-free demo items;
// a variant-bearing code is refused by /api/self-order/scan).
async function stageKioskBasket(page: Page) {
  await resetKiosk(page);
  for (const code of ['5000000000012', '5000000000012', '5000000000029']) {
    const res = await page.request.post('/api/self-order/scan', { form: { code } });
    expect(res.status(), `kiosk scan ${code} failed`).toBe(200);
  }
}

// A non-empty kiosk basket blocks Settings -> Data cleanup, so always empty it.
async function restoreKiosk(page: Page) {
  await resetKiosk(page);
  await setKioskPaymentMode(page, 'kiosk');
}

// Lazy tile photos arrive in an htmx fragment; wait until all are decoded.
async function kioskImagesLoaded(page: Page) {
  // A lazy one outside the picture (in the closed basket, below the fold) never loads.
  await page.waitForFunction(() => [...document.images].every((i) => {
    const r = i.getBoundingClientRect();
    return i.complete || (i.loading === 'lazy' && (!r.width || r.top >= innerHeight || r.bottom <= 0));
  }));
}

// Tap an opener on /self-order/shop and wait for #selforder-modal to be open,
// filled, settled and still (same guarantees as openDialog for record dialogs).
async function openKioskModal(page: Page, opener: string) {
  const btn = page.locator(opener);
  await expect(btn, `kiosk opener ${opener} missing`).toHaveCount(1);
  await btn.click();
  const dlg = page.locator('#selforder-modal');
  await expect(dlg).toHaveAttribute('open', '');
  await expect(dlg).toBeVisible();
  await page.waitForFunction(() => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'), null, { timeout: 10_000 }).catch(() => {});
  await page.waitForFunction(() =>
    [...(document.querySelector('#selforder-modal') as HTMLElement).getAnimations({ subtree: true })].every((a) => a.playState !== 'running'));
  await kioskImagesLoaded(page);
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur()); // showModal autofocus ring
  await page.mouse.move(0, 0); // park the pointer on the inert backdrop: no :hover in frame
}

const KIOSK_STAGE = async (page: Page) => { await setKioskPaymentMode(page, 'kiosk'); await stageKioskBasket(page); };

// Shop-type recipes (ADR-0190). Both go through the till's own endpoints.
async function applyShopType(page: Page, to: string) {
  const res = await page.request.post('/api/settings/shop-type', { form: { to } });
  expect(res.status(), `applying shop type ${to} failed`).toBeLessThan(300);
}
// Restores "no shop type": undo a live change if the strip is offered, then clear.
async function ensureNoShopType(page: Page) {
  await page.request.post('/api/settings/shop-type/undo');
  const res = await page.request.post('/api/settings/shop-type', { form: { to: '' } });
  expect(res.status(), 'clearing the shop type failed').toBeLessThan(300);
}
async function settleAndBlur(page: Page) {
  await page.waitForFunction(() => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'), null, { timeout: 10_000 }).catch(() => {});
  // htmx's "show:...:top" may smooth-scroll; wait until the card's position has not moved for 10 frames,
  // then pin it with an instant scroll, so every run shoots the same offset (ut-docs#2184 determinism).
  const pin = () => page.evaluate(() => new Promise<void>((done) => {
    const el = document.querySelector('#settings-shop-type') as HTMLElement;
    let last = NaN; let still = 0;
    const tick = () => {
      const top = el.getBoundingClientRect().top;
      still = top === last ? still + 1 : 0; last = top;
      if (still >= 10) { done(); return; }
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }));
  await pin();
  await page.locator('#settings-shop-type').evaluate((el) => el.scrollIntoView({ block: 'start', behavior: 'instant' }));
  await pin();
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
}

// ut-docs#7320: the Payout-only workers card needs one payee to show.
let docsPayeeId = '';
const DOCS_PAYEE_NAME = 'Sample Worker';

const extraShots: Record<string, ExtraShot> = {
  // ut-docs#7320: the Payout-only workers card on the Tips tab (one unpaid
  // sample payee, deleted again in teardown; the manager-gated card needs the
  // default auth-off till, where every request is the owner).
  'tips-payees': {
    route: '/reports',
    setup: async (page) => {
      const res = await page.request.post('/api/reports/tips-payees', { form: { label: DOCS_PAYEE_NAME } });
      expect(res.status(), 'creating the sample payee').toBe(200);
      docsPayeeId = String((await res.json())?.data?.id ?? '');
      expect(docsPayeeId, 'sample payee id').not.toBe('');
    },
    interact: async (page) => {
      await page.locator('#report-tab-tips').click();
      const card = page.locator('#tips-payee-manage');
      await expect(card).toBeVisible();
      await card.evaluate((el) => el.scrollIntoView({ block: 'start', behavior: 'instant' }));
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    },
    teardown: async (page) => {
      if (!docsPayeeId) return;
      const res = await page.request.post(`/api/reports/tips-payees/${docsPayeeId}/remove`, { form: {} });
      docsPayeeId = '';
      expect(res.status(), 'removing the sample payee').toBe(200);
    },
    ready: async (page) => {
      expect(await page.locator('#tips-payee-manage [data-payee-row]').count()).toBe(1);
    },
  },
  // Settings cards (ut-docs#337). The topics (backups, updates, data-management,
  // telemetry) are route-less: the card lives on /settings, which display owns.
  // Read-only, so no setup/teardown. The fragment is set in `interact` because
  // capture() appends ?lang= to the route; naming a card's own id shows that
  // card (settings.html resolveHash).
  'backups-card': settingsCardShot('settings-backup'),
  'updates-card': settingsCardShot('settings-update'),
  'power-panel': powerPanelShot('current', 'current', false),
  'power-update': powerPanelShot('ok', 'ready', true),
  'data-management-card': settingsCardShot('settings-data'),
  'telemetry-card': settingsCardShot('settings-telemetry'),
  // ut-docs#7720 (ADR-0238): the shop-details topic's town or city, contact
  // details and the share tick.
  'shop-details-card': settingsCardShot('settings-shop-details'),
  'self-order-shop': {
    route: '/self-order/shop',
    setup: KIOSK_STAGE,
    interact: kioskImagesLoaded,
    teardown: restoreKiosk,
    ready: async (page) => {
      expect(await page.locator('#selforder-cart .selforder-cart-line').count()).toBe(2);
      await expect(page.locator('#selforder-cart .selforder-checkout')).toBeVisible();
      expect(await page.locator('.selforder-cats .cat-chip').count()).toBeGreaterThan(1);
      await expect(page.locator('#selforder-modal')).not.toHaveAttribute('open', '');
    },
  },
  // Apple Juice 1L (itm006) has Pack of 6 / Pack of 12 variants.
  'self-order-options': {
    route: '/self-order/shop',
    setup: KIOSK_STAGE,
    interact: (page) => openKioskModal(page, '#selforder-grid .selforder-tile[hx-get*="item=itm006"]'),
    teardown: restoreKiosk,
    ready: async (page) => {
      const m = page.locator('#selforder-modal .modifier-picker');
      await expect(m).toBeVisible();
      expect(await m.locator('fieldset.modifier-group input[type=radio]').count()).toBeGreaterThanOrEqual(2);
      await expect(m.locator('button[type=submit]')).toBeVisible(); // Add to cart
    },
  },
  // Pay-at-counter: "Pay at the counter" + Place order. No checkout is POSTed.
  'self-order-counter': {
    route: '/self-order/shop',
    setup: async (page) => { await stageKioskBasket(page); await setKioskPaymentMode(page, 'counter'); },
    interact: (page) => openKioskModal(page, '#selforder-cart .selforder-checkout'),
    teardown: restoreKiosk,
    ready: async (page) => {
      const p = page.locator('#selforder-modal .payment-picker');
      await expect(p).toBeVisible();
      await expect(p.locator('.payment-picker-methods')).toHaveCount(0);
      expect(await p.locator('form[hx-post="/api/self-order/checkout"] button[type=submit]').count()).toBe(1);
    },
  },
  // ADR-0190 / ut-docs#6332: shop-type surfaces, all on /settings (display's
  // route). The setup wizard's own tiles step cannot be captured here (the
  // default till is already set up, /setup redirects), so the tiles shot is the
  // Settings pick step, which renders the SAME shop_type_tiles.html partial.
  'choose-shop-type-tiles': {
    route: '/settings',
    setup: ensureNoShopType,
    interact: async (page) => {
      await page.evaluate(() => { location.hash = 'settings-shop-type'; });
      await page.locator('#shop-type-change').click();
      await expect(page.locator('#shop-type-panel .shop-type-tile').first()).toBeVisible();
      await page.locator('#settings-shop-type').evaluate((el) => el.scrollIntoView({ block: 'start', behavior: 'instant' }));
      await settleAndBlur(page);
    },
    ready: async (page) => {
      expect(await page.locator('#shop-type-panel .shop-type-tile').count()).toBeGreaterThanOrEqual(6);
    },
  },
  'choose-shop-type-card': {
    ...settingsCardShot('settings-shop-type'),
    setup: ensureNoShopType,
  },
  'choose-shop-type-preview': {
    route: '/settings',
    setup: ensureNoShopType,
    interact: async (page) => {
      await page.evaluate(() => { location.hash = 'settings-shop-type'; });
      await page.locator('#shop-type-change').click();
      await page.locator('#shop-type-panel .shop-type-tile[data-value="service"]').click();
      await page.locator('#shop-type-panel button.primary').click();
      await expect(page.locator('[data-testid="shop-type-preview"]')).toBeVisible();
      await page.locator('#settings-shop-type').evaluate((el) => el.scrollIntoView({ block: 'start', behavior: 'instant' }));
      await settleAndBlur(page);
    },
    ready: async (page) => {
      await expect(page.locator('[data-testid="shop-type-preview"] #shop-type-confirm')).toBeVisible();
    },
  },
  // Applies a shop type through the till's own endpoint (no PIN under
  // UT_AUTH=off), shows the 7-day Undo strip, then undoes it in teardown.
  'choose-shop-type-undo': {
    route: '/menu',
    setup: async (page) => { await ensureNoShopType(page); await applyShopType(page, 'service'); },
    teardown: ensureNoShopType,
    ready: async (page) => {
      await expect(page.locator('[data-testid="shop-type-undo"]')).toBeVisible();
    },
  },
  'choose-shop-type-home': {
    route: '/settings',
    setup: async (page) => { await ensureNoShopType(page); await applyShopType(page, 'retail'); },
    teardown: ensureNoShopType,
    interact: async (page) => {
      await expect(page.locator('#settings-home')).toBeVisible();
      await settleAndBlur(page);
    },
    ready: async (page) => {
      expect(await page.locator('#settings-home .settings-cat-tile').count()).toBeGreaterThanOrEqual(2);
      await expect(page.locator('#settings-home .settings-cat-tile[data-cat="advanced"]')).toHaveCount(1);
    },
  },
  // ut-docs#7101: itm001 (Coca-Cola) carries the four-picture gallery written by
  // e2e/seed_docs_gallery (fixed generated files, so the PNG is byte-stable).
  // The catalog item editor on its Item image tab: the read-only gallery under
  // the current picture.
  'catalog-item-gallery': {
    route: '/catalog?item=itm001&tab=image',
    interact: async (page) => {
      await expect(page.locator('#item-gallery-panel [data-testid="item-gallery"]')).toBeVisible();
      await waitForPictures(page);
      await settleGalleryShot(page);
    },
    ready: async (page) => {
      await expect(page.locator('#item-gallery-panel [data-testid="ig-counter"]')).toHaveText(/[1\u06F1\u0661].+[4\u06F4\u0664]/);
      expect(await page.locator('#item-gallery-panel .ig-slide').count()).toBe(4);
    },
  },
  // The sale screen with the viewer open from the basket line's photo.
  'sell-gallery': {
    route: '/',
    setup: ensureBasketLines,
    interact: async (page) => {
      await page.locator('#basket [data-testid="line-photos"]').first().click();
      await expect(page.locator('#gallery-frame[open] [data-testid="item-gallery"]')).toBeVisible();
      await waitForPictures(page);
      await settleGalleryShot(page);
    },
    ready: async (page) => {
      await expect(page.locator('#gallery-frame[open] [data-testid="ig-counter"]')).toHaveText(/[1\u06F1\u0661].+[4\u06F4\u0664]/);
    },
  },
  'sell-browse-tiles': browseShot('category_tabs', assertTilesLayout),
  'sell-browse-filters': browseShot('all_filter_chips', assertFiltersLayout),
  'sell-browse-strip': browseShot('strip_overflow', assertStripLayout),
  // ut-docs#335: plugins till (8107), read-only. The catalogue is the fixed
  // snapshot from e2e/seed_docs_plugin_catalog (6 fictional listings).
  'plugins-store': {
    route: '/plugins/store',
    ready: async (page) => {
      await expect(page.locator('#store-grid .store-tile')).toHaveCount(6);
      await expect(page.locator('.store-cats .cat-chip')).toHaveCount(7);
      for (const sel of ['.trust-official', '.trust-verified', '.trust-unverified', '.paid-badge']) {
        expect(await page.locator(`#store-grid ${sel}`).count(), `store grid has no ${sel}`).toBeGreaterThan(0);
      }
      await expect(page.locator('#store-no-matches')).toBeHidden();
      await expect(page.locator('p.empty:not([hidden])')).toHaveCount(0);
      await expect(page.locator('#store-grid .store-tile').last()).toBeInViewport();
    },
  },
  'plugins-listing': {
    route: '/plugins/store/sample-stock-sync',
    // The terms box names two documents: bring the button above the status bar.
    interact: async (page) => {
      await page.locator('[data-store-action="download"]').evaluate((el) => { (el as HTMLElement).style.scrollMarginBottom = '48px'; el.scrollIntoView({ block: 'end', behavior: 'instant' as ScrollBehavior }); });
    },
    ready: async (page) => {
      await expect(page.locator('.store-detail[data-listing-id="sample-stock-sync"]')).toBeVisible();
      await expect(page.locator('.store-detail .trust-unverified')).toBeVisible();
      const perms = page.locator('.perm-desc .perm-desc-item');
      expect(await perms.count(), 'too few permission lines').toBeGreaterThanOrEqual(3);
      await expect(page.locator('.perm-desc .perm-desc-item', { hasText: 'net:validation:validation.example.org' })).toHaveCount(1);
      await expect(page.locator('#store-accept-terms')).toBeVisible();
      await expect(page.locator('#store-accept-terms')).not.toBeChecked();
      const dl = page.locator('[data-store-action="download"]');
      await expect(dl).toBeVisible();
      await expect(dl).toBeInViewport({ ratio: 1 });
    },
  },
};

// Declaration (en markdown) and recipes must agree, both ways.
const declaredExtraShots = extraShotsByTopic() as Record<string, string[]>;
for (const [tid, stems] of Object.entries(declaredExtraShots)) {
  for (const stem of stems) {
    if (!extraShots[stem]) {
      throw new Error(`web/help/en/${tid}.md references img/${stem}.png but docs-shots.spec.ts has no extraShots recipe for "${stem}"`);
    }
  }
}
for (const stem of Object.keys(extraShots)) {
  if (!Object.values(declaredExtraShots).some((stems) => stems.includes(stem))) {
    throw new Error(`extraShots recipe "${stem}" is dead: no web/help/en/*.md references img/${stem}.png`);
  }
}

// Click the seeded row for real (the path record-dialog.js serves), then wait
// until the dialog is open, prefilled, scrim synced, motion finished and
// nothing is focused, so the frame holds no timing- or focus-dependent state.
async function openDialog(page: Page, shot: DialogShot) {
  const target = page.locator(shot.open);
  await expect(target, 'dialog-shot row missing').toHaveCount(1);
  await target.click();
  const dlg = page.locator(shot.dialog);
  await expect(dlg).toBeVisible();
  await expect(dlg).toHaveAttribute('open', '');
  await expect(page.locator(shot.ready)).toBeVisible();
  if (shot.prefilled) await expect(page.locator(shot.prefilled.selector)).toHaveValue(shot.prefilled.value);
  // base.html syncs #ut-scrim on the next animation frame.
  await expect(page.locator('html')).toHaveClass(/\but-scrim-on\b/);
  await expect(page.locator('#ut-scrim')).toBeVisible();
  // Motion backstop (reduced motion is emulated in capture()).
  await page.waitForFunction(
    (sel) =>
      [...(document.querySelector(sel) as HTMLElement).getAnimations({ subtree: true })].every(
        (a) => a.playState !== 'running',
      ),
    shot.dialog,
  );
  // record-dialog.js focuses the first enabled field: blur it so no focus ring
  // is in frame. Blurring fires no focusin, so the focus trap leaves it alone.
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  await expect(dlg).toHaveAttribute('open', '');
  await page
    .waitForFunction(() => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'), null, {
      timeout: 10_000,
    })
    .catch(() => {});
}

// CLOCK-PINNED FOR DETERMINISM (ut-docs#930, was the accepted gap ut-docs#327
// flagged): two screens legitimately render the current time server-side —
// the `designer` topic's receipt preview (#rd-preview, /receipt-designer:
// sampleReceiptDoc's Meta line) and the `alerts` topic's back-office "recent
// problems" panel (/backoffice: each Problem's `.At` timestamp). Both now go
// through internal/clock.Now, which this harness pins to a fixed instant via
// UT_DOCS_SHOTS_NOW (set on the webServers in playwright.docs.config.ts). So
// their dates are byte-stable here while staying the real wall clock in
// production — no masking needed, and the topic's actual content is kept in
// frame. This removes what ut-docs#930 observed as the CONSISTENT,
// every-single-run churn (the 8 alerts/designer PNGs), which was pure
// timestamp drift.
//
// UPDATE (ut-docs#2184): the residual this comment used to describe as an
// accepted, intermittent "single glyph AA" flake on the heaviest text
// screens turned out to be much more widespread than that theory covered —
// measured live (the bug report's own reproduction) as a sub-20-byte churn
// on ~43 UNRELATED screenshots (invoices, multitill, tax-codes, plugins,
// menu, catalog, …) that have nothing to do with text density — later
// re-runs of the same underlying cause (GPU-rasterization nondeterminism)
// varied in exactly how many files it touched per run, which fits: it's a
// nondeterministic race, not a fixed-size set. Root cause: GPU-
// accelerated rasterization (Chromium's default even headless — it uses
// SwiftShader for GL) has compositor/raster-thread scheduling that is not
// guaranteed bit-exact run-to-run — confirmed live by pixel-diffing two
// `tr/catalog` captures, which isolated the residual to ~67 pixels all at
// the SAME relative offset inside each of 5 repeated product-tile icons
// (one shared icon's AA edge, not per-tile content). Fixed at the source in
// playwright.docs.config.ts by forcing software rasterization
// (--disable-gpu et al.) for this harness's own Chromium process — verified
// byte-identical PNGs (every screenshot, not just the affected ones) across
// three consecutive `make docs-shots` runs with no source change, where the
// same runs without the flags reliably differed. scripts/ci/
// guard-docs-shots-determinism.sh asserts this property so it cannot
// silently regress — but its own CI runs have twice shown a much smaller
// residual since this fix landed (0-2 files out of 124, on `fiscal-device`/
// `display`, always in a Chromium build this repo's own dev sandbox could
// not exactly reproduce): a dramatic reduction from the pre-fix 43+, not a
// proven zero. See docs/code-reviews/2026-09-12-docs-shots-determinism-2184.md's
// "Update after pushing to CI" section for the honest full account. The
// check stays deliberately non-required (see the workflow's own comment)
// precisely because of this residual.
//
// THE MANIFEST-vs-PNG CONTRACT (ut-docs#930 AC, still true): guard-docs-shots.sh
// checks freshness from SOURCE-surface hashes recorded in manifest.json, and
// never hashes the PNG bytes. So a PR that touches a screened surface must
// regenerate and commit manifest.json (its recorded surface hash moves), but
// need only commit the PNGs whose CONTENT actually changed. With docs-shots
// now byte-stable, a regenerated PNG that differs from what's committed
// means the surface genuinely changed something visible on that page — not
// noise to triage away. A manifest-only commit (no PNG changes at all) is
// still a legitimate outcome when a surface edit is provably pixel-inert
// (e.g. a comment-only change, ut-docs#2102's escape hatch).

// A blank white 1024×600 PNG compresses to ~2 KB — anything at or below that
// is a broken capture (error page, unstyled shell), and must fail the run
// rather than ship as "documentation".
const MIN_BYTES = 4096;

// Precondition (ut-docs#4407): the generating machine must resolve the app's
// system-font stack to the pinned reference fonts (see PINNED_FONTS in
// lib.js). Checked once per locale per worker; a failure fails the test.
const fontsVerified = new Set<string>();
async function assertPinnedFonts(page: Page, locale: string) {
  if (fontsVerified.has(locale)) return;
  const resolved = await probePlatformFonts(page, { arabic: ['fa', 'ar'].includes(locale) });
  const problem = fontPinProblem(resolved, PINNED_FONTS);
  if (problem) throw new Error(problem);
  fontsVerified.add(locale);
}

async function capture(page: Page, id: string, locale: string, route: string, interact?: (page: Page) => Promise<void>) {
  const shot = dialogShots[id];
  if (shot) {
    // Reduced motion makes UT.motionOff() true, so the popup zoom (ADR-0122 §5)
    // never starts and app.css zeroes transitions: nothing animates into frame.
    await page.emulateMedia({ reducedMotion: 'reduce' });
    if (shot.seed) await shot.seed(page);
  }
  // Same reason as dialog shots: no popup zoom may start in an interact frame.
  if (interact) await page.emulateMedia({ reducedMotion: 'reduce' });
  const sep = route.includes('?') ? '&' : '?';
  let url = `${route}${sep}lang=${locale}`;
  if (pinnedQuery[id]) url += `&${pinnedQuery[id]}`;
  // ADR-0079 (ut-docs#1571): /orders opens a live Server-Sent Events stream
  // (GET /api/orders/stream) the moment it loads — a request that, by
  // design, never completes. goto's `networkidle` below waits for 500ms of
  // NO in-flight requests, so on that page it would never resolve (found
  // live on the first docs-shots run after the change: all four
  // order-status captures timed out at page.goto). A screenshot doesn't
  // need live push, so answer the stream with a 204 here. Deliberately a
  // non-200 status and NOT route.abort(): per the EventSource spec a network
  // error (what abort() looks like) or a 500/502/503/504 makes the browser
  // RECONNECT on a timer — more requests, still never idle — whereas any
  // other non-200 status "fails the connection": CLOSED, one error event,
  // no retry. Deterministically idle, no timing games. Registered per
  // capture because each test gets a fresh page fixture. Any future e2e
  // spec that navigates to /orders with `networkidle` needs the same
  // treatment (none in e2e/tests/ does today).
  await page.route('**/api/orders/stream', (r) => r.fulfill({ status: 204 }));
  // ut-docs#2743: a manager page on a main till also opens the pairing
  // push stream (GET /api/pairings/stream) — same never-idle shape, same 204.
  await page.route('**/api/pairings/stream', (r) => r.fulfill({ status: 204 }));
  await page.goto(url, { waitUntil: 'networkidle' });
  if (mustShow[id]) await expect(page.locator(mustShow[id])).toBeVisible();

  // The locale actually took: RTL locales must render flipped, same
  // assertion as rtl.spec.ts — a screenshot of the wrong locale (or of a
  // redirect target that dropped ?lang) is worse than no screenshot.
  const dir = ['fa', 'ar'].includes(locale) ? 'rtl' : 'ltr';
  await expect(page.locator('html')).toHaveAttribute('dir', dir);

  // Wait for any htmx request/swap/settle to be fully done before capturing.
  // Several topics lazy-load their body after first paint (e.g.
  // /translations' key table is an hx-trigger="load" fragment), and htmx runs
  // a brief settle phase — marked by the .htmx-request/.htmx-swapping/
  // .htmx-settling classes — during which the DOM is mid-transition. goto's
  // networkidle covers the fetch but not the settle, so capturing here raced
  // the swap: the heaviest such table (ar/translations, hundreds of
  // Arabic-script rows) came out with a different byte hash on nearly every
  // run (ut-docs#930). Poll until no htmx-in-flight marker remains.
  await page
    .waitForFunction(
      () => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'),
      null,
      { timeout: 10_000 },
    )
    .catch(() => {}); // no htmx on the page at all → nothing to wait for

  // The app has no webfont, so glyphs come from system fonts: refuse to
  // shoot on a machine that doesn't resolve the pinned ones (ut-docs#4407).
  // Before the waits below so any reflow from the probe settles first.
  await assertPinnedFonts(page, locale);

  // Cheap no-op safety net (no webfonts today): let any font load finish.
  await page.evaluate(() => (document as any).fonts.ready);

  if (shot) await openDialog(page, shot);
  if (interact) await interact(page);

  // fonts.ready resolves when any font FILES have loaded, not when the
  // browser has actually repainted the glyphs with them — a one-frame gap
  // that intermittently captured a page mid-swap (ut-docs#930: `invoices`
  // churning in a single locale on ~half of runs, with no source change).
  // Wait two animation frames so a real paint has landed before the shot.
  await page.evaluate(
    () =>
      new Promise<void>((resolve) =>
        requestAnimationFrame(() => requestAnimationFrame(() => resolve())),
      ),
  );

  const out = path.join(imgRoot, locale, `${id}.png`);
  fs.mkdirSync(path.dirname(out), { recursive: true });
  // Masked, both for the same reason: driven by real machine/runtime state
  // rather than the seeded till itself, so leaving them unmasked would make
  // otherwise-identical captures differ between machines/runs.
  //  - .sb-update: the update-available chip, only appears when the
  //    background update check actually reaches the marketplace (run-till.sh
  //    now sets UT_UPDATE_CHECK=0, ut-docs#5237; the mask stays as a backstop).
  //  - .sb-conn: online/offline, driven client-side by navigator.onLine —
  //    genuinely differs on a network-isolated capture box.
  // maskColor = the statusbar's own background (web/public app.css
  // .statusbar), so a mask reads as empty bar, not a magenta box. That color
  // is itself part of the guarded "surface" fileset now, so a theme change
  // that moves it fails the freshness guard instead of silently mismatching.
  await page.screenshot({
    path: out,
    // Finish/disable CSS transitions & animations so a mid-flight htmx fade or
    // hover transition can't bake a half-painted frame into the shot — the
    // other half of the ut-docs#930 stabilization, alongside the htmx-idle
    // wait above.
    animations: 'disabled',
    // Dialog shots: the full-screen dialog covers the page status bar, and
    // mask boxes paint over covered elements too (dark boxes on the dialog,
    // ut-docs#5581 review M1). Hide the volatile chips' paint instead
    // (visibility keeps layout), which also covers the dialog's own chip.
    ...(shot
      ? { style: '.sb-update, .sb-conn { visibility: hidden !important; }' }
      : { mask: [page.locator('.sb-update'), page.locator('.sb-conn')], maskColor: '#0f172a' }),
  }); // viewport-sized, per config

  // A broken/blank capture must fail loudly, not ship silently.
  expect(fs.existsSync(out), `${out} was not written`).toBe(true);
  expect(fs.statSync(out).size, `${out} is suspiciously small — blank capture?`).toBeGreaterThan(MIN_BYTES);
  if (shot) await expect(page.locator(shot.dialog)).toBeVisible(); // the frame really showed the dialog
}

// Same barcodes as sale.spec.ts (demo catalog, checksums fixed by migration
// 023): the sell screenshots should show a shop mid-sale, not an empty till.
//
// ut-docs#2227: itm001 (Coca-Cola) and itm002 (Pepsi) are plain, variant-free
// demo items -- their variant-bearing "Pack of 6/12" siblings were moved onto
// itm006/itm007/itm008 in demo_catalogue.sql specifically so this and the
// dozens of other e2e/tests specs that scan these two barcodes expecting a
// direct, ungated add (unrelated to variant behavior) keep working unchanged.
// Nothing in flight and no focus ring before the gallery shots are taken
// (ut-docs#338: no hover, focus or running animation in a screenshot).
async function settleGalleryShot(page: Page) {
  await page.waitForFunction(() => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'), null, { timeout: 10_000 }).catch(() => {});
  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
}

// Waits until every picture of the open gallery viewer has decoded, so the
// shot never catches a half-loaded image.
async function waitForPictures(page: Page) {
  await page.waitForFunction(() => {
    // Only the first slide is on screen; the others are loading="lazy" and
    // never load while scrolled out of view.
    const first = document.querySelector('.ig-img') as HTMLImageElement | null;
    return !!first && first.complete && first.naturalWidth > 0;
  });
}

async function ensureBasketLines(page: Page) {
  await page.goto('/');
  const basket = page.locator('#basket');
  if ((await basket.textContent())?.includes('Coca-Cola')) return; // already staged
  // ut-docs#1284: scoped directly to the scan-row's own barcode input, not
  // `getByRole('textbox').first()` -- that used to safely skip the
  // basket's qty-input (type="number" -> ARIA role "spinbutton"), but that
  // card's decimal-corruption fix switched it to type="text" (role
  // "textbox"), so the second fill() below (basket already has a Coca-Cola
  // line by then) could resolve to it instead of the scan field.
  await page.locator('.scan-row input[name="code"]').fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(basket).toContainText('Coca-Cola');
  await page.locator('.scan-row input[name="code"]').fill('5000000000029');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(basket).toContainText('Pepsi');
}

// GET /invoices redirects to /settings until a seller identity is configured
// (that's what turns the feature on) — set it through the till's own settings
// API, which UT_AUTH=off permits (isManagerOrAuthOff), so the invoice
// register actually renders. Idempotent, so it just re-runs per shot.
async function ensureInvoiceSeller(page: Page) {
  const res = await page.request.post('/api/settings/invoice', {
    form: {
      seller_name: 'Demo Shop Ltd',
      seller_address: '1 High Street, Demo Town',
      seller_vat_no: 'GB123456789',
    },
  });
  expect(res.status(), 'configuring the invoice seller failed').toBe(204);
}

// ut-docs#2859 / ADR-0119: the effects level defaults to Auto, which reads
// the host's hardware -- a weak build machine would resolve to Light and
// bake a flat, shadowless look into the manual. Pin Full (the look the
// manual describes) through the till's own endpoint. Idempotent, so it just
// re-runs per shot; the page is loaded fresh by capture() afterwards.
async function ensureFullEffects(page: Page) {
  const res = await page.request.post('/api/settings/effects-level', { form: { level: 'full' } });
  expect(res.status(), 'pinning the effects level failed').toBe(204);
}

// The auth till (8092) is a genuinely fresh install: complete the first-boot
// wizard if it appears (fresh server), or PIN-login (server reused from a
// local e2e run that already set it up) — mirrors login.spec.ts.
async function ensureOperator(page: Page) {
  await page.goto('/');
  if (page.url().includes('/setup')) {
    // Scoped to each numbered section (data-step, set on every <section>
    // in setup.html) rather than a flat sequence of `.setup-nav button`
    // presses kept in sync by count. Seven steps since ut-docs#3709: 1
    // language, 2 country + town or city, 3 business identity (DE only), 4
    // shop name, 5 shop type, 6 admin PIN, 9 shop details (optional,
    // ut-docs#7720), 7 done.
    const step = (n: number) => page.locator(`[data-step="${n}"]`);
    await step(1).locator('.setup-nav button', { hasText: 'Next' }).click(); // language
    // ut-docs#1095: country is a tile picker now, not a <select> — reveal
    // the full list if only the detected tile is showing, then tap GB.
    // isVisible() doesn't auto-wait — wait for the step's own heading
    // first, or this races Alpine's x-show and always reads false
    // (verified against a country-detecting till: reproduced 5/5, fixed by
    // this wait 9/9 — see e2e/tests/login.spec.ts's own note on the fix).
    await step(2).locator('h1').waitFor();
    const showAllBtn = step(2).locator('button', { hasText: 'Show all countries' });
    if (await showAllBtn.isVisible()) await showAllBtn.click();
    await step(2).locator('button.picker-tile[value="GB"]').click();
    await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
    await step(2).locator('.setup-nav button', { hasText: 'Next' }).click(); // country
    await page.locator('input[name=store_name]').fill('Demo Shop');
    await page.locator('input[name=till_name]').fill('Till 1'); // required, no default (ut-docs#4146); the name the screenshots were taken with
    await step(4).locator('.setup-nav button', { hasText: 'Next' }).click(); // shop name (step 3 is the DE-only business-identity step — GB skips it)
    await step(5).locator('.setup-nav button', { hasText: 'Skip for now' }).click(); // shop type: Next is disabled until a pick (ut-docs#6332), so skip (optional, ut-docs#539)
    await step(6).locator('input[name=pin]').fill(ADMIN_PIN);
    await step(6).locator('input[name=pin_confirm]').fill(ADMIN_PIN);
    await step(6).locator('.setup-nav button', { hasText: 'Next' }).click(); // PIN
    await step(9).locator('.setup-nav button', { hasText: 'Skip for now' }).click(); // ut-docs#7720: optional shop details
    await step(11).getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud
    await Promise.all([
      page.waitForURL((u) => !u.pathname.includes('/setup')),
      step(7).locator('button[type=submit]', { hasText: 'Start selling' }).click(),
    ]);
    // The wizard lands on /import?welcome=1 (ut-docs#3709); the shots
    // start from the sale screen.
    await page.goto('/');
  } else if (page.url().includes('/login')) {
    for (const d of ADMIN_PIN.split('')) {
      await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
    }
    await page.locator('button[type=submit].pin-key').click();
    await page.waitForURL((u) => !u.pathname.includes('/login'));
  }
  // ut-docs#3710: never capture the sale screen's first-visit guided tour —
  // mark it done for this operator (same as e2e/tests/helpers.ts
  // markTourDone); every capture below opens its page fresh.
  await page.request.post('/api/tour/done');
  await expect(page.locator('#basket')).toBeVisible();
}

// Topics whose first route requires a real manager session — UT_AUTH=off has
// no operator in the request context, so the default till 403s them. Each is
// captured on the AUTH server (8092) instead, after the same wizard/PIN flow
// login.spec.ts drives. Started as just "users" (ut-docs#327); "translations"
// joined it here (ut-docs#326) — GET /translations has the same
// requireManager gate (internal/pages/translations_page.go) and was failing
// this harness with a blank `dir` attribute (a silent 403/redirect, not a
// captured page) until it was routed to the auth till too. "kitchen-stations"
// (ut-docs#516) joined for the same reason — its requireManager gate has no
// UT_AUTH=off bypass either (internal/pages/kitchen_stations_page.go).
// "promotions" (ut-docs#634) joined for the same reason — its GET
// /promotions handler uses the same requireManager closure
// (internal/pages/promotions_page.go), no UT_AUTH=off bypass.
// "country-settings" (ut-docs#659) joined on the same grounds
// (internal/pages/country_settings_page.go).
// "tables" (ut-docs#814) joined for the same reason — its GET /tables
// handler uses the same requireManager closure
// (internal/pages/tables_page.go), no UT_AUTH=off bypass. Found live
// 2026-08-19: this is exactly the blank-`dir`-attribute failure the
// comment above describes, not a new failure mode.
//
// STALE AS OF ut-docs#901/#902 (independent review, 2026-08-23): every page
// above now gates through canPerform(), which HAS the UT_AUTH=off bypass, so
// none of them still *needs* the auth till — "users" moved to
// canPerform(..., "user_management") in ut-docs#556, and the remaining five
// moved to canPerform(..., "settings") in #902. The list is kept as-is on
// purpose, not by omission: the auth till is a fresh, wizard-seeded install,
// whereas the default till is shared with e2e/tests/ specs that leave their
// own rows behind (tables-keyboard-reposition-826.spec.ts creates "E2E Kbd …"
// tables there since #902), which would leak into the manual's screenshots.
// Narrowing this list is therefore a deliberate follow-up decision about
// screenshot fixtures, not a leftover of the auth fix.
const AUTH_TILL_TOPICS = ['users', 'translations', 'kitchen-stations', 'promotions', 'country-settings', 'tables', 'my-display'];
// "my-display" (ut-docs#3440): the auth-off till has no operator, so the page would only show its
// disabled "sign in" state; the auth till's signed-in admin gets the real, enabled page.

const topics = routedTopics() as { id: string; route: string }[];

// ut-docs#5127: the `claim` topic's first route is the move approval page,
// /settings/cloud/move/{id}. It is captured on its own till (8093,
// run-till-move.sh), whose fake cloud's sync answer carries one pending move
// with this id (keep it equal to MOVE_ID there). A pending move shows a
// banner on every page, so no other topic may use that till.
const MOVE_BASE = 'http://127.0.0.1:8093';
const MOVE_ID = '5127d0c5-0000-4000-8000-000000000001';
const MOVE_TILL_TOPICS = ['claim'];

// ut-docs#5366 (ADR-0176): the `notices` topic's first route is the inbox. It is
// captured on its own till (8105, run-till-notices.sh with the "docs" fixture),
// which pulls three fixed notices (a critical strip, a partner message, an
// info) from a fake cloud, so the screenshot shows the bell, the strip and the
// inbox with one row open. A critical strip shows on every page of a till that
// holds one, so no other topic may use that till.
const NOTICES_BASE = 'http://127.0.0.1:8105';
const NOTICES_OPEN_ID = '5366d000-0000-4000-8000-000000000002';
// The `notifications` topic (ut-docs#6382, ADR-0193) is the successor inbox. Its
// route is captured on the same till: the three cloud notices are mirrored into
// the notifications table, and the (default-off) notifications.enabled switch
// is turned on for the shot and restored after, so the notices shot never sees it.
const NOTIFICATIONS_TILL_TOPICS = ['notifications'];
const NOTICES_TILL_TOPICS = ['notices', ...NOTIFICATIONS_TILL_TOPICS];

// ut-docs#335: the plugins topic's EXTRA shots (store + listing) are taken on a
// docs-only till (8107, run-till-plugins.sh) that boots with a fixed offline
// catalogue snapshot (e2e/seed_docs_plugin_catalog). The catalogue is read by
// other screens too (update chips, /plugins), so no other topic may use that
// till. The header plugins.png stays on the default till.
const PLUGINS_BASE = 'http://127.0.0.1:8107';
const PLUGINS_TILL_TOPICS = ['plugins'];

for (const topic of topics.filter((t) => !AUTH_TILL_TOPICS.includes(t.id) && !MOVE_TILL_TOPICS.includes(t.id) && !NOTICES_TILL_TOPICS.includes(t.id))) {
  for (const locale of LOCALES as string[]) {
    test(`screenshot: ${topic.id} (${locale})`, async ({ page }) => {
      // The basket is server-side state shared across the run — staged once,
      // and only the sell screenshots want it in frame.
      if (topic.id === 'sell') {
        await ensureBasketLines(page);
        // sell.png always shows the default layout, whatever ran before it
        // (the extra shots below change and restore the mode, ut-docs#2615).
        await setBrowsingMode(page, DEFAULT_BROWSING_MODE);
      }
      if (topic.id === 'invoices') await ensureInvoiceSeller(page);
      await ensureFullEffects(page);
      await capture(page, topic.id, locale, routeOverride[topic.id] ?? topic.route);
    });
  }
}

// Extra inline shots (ut-docs#2615), after every default-till topic so nothing
// above ever sees a changed till setting; each recipe restores it in finally.
for (const [tid, stems] of Object.entries(declaredExtraShots)) {
  if (PLUGINS_TILL_TOPICS.includes(tid) || POWER_TILL_TOPICS.includes(tid)) continue; // captured on their own till below
  for (const stem of stems) {
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${stem} (${locale})`, async ({ page }) => {
        const shot = extraShots[stem];
        await ensureFullEffects(page);
        let primary: unknown;
        try {
          await shot.setup?.(page);
          await capture(page, stem, locale, shot.route, shot.interact);
          await shot.ready(page);
        } catch (e) {
          // capture() already wrote the PNG; a failed `ready` means it shows
          // the wrong screen, so it must not stay on disk to be committed.
          primary = e;
          fs.rmSync(path.join(imgRoot, locale, `${stem}.png`), { force: true });
          throw e;
        } finally {
          try {
            await shot.teardown?.(page);
          } catch (te) {
            // Never let a teardown failure mask the original error.
            if (primary === undefined) throw te;
            console.error(`teardown of ${stem} (${locale}) also failed:`, te);
          }
        }
      });
    }
  }
}

test.describe('manager-gated topics (auth till)', () => {
  test.use({ baseURL: AUTH_BASE });
  for (const id of AUTH_TILL_TOPICS) {
    const topic = topics.find((t) => t.id === id);
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${id} (${locale})`, async ({ page }) => {
        test.skip(!topic, `${id} topic no longer declares routes`);
        await ensureOperator(page); // fresh Playwright context per test → log in each time
        await ensureFullEffects(page);
        await capture(page, topic!.id, locale, topic!.route);
      });
    }
  }
});

test.describe('move approval (move till)', () => {
  test.use({ baseURL: MOVE_BASE });
  for (const id of MOVE_TILL_TOPICS) {
    const topic = topics.find((t) => t.id === id);
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${id} (${locale})`, async ({ page }) => {
        test.skip(!topic, `${id} topic no longer declares routes`);
        const route = topic!.route.replace('{id}', MOVE_ID);
        // The move arrives with the till's start-up cloud check-in (about
        // 15s after boot): wait for the page to show it, not "gone".
        await expect(async () => {
          await page.goto(`${route}?lang=${locale}`);
          await expect(page.getByTestId('move-approval')).toBeVisible({ timeout: 1000 });
        }).toPass({ timeout: 60_000 });
        await ensureFullEffects(page);
        await capture(page, topic!.id, locale, route);
        await expect(page.getByTestId('move-approval')).toBeVisible();
      });
    }
  }
});

test.describe('notices (notices till)', () => {
  test.use({ baseURL: NOTICES_BASE });
  for (const id of NOTICES_TILL_TOPICS.filter((t) => !NOTIFICATIONS_TILL_TOPICS.includes(t))) {
    const topic = topics.find((t) => t.id === id);
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${id} (${locale})`, async ({ page }) => {
        test.skip(!topic, `${id} topic no longer declares routes`);
        // Turn the (default-off) setting on, as a shop owner does in Settings.
        expect((await page.request.post('/api/settings/notices', { form: { enabled: 'on' } })).status()).toBe(204);
        const route = `${topic!.route}?tab=all&open=${NOTICES_OPEN_ID}`;
        // The notices arrive with the till's first check-ins: wait for them.
        await expect(async () => {
          await page.goto(`${route}&lang=${locale}`);
          await expect(page.getByTestId('notice-row')).toHaveCount(3, { timeout: 1000 });
        }).toPass({ timeout: 60_000 });
        await expect(page.getByTestId('notices-strip')).toBeVisible();
        await ensureFullEffects(page);
        await capture(page, topic!.id, locale, route);
        await expect(page.getByTestId('notices-strip')).toBeVisible();
      });
    }
  }
});

test.describe('notifications (notices till)', () => {
  test.use({ baseURL: NOTICES_BASE });
  for (const id of NOTIFICATIONS_TILL_TOPICS) {
    const topic = topics.find((t) => t.id === id);
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${id} (${locale})`, async ({ page }) => {
        test.skip(!topic, `${id} topic no longer declares routes`);
        // Cloud notices arrive only while notices.enabled is on; then the
        // notification centre is switched on, as a shop owner does in Settings.
        expect((await page.request.post('/api/settings/notices', { form: { enabled: 'on' } })).status()).toBe(204);
        expect((await page.request.post('/api/settings/notifications', { form: { enabled: 'on' } })).status()).toBe(204);
        try {
          const route = `${topic!.route}?tab=inbox&open=${NOTICES_OPEN_ID}`;
          await expect(async () => {
            await page.goto(`${route}&lang=${locale}`);
            await expect(page.getByTestId('notification-row')).toHaveCount(3, { timeout: 1000 });
          }).toPass({ timeout: 60_000 });
          await ensureFullEffects(page);
          await capture(page, topic!.id, locale, route);
          await expect(page.getByTestId('notification-row').first()).toBeVisible();
        } finally {
          await page.request.post('/api/settings/notifications', { form: { enabled: '' } });
        }
      });
    }
  }
});

test.describe('Power panel (power till)', () => {
  test.use({ baseURL: POWER_BASE });
  for (const stem of POWER_TILL_TOPICS.flatMap((tid) => declaredExtraShots[tid] ?? [])) {
    const shot = extraShots[stem];
    for (const locale of LOCALES as string[]) {
      test(`screenshot: ${stem} (${locale})`, async ({ page }) => {
        await ensureOperator(page);
        await ensureFullEffects(page);
        try {
          await shot.setup?.(page);
          await capture(page, stem, locale, shot.route, shot.interact);
          await shot.ready(page);
        } catch (e) {
          fs.rmSync(path.join(imgRoot, locale, `${stem}.png`), { force: true });
          throw e;
        }
      });
    }
  }
});

test.describe('plugin store (plugins till)', () => {
  test.use({ baseURL: PLUGINS_BASE });
  for (const tid of PLUGINS_TILL_TOPICS) {
    for (const stem of declaredExtraShots[tid] ?? []) {
      const shot = extraShots[stem];
      // Read-only shots only: this till is never restored between captures.
      if (shot.setup || shot.teardown) throw new Error(`${stem}: plugins-till recipes must be read-only (no setup/teardown)`);
      for (const locale of LOCALES as string[]) {
        test(`screenshot: ${stem} (${locale})`, async ({ page }) => {
          await ensureFullEffects(page);
          try {
            await capture(page, stem, locale, shot.route, shot.interact);
            await shot.ready(page);
          } catch (e) {
            fs.rmSync(path.join(imgRoot, locale, `${stem}.png`), { force: true });
            throw e;
          }
        });
      }
    }
  }
});
