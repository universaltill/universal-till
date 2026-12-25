import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { answerTillConfirm, openPhoneDrawer } from './helpers';

// ut-docs#8757, the "on" path: the till of run-till-partner-notice.sh has the
// support partner notice turned on. The shipped build has it off.
// ut-docs#8757: the panel says who can read the report and sends the version of
// that text; without the text on the page (a cached old panel) nothing is sent.
for (const shown of [true, false]) {
  test(`${shown ? 'shown, its version is sent' : 'not shown, nothing is sent'}`, async ({ page }) => {
    await page.goto('/');
    await page.getByTestId('bugreport-toggle').click();
    const notice = page.locator('#ir-partner-notice');
    await expect(notice).toBeVisible();
    await expect(notice).toContainText('support partner');
    if (!shown) await notice.evaluate((el) => el.remove());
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

test('cut off and never scrolled to: nothing is sent; once read, the version is', async ({ page }) => {
  await page.goto('/');
  // A panel too short for the text (a longer translation, large text, a small window).
  await page.addStyleTag({ content: '#bugreport-panel { max-height: 150px !important; }' });
  await page.getByTestId('bugreport-toggle').click();
  expect(await saveWithoutScrolling(page, 'cut off')).not.toContain('partner_notice');
  await page.locator('#ir-partner-notice').scrollIntoViewIfNeeded();
  await page.waitForTimeout(300);
  expect(await saveWithoutScrolling(page, 'read')).toMatch(MARKER);
});

// "Seen" belongs to one report, not to the page.
for (const [name, end] of [
  ['a saved report', async (page: Page) => { expect(await saveWithoutScrolling(page, 'first')).toMatch(MARKER); }],
  ['a discarded draft', async (page: Page) => {
    await page.getByTestId('bugreport-discard').click();
    await answerTillConfirm(page, 'confirm');
    await expect(page.getByTestId('bugreport-panel')).toBeHidden();
  }],
] as const) {
  test(`the next report after ${name} starts unseen`, async ({ page }) => {
    await page.goto('/');
    await page.getByTestId('bugreport-toggle').click();
    await page.locator('#ir-note').fill('seen');
    await page.waitForTimeout(300); // the notice is on screen as the panel opens
    // Now it is out of sight, and stays so through the end of this report.
    await page.addStyleTag({ content: '#bugreport-panel { max-height: 150px !important; }' });
    await scrollPanel(page, 0);
    await end(page);
    if (!(await page.getByTestId('bugreport-panel').isVisible())) await page.getByTestId('bugreport-toggle').click();
    await scrollPanel(page, 0);
    await page.waitForTimeout(300);
    expect(await saveWithoutScrolling(page, 'second')).not.toContain('partner_notice');
    // Read again: the third report carries it.
    await page.locator('#ir-partner-notice').scrollIntoViewIfNeeded();
    await page.waitForTimeout(300);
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
