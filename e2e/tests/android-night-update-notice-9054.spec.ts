import { test, expect } from './fixtures';

// ut-docs#9054: an Android till set up before the setup asked is asked once,
// away from the sale screen. The Android shell is a stub.
const SHOTS = process.env.UT_E2E_SHOTS;
const stub = () => {
  const w = window as any;
  w.__state = w.__state || 'needs_reopen';
  w.AndroidKiosk = { nightUpdateState: () => w.__state, openReopenSettings: () => {}, openAppInfo: () => {}, openInstallPermissionSettings: () => {} };
};

test('no Android shell: the notice is never even requested', async ({ page }) => {
  const asked: string[] = [];
  page.on('request', (r) => { if (r.url().includes('night-update-notice')) asked.push(r.url()); });
  await page.goto('/menu', { waitUntil: 'networkidle' });
  expect(asked).toEqual([]);
});

test('shown once on a set-up till, never on the sale screen, and Later is remembered', async ({ page }) => {
  await page.addInitScript(stub);
  const notice = page.getByTestId('night-update-notice');
  await page.goto('/', { waitUntil: 'networkidle' });
  await expect(notice).toHaveCount(0);
  for (const [w, h] of [[800, 1280], [1280, 800]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto('/menu');
    await expect(notice).toBeVisible();
    await expect(notice.getByRole('button', { name: 'Open Android settings' })).toBeVisible();
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/notice-${w}.png` });
    await notice.getByText('The switch is grey?').click();
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/notice-grey-${w}.png` });
  }
  // In-app navigation to the sale screen drops it.
  await page.locator('#ut-page a[href="/"]:visible').first().click();
  await expect(page).toHaveURL(/\/$/);
  await expect(notice).toHaveCount(0);

  await page.goto('/menu');
  await expect(notice).toBeVisible();
  const saved = page.waitForResponse((r) => r.url().includes('/night-update/dismiss'));
  await notice.getByRole('button', { name: 'Later' }).click();
  expect((await saved).status()).toBe(204);
  await expect(notice).toBeHidden();
  await page.goto('/menu', { waitUntil: 'networkidle' });
  await expect(notice).toHaveCount(0);
  for (const [w, h] of [[800, 1280], [1280, 800]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto('/settings#settings-update');
    const block = page.getByTestId('android-night-update');
    await expect(block).toBeVisible();
    await block.scrollIntoViewIfNeeded();
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/settings-${w}.png` });
  }
});
