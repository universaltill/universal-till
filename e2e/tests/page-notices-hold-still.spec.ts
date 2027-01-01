import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';

// A tap on a tablet hit the wrong control: a notice at the top of the page went
// away by itself a moment before, and the page moved up under the finger. A
// notice may appear or go only when a page opens, when the person presses it, or
// when nobody has touched the till for a minute and no sale or dialog is open.
//
// The notices' answers are played by the test (page.route), the page, htmx and
// the shell are the real ones. The clock is Playwright's, so the minutes a page
// stays open pass at once.

const HTML = (id: string) => `<div data-testid="held-${id}" class="pairing-notice"><span class="pairing-notice-text">Notice ${id}</span><button type="button" data-testid="own-${id}">x</button></div>`;

// Every notice above the page that comes from an answer of the server.
const HELD = [
  ['pairing-notice-mount', '/ui/pairing-notice'],
  ['join-notice-mount', '/ui/join-notice'],
  ['test-shop-banner-mount', '/ui/test-shop-chip'],
  ['shop-name-notice-mount', '/ui/shop-name-notice'],
  ['notice-read-banner-mount', '/ui/notice-read-banner'],
  ['shop-details-notice-mount', '/ui/shop-details-notice'],
  ['move-approval-notice-mount', '/ui/move-approval-notice'],
] as const;
const URGENT = [
  ['replaced-banner-mount', '/ui/replaced-banner'],
  ['payment-attention-line-mount', '/ui/payment-attention-line'],
] as const;

// The played answers: which notices are due now, and how often each was asked.
type Cloud = { due: Set<string>; delay: number };
async function play(page: Page): Promise<Cloud> {
  const c: Cloud = { due: new Set(), delay: 0 };
  for (const [id, path] of [...HELD, ...URGENT]) {
    await page.route((u) => u.pathname === path, async (route) => {
      // With nothing waiting, the pairing answer still carries its stream's marker.
      const body = c.due.has(id) ? HTML(id) : id === 'pairing-notice-mount' ? '<span hidden></span>' : '';
      if (c.delay) await new Promise((r) => setTimeout(r, c.delay));
      await route.fulfill({ status: 200, contentType: 'text/html; charset=utf-8', body }).catch(() => {});
    });
  }
  return c;
}
const top = (page: Page) => page.evaluate(() => document.querySelector('main')!.getBoundingClientRect().top);
const held = (page: Page, id: string) => page.getByTestId(`held-${id}`);

// Opens a page the way the rail does: inside the shell, without a full load.
async function go(page: Page, path: string) {
  await page.evaluate((p) => {
    const a = document.createElement('a');
    a.href = p; a.id = 'e2e-go'; a.textContent = 'go';
    document.querySelector('main')!.prepend(a);
    (window as any).htmx.process(a);
    a.click();
  }, path);
  await expect(page).toHaveURL(new RegExp(path.replace('/', '\\/') + '$'));
  await expect(page.locator('#e2e-go')).toHaveCount(0);
}
// Eleven minutes pass. A person at work touches the page every half minute.
async function minutes(page: Page, n: number, working: boolean) {
  for (let i = 0; i < n * 2; i++) {
    if (working) await touch(page);
    await page.clock.runFor(30_000);
    await page.waitForTimeout(40);
  }
  await page.waitForTimeout(200);
}
// A short press on nothing.
const touch = (page: Page) => page.evaluate(() => {
  for (const t of ['pointerdown', 'pointerup']) document.body.dispatchEvent(new PointerEvent(t, { bubbles: true, pointerType: 'touch' }));
});

