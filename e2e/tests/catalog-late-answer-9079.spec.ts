import type { Page, Route } from '@playwright/test';
import { test, expect } from './fixtures';
import { answerTillConfirm, closeItemForm, openNewItemForm } from './helpers';

// ut-docs#9079: an answer that belongs to an item which is no longer open
// must never fill the editor's panels under another item's name. The save
// itself still happens, and a save that failed is reported by item name.

const PANEL = '#catalog-variants';
const MSG = '#item-form-msg';
let n = 0;

async function newItem(page: Page, prefix: string) {
  const name = `${prefix} ${Date.now().toString(36)}${n++}`;
  await openNewItemForm(page);
  await page.locator('#item-name').fill(name);
  await page.locator('#item-price').fill('4.00');
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/catalog/item') && r.request().method() === 'POST'),
    page.locator('#item-form-submit').click(),
  ]);
  await closeItemForm(page);
  const id = (await card(page, name).getAttribute('data-id'))!;
  return { name, id };
}
const card = (page: Page, name: string) => page.locator('.catalog-row', { hasText: name });
async function open(page: Page, item: { name: string; id: string }, tab = 'variants') {
  await card(page, item.name).click();
  await page.locator(`#item-form-tab-${tab}`).click();
  if (tab === 'variants') await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', item.id);
}
async function twoItems(page: Page) {
  await page.goto('/catalog');
  const a = await newItem(page, 'Late A');
  const b = await newItem(page, 'Late B');
  await open(page, a);
  await page.locator('input[form="vf-new"][name="name"]').fill('Large');
  await page.locator('input[form="vf-new"].variant-price-major').fill('2.00');
  await page.locator('button[form="vf-new"][type=submit]').click();
  await expect(page.locator('.vg-row:not(.vg-new)')).toHaveCount(1);
  return { a, b };
}
// Lets matching requests reach the till at once and holds their answers.
async function hold(page: Page, match: RegExp, method = 'POST', answer?: (r: Route) => Promise<void>) {
  let release = () => {};
  const gate = new Promise<void>((r) => { release = r; });
  let arrived = () => {};
  const reached = new Promise<void>((r) => { arrived = r; });
  await page.route((u) => match.test(u.pathname + u.search), async (route) => {
    if (route.request().method() !== method) return route.fallback();
    if (answer) { arrived(); await gate; return answer(route); }
    const response = await route.fetch();
    arrived(); await gate;
    return route.fulfill({ response });
  });
  return { release, reached };
}
const setPrice = async (page: Page, price: string) => {
  const row = page.locator('.vg-row:not(.vg-new)');
  await row.locator('.variant-price-major').fill(price);
  await row.locator('button[type=submit]', { hasText: 'Save' }).click();
};
const done = (page: Page, part: string, method = 'POST') => page.waitForEvent('requestfinished', (r) => r.url().includes(part) && r.method() === method);
// Watches from now on for the other item's rows under the open item's name.
const watchFor = (page: Page, host: string, id: string) => page.evaluate(({ host, id }) => {
  const w = window as any; w.__wrong = 0;
  const look = () => { const h = document.querySelector(host); if (h && h.outerHTML.includes(id)) w.__wrong++; };
  new MutationObserver(look).observe(document.getElementById('item-form-modal')!, { childList: true, subtree: true, attributes: true });
}, { host, id });
const wrong = (page: Page) => page.evaluate(() => (window as any).__wrong as number);

for (const first of ['the save', 'the new rows'] as const) {
  test(`a price save answered after the switch, ${first} first: the open item's rows are shown, the price is saved`, async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (e) => errors.push(String(e)));
    const { a, b } = await twoItems(page);
    const save = await hold(page, /^\/api\/catalog\/variant$/);
    const rows = await hold(page, new RegExp(`item-variants\\?item_id=${b.id}`), 'GET');
    await setPrice(page, '3.50');
    await save.reached;
    await closeItemForm(page);
    await card(page, b.name).click();
    await page.locator('#item-form-tab-variants').click();
    // The first item's rows are gone at once: nothing can be entered there.
    await expect(page.locator('.vg-row:not(.vg-new)')).toHaveCount(0);
    await watchFor(page, PANEL, a.id);
    const saveDone = done(page, '/api/catalog/variant');
    if (first === 'the save') { save.release(); await saveDone; await page.waitForTimeout(200); rows.release(); }
    else { rows.release(); await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id); save.release(); await saveDone; await page.waitForTimeout(200); }
    await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
    expect(await wrong(page)).toBe(0);
    await expect(page.locator(MSG)).not.toContainText(a.name);
    await closeItemForm(page);
    await open(page, a);
    await expect(page.locator('.vg-row:not(.vg-new) .variant-price-major')).toHaveValue('3.50');
    expect(errors).toEqual([]);
  });
}

