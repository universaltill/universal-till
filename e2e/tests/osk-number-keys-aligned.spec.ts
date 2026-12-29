import { test, expect } from './fixtures';
import { watchConsole, setOskMode, openNewItemForm } from './helpers';

// Owner, 2026-12-29: on the number keyboard the row with the decimal key, 0
// and delete sat to the left of the digits above it, because delete was drawn
// wider. Every key now sits exactly under the one above; the last row (Enter,
// or minus and Enter) is as wide as the three columns.
test.afterEach(async ({ page }) => {
  await setOskMode(page, 'auto');
});

for (const width of [360, 800, 1280]) {
  for (const signed of [false, true]) {
    test(`number keys line up in three columns at ${width}px${signed ? ', with minus' : ''}`, async ({ page }) => {
      const assertClean = watchConsole(page);
      await page.setViewportSize({ width, height: 1100 });
      await setOskMode(page, 'on');
      await page.goto('/catalog');
      await openNewItemForm(page);
      // A plain numeric field of the page, so the test does not depend on one form.
      await page.evaluate((s) => {
        const i = document.createElement('input');
        i.type = 'text';
        i.id = 'osk-align-probe';
        i.inputMode = 'decimal';
        if (s) i.pattern = '-?[0-9]*';
        document.querySelector('#item-name')!.after(i);
      }, signed);
      await page.locator('#osk-align-probe').click();
      await expect(page.locator('#osk button[data-k="7"]')).toBeVisible();

      const rows = await page.locator('#osk .osk-row').evaluateAll((els) =>
        els.map((r) => [...r.children].map((k) => {
          const b = k.getBoundingClientRect();
          return { key: (k as HTMLElement).dataset.k, left: b.left, right: b.right };
        })));
      expect(rows).toHaveLength(5);
      const top = rows[0];
      for (const row of rows.slice(1, 4)) {
        expect(row).toHaveLength(3);
        row.forEach((k, i) => {
          expect(Math.abs(k.left - top[i].left), `${k.key} left edge`).toBeLessThan(1);
          expect(Math.abs(k.right - top[i].right), `${k.key} right edge`).toBeLessThan(1);
        });
      }
      const last = rows[4];
      expect(last.map((k) => k.key)).toEqual(signed ? ['-', '↵'] : ['↵']);
      expect(Math.abs(last[0].left - top[0].left)).toBeLessThan(1);
      expect(Math.abs(last[last.length - 1].right - top[2].right)).toBeLessThan(1);
      if (signed) expect(Math.abs(last[0].right - top[0].right)).toBeLessThan(1);
      assertClean();
    });
  }
}
