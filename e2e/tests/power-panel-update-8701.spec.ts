import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { ADMIN_PIN, ensureOperator, markTourDone, openPhoneDrawer, setOskMode, userIdByUsername, watchConsole } from './helpers';

// ut-docs#8701 (ADR-0290): the Power panel always shows End of day and where
// the update stands; Update and close / turn off are there when an update is
// ready; a tap right after typing the PIN is answered in sight. Own till:
// run-till-power.sh (sign-in on, v1.0.0, a fake release server offering
// v1.1.0 whose download can never work).

const FAKE = 'http://127.0.0.1:8115';
const CASHIER_PIN = '135790';
const byId = (page: Page, id: string) => page.locator(`[data-testid="${id}"]`);
const line = (page: Page) => byId(page, 'power-update-line');

test.beforeEach(async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
});

// What the release server answers from now on, and the till asks it.
async function release(page: Page, mode: 'ok' | 'current' | 'down') {
  expect((await page.request.post(`${FAKE}/_mode?m=${mode}`)).ok()).toBe(true);
  expect((await page.request.post('/api/update/check')).ok()).toBe(true);
}

async function openPanel(page: Page) {
  await byId(page, 'nav-power').scrollIntoViewIfNeeded();
  await byId(page, 'nav-power').click();
  await expect(byId(page, 'power-panel-content')).toBeVisible();
}

test('up to date, a newer version, and no answer: the panel always says which', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'current');
  await page.goto('/settings');
  await openPanel(page);
  await expect(line(page)).toHaveText('The till is up to date (version 1.0.0).');
  await expect(byId(page, 'power-eod')).toBeVisible();
  await expect(page.locator('[data-power-action="update"]')).toHaveCount(0);

  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  await expect(line(page)).toHaveText('Version 1.1.0 is ready. This till has version 1.0.0.');
  await expect(byId(page, 'power-update-close')).toBeVisible();

  // A failed look keeps what the till already knows: the update stays offered.
  await release(page, 'down');
  await page.goto('/settings');
  await openPanel(page);
  await expect(line(page)).toHaveAttribute('data-update-state', 'ready');
});

test('End of day opens the day-end report and the panel is gone', async ({ page }) => {
  const assertClean = watchConsole(page);
  await ensureOperator(page);
  await page.goto('/settings');
  await openPanel(page);
  await byId(page, 'power-eod').click();
  await expect(page).toHaveURL(/\/reports\?tab=eod/);
  await expect(page.locator('#power-panel')).toBeHidden();
  await expect(page.locator('#ut-scrim')).toBeHidden();
  assertClean();
});

test('Update and close that cannot install says so, and the till stays usable', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  await byId(page, 'power-pin').fill(ADMIN_PIN);
  await byId(page, 'power-update-close').click();
  await expect(page.locator('#ut-confirm')).toContainText('Install version 1.1.0 and then close the app?');
  await expect(page.locator('#ut-confirm[data-armed]')).toBeVisible();
  await byId(page, 'till-confirm-ok').click();
  await expect(page.locator('#power-msg.error')).toContainText('The till stays open', { timeout: 30_000 });
  await expect(byId(page, 'power-close')).toBeEnabled();
  expect((await page.request.get('/healthz')).ok()).toBe(true);
  // Opening the panel again still says why.
  await byId(page, 'power-panel-close').click();
  await openPanel(page);
  await expect(byId(page, 'power-update-failed')).toBeVisible();
});

// A tap on an action seemed to do nothing: with the on-screen keyboard open the
// panel's top left the screen, and the answer ("Enter a manager PIN") stood at
// the panel's end, out of sight.
for (const vp of [{ width: 1280, height: 800 }, { width: 1024, height: 600 }, { width: 360, height: 740 }]) {
  test(`touch, on-screen keyboard, ${vp.width}x${vp.height}: the first tap after the PIN asks the question`, async ({ browser, baseURL }) => {
    const ctx = await browser.newContext({ baseURL, viewport: vp, hasTouch: true, reducedMotion: 'reduce' });
    const page = await ctx.newPage();
    await ensureOperator(page);
    await setOskMode(page, 'on');
    try {
      await release(page, 'ok');
      await page.goto('/settings');
      if (vp.width <= 480) await openPhoneDrawer(page);
      await byId(page, 'nav-power').tap();
      await expect(byId(page, 'power-panel-content')).toBeVisible();
      await byId(page, 'power-pin').tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      for (const d of ADMIN_PIN) await page.locator('#osk button', { hasText: new RegExp(`^${d}$`) }).first().tap();
      await expect(byId(page, 'power-pin')).toHaveValue(ADMIN_PIN);

      // The whole panel is above the keyboard...
      const box = (await page.locator('#power-panel').boundingBox())!;
      const osk = (await page.locator('#osk').boundingBox())!;
      expect(box.y).toBeGreaterThanOrEqual(0);
      expect(box.y + box.height, 'panel ends above the keyboard').toBeLessThanOrEqual(osk.y + 1);

      // ...its answers stay in sight...
      await byId(page, 'power-pin').evaluate((el) => { (el as HTMLInputElement).value = ''; });
      await byId(page, 'power-restart').tap();
      await expect(page.locator('#power-msg')).toHaveText(/Enter a manager PIN/);
      await expect(page.locator('#power-msg')).toBeInViewport({ ratio: 1 });
      await byId(page, 'power-pin').fill(ADMIN_PIN);

      // ...and one real tap, at the point the operator sees, is enough.
      const btn = byId(page, 'power-update-close');
      await btn.evaluate((el) => el.scrollIntoView({ block: 'nearest' }));
      const b = (await btn.boundingBox())!;
      await page.touchscreen.tap(b.x + b.width / 2, b.y + b.height / 2);
      await expect(page.locator('#ut-confirm')).toBeVisible();
      await byId(page, 'till-confirm-cancel').tap();
      await expect(byId(page, 'power-pin')).toHaveValue(ADMIN_PIN);
    } finally {
      await page.goto('/'); // the open panel's scrim would cover the Settings form
      await setOskMode(page, 'auto');
      await ctx.close();
    }
  });
}

test('mouse: the first click after the PIN asks the question', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  await byId(page, 'power-pin').click();
  await page.keyboard.type(ADMIN_PIN);
  const b = (await byId(page, 'power-update-close').boundingBox())!;
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
  await expect(page.locator('#ut-confirm')).toBeVisible();
});

test('a cashier reads that a manager closes the day, and sees the update line', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'ok');
  const username = `power8701${Date.now().toString(36)}`;
  expect((await page.request.post('/api/users', { form: { username, display_name: 'Power 8701', role: 'cashier' } })).ok()).toBe(true);
  await page.goto('/users');
  const id = await userIdByUsername(page, username);
  expect((await page.request.post(`/api/users/${id}/pin`, { form: { pin: CASHIER_PIN } })).ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  await page.goto('/login');
  for (const d of CASHIER_PIN) await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
  await page.locator('button[type=submit].pin-key').click();
  await page.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(page);
  await openPanel(page);
  await expect(byId(page, 'power-eod')).toHaveCount(0);
  await expect(byId(page, 'power-eod-manager')).toContainText('only a manager can close the day');
  await expect(line(page)).toHaveAttribute('data-update-state', 'ready');
});
