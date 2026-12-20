import { test, expect } from './fixtures';

// Owner 2026-12-20 (tablet): "Start free trial" could be pressed again and again,
// each tap mailed a new link (the older one dies). After a link was sent the
// button now stays locked for a minute with a countdown.
test('claim-by-email: after a link is sent the button is locked with a countdown', async ({ page }) => {
  let posts = 0;
  await page.route('**/api/enrol/claim-email', async (route) => {
    posts++;
    await route.fulfill({ status: 200, contentType: 'text/html', body: '<p>We sent a link.</p>' });
  });
  await page.goto('/cloud');
  const form = page.locator('form.cloud-email');
  test.skip((await form.count()) === 0, 'this till is not on the email claim form (main-till view)');
  const terms = page.locator('#cloud-terms');
  if (await terms.count()) await terms.check();
  await page.locator('#cloud-email').fill('owner@example.com');
  const btn = form.locator('button[type="submit"]');
  await btn.click();
  await expect(page.locator('#cloud-email-msg')).toContainText('We sent a link.');
  await expect(btn).toBeDisabled();
  await expect(btn).toHaveText(/\(\d+\)$/);
  await page.waitForTimeout(1500);
  await expect(btn).toBeDisabled(); // still locked, not re-enabled by htmx
  expect(posts).toBe(1);
});
