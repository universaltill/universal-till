import { test, expect } from './fixtures';
import { gotoTillsSection, watchConsole } from './helpers';

// ut-docs#7461 item 2: the Phone card readers box shows one plain line ("The
// phone finds this till by itself."); the till's UUID sits behind a closed
// Details. Checked on a 1024x600 till and a 360x740 phone (UX: the long id is
// never on show unless asked for).
for (const vp of [
  { name: 'till 1024x600', width: 1024, height: 600 },
  { name: 'phone 360x740', width: 360, height: 740 },
]) {
  test(`reader box hides the till id behind Details (${vp.name})`, async ({ page }) => {
    const noConsoleErrors = watchConsole(page);
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await gotoTillsSection(page, 'readers');
    const box = page.locator('#reader-settings');
    await expect(box).toBeVisible();
    await expect(box).toContainText('The phone finds this till by itself.');

    const id = box.locator('.till-id');
    await expect(id).toBeHidden(); // inside the closed <details>
    const summary = box.locator('summary');
    const h = (await summary.boundingBox())!.height;
    expect(h).toBeGreaterThanOrEqual(44);
    // A flex summary loses the browser's own disclosure triangle, so "Details"
    // would read as plain text: the box draws its own (Tester, ut-docs#7461).
    const marker = await summary.evaluate((el) => getComputedStyle(el, '::before').content);
    expect(marker).toBe('"▸"');

    await summary.click();
    await expect(id).toBeVisible();
    await expect(id).toHaveText(/\S{8,}/);
    await expect(box).toContainText('Only if the phone cannot find this till');
    noConsoleErrors();
  });
}
