import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, setOskMode } from './helpers';

// Owner 2026-12-16: "I need change language option on the keyboard, they can
// type in different languages." The on-screen keyboard's globe key lists the
// layouts (web/public/osk-layouts.js); the chosen one types into the field,
// is remembered on this till, and never changes the till's own language. The
// barcode field stays Latin. Real OSK keys only, never fill(), so a wrong
// layout or a lost key would fail here.

const key = (page: Page, k: string) => page.locator(`#osk button[data-k="${k}"]`);
const globe = (page: Page) => key(page, 'LANG');

async function typeKeys(page: Page, keys: string[]) {
  for (const k of keys) await key(page, k).click();
}

async function pickLayout(page: Page, id: string) {
  await globe(page).click();
  await expect(page.locator('#osk .osk-menu')).toBeVisible();
  await page.locator(`#osk button[data-lang="${id}"]`).click();
  await expect(page.locator('#osk .osk-menu')).toHaveCount(0);
}

async function openCustomerSearch(page: Page) {
  await page.goto('/settings#settings-data');
  const q = page.locator('#cust-q');
  await q.scrollIntoViewIfNeeded();
  await q.click();
  await expect(page.locator('#osk')).toBeVisible();
  return q;
}

test.afterEach(async ({ page }) => {
  await page.evaluate(() => localStorage.removeItem('ut.osk.layout')).catch(() => {});
  await setOskMode(page, 'auto');
});

test('the globe switches the keyboard language and types Arabic, Persian, German, Turkish and Greek into a customer search', async ({ page }) => {
  const assertClean = watchConsole(page);
  await setOskMode(page, 'on');
  const q = await openCustomerSearch(page);
  const html = page.locator('html');
  await expect(html).toHaveAttribute('lang', /^en/);

  // Default: the page language's layout.
  await expect(globe(page)).toContainText('EN');
  await expect(key(page, 'SPACE')).toHaveText('English');
  await expect(globe(page)).toHaveAttribute('aria-label', 'Keyboard language');

  // Arabic: right-to-left field, letters in typing order.
  await pickLayout(page, 'ar');
  await expect(key(page, 'SPACE')).toHaveText('العربية');
  await typeKeys(page, ['م', 'ر', 'ح', 'ب', 'ا']);
  await expect(q).toHaveValue('مرحبا');
  await expect(q).toHaveAttribute('dir', 'auto');
  // The till's own language did not change.
  await expect(html).toHaveAttribute('lang', /^en/);
  await expect(html).toHaveAttribute('dir', 'ltr');

  // Persian, with a number after the word: nothing is reversed.
  await q.fill('');
  await q.click();
  await pickLayout(page, 'fa');
  await typeKeys(page, ['س', 'ل', 'ا', 'م', 'SPACE', '۱', '۲']);
  await expect(q).toHaveValue('سلام ۱۲');
  // Shift gives the Latin digits on the Persian layout.
  await key(page, '⇧').click();
  await key(page, '3').click();
  await expect(q).toHaveValue('سلام ۱۲3');

  // German: umlauts and ß, Shift+ß = SS.
  await q.fill('');
  await q.click();
  await pickLayout(page, 'de');
  await typeKeys(page, ['g', 'r', 'ü', 'ß', 'e']);
  await expect(q).toHaveValue('grüße');

  // Turkish: Shift + i is the dotted capital İ (the layout's own locale).
  await q.fill('');
  await q.click();
  await pickLayout(page, 'tr');
  await key(page, '⇧').click();
  await key(page, 'i').click();
  await typeKeys(page, ['ş', 'ç', 'ı']);
  await expect(q).toHaveValue('İşçı');

  // Greek: accented vowels on the keyboard, Shift upper-cases.
  await q.fill('');
  await q.click();
  await pickLayout(page, 'el');
  await key(page, '⇧').click();
  await key(page, 'γ').click();
  await typeKeys(page, ['ε', 'ι', 'ά']);
  await expect(q).toHaveValue('Γειά');

  assertClean();
});

test('the chosen layout is remembered on this till, and the barcode field stays Latin', async ({ page }) => {
  const assertClean = watchConsole(page);
  await setOskMode(page, 'on');
  await openCustomerSearch(page);
  await pickLayout(page, 'el');
  await expect(globe(page)).toContainText('ΕΛ');

  // A new page: the keyboard opens in Greek again.
  await openCustomerSearch(page);
  await expect(globe(page)).toContainText('ΕΛ');
  await expect(key(page, 'SPACE')).toHaveText('Ελληνικά');

  // The sale screen's barcode field: Latin, no globe, whatever was chosen.
  await page.goto('/');
  const scan = page.locator('.scan-row input[name="code"]');
  await scan.click();
  await expect(page.locator('#osk')).toBeVisible();
  await expect(globe(page)).toHaveCount(0);
  await expect(key(page, 'SPACE')).toHaveText('English');
  await typeKeys(page, ['a', 'b', '1']);
  await expect(scan).toHaveValue('ab1');

  assertClean();
});

test('a long press on a letter offers its accents', async ({ page }) => {
  const assertClean = watchConsole(page);
  await setOskMode(page, 'on');
  const q = await openCustomerSearch(page);
  await pickLayout(page, 'fr');

  const e = key(page, 'e');
  await expect(e).toHaveClass(/osk-has-alt/);
  const box = (await e.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await expect(page.locator('#osk .osk-alt')).toBeVisible();
  await page.mouse.up();
  // The lift of the long press types nothing.
  await expect(q).toHaveValue('');
  await page.locator('#osk .osk-alt button[data-alt="ê"]').click();
  await expect(q).toHaveValue('ê');
  await expect(page.locator('#osk .osk-alt')).toHaveCount(0);

  // A short tap still types the plain letter.
  await e.click();
  await expect(q).toHaveValue('êe');

  assertClean();
});
