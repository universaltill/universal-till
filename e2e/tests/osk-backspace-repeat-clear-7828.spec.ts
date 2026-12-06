import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, setOskMode } from './helpers';

// ut-docs#7828: the OSK's backspace removed one char per tap and the
// email/number fields have no caret, so fixing a long prefilled address
// took dozens of taps. Hold-to-repeat on the backspace key (500 ms delay,
// then every 75 ms) plus a Clear key that empties the whole field (not on
// textareas). Row 5 is ?123, CLEAR, ... (UX).

const VALUE = 'owner.contact.addr@example.com'; // 30 chars
const field = (page: Page) => page.locator('#ir-contact-email');
const bs = (page: Page) => page.locator('#osk button[data-k="⌫"]');
const clearKey = (page: Page) => page.locator('#osk button[data-k="CLEAR"]');

async function openEmail(page: Page) {
  await setOskMode(page, 'on');
  await page.goto('/');
  await page.getByTestId('bugreport-toggle').click();
  await expect(field(page)).toBeVisible();
  await field(page).fill(VALUE);
  await page.evaluate(() => {
    (window as any).__n = 0;
    document.addEventListener('input', (e) => {
      if ((e.target as HTMLElement).id === 'ir-contact-email') (window as any).__n++;
    });
  });
  await field(page).click();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
}
const events = (page: Page) => page.evaluate(() => (window as any).__n as number);
async function centre(page: Page, sel: string) {
  const b = await page.locator(sel).boundingBox();
  if (!b) throw new Error('no box ' + sel);
  return { x: b.x + b.width / 2, y: b.y + b.height / 2 };
}

test.afterEach(async ({ page }) => {
  await field(page).fill('', { timeout: 1000 }).catch(() => {});
  await page.locator('#ir-note').fill('', { timeout: 1000 }).catch(() => {});
  await setOskMode(page, 'auto');
});

test('Clear key empties the email field with exactly one input event, keeps focus and the keyboard', async ({ page }) => {
  const assertClean = watchConsole(page);
  await openEmail(page);
  await clearKey(page).click();
  await expect(field(page)).toHaveValue('');
  expect(await events(page)).toBe(1);
  await expect(field(page)).toBeFocused();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  await clearKey(page).click();
  expect(await events(page)).toBe(1); // already empty: no-op
  assertClean();
});

test('a tap on backspace removes exactly one char', async ({ page }) => {
  await openEmail(page);
  await bs(page).click();
  await expect(field(page)).toHaveValue(VALUE.slice(0, -1));
  expect(await events(page)).toBe(1);
  await page.waitForTimeout(800);
  await expect(field(page)).toHaveValue(VALUE.slice(0, -1));
});

test('holding backspace repeats until the field is empty, with osk-held feedback', async ({ page }) => {
  await openEmail(page);
  const c = await centre(page, '#osk button[data-k="⌫"]');
  await page.mouse.move(c.x, c.y);
  await page.mouse.down();
  await expect(bs(page)).toHaveClass(/osk-held/);
  await expect(field(page)).toHaveValue('', { timeout: 5000 });
  await page.mouse.up();
  await expect(bs(page)).not.toHaveClass(/osk-held/);
  await expect(field(page)).toHaveValue('');
});

test('a short hold removes 1-3 chars and nothing after release', async ({ page }) => {
  await openEmail(page);
  const c = await centre(page, '#osk button[data-k="⌫"]');
  await page.mouse.move(c.x, c.y);
  await page.mouse.down();
  await page.waitForTimeout(650);
  await page.mouse.up();
  const len = (await field(page).inputValue()).length;
  expect(VALUE.length - len).toBeGreaterThanOrEqual(1);
  expect(VALUE.length - len).toBeLessThanOrEqual(3);
  await page.waitForTimeout(300);
  expect((await field(page).inputValue()).length).toBe(len);
});

test('sliding off the key stops the repeat and the release types nothing', async ({ page }) => {
  await openEmail(page);
  const c = await centre(page, '#osk button[data-k="⌫"]');
  await page.mouse.move(c.x, c.y);
  await page.mouse.down();
  await page.waitForTimeout(700);
  const q = await centre(page, '#osk button[data-k="q"]');
  await page.mouse.move(q.x, q.y, { steps: 3 });
  const len = (await field(page).inputValue()).length;
  await page.waitForTimeout(300);
  expect((await field(page).inputValue()).length).toBe(len);
  await page.mouse.up();
  await expect(field(page)).not.toHaveValue(/q$/);
  expect((await field(page).inputValue()).length).toBe(len);
});

