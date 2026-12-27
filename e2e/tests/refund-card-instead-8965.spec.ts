import { test, expect, Page } from './fixtures';

// ut-docs#8965: the card machine could not cancel the payment. A refund to the
// card is offered, and is sent only after its own tap and its own yes.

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

test('refund to the card is its own step (ut-docs#8965)', async ({ page }) => {
  await openRefund(page);
  const ways: string[] = [];
  let offer = true;
  await page.route('**/api/refund', (route) => {
    ways.push(new URLSearchParams(route.request().postData() || '').get('refund_way') || '');
    return route.fulfill({ status: 402, contentType: 'text/plain', body: 'not cancelled', headers: offer ? { 'X-UT-Refund-Offer': 'card' } : {} });
  });
  const btn = page.locator('#refund-card-instead');
  await expect(btn).toBeHidden();
  await page.locator('#refund-submit').click();
  await expect(btn).toBeVisible();
  // No: nothing is sent.
  await btn.click();
  await expect(page.locator('#ut-confirm')).toContainText('already cancelled there');
  await page.locator('#ut-confirm [data-ut-confirm="cancel"]').click();
  expect(ways).toEqual(['']);
  // Refund again is the cancellation again, never the card refund.
  await page.locator('#refund-submit').click();
  await expect.poll(() => ways.length).toBe(2);
  // Yes: one request with the way, then the form is back to normal.
  await btn.click();
  offer = false;
  // The dialog ignores a yes that comes too soon after it opened (double tap).
  await expect(page.locator('#ut-confirm')).toHaveAttribute('data-armed', '');
  await page.locator('#ut-confirm button', { hasText: 'Refund to the card' }).click();
  await expect.poll(() => ways.length).toBe(3);
  await expect(btn).toBeHidden();
  await page.locator('#refund-submit').click();
  await expect.poll(() => ways.length).toBe(4);
  expect(ways).toEqual(['', '', 'card', '']);
});
