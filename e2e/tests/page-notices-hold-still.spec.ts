import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';

// A tap on a tablet hit the wrong control: a notice at the top of the page went
// away by itself a moment before, and the page moved up under the finger. A
// notice may appear or go only when a page opens or when the person presses it.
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
  ['payment-attention-line-mount', '/ui/payment-attention-line'],
  ['move-approval-notice-mount', '/ui/move-approval-notice'],
] as const;
const URGENT = ['replaced-banner-mount', '/ui/replaced-banner'] as const;

// The played answers: which notices are due now, and how often each was asked.
type Cloud = { due: Set<string>; delay: number };
async function play(page: Page): Promise<Cloud> {
  const c: Cloud = { due: new Set(), delay: 0 };
  for (const [id, path] of [...HELD, URGENT]) {
    await page.route((u) => u.pathname === path, async (route) => {
      const body = c.due.has(id) ? HTML(id) : '';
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
// The page stays open for a while: every timer of these notices (at most 5 minutes) fires.
async function wait11Minutes(page: Page) {
  for (let i = 0; i < 11; i++) { await page.clock.runFor(60_000); await page.waitForTimeout(40); }
  await page.waitForTimeout(200);
}

test.describe('a notice at the top never moves the page by itself', () => {
  test.setTimeout(90_000);
  test.beforeEach(async ({ page }) => { await page.clock.install(); });

  test('a notice that is no longer due stays until the next page opens', async ({ page }) => {
    const c = await play(page);
    HELD.forEach(([id]) => c.due.add(id));
    await page.goto('/shifts');
    for (const [id] of HELD) await expect(held(page, id)).toBeVisible();
    const before = await top(page);
    c.due.clear();
    await wait11Minutes(page);
    for (const [id] of HELD) await expect.soft(held(page, id), id).toBeVisible();
    expect(await top(page)).toBe(before);
    await go(page, '/reports');
    for (const [id] of HELD) await expect.soft(held(page, id), id).toHaveCount(0);
  });

  test('a notice that becomes due waits for the next page', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    const before = await top(page);
    HELD.forEach(([id]) => c.due.add(id));
    await wait11Minutes(page);
    for (const [id] of HELD) await expect.soft(held(page, id), id).toHaveCount(0);
    expect(await top(page)).toBe(before);
    await go(page, '/reports');
    for (const [id] of HELD) await expect.soft(held(page, id), id).toBeVisible();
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

  // Sales rung on a replaced till reach nobody: this one may not wait.
  test('"this till was replaced" appears at once and does not go by itself', async ({ page }) => {
    const c = await play(page);
    await page.goto('/shifts');
    await page.waitForTimeout(300);
    c.due.add(URGENT[0]);
    await page.clock.runFor(61_000);
    await expect(held(page, URGENT[0])).toBeVisible();
    c.due.clear();
    await wait11Minutes(page);
    await expect(held(page, URGENT[0])).toBeVisible();
    await go(page, '/reports');
    await expect(held(page, URGENT[0])).toHaveCount(0);
  });
});
