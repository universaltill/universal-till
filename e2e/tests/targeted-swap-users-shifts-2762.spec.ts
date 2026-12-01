import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { answerTillConfirm } from './helpers';

// ut-docs#2762: a successful save on /users and /shifts used to call
// window.location.reload(), re-rendering the whole shell (a visible
// flash on the till). It now swaps only the changed region
// (UT.refreshRegion, web/public/app.js). The proof that no reload
// happened is a marker set on `window` before the action: a real reload
// gives a fresh window without it.

async function markWindow(page: Page) {
  await page.evaluate(() => { (window as any).__ut2762 = 'still-here'; });
}

async function expectSameWindow(page: Page) {
  expect(await page.evaluate(() => (window as any).__ut2762), 'page was reloaded').toBe('still-here');
}

test('users: create and deactivate update the list in place, no page reload', async ({ page }) => {
  const username = `swap2762_${Date.now()}`;
  await page.goto('/users');
  await markWindow(page);

  // ut-docs#7495: create lives in the record dialog (inside #users-region);
  // a successful write refreshes the region, which closes the dialog.
  await page.locator('#users-new').click();
  const dialog = page.locator('#user-dialog');
  await expect(dialog).toHaveAttribute('open', '');
  const form = page.locator('#user-form');
  await form.locator('input[name="username"]').fill(username);
  await form.locator('input[name="display_name"]').fill('Swap 2762');
  await form.locator('select[name="role"]').selectOption('cashier');
  await dialog.locator('.record-dialog-save').click();

  const row = page.locator('#users-table tr.user-row', { hasText: username });
  await expect(row).toHaveCount(1);
  await expect(page.locator('#user-dialog')).not.toHaveAttribute('open', '');
  await expectSameWindow(page);

  // A row action from the edit dialog: the row re-renders (active ->
  // inactive) and the dialog closes by the same swap.
  await expect(row.locator('td').nth(3)).toContainText('active');
  await row.locator('[data-record-edit]').click();
  await expect(dialog).toHaveAttribute('open', '');
  await dialog.locator('form[data-user-op="active"][data-record-when="active=1"] button[type=submit]').click();
  // Deactivate asks first (ut-docs#7495): confirm in the till's own dialog.
  await answerTillConfirm(page, 'confirm');
  await expect(row.locator('td').nth(3)).toContainText('inactive');
  await expect(dialog).not.toHaveAttribute('open', '');

  // The swapped-in dialog is live again: activate it back.
  await row.locator('[data-record-edit]').click();
  await dialog.locator('form[data-user-op="active"][data-record-when="active=0"] button[type=submit]').click();
  await expect(row.locator('td').nth(3)).not.toContainText('inactive');
  await expectSameWindow(page);
});

test('shifts: open and close swap the page region in place, no page reload', async ({ page }) => {
  await page.goto('/shifts');
  if (await page.locator('#close-shift-form').count()) {
    await page.evaluate(async () => {
      const shiftId = (document.querySelector('#close-shift-form input[name="shift_id"]') as HTMLInputElement).value;
      await fetch('/api/shifts/close', {
        method: 'POST',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: new URLSearchParams({ shift_id: shiftId, closing_cash: '0' }),
      });
    });
    await page.goto('/shifts');
  }
  await markWindow(page);

  await page.locator('#opening-cash').fill('10.00');
  await page.locator('#open-shift-form button[type=submit]').click();
  await expect(page.locator('#close-shift-form')).toBeVisible();
  await expect(page.locator('#open-shift-form')).toHaveCount(0);
  await expect(page.locator('#shift-result')).not.toBeEmpty();
  await expectSameWindow(page);

  // The denomination grid arrived by swap, not page load: its delegated
  // change listener must still build count_protocol.
  await page.locator('#close-shift-form details.catalog-extra summary').first().click();
  const firstDenom = page.locator('#denom-grid .denom-count').first();
  const denom = await firstDenom.getAttribute('data-denom');
  await firstDenom.fill('2');
  await firstDenom.dispatchEvent('change');
  await expect(page.locator('#count-protocol')).toHaveValue(JSON.stringify({ [denom!]: 2 }));

  await page.locator('#closing-cash').fill('10.00');
  await page.locator('#close-shift-form button[type=submit]').click();
  await expect(page.locator('#open-shift-form')).toBeVisible();
  await expect(page.locator('#close-shift-form')).toHaveCount(0);
  await expectSameWindow(page);
});
