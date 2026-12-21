import { test, expect } from './fixtures';
import { setOskMode } from './helpers';

// Owner 2026-12-20 (tablet video, then live on the tablet): every key tapped on
// our on-screen keyboard in an email field made Android's own keyboard come up
// and go away again (a blink per key). Measured on the tablet with logcat: a
// plain text field asked Android for its keyboard 0 times, an email field and a
// number field once PER KEY. Cause: those two types have no selection API, so
// osk.js edited them with `value += text`, and on Android a script write to the
// value of a focused email/number field restarts the input connection.
//
// osk.js now turns an OSK-driven email/number field into type="text" before it
// is first focused (the real type stays in data-osk-type), so every field takes
// the setRangeText path. The server still validates. This spec pins the field
// type and that the keys still type and delete.

test.describe('OSK drives email and number fields as text (keyboard blink)', () => {
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
    await setOskMode(page, 'auto');
  });

  test('the sale screen quantity (number) is text for the keyboard, keys type and delete', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    const qty = page.locator('form.scan-row input[name="qty"]');
    await expect(qty).toHaveAttribute('data-osk-type', 'number');
    await expect(qty).toHaveJSProperty('type', 'text');
    await qty.click();
    await expect(page.locator('#osk')).toBeVisible();
    await page.locator('#osk button[data-k="7"]').click();
    await page.locator('#osk button[data-k="5"]').click();
    await expect(qty).toHaveValue('175');
    await page.locator('#osk button[data-k="⌫"]').click();
    await expect(qty).toHaveValue('17');
  });

  test('an email field is text for the keyboard, with autocorrect off', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    // Any email field the keyboard serves: add one the way a page fragment would.
    await page.evaluate(() => {
      const f = document.createElement('form');
      f.innerHTML = '<input type="email" id="blink-email" name="email">';
      document.body.appendChild(f);
    });
    const email = page.locator('#blink-email');
    await expect(email).toHaveAttribute('data-osk-type', 'email');
    await expect(email).toHaveJSProperty('type', 'text');
    await expect(email).toHaveAttribute('autocorrect', 'off');
    await email.click();
    await expect(page.locator('#osk')).toBeVisible();
    await page.locator('#osk button[data-k="a"]').click();
    await page.locator('#osk button[data-k="b"]').click();
    await expect(email).toHaveValue('ab');
  });
  test('native validity survives the conversion (email shape, number range)', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/');
    const res = await page.evaluate(async () => {
      const f = document.createElement('form');
      f.innerHTML = '<input type="email" id="v-email"><input type="number" id="v-num" min="1" max="9">';
      document.body.appendChild(f);
      await new Promise((r) => setTimeout(r, 50));
      const e = document.getElementById('v-email') as HTMLInputElement;
      const n = document.getElementById('v-num') as HTMLInputElement;
      const out: boolean[] = [];
      const set = (el: HTMLInputElement, v: string) => { el.value = v; el.dispatchEvent(new Event('input', { bubbles: true })); return el.checkValidity(); };
      out.push(set(e, 'a@b, c@d'), set(e, 'a@b.example'), set(n, '12'), set(n, '5'));
      return out;
    });
    expect(res).toEqual([false, true, false, true]);
  });
  test('the Min and Max boxes on /modifiers keep their narrow width once typed as text', async ({ page }) => {
    await setOskMode(page, 'on');
    await page.goto('/modifiers');
    const min = page.locator('input[name="minSelect"]').first();
    await expect(min).toHaveAttribute('data-osk-type', 'number');
    const w = (await min.boundingBox())!.width;
    expect(w, 'Min box width in px').toBeLessThanOrEqual(90);
  });
});
