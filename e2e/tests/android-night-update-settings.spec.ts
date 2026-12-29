import { test, expect } from './fixtures';

test.describe('Android night update settings block', () => {
  test('shows bridge state, opens the matching permission, and refreshes on return', async ({ page }) => {
    await page.addInitScript(() => {
      let state = 'needs_reopen';
      const calls: string[] = [];
      (window as any).nightCalls = calls;
      (window as any).setNightState = (next: string) => { state = next; };
      (window as any).AndroidKiosk = {
        nightUpdateState: () => state,
        openReopenSettings: () => calls.push('reopen'),
        openInstallPermissionSettings: () => calls.push('install'),
      };
    });
    await page.goto('/settings#settings-update');
    const panel = page.getByTestId('android-night-update');
    await expect(panel).toBeVisible();
    await expect(panel).toContainText('Allow the till to open again after a night update.');
    await expect(panel).toContainText('Switch on Display over other apps');
    await panel.getByRole('button', { name: 'Open Android settings' }).click();
    expect(await page.evaluate(() => (window as any).nightCalls)).toEqual(['reopen']);

    await page.evaluate(() => {
      (window as any).setNightState('needs_install');
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await expect(panel).toContainText('Android needs your OK before Universal Till can install its own updates.');
    await expect(panel.getByRole('button', { name: 'Open Android settings' })).toBeVisible();
    await panel.getByRole('button', { name: 'Open Android settings' }).click();
    expect(await page.evaluate(() => (window as any).nightCalls)).toEqual(['reopen', 'install']);

    await page.evaluate(() => {
      (window as any).setNightState('ready');
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await expect(panel).toContainText('Night updates are on. The till installs a new version by itself and opens again.');
    await expect(panel.getByRole('button')).toHaveCount(0);

    await page.evaluate(() => {
      (window as any).setNightState('unsupported');
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await expect(panel).toContainText('This Android version cannot install updates by itself. A manager installs them with one tap.');
    await expect(panel.getByRole('button')).toHaveCount(0);
  });
});
