import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { answerTillConfirm, openPhoneDrawer } from './helpers';

// ut-docs#8757, the "on" path: the till of run-till-partner-notice.sh has the
// support partner notice turned on. The shipped build has it off.
// ut-docs#8757: the panel says who can read the report and sends the version of
// that text; without the text on the page (a cached old panel) nothing is sent.
for (const shown of [true, false]) {
  test(`${shown ? 'shown and ticked, its version is sent' : 'not shown, nothing is sent'}`, async ({ page }) => {
    await page.goto('/');
    await page.getByTestId('bugreport-toggle').click();
    const notice = page.locator('#ir-partner-notice');
    await expect(notice).toBeVisible();
    await expect(notice).toContainText('support partner');
    if (shown) await page.locator('#ir-partner-confirm').check();
    else await notice.evaluate((el) => el.remove());
    await page.locator('#ir-note').fill('e2e: partner notice');
    await page.locator('#ir-contact-email').fill('owner@shop.example');
    const req = page.waitForRequest((r) => r.url().includes('/api/issue-reports') && r.method() === 'POST');
    await page.locator('#ir-save-btn').click();
    const body = (await req).postData() ?? '';
    if (shown) expect(body).toMatch(/name="partner_notice"\r?\n\r?\n1\r?\n/);
    else expect(body).not.toContain('partner_notice');
    await expect(page.locator('#ir-status')).toContainText('Saved');
  });
}

// The text must be readable as the panel opens, on the short till screens too:
// Save sits above it, so a text below the fold tells nobody anything.
for (const [w, h] of [[1024, 600], [1280, 720], [1280, 800], [360, 740]] as const) {
  test(`whole text on screen as the panel opens, ${w}x${h}`, async ({ page }) => {
    await page.setViewportSize({ width: w, height: h });
    await page.goto('/');
    if (w < 700) await openPhoneDrawer(page);
    await page.getByTestId('bugreport-toggle').click();
    const panel = (await page.getByTestId('bugreport-panel').boundingBox())!;
    const box = (await page.locator('#ir-partner-notice').boundingBox())!;
    expect(box.y).toBeGreaterThanOrEqual(panel.y);
    expect(box.y + box.height).toBeLessThanOrEqual(panel.y + panel.height);
  });
}

// Sets the fields and clicks inside the page: Playwright's own actions would
// scroll the panel, and with it the notice.
async function saveWithoutScrolling(page: Page, note: string): Promise<string> {
  await expect(page.locator('#ir-contact-email')).toHaveCount(1);
  await page.evaluate((n) => {
    (document.getElementById('ir-note') as HTMLTextAreaElement).value = n;
    (document.getElementById('ir-contact-email') as HTMLInputElement).value = 'owner@shop.example';
  }, note);
  const req = page.waitForRequest((r) => r.url().includes('/api/issue-reports') && r.method() === 'POST');
  await page.evaluate(() => document.getElementById('ir-save-btn')!.click());
  const body = (await req).postData() ?? '';
  await expect(page.locator('#ir-note')).toHaveValue(''); // saved: the draft is gone
  return body;
}
const MARKER = /name="partner_notice"\r?\n\r?\n1\r?\n/;
const scrollPanel = (page: Page, to: number) => page.evaluate((y) => { document.getElementById('bugreport-panel')!.scrollTop = y; }, to);

// A tick on a text that is cut off is taken back and brings the text into view.
test('cut off: the tick does not hold; with the text in view it does', async ({ page }) => {
  await page.goto('/');
  // A panel too short for the text (a longer translation, large text, a small window).
  await page.addStyleTag({ content: '#bugreport-panel { max-height: 150px !important; }' });
  await page.getByTestId('bugreport-toggle').click();
  const box = page.locator('#ir-partner-confirm');
  await scrollPanel(page, 0);
  await box.evaluate((el) => (el as HTMLElement).focus({ preventScroll: true }));
  await page.keyboard.press('Space');
  await expect(box).not.toBeChecked();
  await expect(page.locator('#ir-partner-notice')).toBeInViewport({ ratio: 0.9 });
  await page.keyboard.press('Space');
  await expect(box).toBeChecked();
  expect(await saveWithoutScrolling(page, 'read')).toMatch(MARKER);
});

// The tick belongs to one report, not to the page.
for (const [name, end] of [
  ['a saved report', async (page: Page) => { expect(await saveWithoutScrolling(page, 'first')).toMatch(MARKER); }],
  ['a discarded draft', async (page: Page) => {
    await page.getByTestId('bugreport-discard').click();
    await answerTillConfirm(page, 'confirm');
    await expect(page.getByTestId('bugreport-panel')).toBeHidden();
  }],
] as const) {
  test(`the next report after ${name} starts without the tick`, async ({ page }) => {
    await page.goto('/');
    await page.getByTestId('bugreport-toggle').click();
    await page.locator('#ir-note').fill('ticked');
    await page.locator('#ir-partner-confirm').check();
    await end(page);
    if (!(await page.getByTestId('bugreport-panel').isVisible())) await page.getByTestId('bugreport-toggle').click();
    await expect(page.locator('#ir-partner-confirm')).not.toBeChecked();
    expect(await saveWithoutScrolling(page, 'second')).not.toContain('partner_notice');
    await page.locator('#ir-partner-confirm').check();
    expect(await saveWithoutScrolling(page, 'third')).toMatch(MARKER);
  });
}

// A language without the text shows no English text and sends no marker.
test('Persian without a translation: no notice, no marker', async ({ page }) => {
  await page.goto('/?lang=fa');
  await page.getByTestId('bugreport-toggle').click();
  await expect(page.locator('#ir-partner-notice')).toHaveCount(0);
  expect(await saveWithoutScrolling(page, 'fa')).not.toContain('partner_notice');
});
