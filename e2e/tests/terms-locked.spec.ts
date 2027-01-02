import { test, expect } from '@playwright/test';
import { SIZES, expectBothAnswers, expectDatesInPlace, expectOwnDirection, expectTextReachable } from './terms-bar';

// Own till, its shop's cloud service locked (run-till-terms-locked.sh). No test
// here answers the question.
const TITLE = 'Cloud service locked: accept the terms to unlock';

for (const lang of ['en', 'ar']) {
  for (const size of SIZES) {
    test(`the locked page says how to unlock at ${size.width}x${size.height} (${lang})`, async ({ page }) => {
      await page.emulateMedia({ reducedMotion: 'reduce' });
      await page.setViewportSize(size);
      await page.goto(`/terms-sign?lang=${lang}`);
      await expect(page.getByRole('heading', { level: 1 })).toContainText(TITLE);
      const text = page.getByTestId('terms-sign-locked');
      await expect(text).toContainText('This till sells as usual and keeps its data.');
      await expectOwnDirection(page, '[data-testid="terms-sign"] :is(h1 > span, h2, h3, p, label > span, .hint-row > label, .btn)');
      await expectDatesInPlace(text.locator('strong'), 2);
      await expect(page.getByTestId('terms-sign-day')).toHaveCount(0);
      await expect(page.getByTestId('terms-sign-without-text')).toContainText('stops at once');
      await expectBothAnswers(page, {
        accept: page.getByTestId('terms-sign-accept'), without: page.getByTestId('terms-sign-decline'),
        tick: page.getByTestId('terms-sign-tick'), name: page.getByTestId('terms-sign-name'), undecided: page.getByTestId('terms-sign-undecided'),
      }, 'on arrival');
      await expectTextReachable(page.getByTestId('terms-sign-text-end'), page.getByTestId('terms-sign-bar'), 'scrolled to the end');
    });
  }
}

test('a locked shop still sells, and Settings says that the cloud is locked', async ({ page }) => {
  // The window comes first, also in front of Settings (ut-docs#9081).
  await page.goto('/settings?lang=en');
  await expect(page).toHaveURL(/terms-sign/);
  await page.getByTestId('terms-sign-undecided').click();
  await expect(page).not.toHaveURL(/terms-sign/);
  await expect(page.getByTestId('settings-terms-notice')).toContainText(TITLE);
  await page.goto('/?lang=en');
  await expect(page).not.toHaveURL(/terms-sign/);
});
