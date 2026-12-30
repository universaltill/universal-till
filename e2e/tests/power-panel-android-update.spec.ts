import { test, expect } from './fixtures';
import { ADMIN_PIN, ensureOperator } from './helpers';

// Power panel Android update uses the shared updater and native bridge.
// Plant the Android action in this browser test (the e2e server runs on Linux).
async function plantAndroidAction(page: import('@playwright/test').Page) {
  await page.evaluate(() => {
    const c = document.getElementById('power-panel-content')!;
    const actions = c.querySelector('.power-actions')!;
    const b = document.createElement('button');
    b.type = 'button';
    b.className = 'btn primary power-action';
    b.dataset.powerAction = 'android-update';
    b.dataset.testid = 'power-update-android';
    b.dataset.confirmQ = 'Install version 1.1.0 and close the app?';
    b.dataset.confirmOk = 'Update now';
    b.textContent = 'Update and close';
    actions.prepend(b);
  });
}

async function openPanel(page: import('@playwright/test').Page) {
  await page.goto('/settings');
  await page.locator('[data-testid="nav-power"]').click();
  await expect(page.locator('[data-testid="power-panel-content"]')).toBeVisible();
  await plantAndroidAction(page);
}

test('Android Power update calls the shared installer and handles refusals', async ({ page }) => {
  await ensureOperator(page);
  expect((await page.request.post('/api/settings/power-pin', { form: { value: 'on' } })).status()).toBe(204);
  await page.addInitScript(() => {
    (window as any).__installCalls = 0;
    (window as any).AndroidKiosk = { installUpdate: () => { (window as any).__installCalls++; } };
  });
  let status = 200;
  await page.route('**/api/update/android-install', async (route) => {
    await route.fulfill({ status, contentType: 'application/json', body: JSON.stringify({ data: {}, error: null }) });
  });

  await openPanel(page);
  const button = page.getByTestId('power-update-android');
  const pin = page.getByTestId('power-pin');
  await pin.fill(ADMIN_PIN);
  await button.click();
  await page.locator('#ut-confirm[data-armed]').waitFor();
  await page.getByTestId('till-confirm-ok').click();
  await expect.poll(() => page.evaluate(() => (window as any).__installCalls)).toBe(1);
  await expect(button).toBeDisabled();

  await page.evaluate(() => document.dispatchEvent(new CustomEvent('ut:android-update', { detail: { state: 'failed' } })));
  await expect(button).toBeEnabled();

  status = 403;
  await pin.fill(ADMIN_PIN);
  await button.click();
  await page.locator('#ut-confirm[data-armed]').waitFor();
  await page.getByTestId('till-confirm-ok').click();
  await expect(page.getByTestId('power-msg')).toContainText('Incorrect PIN or not authorized.');
  expect(await page.evaluate(() => (window as any).__installCalls)).toBe(1);

  status = 409;
  await pin.fill(ADMIN_PIN);
  await button.click();
  await page.locator('#ut-confirm[data-armed]').waitFor();
  await page.getByTestId('till-confirm-ok').click();
  await expect(page.getByTestId('power-msg')).toContainText('A sale or order is still open');
  await expect(button).toBeEnabled();
  expect(await page.evaluate(() => (window as any).__installCalls)).toBe(1);
});
