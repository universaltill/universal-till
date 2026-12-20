import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { mkdirSync } from 'fs';

// 2026-12-20: the "Why is this line being removed?" sheet's three reason
// buttons (Void / Comp / Waste) each carry an icon, a name and a one-line
// plain-English hint, in three distinct colours, and still post the same
// reason as before. Screenshots for the owner go to SHOTS_DIR when set.

const SHOTS_DIR = process.env.SHRINKAGE_SHOTS_DIR || '';

const REASONS: Array<{ reason: string; label: string; hint: RegExp }> = [
  { reason: 'void', label: 'Void', hint: /by mistake.*stock unchanged/i },
  { reason: 'comp', label: 'Comp', hint: /free.*stock goes down/i },
  { reason: 'waste', label: 'Waste', hint: /Spoiled.*stock goes down/i },
];

async function addPricedLine(page: Page) {
  await page.goto('/');
  await page.request.post('/api/pos/reset');
  await page.goto('/');
  const tile = page.locator('.products-tab-panel .btn-tile').first();
  await expect(tile).toBeVisible();
  await tile.click();
  await expect(page.locator('#basket-lines .shrinkage-remove-toggle')).toHaveCount(1);
}

async function openSheet(page: Page) {
  const toggle = page.locator('#basket-lines .shrinkage-remove-toggle').first();
  if (await toggle.isHidden()) await page.locator('.basket-phonebar').click();
  await toggle.click();
  const sheet = page.locator('.shrinkage-sheet[open]').first();
  await expect(sheet).toBeVisible();
  return sheet;
}

test.describe('shrinkage reason sheet icons and hints', () => {
  test('three buttons, each with icon, name and hint; first is focused', async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await addPricedLine(page);
    const sheet = await openSheet(page);
    const buttons = sheet.locator('.shrinkage-sheet-actions .btn');
    await expect(buttons).toHaveCount(3);

    const colours = new Set<string>();
    for (let i = 0; i < REASONS.length; i++) {
      const b = buttons.nth(i);
      const r = REASONS[i];
      await expect(b).toHaveAttribute('data-reason', r.reason);
      await expect(b.locator('.btn-ico svg')).toHaveCount(1);
      await expect(b.locator('.shrinkage-reason-label')).toHaveText(r.label);
      await expect(b.locator('.shrinkage-reason-hint')).toHaveText(r.hint);
      // Name is just the label (hint is the description), so role lookups by name still work.
      await expect(sheet.getByRole('button', { name: r.label, exact: true })).toHaveCount(1);
      const box = await b.boundingBox();
      expect(box!.height).toBeGreaterThanOrEqual(44);
      colours.add(await b.evaluate((e) => getComputedStyle(e).backgroundColor));
    }
    expect(colours.size, 'three distinct colours').toBe(3);

    // WCAG AA: white text on each background is at least 4.5:1.
    for (let i = 0; i < 3; i++) {
      const ratio = await buttons.nth(i).evaluate((e) => {
        const lum = (c: string) => {
          const m = c.match(/\d+(\.\d+)?/g)!.map(Number).slice(0, 3).map((v) => {
            v /= 255;
            return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
          });
          return 0.2126 * m[0] + 0.7152 * m[1] + 0.0722 * m[2];
        };
        const cs = getComputedStyle(e);
        const a = lum(cs.color), b = lum(cs.backgroundColor);
        return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
      });
      expect(ratio).toBeGreaterThanOrEqual(4.5);
    }

    // The existing default focus lands on the first button.
    await expect(buttons.first()).toBeFocused();
    // Keyboard: Tab moves to the second reason.
    await page.keyboard.press('Tab');
    await expect(buttons.nth(1)).toBeFocused();
    await page.keyboard.press('Shift+Tab');

  });

  for (const r of REASONS) {
    test(`tapping ${r.label} still posts reason=${r.reason}`, async ({ page }) => {
      await addPricedLine(page);
      const sheet = await openSheet(page);
      const [req] = await Promise.all([
        page.waitForRequest((q) => q.url().includes('/api/pos/remove') && q.method() === 'POST'),
        sheet.getByRole('button', { name: r.label, exact: true }).click(),
      ]);
      expect(req.postData() || '').toContain(`reason=${r.reason}`);
      await expect(page.locator('#basket-lines .shrinkage-remove-toggle')).toHaveCount(0);
    });
  }

  test('phone width: sheet fits, buttons stay 44px and inside the viewport', async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 640 });
    await addPricedLine(page);
    const sheet = await openSheet(page);
    const vw = 360;
    const buttons = sheet.locator('.shrinkage-sheet-actions .btn');
    for (let i = 0; i < 3; i++) {
      const box = (await buttons.nth(i).boundingBox())!;
      expect(box.height).toBeGreaterThanOrEqual(44);
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(vw);
    }
    await expect(buttons.first()).toBeFocused();
  });

  test('RTL: icon sits at the inline start (right edge), text aligns to the start', async ({ page }) => {
    await page.setViewportSize({ width: 1280, height: 800 });
    await addPricedLine(page);
    await page.evaluate(() => { document.documentElement.dir = 'rtl'; });
    const sheet = await openSheet(page);
    const b = sheet.locator('.shrinkage-sheet-actions .btn').first();
    const ico = (await b.locator('.btn-ico').boundingBox())!;
    const txt = (await b.locator('.shrinkage-reason-text').boundingBox())!;
    expect(ico.x).toBeGreaterThan(txt.x);
    if (SHOTS_DIR) await sheet.screenshot({ path: `${SHOTS_DIR}/sheet-rtl.png` });
  });

  for (const [w, h] of [[1280, 800], [800, 600], [360, 740]]) {
    test(`screenshot at ${w}px`, async ({ page }) => {
      test.skip(!SHOTS_DIR, 'set SHRINKAGE_SHOTS_DIR to save owner screenshots');
      mkdirSync(SHOTS_DIR, { recursive: true });
      await page.setViewportSize({ width: w, height: h });
      await addPricedLine(page);
      await openSheet(page);
      await page.screenshot({ path: `${SHOTS_DIR}/page-${w}.png` });
    });
  }
});
