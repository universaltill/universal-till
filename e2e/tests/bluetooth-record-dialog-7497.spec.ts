import { test, expect } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#7497: /bluetooth-devices adopts the list/edit dialog standard. The
// e2e runner has no bluetoothd (the page renders its "not available" state),
// so this proves what is identical on every host: New is disabled and says why,
// the empty state does not tell the operator to tap a dead +, the dialog holds
// the scan/pair controls, has no Save, and traps focus. Real pairing needs real
// hardware (a documented gap, as in bluetooth-devices-76.spec.ts).
test.describe('Bluetooth devices list + dialog (ut-docs#7497)', () => {
  test('+ is disabled and describes the notice when there is no Bluetooth', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/bluetooth-devices');
    const add = page.locator('#bt-new');
    await expect(add).toHaveAttribute('aria-label', /.+/);
    await expect(add).toHaveAttribute('title', /.+/);
    if (await add.isDisabled()) {
      // Degraded host: the visible reason is what + points at, and the empty
      // state must not say "tap +".
      await expect(add).toHaveAttribute('aria-describedby', 'bt-state-notice');
      await expect(page.locator('#bt-state-notice')).toBeVisible();
      await expect(page.locator('[data-testid=bt-paired-list]')).not.toContainText('+');
    }
    assertClean();
  });

  test('the pair dialog has no Save, holds Scan, traps focus and closes silently', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/bluetooth-devices');
    // On a degraded host + is disabled; the dialog wiring is what is tested.
    await page.locator('#bt-new').evaluate((b: HTMLButtonElement) => { b.disabled = false; });
    await page.locator('#bt-new').click();
    const dlg = page.locator('#bt-dialog');
    await expect(dlg).toHaveAttribute('open', '');
    await expect(dlg.locator('.record-dialog-save')).toHaveCount(0);
    await expect(dlg.locator('#bt-scan-btn')).toBeVisible();
    // Nothing to type: focus lands on Close, never on Scan (a scan is radio work).
    await expect(dlg.locator('.record-dialog-close')).toBeFocused();
    // The paired-device section is not shown in pair mode.
    await expect(dlg.locator('#bt-device-section')).toBeHidden();
    // Tab stays inside the dialog.
    for (let i = 0; i < 6; i++) await page.keyboard.press('Tab');
    expect(await page.evaluate(() => !!document.activeElement?.closest('#bt-dialog'))).toBe(true);
    // Never dirty: Escape closes without asking, and focus returns to +.
    await page.keyboard.press('Escape');
    await expect(dlg).not.toHaveAttribute('open', '');
    await expect(page.locator('#bt-new')).toBeFocused();
    assertClean();
  });

  test('a paired row opens the device dialog with name and address and a Forget control', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/bluetooth-devices');
    await page.locator('#bt-paired').evaluate((card) => {
      const t = document.createElement('table');
      t.innerHTML = '<tbody><tr class="bt-row" data-address="AA:BB:CC:DD:EE:07" data-record-open="bt-dialog" ' +
        'data-record-action="/api/bluetooth-devices/forget" data-field-name="Probe 7497" ' +
        'data-field-address="AA:BB:CC:DD:EE:07" data-field-status="Connected">' +
        '<td><button type="button" class="record-row-open" data-record-edit>Probe 7497</button></td></tr></tbody>';
      card.insertBefore(t, card.querySelector('#bt-paired-msg'));
    });
    await page.getByRole('button', { name: 'Probe 7497' }).click();
    const dlg = page.locator('#bt-dialog');
    await expect(dlg).toHaveAttribute('open', '');
    await expect(dlg.locator('output[name="name"]')).toHaveText('Probe 7497');
    await expect(dlg.locator('output[name="address"]')).toHaveText('AA:BB:CC:DD:EE:07');
    const forget = dlg.locator('[data-bt-forget]');
    await expect(forget).toBeVisible();
    await expect(forget).toHaveAttribute('aria-label', /.+/);
    await expect(forget).toHaveAttribute('title', /.+/);
    await expect(dlg.locator('#bt-pair-section')).toBeHidden();
    assertClean();
  });
});
