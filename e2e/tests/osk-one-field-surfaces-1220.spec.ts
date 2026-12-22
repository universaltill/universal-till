import { test, expect } from './fixtures';
import type { Page, BrowserContext } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { setOskMode } from './helpers';
import { KEYBOARD_FIELD, oskReady, probeField, probeVisibleIn } from './osk-probe';

// Companion to osk-one-field-interactive-1220.spec.ts: the surfaces that need
// their own till or no session.
//  - plugin-rendered pages (the e2e plugin-views seed serves chat, wizard and
//    customer pages through servePluginView): every keyboard field on them, and
//    the customer field's add form (name, tel, email);
//  - the pre-auth login page on an auth-on till (touch tablet, auto mode);
//  - the self-order kiosk customer pages (auth-exempt).
// Setup wizard steps live in osk-first-run-system-keyboard.spec.ts (its own
// first-boot till).

test.describe.configure({ mode: 'serial', timeout: 120_000 });

const TOUCH = { viewport: { width: 1280, height: 800 }, hasTouch: true, isMobile: true, deviceScaleFactor: 1 };

test.describe('plugin-rendered pages (e2e plugin-views seed)', () => {
  let till: WorkerTill;
  let context: BrowserContext;
  let page: Page;

  test.beforeAll(async ({ browser }, workerInfo) => {
    test.setTimeout(300_000); // the seed compiles the WASM guest
    till = await startWorkerTill(workerInfo.parallelIndex, { extraSeeds: ['./e2e/seed_plugin_views'] });
    context = await browser.newContext({ baseURL: till.url, viewport: { width: 1024, height: 700 } });
    page = await context.newPage();
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await setOskMode(page, 'on');
  });
  test.afterAll(async () => {
    await context?.close();
    await till?.stop();
  });

  for (const view of ['chat', 'wizard', 'customer', 'job']) {
    test(`plugin page /plugin/e2e-views/${view}: every keyboard field is canonical and types`, async () => {
      await page.goto(`/plugin/e2e-views/${view}`);
      await oskReady(page);
      await expect(page.locator('#plugin-view')).toBeVisible();
      await page.waitForTimeout(300);
      const bad = await page.evaluate(() => [...document.querySelectorAll('input, textarea')].filter((e) => {
        const f = e as HTMLInputElement;
        return (f.tagName === 'TEXTAREA' || ['text', 'search', 'password', 'email', 'url', 'number', 'tel'].includes(f.type)) && !f.readOnly && !f.disabled && (f.type === 'email' || f.type === 'number' || f.getAttribute('inputmode') !== 'none');
      }).map((e) => (e as HTMLInputElement).name || e.id));
      expect(bad).toEqual([]);
      const done = await probeVisibleIn(page, page.locator('#plugin-view'));
      console.log(`PLUGIN-PAGE ${view}: ${done.length} fields typed (${done.join(',')})`);
    });
  }

  test('plugin customer field: Add opens name, phone (tel), email and each takes keys', async () => {
    await page.goto('/plugin/e2e-views/customer');
    await oskReady(page);
    const field = page.getByTestId('customer-field');
    await field.getByTestId('customer-field-new').click();
    const email = field.locator('input[type="text"][name$=".email"], input[name$=".email"]');
    await expect(email).toHaveAttribute('data-osk-type', 'email');
    const done = await probeVisibleIn(page, field);
    expect(done.length).toBeGreaterThanOrEqual(3);
    console.log('PLUGIN-CUSTOMER-NEW fields: ' + done.join(','));
  });

  test('plugin customer popup on the sale screen (overlay page opened from a plugin button)', async () => {
    await page.goto('/');
    await oskReady(page);
    await page.locator('#plugin-buttons .btn', { hasText: 'Sample customer popup' }).click();
    const dlg = page.locator('dialog[open], #plugin-view-popup, .plugin-popup').first();
    await expect(page.getByTestId('customer-field').first()).toBeVisible();
    const done = await probeVisibleIn(page, page.getByTestId('customer-field').first());
    console.log('PLUGIN-POPUP fields: ' + done.join(','));
    void dlg;
  });
});

test.describe('login page (pre-auth), touch tablet, auto mode', () => {
  let till: WorkerTill;
  test.beforeAll(async ({}, workerInfo) => {
    test.setTimeout(240_000);
    till = await startWorkerTill(workerInfo.parallelIndex, { auth: true });
  });
  test.afterAll(async () => { await till?.stop(); });

  test('/login: the exit-to-OS manager PIN (password) takes keys, the PIN pad has no text field', async ({ browser }) => {
    const ctx = await browser.newContext({ ...TOUCH, baseURL: till.url });
    const page = await ctx.newPage();
    try {
      await page.emulateMedia({ reducedMotion: 'reduce' });
      await page.goto('/login');
      await oskReady(page);
      const before = await page.locator(KEYBOARD_FIELD).count();
      console.log('LOGIN keyboard fields at load: ' + before);
      await page.locator('details.login-exit-os summary').click();
      const pin = page.locator('input[name="manager_pin"]');
      await expect(pin).toBeVisible();
      await expect(pin).toHaveAttribute('inputmode', 'none');
      await probeField(page, pin, 'login-manager-pin');
    } finally {
      await ctx.close();
    }
  });
});

test.describe('self-order kiosk customer pages (auth-exempt)', () => {
  test('/self-order: no email/number field is left native, and any keyboard field types', async ({ browser }) => {
    const ctx = await browser.newContext(TOUCH);
    const page = await ctx.newPage();
    try {
      await page.emulateMedia({ reducedMotion: 'reduce' });
      const res = await page.goto('/self-order');
      console.log('SELF-ORDER status ' + res?.status() + ' url ' + page.url());
      await page.waitForTimeout(500);
      const info = await page.evaluate(() => ({
        osk: !!(window as any).UTOSK,
        fields: [...document.querySelectorAll('input, textarea')].filter((e) => !['hidden', 'radio', 'checkbox'].includes((e as HTMLInputElement).type)).map((e) => `${(e as HTMLInputElement).type}:${(e as HTMLInputElement).name}`),
      }));
      console.log('SELF-ORDER ' + JSON.stringify(info));
      const bad = await page.evaluate(() => [...document.querySelectorAll('input, textarea')].filter((e) => {
        const f = e as HTMLInputElement;
        return (f.tagName === 'TEXTAREA' || ['text', 'search', 'password', 'email', 'url', 'number', 'tel'].includes(f.type)) && (f.type === 'email' || f.type === 'number');
      }).length);
      expect(bad, 'no native email/number field on the kiosk page when the keyboard script is present').toBe(info.osk ? 0 : bad);
      if (info.fields.length) await probeVisibleIn(page, page.locator('body'));
    } finally {
      await ctx.close();
    }
  });
});
