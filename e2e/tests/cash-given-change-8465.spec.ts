import { test, expect } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#8465 (tester round 3, money): cash handed over above the due must
// give change, on every tender path. "Cash given…" asks what was handed over
// (exact / quick notes / other amount) and the receipt says the change; the
// Split tab fills the Change box itself for a cash leg.
test.describe('cash given and change (ut-docs#8465)', () => {
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });

  async function oneItem(page) {
    await page.goto('/');
    await page.waitForSelector('.pos-container');
    await page.getByRole('textbox').first().fill('5000000000012');
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
      page.locator('.scan-row button[type=submit]').click(),
    ]);
    await page.waitForSelector('.basket table tbody tr');
    await page.getByTestId('payment-open').click();
  }

  test('Cash given: a quick note pays and the receipt says the change', async ({ page }) => {
    const assertClean = watchConsole(page);
    await oneItem(page);
    await page.getByTestId('pay-cash-given').click();
    const panel = page.getByTestId('cash-given-panel');
    await expect(panel).toBeVisible();
    const quick = panel.getByTestId('cash-given-quick').first();
    await expect(quick).toBeVisible();
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/tender')),
      quick.click(),
    ]);
    const change = page.getByTestId('receipt-change-due');
    await expect(change).toBeVisible();
    await expect(change).toContainText(/Change to give/);
    assertClean();
  });

  test('Cash given: other amount typed in major units', async ({ page }) => {
    await oneItem(page);
    await page.getByTestId('pay-cash-given').click();
    await page.getByTestId('cash-given-input').fill('100');
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/tender')),
      page.getByTestId('cash-given-take').click(),
    ]);
    await expect(page.getByTestId('receipt-change-due')).toBeVisible();
  });

  test('Split: a cash leg above the due fills the Change box', async ({ page }) => {
    await oneItem(page);
    await page.locator('.tender .tab', { hasText: /split/i }).click();
    const sel = page.locator('#split-tender-form select[name="method"]');
    const cashValue = await sel.locator('option[data-cash="1"]').first().getAttribute('value');
    test.skip(!cashValue, 'no cash method');
    await sel.selectOption(cashValue!);
    await page.locator('#split-tender-form input[name="amount"]').fill('100');
    const changeBox = page.locator('#split-tender-form input[name="change"]');
    await expect(changeBox).not.toHaveValue(/^(0|0\.00)?$/);
  });
});
