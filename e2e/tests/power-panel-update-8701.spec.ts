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
  await ensureOperator(page); // only a manager changes the setting
  expect((await page.request.post('/api/settings/power-pin', { form: { value: 'on' } })).status()).toBe(204);
});

test.afterEach(async ({ page }) => {
  await page.request.post('/api/settings/power-pin', { form: { value: '' } }).catch(() => undefined);
});

// What the release server answers from now on, and the till asks it.
async function release(page: Page, mode: 'ok' | 'current' | 'down' | 'nofile') {
  // Automatic updates off: else the till starts to fetch by itself some time
  // after it started, and the panel rightly says "Getting version ...".
  expect((await page.request.post('/api/settings/update-schedule')).ok()).toBe(true);
  expect((await page.request.post(`${FAKE}/_mode?m=${mode}`)).ok()).toBe(true);
  expect((await page.request.post('/api/update/check')).ok()).toBe(true);
}

// The update buttons open the one update popup, with the PIN typed in the panel.
const pop = (page: Page) => byId(page, 'update-progress');
async function updateAndClose(page: Page) {
  await byId(page, 'power-pin').fill(ADMIN_PIN);
  await byId(page, 'power-update-close').click();
  await expect(byId(page, 'update-text')).toContainText('Install version 1.1.0 and then close the app?');
  await expect(byId(page, 'update-pin')).toBeHidden();
  await byId(page, 'update-go').click();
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
  await expect(page.locator('#power-panel [data-update-open]')).toHaveCount(0);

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

// ut-docs#8981: v0.46.3 came out before its Mac file. Not offered, not "up to
// date", and never the failed install the shop saw.
test('a newer version without this till\'s file is not offered, and the till says so', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'nofile');
  expect(await (await page.request.post('/api/update/check')).text()).toContain('Version 1.1.0 is not ready for this computer yet.');
  await page.goto('/settings');
  await expect(page.locator('#sb-update-btn')).toHaveCount(0);
  await openPanel(page);
  await expect(line(page)).toHaveText('Version 1.1.0 is out, but it is not ready for this computer yet. The till keeps looking.');
  await expect(page.locator('#power-panel [data-update-open]')).toHaveCount(0);

  await release(page, 'ok'); // the file has arrived
  await page.goto('/settings');
  await expect(page.locator('#sb-update-btn')).toBeVisible();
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
  await updateAndClose(page);
  await expect(byId(page, 'update-error')).toContainText('The till stays open', { timeout: 30_000 });
  expect((await page.request.get('/healthz')).ok()).toBe(true);
  // The panel still says why.
  await byId(page, 'update-close').click();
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
      await expect(byId(page, 'update-go')).toBeVisible();
      await expect(byId(page, 'update-pin')).toBeHidden();
      await byId(page, 'update-later').tap();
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
  // The click opened the on-screen keyboard, which then brings the button into
  // sight; before that the button's place on the screen is a digit key.
  await expect.poll(async () => {
    const osk = await page.locator('#osk.osk-open').boundingBox();
    const btn = await byId(page, 'power-update-close').boundingBox();
    return !!btn && (!osk || btn.y + btn.height <= osk.y);
  }).toBe(true);
  const b = (await byId(page, 'power-update-close').boundingBox())!;
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
  await expect(byId(page, 'update-go')).toBeVisible();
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

// The till's answers are played back here (this till's own update can never
// succeed): what the panel does once the new version runs.
async function playUpdate(page: Page, then: string, states: (object | number)[]) {
  await page.route('**/api/power/update', (r) => r.fulfill({ json: { data: { updating: true, version: '1.1.0', then, downloads: false }, error: null } }));
  await page.route('**/api/power/update-status', (r) => {
    const s = states.length > 1 ? states.shift()! : states[0];
    return typeof s === 'number' ? r.fulfill({ status: s, body: '{}' }) : r.fulfill({ json: { data: s, error: null } });
  });
  await updateAndClose(page);
}

test('the new version runs but does not close: the popup says so and can be closed', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  await playUpdate(page, 'close', [{ state: 'updating', running_version: '1.0.0' }, { state: 'idle', running_version: '1.1.0' }]);
  await expect(byId(page, 'update-text')).toContainText('the till was not closed', { timeout: 15_000 });
  await byId(page, 'update-close').click();
  await expect(pop(page)).toBeHidden();
});

