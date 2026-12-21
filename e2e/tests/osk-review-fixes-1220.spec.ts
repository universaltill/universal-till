import { test, expect } from './fixtures';
import { setOskMode } from './helpers';

// Independent review of release 1220 (fields the keyboard types as text).

test.describe('OSK converted fields: review 1220', () => {
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
    await setOskMode(page, 'auto');
  });

  // S3: the "not a number" text of a converted number field was an English
  // literal in osk.js (the detached number probe sanitises "3x7" to "", so it
  // has no message of its own). It comes from the page's locale now.
  test('a converted number field with letters says the translated text', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    const body = page.locator('body');
    await expect(body).toHaveAttribute('data-osk-invalid-number', 'Enter a valid number.');
    await expect(body).toHaveAttribute('data-osk-invalid-email', 'Enter a valid email address.');
    const msg = await page.evaluate(async () => {
      document.body.dataset.oskInvalidNumber = 'Locale text for a bad number';
      const f = document.createElement('form');
      f.innerHTML = '<input type="number" id="s3-num">';
      document.body.appendChild(f);
      await new Promise((r) => setTimeout(r, 50));
      const n = document.getElementById('s3-num') as HTMLInputElement;
      n.value = '3x7';
      n.dispatchEvent(new Event('input', { bubbles: true }));
      return { valid: n.checkValidity(), text: n.validationMessage };
    });
    expect(msg).toEqual({ valid: false, text: 'Locale text for a bad number' });
  });

  // S4: `.cloud-email input[type=email]` stopped matching once osk.js turned
  // the claim field into type=text, so the box shrank after first paint.
  test('the claim email box keeps its large size when the keyboard converts it', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/cloud');
    const email = page.locator('#cloud-email');
    await expect(email).toHaveAttribute('data-osk-type', 'email');
    await expect(email).toHaveJSProperty('type', 'text');
    const css = await email.evaluate((el) => {
      const s = getComputedStyle(el);
      return { minHeight: s.minHeight, fontSize: s.fontSize };
    });
    expect(css.minHeight).toBe('52px');
    const rootPx = await page.evaluate(() => parseFloat(getComputedStyle(document.documentElement).fontSize));
    expect(parseFloat(css.fontSize)).toBeCloseTo(rootPx * 1.15, 1);
  });

  // S5: a former number field typed at the caret, and a tap near its left
  // edge put the caret before the value: "12", tap, 5 gave "512". A cashier
  // tapping the quantity box expects the digit after what is there (the old
  // append behaviour). A second tap on the open field is a deliberate caret
  // placement and is honoured.
  test('first tap on a prefilled number field appends; a re-tap places the caret', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    const qty = page.locator('form.scan-row input[name="qty"]');
    await expect(qty).toHaveAttribute('data-osk-type', 'number');
    await qty.fill('12');
    await qty.evaluate((el: HTMLInputElement) => el.blur());
    const box = await qty.boundingBox();
    if (!box) throw new Error('qty has no box');
    const leftEdge = { x: 3, y: box.height / 2 };
    await qty.click({ position: leftEdge });
    await expect(page.locator('#osk')).toBeVisible();
    await page.locator('#osk button[data-k="5"]').click();
    await expect(qty).toHaveValue('125');
    // Deliberate placement: tap the open field again at its left edge.
    await qty.click({ position: leftEdge });
    await page.locator('#osk button[data-k="9"]').click();
    await expect(qty).toHaveValue('9125');
  });

  test('a number field focused by script (keyboard follows focus) appends too', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    await page.evaluate(async () => {
      const f = document.createElement('form');
      f.innerHTML = '<input type="text" id="s5-a"><input type="number" id="s5-b" value="12">';
      document.body.appendChild(f);
      await new Promise((r) => setTimeout(r, 50));
    });
    await page.locator('#s5-a').click();
    await expect(page.locator('#osk')).toBeVisible();
    await page.evaluate(() => (document.getElementById('s5-b') as HTMLInputElement).focus());
    await page.locator('#osk button[data-k="5"]').click();
    await expect(page.locator('#s5-b')).toHaveValue('125');
  });
});
