import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, setOskMode } from './helpers';

// ut-docs#7720: a phone field gets the numeric pad, whose decimal key used to
// be '.', so "+44 ..." could not be typed on a kiosk Pi with no OS keyboard.
// The pad's decimal key types '+' into a type="tel" field and never the
// comma of a comma-decimal till. Real OSK keys only, never fill().

const padKey = (page: Page, k: string) => page.locator(`#osk button[data-k="${k}"]`);

test.afterEach(async ({ page }) => {
  await setOskMode(page, 'auto');
});

for (const lang of ['en', 'de']) {
  test(`${lang}: the Shop details phone field gets a "+" key on the pad`, async ({ page }) => {
    const assertClean = watchConsole(page);
    await setOskMode(page, 'on');
    await page.goto(`/settings?lang=${lang}#settings-shop-details`);
    const phone = page.locator('#settings-shop-details input[name="details_phone"]');
    await phone.scrollIntoViewIfNeeded();
    await phone.click();
    await expect(page.locator('#osk')).toBeVisible();
    await expect(padKey(page, '+')).toBeVisible();
    await expect(padKey(page, '.')).toHaveCount(0);
    await expect(padKey(page, ',')).toHaveCount(0);
    for (const k of ['+', '4', '4']) await padKey(page, k).click();
    await expect(phone).toHaveValue('+44');
    assertClean();
  });
}
