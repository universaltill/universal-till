import { test, expect, Page } from './fixtures';

// ut-docs#7398: a refused refund shows its message only under the Refund
// button (no second site-wide banner), and "Sending refund…" shows next to the
// disabled button while the POST runs.

async function openRefund(page: Page) {
  await page.goto('/');
  await page.getByRole('textbox').first().fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await page.getByTestId('payment-open').click();
  await page.locator('.pay-btn', { hasText: 'Cash' }).first().click();
  await expect(page.locator('#basket.receipt-view')).toBeVisible();
  await page.locator('button[data-action*="go:/refund/"]').click();
  await expect(page.locator('#refund-form')).toBeVisible();
}

for (const status of [409, 500]) {
  test(`refund ${status}: message only in #refund-msg, no #pos-alert (ut-docs#7398)`, async ({ page }) => {
    await openRefund(page);
    await page.route('**/api/refund', (route) =>
      route.fulfill({ status, contentType: 'text/plain', body: 'refund refused for test' }));
    await page.evaluate(() => {
      const w = window as any;
      w.__alertShown = false;
      const a = document.getElementById('pos-alert')!;
      new MutationObserver(() => { if (!a.hidden) w.__alertShown = true; })
        .observe(a, { attributes: true, attributeFilter: ['hidden'] });
    });
    await page.locator('#refund-submit').click();
    await expect(page.locator('#refund-msg')).toContainText('refund refused for test');
    // The banner self-heals on the next successful request, so toBeHidden()
    // alone retries until it is gone: watch that it was never unhidden.
    await page.waitForTimeout(500);
    expect(await page.evaluate(() => (window as any).__alertShown)).toBe(false);
    await expect(page.locator('#pos-alert')).toBeHidden();
  });
}

test('refund: "Sending refund…" shows while the POST runs, hidden after (ut-docs#7398)', async ({ page }) => {
  await openRefund(page);
  const sending = page.getByTestId('refund-sending');
  await expect(sending).toBeHidden();
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  await page.route('**/api/refund', async (route) => {
    await held;
    await route.fulfill({ status: 409, contentType: 'text/plain', body: 'held' });
  });
  await page.locator('#refund-submit').click();
  await expect(sending).toBeVisible();
  await expect(sending).toHaveText('Sending refund…');
  await expect(page.locator('#refund-submit')).toBeDisabled();
  release();
  await expect(sending).toBeHidden();
  await expect(page.locator('#refund-submit')).toBeEnabled();
});

test('refund: a new submit clears the previous refusal while sending (ut-docs#7398)', async ({ page }) => {
  await openRefund(page);
  let n = 0;
  let release!: () => void;
  const held = new Promise<void>((r) => (release = r));
  await page.route('**/api/refund', async (route) => {
    if (++n === 2) await held;
    await route.fulfill({ status: 409, contentType: 'text/plain', body: 'refused ' + n });
  });
  await page.locator('#refund-submit').click();
  await expect(page.locator('#refund-msg')).toContainText('refused 1');
  await page.locator('#refund-submit').click();
  await expect(page.getByTestId('refund-sending')).toBeVisible();
  await expect(page.locator('#refund-msg')).toHaveText('');
  release();
  await expect(page.locator('#refund-msg')).toContainText('refused 2');
});

test('refund: a re-POST from another form (manager-PIN dialog) still shows no #pos-alert (ut-docs#7398)', async ({ page }) => {
  await openRefund(page);
  await page.route('**/api/refund', (route) =>
    route.fulfill({ status: 409, contentType: 'text/plain', body: 'refused after approval' }));
  // The elevation dialog re-posts the approved action from its own form,
  // outside #refund-form[data-own-error]; stand one in for it.
  await page.evaluate(() => {
    const w = window as any;
    const f = document.createElement('form');
    f.id = 'stand-in-elevation';
    f.setAttribute('hx-post', '/api/refund');
    f.setAttribute('hx-swap', 'none');
    f.innerHTML = '<button type="submit" id="stand-in-approve">Approve</button>';
    document.body.appendChild(f);
    w.htmx.process(f);
    w.__alertShown = false;
    const a = document.getElementById('pos-alert')!;
    new MutationObserver(() => { if (!a.hidden) w.__alertShown = true; })
      .observe(a, { attributes: true, attributeFilter: ['hidden'] });
  });
  await page.locator('#stand-in-approve').click();
  await expect(page.locator('#refund-msg')).toContainText('refused after approval');
  await page.waitForTimeout(500);
  expect(await page.evaluate(() => (window as any).__alertShown)).toBe(false);
  await expect(page.locator('#pos-alert')).toBeHidden();
});