test('a barcode answered after the switch stays out, and the saved item card is still refreshed', async ({ page }) => {
  const { a, b } = await twoItems(page);
  const save = await hold(page, /^\/api\/catalog\/barcode$/);
  const code = `29${Date.now()}`.slice(0, 13);
  await page.locator(`${PANEL} .catalog-detail-side input[name="barcode"], ${PANEL} form.chip-add[hx-post="/api/catalog/barcode"] input[name="barcode"]`).first().fill(code);
  await page.locator(`${PANEL} form.chip-add[hx-post="/api/catalog/barcode"] button[type=submit]`).first().click();
  await save.reached;
  await closeItemForm(page);
  await open(page, b);
  await watchFor(page, PANEL, a.id);
  const saveDone = done(page, '/api/catalog/barcode');
  save.release(); await saveDone;
  await expect(page.locator(`#catalog-row-${a.id}`)).toContainText(code);
  expect(await wrong(page)).toBe(0);
  await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
});

for (const how of ['refused', 'html', 'network'] as const) {
  for (const editor of ['open', 'closed'] as const) {
    test(`a save that failed (${how}) after the switch is reported with the item's name (editor ${editor})`, async ({ page }) => {
      const { a, b } = await twoItems(page);
      const save = await hold(page, /^\/api\/catalog\/variant$/, 'POST', async (route) => {
        if (how === 'network') return route.abort();
        await route.fulfill({
          status: how === 'html' ? 409 : 400,
          contentType: how === 'html' ? 'text/html' : 'text/plain',
          body: how === 'html' ? `<div class="muted">changed elsewhere ${a.id}</div>` : 'Price is not valid',
        });
      });
      await setPrice(page, '3.50');
      await save.reached;
      await closeItemForm(page);
      await open(page, b);
      if (editor === 'closed') await closeItemForm(page);
      save.release();
      if (editor === 'closed') {
        await expect(page.locator('#pos-alert')).toBeVisible();
        await card(page, b.name).click();
      }
      await expect(page.locator(`${MSG} .pos-notice.error`)).toContainText(a.name);
      if (how === 'refused') await expect(page.locator(MSG)).toContainText('Price is not valid');
      await page.locator('#item-form-tab-variants').click();
      await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
      await expect(page.locator(PANEL)).not.toContainText('changed elsewhere');
    });
  }
}

test('rows that load slowly for the first item never show under the second', async ({ page }) => {
  const { a, b } = await twoItems(page);
  await closeItemForm(page);
  const rows = await hold(page, new RegExp(`item-variants\\?item_id=${a.id}`), 'GET');
  await card(page, a.name).click();
  await rows.reached;
  await closeItemForm(page);
  await card(page, b.name).click();
  await watchFor(page, PANEL, a.id);
  rows.release();
  await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
  expect(await wrong(page)).toBe(0);
});

test('a slow load does not reach a new, empty item either', async ({ page }) => {
  const { a } = await twoItems(page);
  await closeItemForm(page);
  const rows = await hold(page, new RegExp(`item-variants\\?item_id=${a.id}`), 'GET');
  await card(page, a.name).click();
  await rows.reached;
  await closeItemForm(page);
  await openNewItemForm(page);
  await watchFor(page, PANEL, a.id);
  const d = done(page, 'item-variants', 'GET');
  rows.release(); await d; await page.waitForTimeout(200);
  expect(await wrong(page)).toBe(0);
});

test('deleting an item does not leave the next one without its rows', async ({ page }) => {
  const { b } = await twoItems(page);
  // Only the reset after the delete names no item.
  await page.route((u) => u.pathname === '/api/catalog/item-variants', async (route) => {
    const own = new URL(route.request().url()).searchParams.get('item_id');
    await (own ? rows : reset);
    await route.continue();
  });
  let giveReset = () => {}, giveRows = () => {};
  const reset = new Promise<void>((r) => { giveReset = r; });
  const rows = new Promise<void>((r) => { giveRows = r; });
  const asked = page.waitForRequest((r) => /item-variants$/.test(r.url()));
  await page.locator('#item-form-delete').click();
  await answerTillConfirm(page, 'confirm');
  await asked;
  await card(page, b.name).click();
  await page.locator('#item-form-tab-variants').click();
  const d = done(page, 'item-variants', 'GET');
  giveReset(); await d; await page.waitForTimeout(200);
  giveRows();
  await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
});

test('the first item opened again still takes its own late answer', async ({ page }) => {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  const { a, b } = await twoItems(page);
  const save = await hold(page, /^\/api\/catalog\/variant$/);
  await setPrice(page, '3.50');
  await save.reached;
  await closeItemForm(page);
  await open(page, b);
  await closeItemForm(page);
  await open(page, a);
  const d = done(page, '/api/catalog/variant');
  save.release(); await d;
  await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', a.id);
  await expect(page.locator('.vg-row:not(.vg-new) .variant-price-major')).toHaveValue('3.50');
  await expect(page.locator(`${MSG} .pos-notice.error`)).toHaveCount(0);
  expect(errors).toEqual([]);
});

