import { test, expect } from './fixtures';
import { watchConsole, answerTillConfirm } from './helpers';

// ut-docs#2762 slice 2 + ut-docs#7497: Pair and Forget on /bluetooth-devices
// re-render only the paired-devices card (#bt-paired, UT.refreshRegion), never
// the whole page, and (the dialog standard) never while the dialog is open: a
// pair success keeps #bt-dialog open and the list refreshes once, when it
// closes; Forget closes the dialog and refreshes once. The e2e runner has no
// bluetoothd, so the JSON endpoints are stubbed with page.route — what is
// under test is the page script's handling of a success, not BlueZ. The
// refresh itself is a real GET of the page. A marker on `window` proves no
// reload happened.
test('bluetooth: pair and forget refresh the paired card in place, no page reload', async ({ page }) => {
  const assertClean = watchConsole(page);
  const ok = { status: 200, contentType: 'application/json', body: JSON.stringify({ data: { ok: true }, error: null }) };
  await page.route('**/api/bluetooth-devices/scan', (r) => r.fulfill({
    status: 200, contentType: 'application/json',
    body: JSON.stringify({ data: { devices: [{ address: 'AA:BB:CC:DD:EE:01', name: 'Probe Scanner 2762', icon: 'input-keyboard' }] }, error: null }),
  }));
  await page.route('**/api/bluetooth-devices/pair', (r) => r.fulfill(ok));
  await page.route('**/api/bluetooth-devices/forget', (r) => r.fulfill(ok));

  await page.goto('/bluetooth-devices');
  // Without Bluetooth on the host + and Scan render disabled; the click path
  // is what is tested here, so enable them.
  await page.locator('#bt-new').evaluate((b: HTMLButtonElement) => { b.disabled = false; });
  await page.evaluate(() => { (window as any).__ut2762 = 'still-here'; });

  const dialog = page.locator('#bt-dialog');
  await page.locator('#bt-new').click();
  await expect(dialog).toHaveAttribute('open', '');
  // Pair mode has no Save, and focus lands on Close (nothing to type).
  await expect(dialog.locator('.record-dialog-save')).toHaveCount(0);

  // Opening resets Scan to its server state (disabled here): enable it again.
  await page.locator('#bt-scan-btn').evaluate((b: HTMLButtonElement) => { b.disabled = false; });

  // Pair: the candidate leaves the scan list and the confirmation shows in
  // the dialog, which stays open; the paired card is NOT touched meanwhile.
  await page.locator('#bt-scan-btn').click();
  const candidate = page.locator('#bt-scan-results li', { hasText: 'Probe Scanner 2762' });
  await expect(candidate).toHaveCount(1);
  await page.locator('#bt-paired').evaluate((card) => { card.setAttribute('data-stale', '1'); });
  await candidate.getByRole('button').click();
  await expect(candidate).toHaveCount(0);
  await expect(page.locator('#bt-dialog-msg')).not.toBeEmpty();
  await expect(dialog).toHaveAttribute('open', '');
  await expect(page.locator('#bt-paired[data-stale]')).toHaveCount(1); // no refresh while open

  // Closing flushes the pending refresh once: the card is replaced.
  await dialog.locator('.record-dialog-close').click();
  await expect(dialog).not.toHaveAttribute('open', '');
  await expect(page.locator('#bt-paired[data-stale]')).toHaveCount(0); // card was replaced
  expect(await page.evaluate(() => (window as any).__ut2762), 'page was reloaded').toBe('still-here');

  // Forget: a paired row (planted, since the host has none) opens the same
  // dialog in device mode; Forget asks, closes the dialog and refreshes once,
  // and the confirmation survives the card's refresh.
  await page.locator('#bt-paired').evaluate((card) => {
    const t = document.createElement('table');
    t.id = 'bt-table';
    t.innerHTML = '<tbody><tr class="bt-row" data-address="AA:BB:CC:DD:EE:01" data-record-open="bt-dialog" ' +
      'data-record-action="/api/bluetooth-devices/forget" data-field-name="Probe Scanner 2762" ' +
      'data-field-address="AA:BB:CC:DD:EE:01" data-field-status="connected">' +
      '<td><button type="button" class="record-row-open" data-record-edit>Probe row</button></td></tr></tbody>';
    card.insertBefore(t, card.querySelector('#bt-paired-msg'));
  });
  await page.getByRole('button', { name: 'Probe row' }).click();
  await expect(dialog).toHaveAttribute('open', '');
  await expect(dialog.locator('output[name="address"]')).toHaveText('AA:BB:CC:DD:EE:01');
  await dialog.locator('[data-bt-forget]').click();
  await answerTillConfirm(page, 'confirm');
  await expect(dialog).not.toHaveAttribute('open', '');
  await expect(page.getByRole('button', { name: 'Probe row' })).toHaveCount(0);
  await expect(page.locator('#bt-paired-msg')).not.toBeEmpty();
  expect(await page.evaluate(() => (window as any).__ut2762), 'page was reloaded').toBe('still-here');
  assertClean();
});
