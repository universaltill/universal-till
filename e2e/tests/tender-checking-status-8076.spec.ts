import { test, expect } from './fixtures';

// ut-docs#8076: after a tender's response is lost, the Pay overlay says
// "Checking with the till…" (non-modal) and then the real outcome, instead of
// a stale red "Connection problem" line.
const BARCODE = '5000000000012';

test.describe('tender checking status (ut-docs#8076)', () => {
  test.beforeEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });

  async function scanItem(page) {
    await page.goto('/');
    await page.waitForSelector('.pos-container');
    await page.locator('.scan-row input[name="code"]').fill(BARCODE);
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
      page.locator('.scan-row button[type=submit]').click(),
    ]);
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
  }

  // The server commits, the browser loses the answer.
  function dropTenderResponse(page): Promise<void> {
    return new Promise((resolve) => {
      void page.route('**/api/pos/tender', async (route) => {
        await route.fetch();
        await route.abort('connectionreset');
        resolve();
      });
    });
  }

  // Delay the first lost re-read so "Checking" is observable; optionally
  // answer it as "still committing" (In-Flight header) or fail it.
  async function slowFirstLostRead(page, mode: 'delay' | 'in-flight' | 'fail') {
    let first = true;
    await page.route('**/ui/basket', async (route) => {
      const req = route.request();
      if (!first || req.headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      first = false;
      await new Promise((r) => setTimeout(r, 800));
      if (mode === 'fail') { await route.abort('connectionreset'); return; }
      if (mode === 'delay') { await route.continue(); return; }
      const res = await route.fetch();
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-in-flight': '1' } });
    });
  }

  async function assertNotModal(page) {
    expect(await page.evaluate(() => document.querySelector('#payment-overlay')!.matches(':modal'))).toBe(false);
  }

  test('still committing: checking line, then the recovered receipt', async ({ page }) => {
    await scanItem(page);
    const dropped = dropTenderResponse(page);
    await slowFirstLostRead(page, 'in-flight');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await dropped;
    await page.unroute('**/api/pos/tender');

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await expect(page.getByText('Connection problem')).toBeHidden();
    await assertNotModal(page);

    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('receipt-recovered-notice')).toBeVisible();
    await expect(page.locator('#payment-overlay')).toBeHidden();
    await expect(page.getByTestId('payment-check')).toBeHidden();
    await expect(page.locator('#payment-notice')).toBeHidden();
    await expect(page.getByText('Connection problem')).toBeHidden();
  });

  test('dropped before the server saw it: did not go through, pay again works', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'delay');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await assertNotModal(page);
    await expect(page.getByTestId('payment-check')).toContainText('The sale did not go through', { timeout: 10_000 });
    await expect(page.locator('#payment-overlay')).toHaveAttribute('open', '');
    await expect(page.locator('#payment-notice')).toBeHidden();
    await expect(page.locator('#basket')).toContainText('Coca-Cola');

    await page.unroute('**/api/pos/tender');
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('receipt-recovered-notice')).toHaveCount(0);
  });

  test('split tab: did not go through keeps the payments listed', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'delay');
    await page.getByTestId('payment-open').click();
    await page.locator('.tender .tab', { hasText: /split/i }).click();
    await page.locator('#split-tender-form select[name="method"]').selectOption({ index: 0 });
    await page.locator('#split-tender-form input[name="amount"]').fill('100.00');
    await page.locator('#split-tender-add').click();
    await page.waitForSelector('.payment-pill');
    await page.locator('#split-tender-submit').click();

    await expect(page.getByTestId('payment-check')).toContainText('The sale did not go through', { timeout: 10_000 });
    await expect(page.locator('.payment-pill').first()).toBeVisible();
    await expect(page.locator('#split-tender-status')).not.toContainText('Could not reach the till');
  });

  test('a failed re-read keeps saying checking, then the real outcome', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'fail');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.waitForTimeout(1200);
    await expect(page.getByTestId('payment-check')).not.toContainText('did not go through');
    await expect(page.getByTestId('payment-check')).toContainText('The sale did not go through', { timeout: 10_000 });
  });
});
