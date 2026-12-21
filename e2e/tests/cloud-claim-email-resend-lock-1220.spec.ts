import { test, expect, type Page } from './fixtures';

// Owner 2026-12-20 (tablet): "Start free trial" could be pressed again and again,
// each tap mailed a new link (the older one dies). After a link was sent the
// button now stays locked for a minute with a countdown.
//
// Review 1220 S1: every answer of POST /api/enrol/claim-email is a 200 (an
// error sentence too), so the lock keys on the X-UT-Claim-Sent header the
// server sets on the sent answer only. An error answer leaves the button free.

async function openForm(page: Page) {
  await page.goto('/cloud');
  const form = page.locator('form.cloud-email');
  await expect(form).toHaveCount(1); // never a silent skip: the till under test shows the claim form
  const terms = page.locator('#cloud-terms');
  if (await terms.count()) await terms.check();
  await page.locator('#cloud-email').fill('owner@example.com');
  return form.locator('button[type="submit"]');
}

test('claim-by-email: after a link is sent the button is locked with a countdown', async ({ page }) => {
  let posts = 0;
  await page.route('**/api/enrol/claim-email', async (route) => {
    posts++;
    await route.fulfill({ status: 200, contentType: 'text/html', headers: { 'X-UT-Claim-Sent': '1' },
      body: '<p class="cloud-sent" data-testid="cloud-email-sent">We sent a link.</p>' });
  });
  const btn = await openForm(page);
  await btn.click();
  await expect(page.locator('#cloud-email-msg')).toContainText('We sent a link.');
  await expect(btn).toBeDisabled();
  await expect(btn).toHaveText(/\(\d+\)$/);
  await page.waitForTimeout(1500);
  await expect(btn).toBeDisabled(); // still locked, not re-enabled by htmx
  expect(posts).toBe(1);
});

for (const [name, body] of [
  ['address the server refuses', '<span class="error" role="alert">✗ That email address does not look right.</span>'],
  ['no connection to the cloud', '<span class="error" role="alert">✗ Could not reach Universal Till Cloud.</span>'],
  ['rate limited', '<span class="error" role="alert">✗ Too many requests. Please try again later.</span>'],
]) {
  test(`claim-by-email: an error answer (${name}) does not lock the button`, async ({ page }) => {
    let posts = 0;
    await page.route('**/api/enrol/claim-email', async (route) => {
      posts++;
      await route.fulfill({ status: 200, contentType: 'text/html', body });
    });
    const btn = await openForm(page);
    const label = (await btn.textContent())?.trim() ?? '';
    await btn.click();
    await expect(page.locator('#cloud-email-msg [role="alert"]')).toBeVisible();
    await page.waitForTimeout(1200); // past the first countdown tick
    await expect(btn).toBeEnabled();
    await expect(btn).toHaveText(label);
    await btn.click(); // the owner can correct the address and try again at once
    await expect.poll(() => posts).toBe(2);
  });
}
