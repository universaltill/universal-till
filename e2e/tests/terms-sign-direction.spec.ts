import { test, expect } from '@playwright/test';
import { SIZES, expectDatesInPlace, expectOwnDirection } from './terms-bar';

// Legal, lock-read.md (a) 7: the page may be shown on right-to-left tills once
// its English sentences are drawn left to right with the date in its place.
for (const lang of ['ar', 'fa', 'en']) {
  for (const size of SIZES) {
    test(`sentences and dates keep their order at ${size.width}x${size.height} (${lang})`, async ({ page }) => {
      await page.setViewportSize(size);
      await page.goto(`/terms-sign?lang=${lang}`);
      await expect(page.locator('html')).toHaveAttribute('dir', lang === 'en' ? 'ltr' : 'rtl');
      await expectOwnDirection(page, '[data-testid="terms-sign"] :is(h1 > span, h2, h3, p, label > span, .hint-row > label, .btn)');
      await expectDatesInPlace(page.getByTestId('terms-sign-day').locator('strong'), 1);
      await expect(page.getByTestId('terms-sign-without-text')).toContainText('at once or within 14 days at the latest');
    });
  }
}
