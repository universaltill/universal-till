import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';

// ut-docs#8773, second review: a refused tick says why, only a person's own
// tick counts, and the text must be readable, not merely uncovered. On the
// till of run-till-partner-notice.sh, like the other two partner notice specs.
const box = (page: Page) => page.locator('#ir-partner-confirm');
const refused = (page: Page) => page.locator('#ir-partner-refused');

test.beforeEach(async ({ page }) => {
  await page.goto('/');
  await page.getByTestId('bugreport-toggle').click();
  await expect(box(page)).toBeVisible();
});

// !important on every declaration: the till's light effects mode (CI runs it)
// forces filter and text-shadow off with !important, and the test style must win.
const important = (css: string) => css.replace(/;?\s*}/g, ' !important; }').replace(/;(?!\s*!)(?=\s*[a-z-]+\s*:)/g, ' !important;');
const style = (page: Page, css: string) => page.addStyleTag({ content: important(css) }).then((h) => h.evaluate((el) => { (el as HTMLElement).id = 'e2e-style'; }));
const unstyle = (page: Page) => page.evaluate(() => document.getElementById('e2e-style')!.remove());

test('a refused tick says why, announced and on screen, and the next good tick clears it', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 600 });
  await expect(refused(page)).toHaveAttribute('role', 'alert');
  await expect(refused(page)).toBeEmpty();
  await style(page, '#ir-partner-notice { opacity: 0; }');
  await box(page).click();
  await expect(box(page)).not.toBeChecked();
  await expect(refused(page)).toContainText('tick again');
  await expect(refused(page)).toBeInViewport({ ratio: 0.9 });
  await unstyle(page);
  await box(page).click();
  await expect(box(page)).toBeChecked();
  await expect(refused(page)).toBeEmpty();
});

// element.click() on the box, or on the label around it, ends in a change
// event that Chromium marks as trusted.
for (const how of ['the box', 'the label', 'a change event'] as const) {
  test(`a tick made by a script through ${how} does not count`, async ({ page }) => {
    await box(page).evaluate((el, h) => {
      const b = el as HTMLInputElement;
      if (h === 'the box') b.click();
      else if (h === 'the label') (b.closest('label') as HTMLElement).click();
      else { b.checked = true; b.dispatchEvent(new Event('change', { bubbles: true })); }
    }, how);
    await expect(box(page)).not.toBeChecked();
    await expect(refused(page)).not.toBeEmpty();
    // The person's own tick on the text works right after it.
    await page.locator('#ir-partner-notice').click();
    await expect(box(page)).toBeChecked();
  });
}

for (const [name, css] of [
  ['1px text', '#ir-partner-notice { font-size: 1px; }'],
  ['shrunk text', '#ir-partner-notice { display: inline-block; transform: scale(.3); }'],
  ['text squeezed sideways', '#ir-partner-notice { display: inline-block; transform: scaleX(.1); }'],
  ['transparent text', '#ir-partner-notice { color: transparent; }'],
  ['text with a transparent fill', '#ir-partner-notice { -webkit-text-fill-color: rgba(0, 0, 0, .05); }'],
  ['text in the colour of the panel', '#ir-partner-notice { color: #fff; } #bugreport-panel { background: #fff; }'],
  ['zero opacity', '#ir-partner-notice { opacity: 0; }'],
  ['a faint row', '#bugreport-panel .bugreport-partner-confirm { opacity: .3; }'],
  ['blurred text', '#ir-partner-notice { filter: blur(6px); }'],
  ['a blurred row', '#bugreport-panel .bugreport-partner-confirm { filter: blur(6px); }'],
] as const) {
  test(`${name} cannot be confirmed`, async ({ page }) => {
    await style(page, css);
    await box(page).focus();
    await page.keyboard.press('Space');
    await expect(box(page)).not.toBeChecked();
    await expect(refused(page)).not.toBeEmpty();
    await unstyle(page);
    await page.keyboard.press('Space');
    await expect(box(page)).toBeChecked();
  });
}

// The shop's own dark theme and large text are readable.
for (const [name, css] of [
  ['dark colours', '#bugreport-panel { background: #0f172a; } #ir-partner-notice { color: #94a3b8; }'],
  ['large text', '#ir-partner-notice { font-size: 20px; }'],
] as const) {
  test(`${name} can be confirmed`, async ({ page }) => {
    await style(page, css);
    await page.locator('#ir-partner-notice').scrollIntoViewIfNeeded();
    await box(page).click();
    await expect(box(page)).toBeChecked();
  });
}
