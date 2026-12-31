import { test, expect } from './fixtures';
import type { Locator, Page } from '@playwright/test';
import { setOskMode, watchConsole } from './helpers';
import { oskReady } from './osk-probe';

// Owner request 2026-12-31: the address goes country, region, town, postcode,
// then the street, and each level narrows the next, on Shop details and on a
// customer address alike. The till's local reference data is played here.
const places: Record<string, { regions: Record<string, string>; towns: [string, string][]; postcodes: Record<string, string> }> = {
  GB: { regions: { ENG: 'England', SCT: 'Scotland' }, towns: [['Leeds', 'ENG'], ['Leith', 'SCT']], postcodes: {} },
  DE: { regions: { '02': 'Bayern', '05': 'Hessen' }, towns: [['Munich', '02'], ['Frankfurt', '05'], ['Nuremberg', '02'], ['Hof', '02']], postcodes: { '80331': '02', '60311': '05' } },
};

// Other names of a region, as the till answers them (packs with local names).
const also: Record<string, string[]> = { Bayern: ['Bavaria'], Hessen: ['Hesse'] };

async function playData(page: Page) {
  await page.route('**/ui/refdata/lookup?**', (route) => {
    const q = new URL(route.request().url()).searchParams;
    const p = places[q.get('country') || ''];
    const region = q.get('region') || '';
    const text = (q.get('q') || '').toLowerCase();
    let data: unknown = {};
    if (p && q.get('kind') === 'regions') data = { pack: true, regions: Object.entries(p.regions).map(([code, name]) => ({ code, name, also: also[name] })) };
    if (p && q.get('kind') === 'cities') data = { cities: p.towns.filter(([n, r]) => (!region || r === region) && n.toLowerCase().startsWith(text)).map(([name, r]) => ({ name, region: p.regions[r], region_code: r })) };
    if (p && q.get('kind') === 'known') {
      const pc = p.postcodes[q.get('postcode') || ''];
      data = { known: { city: p.towns.some(([n, r]) => n === q.get('city') && (!region || r === region)), postcode: !!pc && (!region || pc === region), postcodes: Object.keys(p.postcodes).length > 0 } };
    }
    return route.fulfill({ json: { data, error: null } });
  });
}

// osk.js leaves and re-enters a field once, right after it gets the focus.
async function pickCountry(form: Locator, text: string) {
  const country = form.getByRole('combobox', { name: 'Country' });
  await country.click();
  await expect(async () => {
    await country.fill(text);
    await country.page().waitForTimeout(120);
    expect(await country.inputValue()).toBe(text);
  }).toPass();
  await country.press('Enter');
}

const towns = (form: Locator) => form.locator('[data-ref-city-list] [role=option]').allTextContents();

const forms: Record<string, (page: Page) => Promise<Locator>> = {
  'shop details': async (page) => {
    await page.goto('/settings#settings-shop-details');
    return page.locator('#settings-shop-details [data-address-form]');
  },
  'customer address': async (page) => {
    await page.goto('/customers/new');
    await page.locator('[data-toggle-block]').click();
    return page.locator('[data-address-form]');
  },
};

test.beforeEach(async ({ page }) => {
  await page.request.post('/api/settings/upsert', { form: { key: 'store.country', value: 'GB' } });
  await playData(page);
});

for (const [name, open] of Object.entries(forms)) {
  test(`${name}: country, region, town and postcode narrow each other`, async ({ page }) => {
    const assertClean = watchConsole(page);
    const f = await open(page);
    const region = f.locator('select[data-ref-region]');
    const town = f.locator('[data-ref-city]');
    const postcode = f.getByLabel('Postcode', { exact: true });
    const emptied = f.locator('[data-addr-emptied]');
    await expect(region).toBeVisible();
    const order = await f.locator('.sd-grid').first().locator('label:visible').allTextContents();
    expect(order.slice(0, 6)).toEqual(['Country', 'Region / state', 'Town or city', 'Postcode', 'Company name', 'Address line 1']);

    // A place that is not in the new country is emptied, and named.
    await region.selectOption('England');
    await town.fill('Leeds');
    await postcode.fill('LS1 1AA');
    await pickCountry(f, 'germ');
    await expect(emptied).toHaveText('Emptied, because it is not in Germany: Region / state (England), Town or city (Leeds), Postcode (LS1 1AA)');
    await expect(town).toHaveValue('');
    await expect(region).toHaveValue('');
    expect(await region.locator('option').allTextContents()).toEqual(['', 'Bayern', 'Hessen', 'Not in the list: type it']);

    // The box opens with the biggest towns; the region narrows them; typing too.
    await town.click();
    await expect.poll(() => towns(f)).toEqual(['Munich, Bayern', 'Frankfurt, Hessen', 'Nuremberg, Bayern', 'Hof, Bayern']);
    await region.selectOption('Bayern');
    await expect(emptied).toBeHidden();
    await town.click();
    await expect.poll(() => towns(f)).toEqual(['Munich', 'Nuremberg', 'Hof']);
    await town.pressSequentially('n');
    await expect.poll(() => towns(f)).toEqual(['Nuremberg']);
    await f.getByRole('option', { name: 'Nuremberg' }).click();
    await expect(town).toHaveValue('Nuremberg');

    // Another region: only what is not there goes.
    await postcode.fill('60311');
    await region.selectOption('Hessen');
    await expect(emptied).toHaveText('Emptied, because it is not in Hessen: Town or city (Nuremberg)');
    await expect(postcode).toHaveValue('60311');

    // Free text: a village no list has stays, and so may the region be typed.
    await town.fill('Kleinkleckersdorf');
    await region.selectOption('Bayern');
    await expect(emptied).toHaveText('Emptied, because it is not in Bayern: Postcode (60311)');
    await expect(town).toHaveValue('Kleinkleckersdorf');
    await region.selectOption({ label: 'Not in the list: type it' });
    const typed = f.locator('input[data-ref-region]');
    await expect(typed).toBeFocused();
    await typed.fill('Franconia');
    await expect(typed).toHaveValue('Franconia');
    assertClean();
  });
}

