import { test, expect } from './fixtures';

// An English sentence on a right-to-left till keeps its word order, but it
// stands where the page begins: under the heading, not at the far side.
for (const lang of ['ar', 'en']) {
  test(`"There is no notice waiting." stands at the page's start (${lang})`, async ({ page }) => {
    await page.goto(`/terms-notice?lang=${lang}`);
    const line = page.getByTestId('terms-notice-none');
    await expect(line).toBeVisible();
    const gap = await line.evaluate((p) => {
      const range = document.createRange();
      range.selectNodeContents(p);
      const text = range.getBoundingClientRect(), box = p.getBoundingClientRect();
      return document.documentElement.dir === 'rtl' ? box.right - text.right : text.left - box.left;
    });
    expect(Math.abs(gap)).toBeLessThan(3);
    // The full stop stays at the sentence's own end.
    expect(await line.evaluate((p) => getComputedStyle(p.querySelector('bdi') ?? p).direction)).toBe('ltr');
  });
}
