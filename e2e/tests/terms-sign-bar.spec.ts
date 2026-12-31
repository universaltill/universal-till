import { test, expect } from '@playwright/test';
import { SIZES, expectBothAnswers, expectTextReachable } from './terms-bar';

// Own till with the question waiting (run-till-terms.sh, project `terms`). No
// test here answers it, so every test finds it open.
for (const size of SIZES) {
  for (const lang of ['en', 'ar']) {
    test(`both answers are on the screen at ${size.width}x${size.height} (${lang})`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: size, hasTouch: true, isMobile: size.width < 700, reducedMotion: 'reduce' });
      const page = await ctx.newPage();
      await page.goto(`/terms-sign?lang=${lang}`);
      await expect(page.getByTestId('terms-sign')).toBeVisible();
      if (lang === 'ar') await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
      const a = {
        accept: page.getByTestId('terms-sign-accept'), without: page.getByTestId('terms-sign-decline'),
        tick: page.getByTestId('terms-sign-tick'), name: page.getByTestId('terms-sign-name'), undecided: page.getByTestId('terms-sign-undecided'),
      };
      const bar = page.getByTestId('terms-sign-bar');
      await expectBothAnswers(page, a, 'on arrival');
      await expectTextReachable(page.getByTestId('terms-sign-text-end'), bar, 'scrolled to the end');
      await expectBothAnswers(page, a, 'scrolled to the end');

      // Accept without the box: the reason is on the screen too.
      await a.accept.tap();
      await expect(page.locator('#terms-sign-msg')).not.toBeEmpty();
      await expect(page.locator('#terms-sign-msg')).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'after a refusal');

      await a.name.tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      await page.waitForTimeout(150); // osk.js moves the field 60 ms after it opens
      await expect(a.name).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'keyboard open');

      // The same from the top of the page: nothing was scrolled before.
      await page.goto(`/terms-sign?lang=${lang}`);
      await a.name.tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      await page.waitForTimeout(300);
      await expect(a.name).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'keyboard opened from the top');
      await ctx.close();
    });
  }
}

test('the hint of the name opens and leaves every button on the screen', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 600 });
  await page.goto('/terms-sign?lang=en');
  const bar = page.getByTestId('terms-sign-bar');
  await expect(bar.locator('.hint-text')).toBeHidden();
  await bar.locator('[data-hint]').click();
  await expect(bar.locator('.hint-text')).toBeVisible();
  await expectBothAnswers(page, {
    accept: page.getByTestId('terms-sign-accept'), without: page.getByTestId('terms-sign-decline'),
    tick: page.getByTestId('terms-sign-tick'), name: page.getByTestId('terms-sign-name'), undecided: page.getByTestId('terms-sign-undecided'),
  }, 'hint open');
});
