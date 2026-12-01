import { test, expect } from './fixtures';

// ut-docs#7317 (feature ut-docs#7306): the "Payout-only workers" card on the
// Reports tips tab was a table whose Remove payee button was pushed past the
// right edge at 390px (page scrolled sideways, button 105x67, and the tab
// panel intercepted the pointer). The card is now a wrapping list: no
// sideways scroll, both buttons >= 44px, and a real pointer click lands.

test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

test('payout-only workers card fits 390px, touch targets >= 44px, click not intercepted', async ({ page }) => {
  const name = `Phone Payee ${Date.now()}`;
  const made = await page.request.post('/api/reports/tips-payees', { form: { label: name } });
  expect(made.ok()).toBe(true);

  await page.goto('/reports');
  await page.locator('#report-tab-tips').click();
  const card = page.locator('#tips-payee-manage');
  await expect(card).toBeVisible();
  await card.scrollIntoViewIfNeeded();

  const dims = await page.evaluate(() => ({
    sw: document.documentElement.scrollWidth,
    cw: document.documentElement.clientWidth,
  }));
  expect(dims.sw).toBe(dims.cw);

  const row = card.locator('[data-payee-row]').filter({ hasText: new RegExp(name, 'i') }).first();
  const remove = row.locator('[data-payee-remove]');
  const correct = row.locator('[data-payee-correct]');
  for (const b of [remove, correct]) {
    const box = (await b.boundingBox())!;
    expect(box.height).toBeGreaterThanOrEqual(44);
    expect(box.width).toBeGreaterThanOrEqual(44);
    expect(box.x).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width).toBeLessThanOrEqual(390);
  }

  // A real pointer click (no force, no DOM click()) opens the confirm.
  await remove.click({ timeout: 5000 });
  await expect(page.locator('#ut-confirm')).toBeVisible();
  await page.keyboard.press('Escape');
});