test('a region is found by its local and by its English name', async ({ page }) => {
  const f = await forms['customer address'](page);
  await pickCountry(f, 'germ');
  const region = f.locator('select[data-ref-region]');
  await expect(region.locator('option')).toHaveCount(4);
  await region.focus();
  await page.keyboard.type('hesse');
  await expect(region).toHaveValue('Hessen');
  await page.waitForTimeout(1100); // a pause starts a new word
  await page.keyboard.type('bava');
  await expect(region).toHaveValue('Bayern');
  await page.waitForTimeout(1100);
  await page.keyboard.type('hessen');
  await expect(region).toHaveValue('Hessen');
});

test('a country without data keeps every field free', async ({ page }) => {
  const f = await forms['customer address'](page);
  await pickCountry(f, 'finl');
  await expect(f.locator('input[data-ref-region]')).toBeVisible();
  await f.locator('input[data-ref-region]').fill('Uusimaa');
  await f.locator('[data-ref-city]').click();
  await f.locator('[data-ref-city]').fill('Helsinki');
  await expect(f.locator('[data-ref-city-list]')).toBeHidden();
  await expect(f.locator('[data-addr-emptied]')).toBeHidden();
});

test('what no list knows is never emptied, and a typed region survives a picked town', async ({ page }) => {
  const f = await forms['customer address'](page);
  await pickCountry(f, 'germ');
  const region = f.locator('select[data-ref-region]');
  const town = f.locator('[data-ref-city]');
  const postcode = f.getByLabel('Postcode', { exact: true });
  await expect(region.locator('option')).toHaveCount(4);
  // The data has not every postcode: one it does not know stays when a region is picked.
  await postcode.fill('99999');
  await region.selectOption('Bayern');
  await region.selectOption('Hessen');
  await page.waitForTimeout(300);
  await expect(postcode).toHaveValue('99999');
  await expect(f.locator('[data-addr-emptied]')).toBeHidden();
  // "Not in the list" is the person's own word: a town from the list does not replace it.
  await region.selectOption({ label: 'Not in the list: type it' });
  await f.locator('input[data-ref-region]').fill('Franconia');
  await town.click();
  await f.getByRole('option', { name: 'Nuremberg' }).click();
  await expect(town).toHaveValue('Nuremberg');
  await expect(f.locator('input[data-ref-region]')).toHaveValue('Franconia');
});

test('a new country without data yet empties nothing until its data is there', async ({ page }) => {
  const f = await forms['customer address'](page);
  const town = f.locator('[data-ref-city]');
  await f.locator('select[data-ref-region]').selectOption('England');
  await town.fill('Leeds');
  await pickCountry(f, 'finl');
  await expect(f.locator('input[data-ref-region]')).toHaveValue('England');
  await page.waitForTimeout(300);
  await expect(town).toHaveValue('Leeds');
  await expect(f.locator('[data-addr-emptied]')).toBeHidden();
  // The download landed: now the form knows, and says so.
  places.FI = { regions: { '01': 'Uusimaa' }, towns: [['Helsinki', '01']], postcodes: {} };
  try {
    await town.click();
    await expect(f.locator('[data-addr-emptied]')).toHaveText('Emptied, because it is not in Finland: Region / state (England), Town or city (Leeds)');
    await expect(town).toHaveValue('');
  } finally { delete places.FI; }
});

test('text typed while the places are being checked is kept', async ({ page }) => {
  const f = await forms['customer address'](page);
  const town = f.locator('[data-ref-city]');
  await f.locator('select[data-ref-region]').selectOption('England');
  await town.fill('Leeds');
  await page.waitForTimeout(300);
  let release = () => {};
  const held = new Promise<void>((ok) => { release = ok; });
  await page.route('**/ui/refdata/lookup?kind=known**', async (route) => { await held; await route.fallback(); });
  const asked = page.waitForRequest('**/ui/refdata/lookup?kind=known**');
  await pickCountry(f, 'germ');
  await asked;
  await town.fill('Hof');
  release();
  await expect(f.locator('[data-addr-emptied]')).toHaveText('Emptied, because it is not in Germany: Region / state (England)');
  await expect(town).toHaveValue('Hof');
});

