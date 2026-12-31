import { test, expect, type Page } from '@playwright/test';
import { SIZES, expectBothAnswers, expectTextReachable } from './terms-bar';

// Setup step 11 (ADR-0289), on the till that stays at first boot
// (run-till-firstrun.sh). The wizard is moved to the step, never submitted.
async function openStep(page: Page, lang: string) {
  await page.goto(`/setup?lang=${lang}`);
  await page.waitForFunction(() => {
    const A = (window as any).Alpine;
    const root = A && [...document.querySelectorAll('[x-data]')].find((e) => (e as any)._x_dataStack && 'termsAnswer' in A.$data(e));
    if (!root) return false;
    A.$data(root).step = 11;
    return true;
  });
}

for (const size of SIZES) {
  for (const lang of ['en', 'ar']) {
    test(`setup: both answers are on the screen at ${size.width}x${size.height} (${lang})`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: size, hasTouch: true, isMobile: size.width < 700, reducedMotion: 'reduce' });
      const page = await ctx.newPage();
      await openStep(page, lang);
      const step = page.getByTestId('setup-terms');
      await expect(step).toBeVisible();
      if (lang === 'ar') await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
      const a = {
        accept: step.locator('[data-next]'), without: page.getByTestId('setup-terms-without'),
        tick: step.locator('input[name=accept_terms]'), name: step.locator('#setup-terms-name'),
      };
      await expectBothAnswers(page, a, 'on arrival');
      await expectTextReachable(page.getByTestId('setup-terms-text-end'), step.locator('.setup-nav'), 'scrolled to the end');
      await expectBothAnswers(page, a, 'scrolled to the end');

      await a.accept.tap();
      await expect(page.locator('#setup-err-11')).toBeVisible();
      await expect(page.locator('#setup-err-11')).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'after a refusal');

      await a.name.tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      await page.waitForTimeout(150); // osk.js moves the field 60 ms after it opens
      await expect(a.name).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'keyboard open');

      // The same from the top of the page: nothing was scrolled before.
      await openStep(page, lang);
      await a.name.tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      await page.waitForTimeout(300);
      await expect(a.name).toBeInViewport({ ratio: 1 });
      await expectBothAnswers(page, a, 'keyboard opened from the top');
      await ctx.close();
    });
  }
}
