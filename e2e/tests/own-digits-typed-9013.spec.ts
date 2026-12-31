import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, setOskMode, openNewItemForm, closeItemForm } from './helpers';

// ut-docs#9013: an Arabic or Persian keyboard's digits are accepted in price,
// cash and quantity fields. Stored values are read back from the server.

const DEMO_BARCODE = '5000000000012';

const oskKey = (page: Page, k: string) => page.locator(`#osk button[data-k="${k}"]`);

// An item of this spec's own, priced 45.00 as typed in Arabic digits.
async function createItem(page: Page, barcode: string): Promise<string> {
  await page.goto('/catalog?lang=ar');
  await openNewItemForm(page);
  await page.locator('#item-name').fill(`Own digits ${barcode}`);
  await page.locator('#item-barcode').fill(barcode);
  await page.locator('#item-price').fill('٤٥٫٠٠');
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/catalog/item') && r.request().method() === 'POST'),
    page.locator('#item-form-submit').click(),
  ]);
  await closeItemForm(page);
  const html = await (await page.request.get('/catalog')).text();
  const id = await page.locator('.catalog-row', { hasText: barcode }).getAttribute('data-id');
  return html.match(new RegExp(`data-id="${id}"[\\s\\S]*?data-price="([^"]*)"`))![1];
}

async function scan(page: Page, code: string) {
  await page.goto('/?lang=ar');
  await page.locator('.scan-row input[name="code"]').fill(code);
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
    page.locator('.scan-row button[type=submit]').click(),
  ]);
  await expect(page.locator('#basket .qty-input')).toHaveCount(1);
}

// The amounts on an Arabic page are drawn in Arabic digits.
const latin = (s: string) => s
  .replace(/[٠-٩]/g, (c) => String(c.charCodeAt(0) - 0x0660))
  .replace(/٫/g, '.').replace(/[٬‎‏⁦⁧⁩]/g, '');

test.describe('typed Arabic digits (ut-docs#9013)', () => {
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
    await page.evaluate(() => localStorage.removeItem('ut.osk.layout')).catch(() => {});
    await setOskMode(page, 'auto');
  });

  test('item price, basket quantity and cash given from the on-screen Arabic keyboard', async ({ page }) => {
    const assertClean = watchConsole(page);
    const barcode = `29${Date.now()}`.slice(0, 13);
    expect(await createItem(page, barcode)).toBe('4500');

    // A stocked demo item from here (a brand-new item has no stock to sell).
    await scan(page, DEMO_BARCODE);
    const qty = page.locator('#basket .qty-input');
    await qty.fill('٣');
    await Promise.all([
      page.waitForResponse((r) => r.url().endsWith('/api/pos/line')),
      qty.press('Tab'),
    ]);
    await expect(page.locator('#basket .qty-input')).toHaveValue('3');

    await setOskMode(page, 'on');
    await page.goto('/?lang=ar');
    await page.getByTestId('payment-open').click();
    await page.getByTestId('pay-cash-given').click();
    const panel = page.getByTestId('cash-given-panel');
    const due = Number(latin(await panel.locator('.cash-given-due strong').innerText()).replace(/[^0-9.]/g, ''));
    expect(due).toBeGreaterThan(0);
    const given = page.getByTestId('cash-given-input');
    await given.click();
    await expect(page.locator('#osk')).toBeVisible();
    for (const k of ['٢', '٠', '٠', '.', '٠', '٠']) await oskKey(page, k).click();
    await expect(given).toHaveValue('٢٠٠.٠٠');
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/tender')),
      page.getByTestId('cash-given-take').click(),
    ]);
    const change = latin(await page.getByTestId('receipt-change-due').locator('strong').innerText());
    expect(Number(change.replace(/[^0-9.]/g, ''))).toBeCloseTo(200 - due, 2);
    assertClean();
  });

  // ut-docs#9013: with the on-screen keyboard off the discount box was
  // type=number, which reports "" for own digits typed over a value: posted,
  // that silently cleared the discount. It is a text box in both modes.
  for (const mode of ['off', 'on'] as const) {
    test(`line discount, on-screen keyboard ${mode}: own digits are read, the rest refused`, async ({ page }) => {
      await setOskMode(page, mode);
      await scan(page, DEMO_BARCODE);
      const disc = page.locator('#basket .disc-input');
      const leave = async () => {
        const [resp] = await Promise.all([
          page.waitForResponse((r) => r.url().endsWith('/api/pos/line')),
          disc.press('Tab'),
        ]);
        await page.waitForLoadState('networkidle');
        return resp.status();
      };
      await disc.fill('30');
      expect(await leave()).toBe(200);
      await expect(disc).toHaveValue('30');
      // Typed over the discount, as a cashier with an Arabic keyboard would.
      await disc.selectText();
      await page.keyboard.type('١٠');
      await expect(disc).toHaveValue('١٠');
      expect(await leave()).toBe(200);
      await expect(disc).toHaveValue('10');
      // Unreadable: refused with a message, the discount stays.
      await disc.selectText();
      await page.keyboard.type('١٬٠');
      expect(await leave()).toBe(400);
      await expect(page.locator('#toast-message.error')).toContainText(
        await page.locator('body').getAttribute('data-osk-invalid-number') as string);
      await expect(disc).toHaveValue('10');
      // Emptying the box is how a discount is removed.
      await disc.fill('');
      expect(await leave()).toBe(200);
      await expect(disc).toHaveValue('');
    });
  }

  test('a plugin number stepper counts on from a typed Arabic digit', async ({ page }) => {
    await page.goto('/?lang=ar');
    await page.evaluate(() => {
      document.body.insertAdjacentHTML('afterbegin',
        '<div class="pv-stepper-field" id="t9013" style="position:fixed;top:0;left:0;z-index:99999">'
        + '<div class="pv-stepper" data-pv-step="1" data-pv-min="1"><input type="text" value="">'
        + '<button type="button" data-pv-delta="1">+</button></div>'
        + '<button type="button" class="pv-preset" data-pv-set="5">5</button></div>');
    });
    const box = page.locator('#t9013 input');
    await box.fill('٥');
    await expect(page.locator('#t9013 .pv-preset')).toHaveAttribute('aria-pressed', 'true');
    await page.locator('#t9013 [data-pv-delta]').click();
    await expect(box).toHaveValue('6');
  });
});