test('a found address uses the region of the list, by any of its names', async ({ page }) => {
  await page.route('**/ui/customers/address-lookup**', (route) => route.fulfill({ json: { data: { addresses: [
    { line: '1 Beispielweg, Hof', line1: '1 Beispielweg', city: 'Hof', region: 'Bavaria', postcode: '95028', country: 'DE' }], attribution: 'x' }, error: null } }));
  const f = await forms['customer address'](page);
  await pickCountry(f, 'germ');
  const region = f.locator('select[data-ref-region]');
  await expect(region.locator('option')).toHaveCount(4);
  await f.locator('[data-addr-search]').pressSequentially('beispiel');
  await f.locator('[data-addr-list] [role=option]').first().click();
  await expect(region).toHaveValue('Bayern');
  await expect(region.locator('option')).toHaveCount(4);
  await expect(f.locator('[data-ref-city]')).toHaveValue('Hof');
});

test('the region box does not turn into a list under somebody typing in it', async ({ page }) => {
  let release = () => {};
  const held = new Promise<void>((ok) => { release = ok; });
  await page.route('**/ui/refdata/lookup?kind=regions**', async (route) => { await held; await route.fallback(); });
  const f = await forms['customer address'](page);
  const box = f.locator('input[data-ref-region]');
  await box.click();
  await box.fill('Engl');
  const answered = page.waitForResponse('**/ui/refdata/lookup?kind=regions**');
  release();
  await answered;
  await page.waitForTimeout(200);
  await expect(box).toBeFocused();
  await expect(box).toHaveValue('Engl');
  await f.locator('[data-ref-city]').click();
  await expect(f.locator('select[data-ref-region]')).toHaveValue('Engl'); // what was typed is kept as a row
});

// Phone width, and right to left: one field under the other, nothing wider than the screen,
// every box as wide and as high as its neighbours, the open list inside the screen.
for (const lang of ['en', 'ar', 'de']) {
  test(`phone width (${lang}): the boxes and the open list fit`, async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(`/settings?lang=${lang}#settings-shop-details`);
    const f = page.locator('#settings-shop-details [data-address-form]');
    const region = f.locator('select[data-ref-region]');
    await expect(region).toBeVisible();
    const boxes = [f.locator('[data-country-input]'), region, f.locator('[data-ref-city]')];
    const sizes = await Promise.all(boxes.map(async (b) => (await b.boundingBox())!));
    for (const b of sizes) {
      expect(b.height).toBeGreaterThanOrEqual(44);
      expect(Math.abs(b.width - sizes[0].width)).toBeLessThan(2);
      expect(Math.abs(b.x - sizes[0].x)).toBeLessThan(2);
    }
    await f.locator('[data-ref-city]').click();
    const list = f.locator('[data-ref-city-list]');
    await expect(list).toBeVisible();
    const l = (await list.boundingBox())!;
    expect(l.x).toBeGreaterThanOrEqual(0);
    expect(l.x + l.width).toBeLessThanOrEqual(390);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    // The open country list lies over the next box; a tap beside it closes it, and the box is free.
    const country = f.locator('[data-country-input]');
    await country.click();
    await country.press('q');
    await expect(f.locator('[data-country-list]')).toBeVisible();
    await page.locator('#settings-shop-details h2').first().click();
    await expect(f.locator('[data-country-list]')).toBeHidden();
    await expect(f.locator('input[data-country-code]')).toHaveValue('GB');
    await region.click({ trial: true });
  });
}

test('phone width with the on-screen keyboard: an open list is above the keyboard', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await setOskMode(page, 'on');
  await page.goto('/settings#settings-shop-details');
  await oskReady(page);
  try {
  const f = page.locator('#settings-shop-details [data-address-form]');
  await expect(f.locator('select[data-ref-region]')).toBeVisible();
  // The whole list box must be in sight, not behind the keyboard, and so must the box typed in.
  const inSight = async (box: Locator, list: Locator) => {
    await expect(page.locator('#osk.osk-open')).toBeVisible();
    await expect(list).toBeVisible();
    await expect.poll(async () => {
      const b = await box.boundingBox(), r = await list.boundingBox(), k = await page.locator('#osk').boundingBox();
      return !!b && !!r && !!k && b.y >= 0 && r.y + r.height <= k.y;
    }).toBe(true);
    await list.locator('[role=option]:visible').first().click({ trial: true });
  };
  const town = f.locator('[data-ref-city]'), country = f.locator('[data-country-input]');
  await town.click();
  await inSight(town, f.locator('[data-ref-city-list]'));
  await country.click();
  await inSight(country, f.locator('[data-country-list]'));
  } finally { await setOskMode(page, 'auto'); }
});
