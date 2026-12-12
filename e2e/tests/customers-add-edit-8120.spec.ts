import { test, expect } from './fixtures';

// ut-docs#8120 slice 1: add and edit a customer from the Customers page.
// Runs on the default auth-off till. Names and addresses are generic test data.

test('add a customer, warn on a duplicate, edit with marketing consent', async ({ page }) => {
  const stamp = Date.now();
  const email = `zoe-${stamp}@example.com`;

  await page.goto('/customers/new');
  await expect(page.locator('#customer-form')).toBeVisible();
  // Consent is never pre-ticked.
  await expect(page.locator('input[name="marketing_consent"]')).not.toBeChecked();
  await page.locator('input[name="name"]').fill(`Zoë ${stamp}`);
  await page.locator('input[name="email"]').fill(email);
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page).toHaveURL(/\/customers\/[0-9a-f-]{36}$/);
  await expect(page.locator('h1')).toContainText(`Zoë ${stamp}`);

  // Same email again: warned, not saved, then saved on "Save anyway".
  await page.goto('/customers/new');
  await page.locator('input[name="name"]').fill(`Zoë Two ${stamp}`);
  await page.locator('input[name="email"]').fill(email.toUpperCase());
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByText('This may be a customer you already have')).toBeVisible();
  await page.getByRole('button', { name: 'Save anyway' }).click();
  await expect(page).toHaveURL(/\/customers\/[0-9a-f-]{36}$/);

  // Edit: tick consent, the detail page shows it with a date.
  await page.getByRole('link', { name: 'Edit', exact: true }).click();
  // Playwright scrolls only "if needed", which can leave the box under the
  // sticky status bar at the bottom of the viewport; centre it first.
  const consent = page.locator('input[name="marketing_consent"]');
  await consent.evaluate((el) => el.scrollIntoView({ block: 'center' }));
  await consent.check();
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(page.getByText(/Yes, recorded/)).toBeVisible();

  // Nothing blocks the status bar: no open dialog on the form page.
  await page.goto('/customers/new');
  await expect(page.locator('dialog[open]')).toHaveCount(0);
});
