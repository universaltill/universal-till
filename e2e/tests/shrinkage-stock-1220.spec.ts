import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';

// 2026-12-20 owner decision: removing a line as Comp or Waste takes it out of
// stock; Void does not (nothing left the shop). Asserted on the Inventory
// page's stock figure, through the real UI.

const PEPSI_BARCODE = '5000000000029';

async function stockFigure(page: Page): Promise<number> {
  await page.goto('/inventory');
  const row = page.locator('.stock-row', { hasText: 'Pepsi Can 330ml' }).first();
  await expect(row).toBeVisible();
  return parseFloat((await row.locator('td').nth(3).innerText()).trim());
}

async function receive(page: Page, qty: number) {
  await page.goto('/inventory');
  await page.locator('.stock-row', { hasText: 'Pepsi Can 330ml' }).first().locator('td').first().click();
  await page.locator('#stock-location').selectOption({ label: 'Main Store' });
  await page.locator('#stock-form input[name=quantity]').fill(String(qty));
  await page.locator('#stock-form input[name=reason]').fill('e2e: shrinkage stock');
  await page.locator('#stock-form button[type=submit]').click();
  await expect(page.locator('#result')).toContainText('Stock movement created');
}

async function removeLineAs(page: Page, reason: string) {
  await page.goto('/');
  await page.request.post('/api/pos/reset');
  await page.goto('/');
  await page.getByRole('textbox').first().fill(PEPSI_BARCODE);
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Pepsi');
  const toggle = page.locator('#basket-lines .shrinkage-remove-toggle').first();
  if (await toggle.isHidden()) await page.locator('.basket-phonebar').click();
  await toggle.click();
  const sheet = page.locator('.shrinkage-sheet[open]').first();
  await expect(sheet).toBeVisible();
  await sheet.locator(`.btn[data-reason="${reason}"]`).click();
  await expect(page.locator('#basket-lines .shrinkage-remove-toggle')).toHaveCount(0);
}

test.describe('removing a line and stock', () => {
  test.beforeEach(async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await receive(page, 10);
  });

  for (const [reason, delta] of [['comp', -1], ['waste', -1], ['void', 0]] as const) {
    test(`${reason} changes stock by ${delta}`, async ({ page }) => {
      const before = await stockFigure(page);
      await removeLineAs(page, reason);
      expect(await stockFigure(page)).toBe(before + delta);
    });
  }
});
