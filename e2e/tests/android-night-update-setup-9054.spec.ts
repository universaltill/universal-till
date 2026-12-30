import { test, expect, type Page } from '@playwright/test';

// ut-docs#9054: on Android the first setup asks for what a silent night update
// needs. The Android shell is a stub here; own till that stays at first boot.
const SHOTS = process.env.UT_E2E_SHOTS;

async function androidShell(page: Page, state: string) {
  await page.addInitScript((first) => {
    const w = window as any;
    w.__state = first; w.__calls = [];
    w.AndroidKiosk = {
      nightUpdateState: () => w.__state,
      openReopenSettings: () => w.__calls.push('reopen'),
      openInstallPermissionSettings: () => w.__calls.push('install'),
      openAppInfo: () => w.__calls.push('info'),
    };
  }, state);
}
const back = (page: Page, state: string) => page.evaluate((s) => {
  (window as any).__state = s;
  document.dispatchEvent(new Event('visibilitychange'));
}, state);
const next = (page: Page, n: number) => page.locator(`[data-step="${n}"] [data-next]`);

for (const size of [{ width: 800, height: 1280 }, { width: 1280, height: 800 }]) {
  test(`Android setup asks, helps with the grey switch and sees the permission (${size.width}x${size.height})`, async ({ page }) => {
    await page.setViewportSize(size);
    await androidShell(page, 'needs_reopen');
    await page.goto('/setup?lang=en');
    await next(page, 1).click();
    const step = page.locator('[data-step="10"]');
    await expect(step).toBeVisible();
    await expect(step.locator('h1')).toHaveText('Let this till update itself at night');
    await expect(next(page, 10)).toHaveText('Later');
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-${size.width}.png` });

    await step.getByRole('button', { name: 'Open Android settings' }).click();
    await back(page, 'needs_reopen'); // the switch was grey
    await expect(step.locator('li').first()).toBeVisible();
    for (const b of [next(page, 10), step.getByRole('button', { name: 'Open App info' })]) await expect(b).toBeInViewport({ ratio: 1 });
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-grey-${size.width}.png` });
    await step.getByRole('button', { name: 'Open App info' }).click();

    await back(page, 'needs_install');
    await expect(step).toContainText('Allow from this source');
    await expect(step.locator('details')).toBeHidden();
    await step.getByRole('button', { name: 'Open Android settings' }).click();
    expect(await page.evaluate(() => (window as any).__calls)).toEqual(['reopen', 'info', 'install']);

    // No event at all (split screen): the page still notices.
    await page.evaluate(() => { (window as any).__state = 'ready'; });
    await expect(step).toContainText('Night updates are on.');
    await expect(next(page, 10)).toHaveText('Next');
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-ready-${size.width}.png` });
    await next(page, 10).click();
    await expect(page.locator('[data-step="2"]')).toBeVisible();
    await expect(page.locator('input[name=night_update_asked]')).toHaveValue('1');
  });
}

test('Later goes on, also offline', async ({ page, context }) => {
  await androidShell(page, 'needs_reopen');
  await page.goto('/setup?lang=en');
  await context.setOffline(true);
  await next(page, 1).click();
  await next(page, 10).click();
  await expect(page.locator('[data-step="2"]')).toBeVisible();
  await context.setOffline(false);
});

for (const [name, state] of [['no Android shell', null], ['a store build', ''], ['an old Android', 'unsupported'], ['nothing missing', 'ready']] as const) {
  test(`the step is not shown: ${name}`, async ({ page }) => {
    if (state !== null) await androidShell(page, state);
    await page.goto('/setup?lang=en');
    await next(page, 1).click();
    await expect(page.locator('[data-step="2"]')).toBeVisible();
    await expect(page.locator('[data-step="10"]')).toBeHidden();
    await expect(page.locator('input[name=night_update_asked]')).toHaveValue('0');
  });
}
