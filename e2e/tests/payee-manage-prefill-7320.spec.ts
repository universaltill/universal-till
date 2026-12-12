import { test, expect } from './fixtures';

// ut-docs#7320 (follow-up of ut-docs#7306): the Correct name field starts with
// the worker's current name. Pressing Correct name with that name unchanged, or
// with the field cleared, sends no request and opens no dialog; a real edit
// asks for confirmation first.

test('Correct name: prefilled, unchanged and cleared send nothing, an edit confirms', async ({ page }) => {
  const name = `Prefill Payee ${Date.now()}`;
  const made = await page.request.post('/api/reports/tips-payees', { form: { label: name } });
  expect(made.ok()).toBe(true);

  const nameRequests: string[] = [];
  page.on('request', (r) => {
    if (/\/api\/reports\/tips-payees\/[^/]+\/name/.test(r.url())) nameRequests.push(r.url());
  });

  await page.goto('/reports');
  await page.locator('#report-tab-tips').click();
  const row = page.locator('#tips-payee-manage [data-payee-row]').filter({ hasText: name });
  await expect(row).toHaveCount(1);
  const input = row.locator('[data-payee-newname]');
  await expect(input).toHaveValue(name);
  await expect(input).toHaveAttribute('aria-label', `New name for ${name}`);
  const correct = row.locator('[data-payee-correct]');
  await expect(correct).toHaveAttribute('aria-label', `Correct name: ${name}`);

  // Unchanged: no dialog, no request.
  await correct.click();
  await page.waitForTimeout(500); // let a (wrongly) fired handler show itself
  expect(nameRequests).toHaveLength(0);
  await expect(page.locator('#ut-confirm')).toBeHidden();
  // Cleared: no dialog, no request.
  await input.fill('');
  await correct.click();
  await page.waitForTimeout(500);
  await expect(page.locator('#ut-confirm')).toBeHidden();
  expect(nameRequests).toHaveLength(0);

  // Edited: the confirmation opens (dismissed, so nothing is renamed).
  await input.fill(`${name} Edited`);
  await correct.click();
  await expect(page.locator('#ut-confirm')).toBeVisible();
  await page.keyboard.press('Escape');
  expect(nameRequests).toHaveLength(0);

  // Clean up: an unpaid payee is deleted.
  const id = await row.getAttribute('data-id');
  const rm = await page.request.post(`/api/reports/tips-payees/${id}/remove`, { form: {} });
  expect(rm.ok()).toBe(true);
});