test('a restart too quick to notice still ends the wait', async ({ page }) => {
  await ensureOperator(page);
  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  await page.route('**/api/power/update', (r) => r.fulfill({ json: { data: { updating: true, version: '1.1.0', then: 'restart' }, error: null } }));
  await page.route('**/api/power/update-status', (r) => r.fulfill({ json: { data: { state: 'idle', running_version: '1.1.0' }, error: null } }));
  await byId(page, 'power-pin').fill(ADMIN_PIN);
  await byId(page, 'power-update-restart').click();
  await byId(page, 'update-go').click();
  await expect(byId(page, 'update-text')).toContainText('Updated to version 1.1.0');
  await expect(pop(page)).toBeHidden({ timeout: 15_000 }); // reloaded
});

// The footer: one press, the real answer of this till, and its real failure.
test('the footer button opens the same popup and a failed download says so', async ({ page }) => {
  await ensureOperator(page);
  await page.request.post('/api/pos/reset');
  await release(page, 'ok');
  await page.goto('/settings');
  await page.locator('#sb-update-btn').click();
  await expect(byId(page, 'update-text')).toContainText('Install version 1.1.0 now? The till restarts');
  await expect(byId(page, 'update-pin')).toBeHidden(); // a signed-in manager is not asked again
  await byId(page, 'update-go').click();
  await expect(byId(page, 'update-retry')).toBeVisible({ timeout: 30_000 });
  await expect(byId(page, 'update-error')).not.toBeEmpty();
  await byId(page, 'update-close').click();
  await expect(pop(page)).toBeHidden();
  await page.getByTestId('settings-update-open').evaluate((b) => (b as HTMLElement).click());
  await expect(byId(page, 'update-go')).toBeVisible(); // the till is usable, the next try is one press away
});

for (const size of [{ width: 1280, height: 720 }, { width: 1024, height: 600 }]) {
  test(`End of day shows the Run button at once (${size.width}x${size.height})`, async ({ page }) => {
    await page.setViewportSize(size);
    await ensureOperator(page);
    await page.goto('/settings');
    await openPanel(page);
    await byId(page, 'power-eod').click();
    await expect(page.locator('#report-tab-eod')).toHaveClass(/\bactive\b/);
    const run = page.locator('[hx-post="/api/reports/eod/run"]');
    await expect(run).toBeInViewport({ ratio: 1 });
    // Not under the status bar: the middle of the button answers.
    expect(await run.evaluate((el) => {
      const r = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
    })).toBe(true);
  });
}

// This till's download server never answers (run-till-power.sh): no internet.
async function updateWithoutInternet(page: Page) {
  await ensureOperator(page);
  await page.request.post('/api/pos/reset');
  await release(page, 'ok');
  await page.goto('/settings');
  await openPanel(page);
  // Until the till has accepted the update it refuses a scan (no line is added).
  const accepted = page.waitForResponse('**/api/power/update');
  await updateAndClose(page);
  expect((await accepted).ok()).toBe(true);
  await expect(pop(page)).toHaveAttribute('aria-busy', 'true');
}

test('no internet: the popup says so within seconds and the till stays open', async ({ page }) => {
  await updateWithoutInternet(page);
  await expect(byId(page, 'update-error')).toContainText(/update server does not answer.*The till stays open/, { timeout: 15_000 });
  await expect(byId(page, 'update-close')).toBeVisible();
});

test('a sale rung up while the update is fetched goes through and stops the update', async ({ page }) => {
  await updateWithoutInternet(page);
  const sale = await page.request.post('/api/pos/scan', { form: { code: '5000000000012', qty: '1' } });
  expect(sale.ok(), await sale.text()).toBe(true);
  await expect(byId(page, 'update-error')).toContainText('A sale was started', { timeout: 8_000 });
  await page.request.post('/api/pos/reset');
});