// --- Review findings -------------------------------------------------------
// A boosted visit: the page is swapped, its scripts' requests live on.
async function visit(page: Page, href: string, probe: string) {
  await page.evaluate((h) => {
    (window as any).__samePage = true;
    const a = document.createElement('a'); a.href = h; a.id = 'visit-9079'; a.textContent = h;
    document.getElementById('ut-page')!.appendChild(a);
    (window as any).htmx.process(a); a.click();
  }, href);
  await expect(page).toHaveURL(new RegExp(`${href}$`));
  await expect(page.locator(probe).first()).toBeVisible();
  await expect(page.locator('#visit-9079')).toHaveCount(0);
  expect(await page.evaluate(() => (window as any).__samePage)).toBe(true);
}

for (const answer of ['saved', 'refused'] as const) {
  test(`an answer after the page was left and opened again stays out (${answer})`, async ({ page }) => {
    const { a, b } = await twoItems(page);
    const save = await hold(page, /^\/api\/catalog\/variant$/, 'POST', answer === 'refused'
      ? (route) => route.fulfill({ status: 409, contentType: 'text/html', body: `<div>changed elsewhere ${a.id}</div>` }) : undefined);
    await setPrice(page, '3.50');
    await save.reached;
    await closeItemForm(page);
    await visit(page, '/menu', '#ut-page');
    await visit(page, '/catalog', '.catalog-row');
    await open(page, b);
    await watchFor(page, PANEL, a.id);
    const d = done(page, '/api/catalog/variant');
    save.release(); await d; await page.waitForTimeout(200);
    expect(await wrong(page)).toBe(0);
    await expect(page.locator(PANEL)).toHaveAttribute('data-item-id', b.id);
    if (answer === 'refused') expect(await page.locator('#pos-alert').evaluate((e: HTMLElement) => e.hidden)).toBe(false);
  });
}

for (const order of ['in order', 'the other way round'] as const) {
  test(`two fast saves answered ${order}: both new prices are shown`, async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', (e) => errors.push(String(e)));
    await twoItems(page);
    await page.locator('input[form="vf-new"][name="name"]').fill('Small');
    await page.locator('input[form="vf-new"].variant-price-major').fill('1.00');
    await page.locator('button[form="vf-new"][type=submit]').click();
    const rows = page.locator('.vg-row:not(.vg-new)');
    await expect(rows).toHaveCount(2);
    const gates: (() => void)[] = [];
    await page.route((u) => u.pathname === '/api/catalog/variant', async (route) => {
      const response = await route.fetch();
      await new Promise<void>((r) => gates.push(r));
      await route.fulfill({ response });
    });
    const names = await rows.locator('input[name="name"]').evaluateAll((els) => els.map((e) => (e as HTMLInputElement).value));
    const price = (name: string) => rows.nth(names.indexOf(name)).locator('.variant-price-major');
    for (const [i, [name, value]] of [['Large', '3.50'], ['Small', '1.50']].entries()) {
      await price(name).fill(value);
      await rows.nth(names.indexOf(name)).locator('button[type=submit]', { hasText: 'Save' }).click();
      await expect.poll(() => gates.length).toBe(i + 1);
    }
    for (const g of order === 'in order' ? gates : [...gates].reverse()) {
      const d = done(page, '/api/catalog/variant');
      g(); await d; await page.waitForTimeout(150);
    }
    await expect(price('Large')).toHaveValue('3.50');
    await expect(price('Small')).toHaveValue('1.50');
    expect(errors).toEqual([]);
  });
}

test('the same item opened again: what is typed after the save is shown stays', async ({ page }) => {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  const { a } = await twoItems(page);
  const save = await hold(page, /^\/api\/catalog\/variant$/);
  const rows = await hold(page, new RegExp(`item-variants\\?item_id=${a.id}`), 'GET');
  await setPrice(page, '3.50');
  await save.reached;
  await closeItemForm(page);
  await card(page, a.name).click();
  await page.locator('#item-form-tab-variants').click();
  await rows.reached;
  save.release();
  const price = page.locator('.vg-row:not(.vg-new) .variant-price-major');
  await expect(price).toHaveValue('3.50');
  await price.fill('9.75');
  const d = done(page, 'item-variants', 'GET');
  rows.release(); await d; await page.waitForTimeout(200);
  await expect(price).toHaveValue('9.75');
  expect(errors).toEqual([]);
});

// The other panels of the editor that show the open item.
for (const [what, url, host] of [
  ['modifiers', '/api/catalog/modifier-groups-panel', '#item-modifiers-host'],
  ['plugin panels', '/ui/slot/item.edit.actions', '#item-plugin-slot'],
] as const) {
  test(`${what} that load slowly for the first item never show under the second`, async ({ page }) => {
    const { a, b } = await twoItems(page);
    await closeItemForm(page);
    await page.route((u) => u.pathname === url, async (route) => {
      const id = new URL(route.request().url()).searchParams.get('item_id');
      if (id === a.id) await gate;
      await route.fulfill({ contentType: 'text/html', body: `<p>panel of ${id}</p>` });
    });
    let release = () => {};
    const gate = new Promise<void>((r) => { release = r; });
    await card(page, a.name).click();
    await closeItemForm(page);
    await card(page, b.name).click();
    await watchFor(page, host, a.id);
    release();
    await expect(page.locator(host)).toContainText(`panel of ${b.id}`);
    expect(await wrong(page)).toBe(0);
  });
}
