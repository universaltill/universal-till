import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { createTable, deactivateAllTables, drainParkedOrders, watchConsole, answerTillConfirm } from './helpers';

// Tester #7496: an occupied table's row keeps QR + "Free table" on the row
// (data-card-keep), tapping Free table does not open the record dialog, asks
// first, and frees the table.
const A = 'E2E Occ 7496';

test.beforeEach(async ({ page }) => {
  await drainParkedOrders(page.request);
  await page.goto('/tables');
  await deactivateAllTables(page);
  await page.goto('/tables');
  await createTable(page, A);
});
test.afterEach(async ({ page }) => {
  await drainParkedOrders(page.request);
  await deactivateAllTables(page);
});

async function parkOnTable(page: Page, table: string, label: string) {
  await page.goto('/');
  await page.locator('.scan-row input[name="code"]').fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await page.getByTestId('table-picker-open').click();
  await page.locator('.table-picker-option', { hasText: table }).click();
  await page.locator('.tender-default-footer button', { hasText: 'Hold Sale' }).click();
  await page.locator('#hold-label-input').fill(label);
  await page.locator('#hold-modal button[type=submit]').click();
  await expect(page.locator('#hold-modal')).toBeHidden();
}

for (const vp of [{ w: 1024, h: 600, l: 'en' }, { w: 1280, h: 800, l: 'en' }, { w: 390, h: 844, l: 'en' }, { w: 1024, h: 600, l: 'fa' }]) {
  test(`occupied row: Free table on the row at ${vp.w}x${vp.h} ${vp.l}`, async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.setViewportSize({ width: 1024, height: 600 });
    await parkOnTable(page, A, 'Occ 7496');
    await page.setViewportSize({ width: vp.w, height: vp.h });
    await page.goto(`/tables${vp.l === 'fa' ? '?lang=fa' : ''}`);
    // Every run creates a fresh table with the same label and the previous one
    // stays listed as deactivated, so pick the ACTIVE row.
    const row = page.locator('tr.table-row[data-field-active="1"]', { hasText: A });
    const free = row.locator('form[action$="/release"] button[type=submit]');
    await expect(free).toBeVisible();
    const qr = row.getByTestId('table-qr-open');
    await expect(qr).toBeVisible();
    const fb = (await free.boundingBox())!;
    const qb = (await qr.boundingBox())!;
    expect(fb.height, 'Free table >= 44px tall').toBeGreaterThanOrEqual(44);
    expect(qb.height, 'QR >= 44px tall').toBeGreaterThanOrEqual(44);
    const overlap = !(fb.x + fb.width <= qb.x || qb.x + qb.width <= fb.x || fb.y + fb.height <= qb.y || qb.y + qb.height <= fb.y);
    expect(overlap, 'QR and Free table do not overlap').toBe(false);
    expect(fb.x >= 0 && fb.x + fb.width <= vp.w, 'Free table inside the viewport horizontally').toBe(true);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth), 'no sideways scroll').toBe(true);
    await free.scrollIntoViewIfNeeded();

    if (vp.l === 'en' && vp.w === 1024) {
      // Tap Free table: confirm, not the record dialog; cancel keeps it occupied.
      await free.click();
      await expect(page.locator('#table-dialog')).not.toHaveAttribute('open', '');
      await answerTillConfirm(page, 'cancel');
      await expect(free).toBeVisible();
      await free.click();
      await answerTillConfirm(page, 'confirm');
      // Behaviour kept from #1393: the claim is cleared, a held order keeps the table occupied, and says so.
      await expect(page.getByText(/held order attached/)).toBeVisible();
      await expect(page.locator('#table-dialog')).not.toHaveAttribute('open', '');
    }
    assertClean();
  });
}
