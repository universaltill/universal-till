import { test, expect } from './fixtures';
import type { Browser, BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { markTourDone } from './helpers';

// ut-docs#8740: a customer may take minutes on the card machine. No timer of
// the screen may act meanwhile: the self-order kiosk used to reset (the
// approved payment was then reversed, with no sale), and the cashier's
// auto-lock used to fire during a split payment. Driven against a real till
// with a test card plugin that approves after WAIT_S seconds; the timers are
// set shorter than that.
const WAIT_S = 9;
const BARCODE = '5000000000012';
let till: WorkerTill;

test.beforeAll(async ({ browser }, workerInfo) => {
  test.setTimeout(240_000); // the extra seed compiles the WASM guest
  process.env.UT_E2E_CARD_WAIT_SECONDS = String(WAIT_S);
  till = await startWorkerTill(workerInfo.parallelIndex, { auth: true, extraSeeds: ['./e2e/seed_slow_card'] });
  const ctx = await browser.newContext({ baseURL: till.url });
  const page = await ctx.newPage();
  await login(page);
  const res = await page.request.post('/api/settings/kiosk-idle-reset', { form: { seconds: '4' } });
  expect(res.ok(), 'set the kiosk idle reset').toBe(true);
  await ctx.close();
});

test.afterAll(async () => {
  delete process.env.UT_E2E_CARD_WAIT_SECONDS;
  await till?.stop();
});

async function login(p: Page) {
  await p.goto('/login');
  for (const d of till.adminPin!.split('')) {
    await p.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await p.locator('button[type=submit].pin-key').click();
  await p.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(p);
}

// ---------------------------------------------------------------- kiosk

async function kioskAtPicker(browser: Browser): Promise<{ ctx: BrowserContext; k: Page }> {
  const ctx = await browser.newContext({ baseURL: till.url, hasTouch: true, viewport: { width: 1024, height: 600 } });
  const k = await ctx.newPage();
  await k.emulateMedia({ reducedMotion: 'reduce' });
  await k.goto('/self-order');
  expect((await k.request.post('/api/self-order/scan', { form: { code: BARCODE } })).ok()).toBe(true);
  await k.goto('/self-order/shop');
  await k.locator('#selforder-cart .selforder-checkout').click();
  await expect(card(k)).toBeVisible();
  return { ctx, k };
}

const card = (k: Page) => k.locator('#selforder-modal button[name=method][value=e2eslow]');
const picker = (k: Page) => k.locator('#selforder-modal');

test('kiosk: no idle reset and no way out while the card machine waits, then it restarts', async ({ browser }) => {
  const { ctx, k } = await kioskAtPicker(browser);
  try {
    const answered = k.waitForResponse((r) => r.url().includes('/api/self-order/checkout'), { timeout: 30_000 });
    await card(k).click();
    // A touch restarts nothing, Escape closes nothing.
    await k.touchscreen.tap(20, 20);
    await k.keyboard.press('Escape');
    await k.keyboard.press('Escape'); // Chrome lets a page refuse only the first
    await k.waitForTimeout(5500); // past the 4 s reset, payment still open
    expect(new URL(k.url()).pathname, 'the kiosk reset during the payment').toBe('/self-order/shop');

    const waiting = picker(k).getByTestId('kiosk-card-waiting');
    await expect(waiting).toBeVisible();
    await expect(waiting).toContainText('Waiting for the card machine');
    await expect(card(k)).toBeHidden();
    await expect(picker(k).locator('[data-action="close-clear:selforder-modal"]')).toBeHidden();
    await expect(picker(k).locator('.selforder-exit')).toBeHidden();

    expect((await answered).status()).toBe(200);
    await expect(picker(k)).toContainText('Order placed');
    // The timer runs again: the kiosk returns to the start by itself.
    await k.waitForURL((u) => u.pathname === '/self-order', { timeout: 10_000 });
  } finally {
    await ctx.close();
  }
});

test('kiosk: a dropped connection ends the wait, offers no second payment and restarts the timer', async ({ browser }) => {
  const { ctx, k } = await kioskAtPicker(browser);
  try {
    await k.route('**/api/self-order/checkout', async (r) => {
      await new Promise((ok) => setTimeout(ok, 5000)); // longer than the reset
      await r.abort('connectionreset');
    });
    await card(k).click();
    await k.waitForTimeout(4500);
    expect(new URL(k.url()).pathname, 'the kiosk reset during the payment').toBe('/self-order/shop');

    await expect(picker(k).getByTestId('kiosk-card-unknown')).toContainText('Do not pay again');
    await expect(picker(k).getByTestId('kiosk-card-waiting')).toBeHidden();
    await expect(card(k)).toBeHidden();
    await expect(picker(k).locator('.selforder-exit')).toBeVisible();
    await k.waitForURL((u) => u.pathname === '/self-order', { timeout: 10_000 });
  } finally {
    await ctx.close();
  }
});

test('kiosk: a refusal ends the wait and lets the customer choose again', async ({ browser }) => {
  const { ctx, k } = await kioskAtPicker(browser);
  try {
    // The till's own picker re-render, as a declined card answers it.
    const html = await (await k.request.get('/api/self-order/checkout')).text();
    await k.route('**/api/self-order/checkout', (r) => r.fulfill({ status: 402, contentType: 'text/html', body: html }));
    await card(k).click();
    await expect(card(k)).toBeVisible();
    await expect(picker(k).getByTestId('kiosk-card-waiting')).toBeHidden();
    await k.waitForURL((u) => u.pathname === '/self-order', { timeout: 10_000 });
  } finally {
    await ctx.close();
  }
});