test.describe('a notice at the top never moves the page under a finger', () => {
  test.setTimeout(90_000);
  test.beforeEach(async ({ page }) => { await page.clock.install(); });

  test('while a person works: one that is over goes blank in its place, its room closes later', async ({ page }) => {
    const c = await play(page);
    HELD.forEach(([id]) => c.due.add(id));
    await page.goto('/shifts');
    for (const [id] of HELD) await expect(held(page, id)).toBeVisible();
    const before = await top(page);
    c.due.clear();
    await minutes(page, 11, true);
    for (const [id] of HELD) await expect.soft(held(page, id), id).toBeHidden();
    expect(await top(page)).toBe(before);
    await go(page, '/reports');
    for (const [id] of HELD) await expect.soft(held(page, id), id).toHaveCount(0);
    expect(await top(page)).toBeLessThan(before);
  });

  test('while a person works a new one waits for the next page', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    const before = await top(page);
    HELD.forEach(([id]) => c.due.add(id));
    await minutes(page, 11, true);
    for (const [id] of HELD) await expect.soft(held(page, id), id).toHaveCount(0);
    expect(await top(page)).toBe(before);
    await go(page, '/reports');
    for (const [id] of HELD) await expect.soft(held(page, id), id).toBeVisible();
  });

  test('after a quiet minute a new one appears on the idle sale screen, and goes when it is over', async ({ page }) => {
    const c = await play(page);
    await page.goto('/');
    await page.waitForTimeout(300);
    c.due.add('pairing-notice-mount');
    await page.clock.runFor(50_000);
    await page.waitForTimeout(150);
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
    await page.clock.runFor(20_000);
    await expect(held(page, 'pairing-notice-mount')).toBeVisible();
    c.due.clear();
    await minutes(page, 1, false);
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
  });

  test('a quiet minute does not count while a sale or a dialog is open', async ({ page }) => {
    const c = await play(page);
    await page.goto('/');
    await page.waitForTimeout(300);
    await page.locator('#buttons button, .pos-button, [data-item-id]').first().click();
    await expect(page.locator('#basket-lines .line-item')).toHaveCount(1);
    c.due.add('pairing-notice-mount');
    await minutes(page, 3, false);
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
    // The sale ends (the till is shared with the next tests).
    await page.evaluate(() => (window as any).htmx.ajax('POST', '/api/pos/reset', { target: '#basket', swap: 'outerHTML' }));
    await expect(page.locator('#basket-lines .line-item')).toHaveCount(0);
    await page.evaluate(() => {
      const d = document.createElement('dialog'); d.id = 'e2e-dialog'; d.textContent = 'x';
      document.body.append(d); d.show();
    });
    await minutes(page, 3, false);
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
    await page.evaluate(() => document.getElementById('e2e-dialog')!.remove());
    await minutes(page, 2, false);
    await expect(held(page, 'pairing-notice-mount')).toBeVisible();
  });

  test('each notice is asked once as the first page opens', async ({ page }) => {
    const asked: string[] = [];
    page.on('request', (r) => { asked.push(new URL(r.url()).pathname); });
    const c = await play(page);
    HELD.forEach(([id]) => c.due.add(id));
    await page.goto('/shifts');
    for (const [id] of HELD) await expect(held(page, id)).toBeVisible();
    await page.waitForTimeout(300);
    for (const [, path] of [...HELD, ...URGENT]) expect.soft(asked.filter((a) => a === path), path).toHaveLength(1);
  });

  test('a slow till: an answer later than 2 s is shown as the next page opens', async ({ page }) => {
    const c = await play(page);
    c.due.add('join-notice-mount');
    c.delay = 600;
    const answer = page.waitForResponse((r) => r.url().includes('/ui/join-notice'));
    await page.goto('/shifts');
    await page.clock.runFor(3000);
    await answer;
    await page.waitForTimeout(150);
    await expect(held(page, 'join-notice-mount')).toHaveCount(0);
    c.delay = 20_000; // the next page cannot get an answer of its own in time
    await go(page, '/reports');
    await expect(held(page, 'join-notice-mount')).toBeVisible({ timeout: 1000 });
  });

  test('a reminder is not carried onto a page it is not meant for', async ({ page }) => {
    const c = await play(page);
    c.due.add('shop-details-notice-mount');
    await page.goto('/shifts');
    await expect(held(page, 'shop-details-notice-mount')).toBeVisible();
    c.delay = 20_000; // no help from the server
    await go(page, '/');
    await touch(page);
    await expect(held(page, 'shop-details-notice-mount')).toHaveCount(0, { timeout: 1000 });
  });

  // The reported case: shown on one page, not meant for Settings. It goes as
  // Settings opens, not minutes later.
  test('a notice not meant for the next page goes as that page opens', async ({ page }) => {
    const c = await play(page);
    c.due.add('shop-details-notice-mount');
    await page.goto('/shifts');
    await expect(held(page, 'shop-details-notice-mount')).toBeVisible();
    c.due.clear();
    await go(page, '/settings');
    await expect(held(page, 'shop-details-notice-mount')).toHaveCount(0, { timeout: 3000 });
  });

  test('an answer that comes after the person touched the page changes nothing', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    await page.clock.runFor(301_000); // its last answer is too old: the next page asks
    c.due.add('shop-details-notice-mount');
    c.delay = 500;
    await go(page, '/reports');
    const before = await top(page);
    const answer = page.waitForResponse((r) => r.url().includes('/ui/shop-details-notice'));
    await page.locator('main h1, main h2').first().click();
    await answer;
    await page.waitForTimeout(200);
    await expect(held(page, 'shop-details-notice-mount')).toHaveCount(0);
    expect(await top(page)).toBe(before);
  });

  test('an answer that comes long after the page opened changes nothing', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    await page.clock.runFor(301_000); // its last answer is too old: the next page asks
    c.due.add('shop-details-notice-mount');
    c.delay = 800;
    const asked = page.waitForRequest((r) => r.url().includes('/ui/shop-details-notice'));
    const answer = page.waitForResponse((r) => r.url().includes('/ui/shop-details-notice'));
    await go(page, '/reports');
    await asked;
    await page.clock.runFor(3000);
    await answer;
    await page.waitForTimeout(200);
    await expect(held(page, 'shop-details-notice-mount')).toHaveCount(0);
  });

  test('a pairing request pushed to an open page waits for the next page', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    c.due.add('pairing-notice-mount');
    await page.locator('main h1, main h2').first().click(); // an unrelated press just before
    await page.evaluate(() => (window as any).htmx.trigger(document.body, 'tills-changed', { pushed: true }));
    await page.waitForTimeout(700);
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
    await go(page, '/reports');
    await expect(held(page, 'pairing-notice-mount')).toBeVisible();
  });

  test("the person's own press takes a notice away at once", async ({ page }) => {
    const c = await play(page);
    c.due.add('pairing-notice-mount');
    await page.goto('/shifts');
    await page.clock.runFor(5000);
    c.due.clear();
    await page.getByTestId('own-pairing-notice-mount').click();
    // What the server's answer to Approve or Deny does.
    await page.evaluate(() => (window as any).htmx.trigger(document.body, 'tills-changed'));
    await expect(held(page, 'pairing-notice-mount')).toHaveCount(0);
  });

  // Money: these may not wait for a page, but they wait for the finger.
  for (const [id] of URGENT) {
    test(`urgent ${id}: appears on the open sale screen, never under a finger`, async ({ page }) => {
      const c = await play(page);
      await page.goto('/');
      await page.waitForTimeout(300);
      await page.clock.runFor(5000);
      const before = await top(page);
      await page.evaluate(() => document.body.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true, pointerType: 'touch' })));
      c.due.add(id);
      await page.clock.runFor(15_000);
      await page.evaluate(() => (window as any).htmx.trigger(document.querySelector('[data-page-notice="urgent"][id$="-mount"]'), 'ut:page-shown'));
      await page.evaluate((i) => (window as any).htmx.trigger(document.getElementById(i), 'ut:page-shown'), id);
      await page.waitForTimeout(300);
      await expect(held(page, id)).toHaveCount(0); // the finger is down
      expect(await top(page)).toBe(before);
      await page.evaluate(() => document.body.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'touch' })));
      await page.clock.runFor(2500);
      await expect(held(page, id)).toBeVisible();
      // Over while a person works: blank in its place, then the room closes.
      const shown = await top(page);
      c.due.clear();
      await minutes(page, 2, true);
      await expect(held(page, id)).toBeHidden();
      expect(await top(page)).toBe(shown);
      await minutes(page, 3, false);
      await expect(held(page, id)).toHaveCount(0);
    });
  }
});
