import { test, expect } from './fixtures';

// The first-boot wizard's Android update button. The server only renders it on
// Android and only before the first operator exists, so /setup is answered here
// with its markup (setupAndroidInstallHTML) and the real android-update.js.
test('setup page installs the Android update from its own button', async ({ page }) => {
  await page.addInitScript(() => {
    const w = window as any;
    w.__installs = 0; w.__opened = 0;
    w.AndroidKiosk = { installUpdate: () => { w.__installs++; }, openInstallPermissionSettings: () => { w.__opened++; } };
  });
  const banner = `<div data-android-setup-update data-downloading="Downloading" data-progress="Loaded %d%%" data-installing="Opening" data-retry="Failed" data-again="Again" data-allowdenied="Denied" data-nobridge="No app"><button type="button" data-android-setup-install>Update now</button><p data-android-setup-msg></p><div data-android-setup-allow hidden><button type="button" data-android-setup-open>Open settings</button></div></div>`;
  await page.route('**/setup', (route) => route.fulfill({
    contentType: 'text/html',
    body: `<!doctype html><script defer src="/public/android-update.js"></script>${banner}`,
  }));
  await page.goto('/setup');
  const w = (k: string) => page.evaluate((key) => (window as any)[key], k);
  const tell = (s: object) => page.evaluate((v) => (window as any).utAndroidUpdate(v), s);
  const button = page.locator('[data-android-setup-install]');
  const msg = page.locator('[data-android-setup-msg]');
  const allow = page.locator('[data-android-setup-allow]');

  await button.click();
  expect(await w('__installs')).toBe(1);
  await expect(button).toBeDisabled();
  await expect(msg).toHaveText('Downloading');

  await tell({ state: 'downloading', percent: 40 });
  await expect(msg).toHaveText('Loaded 40%');

  await tell({ state: 'needs_permission' });
  await expect(allow).toBeVisible();
  await page.locator('[data-android-setup-open]').click();
  expect(await w('__opened')).toBe(1);
  await tell({ state: 'permission_granted' });
  await expect(allow).toBeHidden();
  expect(await w('__installs')).toBe(2);

  await tell({ state: 'failed' });
  await expect(msg).toHaveText('Failed');
  await expect(button).toBeEnabled();

  expect(new URL(page.url()).pathname).toBe('/setup');

  await page.evaluate(() => { delete (window as any).AndroidKiosk; });
  await button.click();
  await expect(msg).toHaveText('No app');
});