test('keyboard row 5 order starts ?123, CLEAR and labels come from locale keys', async ({ page }) => {
  await openEmail(page);
  const keys = await page.locator('#osk .osk-row:last-child button').evaluateAll((bs) => bs.map((b) => (b as HTMLElement).dataset.k));
  expect(keys.slice(0, 2)).toEqual(['?123', 'CLEAR']);
  await expect(bs(page)).toHaveAttribute('aria-label', 'Backspace');
  await expect(clearKey(page)).toHaveText('Clear');
});

test('number pad: Clear + hold work, still 5 rows, reserved height unchanged', async ({ page }) => {
  await setOskMode(page, 'on');
  await page.goto('/inventory');
  await page.locator('#stock-table .stock-row[data-variant=""]').first().locator('td').first().click();
  const cost = page.locator('#stock-cost');
  await cost.fill('123456.78');
  await cost.click();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  await expect(page.locator('#osk .osk-row')).toHaveCount(5);
  const h = () => page.evaluate(() => document.documentElement.style.getPropertyValue('--osk-reserved-height'));
  const before = await h();
  expect(before).not.toBe('');
  await expect(clearKey(page)).toBeVisible();
  const c = await centre(page, '#osk button[data-k="⌫"]');
  await page.mouse.move(c.x, c.y);
  await page.mouse.down();
  await expect(cost).toHaveValue('', { timeout: 5000 });
  await page.mouse.up();
  await cost.fill('9.99');
  await clearKey(page).click();
  await expect(cost).toHaveValue('');
  expect(await h()).toBe(before);
});

test('signed pad keeps CLEAR beside the minus key and still has 5 rows', async ({ page }) => {
  await setOskMode(page, 'on');
  await page.goto('/inventory');
  await page.locator('#stock-table .stock-row[data-variant=""]').first().locator('td').first().click();
  const q = page.locator('#stock-form input[name="quantity"]');
  await q.click();
  await expect(page.locator('#osk .osk-row')).toHaveCount(5);
  const keys = await page.locator('#osk .osk-row:last-child button').evaluateAll((bs) => bs.map((b) => (b as HTMLElement).dataset.k));
  expect(keys).toEqual(['CLEAR', '-', '↵']);
});

test('textarea gets no Clear key but the row stays and hold-backspace works', async ({ page }) => {
  await setOskMode(page, 'on');
  await page.goto('/');
  await page.getByTestId('bugreport-toggle').click();
  const note = page.locator('#ir-note');
  await note.fill('hello world note text');
  await note.click();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  await expect(clearKey(page)).toHaveCount(0);
  await expect(page.locator('#osk .osk-row')).toHaveCount(5);
  const c = await centre(page, '#osk button[data-k="⌫"]');
  await page.mouse.move(c.x, c.y);
  await page.mouse.down();
  await expect.poll(async () => (await note.inputValue()).length, { timeout: 5000 }).toBeLessThan(10);
  await page.mouse.up();
});

// Tester B2: a second finger cancels a running hold-repeat; the first finger's
// later release must then add no deletion, and the second key acts normally.
async function touch(page: Page, sel: string, type: 'pointerdown' | 'pointerup', id: number) {
  await page.evaluate(([s, t, i]) => {
    const el = document.querySelector(s as string) as HTMLElement;
    const r = el.getBoundingClientRect();
    el.dispatchEvent(new PointerEvent(t as string, {
      bubbles: true, cancelable: true, composed: true, pointerId: i as number, pointerType: 'touch',
      isPrimary: i === 1, clientX: r.x + r.width / 2, clientY: r.y + r.height / 2, button: 0, buttons: t === 'pointerdown' ? 1 : 0,
    }));
  }, [sel, type, id] as const);
}

test('second finger during a backspace hold: the first release deletes nothing and the second key types', async ({ page }) => {
  await openEmail(page);
  await touch(page, '#osk button[data-k="⌫"]', 'pointerdown', 1);
  await expect(bs(page)).toHaveClass(/osk-held/);
  await page.waitForTimeout(300);
  const held = await field(page).inputValue();
  expect(held.length).toBeLessThan(VALUE.length);
  await touch(page, '#osk button[data-k="s"]', 'pointerdown', 2);
  await touch(page, '#osk button[data-k="s"]', 'pointerup', 2);
  await expect(field(page)).toHaveValue(held + 's');
  await touch(page, '#osk button[data-k="⌫"]', 'pointerup', 1);
  await page.waitForTimeout(300);
  await expect(field(page)).toHaveValue(held + 's');
  await expect(bs(page)).not.toHaveClass(/osk-held/);
});

test('touch tap on backspace still removes exactly one char', async ({ page }) => {
  await openEmail(page);
  await touch(page, '#osk button[data-k="⌫"]', 'pointerdown', 1);
  await touch(page, '#osk button[data-k="⌫"]', 'pointerup', 1);
  await page.waitForTimeout(700);
  await expect(field(page)).toHaveValue(VALUE.slice(0, -1));
});
