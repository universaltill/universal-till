import { test, expect, Page } from './fixtures';

// ut-docs#8142: scheduleToastDismiss() removes a plain non-error .pos-notice
// after ~2.5 s. A notice that is page state carries data-persist and must
// still be readable 3 s after load; a real toast must still auto-dismiss.
// (The shadow-documents banner needs a shadow-till config this harness does
// not seed; Go test TestPageStateNotices_CarryDataPersist_8142 pins its
// data-persist attribute.)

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

test('refund: already-refunded notice is still visible 3 s after load (ut-docs#8142)', async ({ page }) => {
  await openRefund(page);
  await page.goto(page.url().split('?')[0] + '?notice=already_refunded');
  const notice = page.getByTestId('refund-already-refunded');
  await expect(notice).toBeVisible();
  await page.waitForTimeout(3000);
  await expect(notice).toBeVisible();
});

test('data-persist notice survives 3 s, a plain toast auto-dismisses (ut-docs#8142)', async ({ page }) => {
  await page.goto('/');
  await page.evaluate(() => {
    for (const [id, persist] of [['t-persist', true], ['t-toast', false]] as const) {
      const n = document.createElement('div');
      n.className = 'pos-notice info';
      n.id = id;
      n.setAttribute('role', 'status');
      if (persist) n.setAttribute('data-persist', '');
      n.innerHTML = '<span class="notice-text">x</span>';
      document.body.appendChild(n);
    }
    (window as any).scheduleToastDismiss();
  });
  await page.waitForTimeout(3000);
  await expect(page.locator('#t-toast')).toHaveCount(0);
  await expect(page.locator('#t-persist')).toBeVisible();
});
