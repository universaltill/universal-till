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

test('the line about a running day closing stays, goes, and comes back at the next wait (ut-docs#9002)', async ({ page }) => {
  await page.goto('/');
  const starter = await page.locator('#fiscal-closing-wait').evaluate((e) => e.outerHTML);
  let waits = true;
  await page.route('**/ui/fiscal/closing-wait*', (route) => {
    if (waits && route.request().url().includes('shown=1')) return route.fulfill({ status: 204 });
    const line = '<div id="fiscal-closing-wait" class="pos-notice info fiscal-closing-wait" role="alert" data-persist data-testid="fiscal-closing-wait" hx-get="/ui/fiscal/closing-wait?shown=1" hx-trigger="every 1s" hx-swap="outerHTML">x</div>';
    return route.fulfill({ contentType: 'text/html', body: waits ? line : starter });
  });
  const line = page.getByTestId('fiscal-closing-wait');
  for (let i = 0; i < 2; i++) {
    waits = true;
    await page.evaluate(() => document.body.dispatchEvent(new CustomEvent('ut:tender-begin')));
    await expect(line).toBeVisible();
    await page.waitForTimeout(3500);
    await expect(line).toBeVisible();
    waits = false;
    await expect(line).toHaveCount(0);
    await page.waitForTimeout(3500); // app.js removes a notice after 2.75 s
    await expect(page.locator('#fiscal-closing-wait')).toHaveCount(1);
  }
});
