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

const OTHER = 'Not in the list: type it';
const note = (form: Locator, box: string) => form.locator(`[data-addr-note="${box}"]`);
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
    await expect(region).toBeVisible();
    const order = await f.locator('.sd-grid').first().locator('label:visible').allTextContents();
    expect(order.slice(0, 6)).toEqual(['Country', 'Region / state', 'Town or city', 'Postcode', 'Company name', 'Address line 1']);

    // Another country: the text stays, and what our data knows elsewhere only gets a note.
    await region.selectOption('England');
    await town.fill('Leeds');
    await postcode.fill('LS1 1AA');
    await pickCountry(f, 'germ');
    await expect(note(f, 'city')).toHaveText('Please check: Leeds is not in our list for Germany.');
    await expect(note(f, 'region')).toHaveText('Please check: England is not in our list for Germany.');
    await expect(note(f, 'postcode')).toBeHidden(); // no list of British postcodes, so nothing is known
    await expect(town).toHaveValue('Leeds');
    await expect(postcode).toHaveValue('LS1 1AA');
    await expect(region).toHaveValue('England');
    expect(await region.locator('option').allTextContents()).toEqual(['', 'Bayern', 'Hessen', 'Not in the list: type it', 'England']);
    // A note goes when its text does.
    await town.fill('');
    await expect(note(f, 'city')).toBeHidden();
    await region.selectOption('');
    await expect(note(f, 'region')).toBeHidden();

    // The box opens with the biggest towns; the region narrows them; typing too.
    await town.click();
    await expect.poll(() => towns(f)).toEqual(['Munich, Bayern', 'Frankfurt, Hessen', 'Nuremberg, Bayern', 'Hof, Bayern']);
    await region.selectOption('Bayern');
    await town.click();
    await expect.poll(() => towns(f)).toEqual(['Munich', 'Nuremberg', 'Hof']);
    await town.pressSequentially('n');
    await expect.poll(() => towns(f)).toEqual(['Nuremberg']);
    await f.getByRole('option', { name: 'Nuremberg' }).click();
    await expect(town).toHaveValue('Nuremberg');

    // Another region: a note beside what is elsewhere, gone again when it fits.
    await postcode.fill('60311');
    await region.selectOption('Hessen');
    await expect(note(f, 'city')).toHaveText('Please check: Nuremberg is not in our list for Hessen.');
    await expect(note(f, 'postcode')).toBeHidden();
    await region.selectOption('Bayern');
    await expect(note(f, 'postcode')).toHaveText('Please check: 60311 is not in our list for Bayern.');
    await expect(note(f, 'city')).toBeHidden();
    await expect(town).toHaveValue('Nuremberg');
    await expect(postcode).toHaveValue('60311');

    // Free text: a village no list has gets no note, and the region may be typed.
    await town.fill('Kleinkleckersdorf');
    await region.selectOption('Hessen');
    await page.waitForTimeout(300);
    await expect(note(f, 'city')).toBeHidden();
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
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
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
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  // "Not in the list" is the person's own word: a town from the list does not replace it.
  await region.selectOption({ label: 'Not in the list: type it' });
  await f.locator('input[data-ref-region]').fill('Franconia');
  await town.click();
  await f.getByRole('option', { name: 'Nuremberg' }).click();
  await expect(town).toHaveValue('Nuremberg');
  await expect(f.locator('input[data-ref-region]')).toHaveValue('Franconia');
});

test('a new country without data gets notes only when its data is there', async ({ page }) => {
  const f = await forms['customer address'](page);
  const town = f.locator('[data-ref-city]');
  await f.locator('select[data-ref-region]').selectOption('England');
  await town.fill('Leeds');
  await pickCountry(f, 'finl');
  await expect(f.locator('input[data-ref-region]')).toHaveValue('England');
  await page.waitForTimeout(300);
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  places.FI = { regions: { '01': 'Uusimaa' }, towns: [['Helsinki', '01']], postcodes: {} };
  try {
    await town.click();
    await expect(note(f, 'city')).toHaveText('Please check: Leeds is not in our list for Finland.');
    await expect(town).toHaveValue('Leeds');
  } finally { delete places.FI; }
});

// Finding 3 of the second review: typed for the new country, its data comes later.
test('an address typed for the new country is left alone when its data arrives', async ({ page }) => {
  const f = await forms['customer address'](page);
  const town = f.locator('[data-ref-city]'), postcode = f.getByLabel('Postcode', { exact: true });
  await expect(f.locator('select[data-ref-region]')).toBeVisible();
  await pickCountry(f, 'finl');
  await town.fill('Leeds');
  await postcode.fill('00099');
  places.FI = { regions: { '01': 'Uusimaa' }, towns: [['Helsinki', '01']], postcodes: { '00100': '01' } };
  try {
    await town.click();
    await expect(f.locator('select[data-ref-region]')).toBeVisible();
    await page.waitForTimeout(300);
    await expect(town).toHaveValue('Leeds');
    await expect(postcode).toHaveValue('00099');
    await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  } finally { delete places.FI; }
});

async function germany(page: Page) {
  const f = await forms['customer address'](page);
  await expect(f.locator('select[data-ref-region]')).toBeVisible();
  await pickCountry(f, 'germ');
  await expect(f.locator('select[data-ref-region] option')).toHaveCount(4);
  return { f, region: f.locator('select[data-ref-region]'), town: f.locator('[data-ref-city]'), postcode: f.getByLabel('Postcode', { exact: true }) };
}

for (const [name, answer] of [['fails', { status: 500, body: '' }], ['does not say', { json: { data: {}, error: null } }]] as const) {
  test(`a check that ${name} means "don't know"`, async ({ page }) => {
    const { f, region, town, postcode } = await germany(page);
    await town.fill('Munich');
    await postcode.fill('80331');
    await page.route('**/ui/refdata/lookup?kind=known&country=DE&region=0*', (route) => route.fulfill(answer));
    await region.selectOption('Hessen');
    await page.waitForTimeout(400);
    await expect(town).toHaveValue('Munich');
    await expect(postcode).toHaveValue('80331');
    await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  });
}

test('stepping through the regions by key checks once, when the choice has settled', async ({ page }) => {
  const { f, region, town, postcode } = await germany(page);
  await town.fill('Munich');
  await postcode.fill('80331');
  const asked: string[] = [];
  page.on('request', (r) => { const q = new URL(r.url()).searchParams; if (q.get('kind') === 'known' && q.get('region')) asked.push(q.get('region')!); });
  // As a browser that fires change at every arrow key on a closed list.
  await region.focus();
  await region.evaluate((el: HTMLSelectElement) => {
    for (const v of ['Hessen', 'Bayern', 'Hessen', 'Bayern']) {
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
      el.value = v; el.dispatchEvent(new Event('change', { bubbles: true }));
    }
  });
  await page.keyboard.type('hessen', { delay: 100 });
  expect(asked).toEqual([]);
  await expect(note(f, 'city')).toHaveText('Please check: Munich is not in our list for Hessen.');
  await expect(note(f, 'postcode')).toHaveText('Please check: 80331 is not in our list for Hessen.');
  await expect(town).toHaveValue('Munich');
  expect(asked).toEqual(['05']);
  await page.waitForTimeout(1100); // a pause starts a new word
  await page.keyboard.type('bay', { delay: 100 });
  await region.blur(); // leaving the box settles it at once
  await expect.poll(() => asked).toEqual(['05', '02']);
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
});

test('a postcode no country knows survives a country change', async ({ page }) => {
  const f = await forms['customer address'](page);
  await expect(f.locator('select[data-ref-region]')).toBeVisible();
  await f.getByLabel('Postcode', { exact: true }).fill('99999');
  await pickCountry(f, 'germ');
  await expect(f.locator('select[data-ref-region]')).toContainText('Hessen');
  await page.waitForTimeout(300);
  await expect(f.getByLabel('Postcode', { exact: true })).toHaveValue('99999');
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
});

test('a region typed by hand survives a country change', async ({ page }) => {
  const f = await forms['customer address'](page);
  const region = f.locator('select[data-ref-region]');
  await region.selectOption({ label: OTHER });
  await f.locator('input[data-ref-region]').fill('Franconia');
  await pickCountry(f, 'germ');
  await expect(region).toHaveValue('Franconia');
  await page.waitForTimeout(300);
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
});

test('a postcode of the country before gets a note, gone when the country is back', async ({ page }) => {
  places.GB.postcodes = { LS1: 'ENG' };
  try {
    const f = await forms['customer address'](page);
    const postcode = f.getByLabel('Postcode', { exact: true });
    await expect(f.locator('select[data-ref-region]')).toBeVisible();
    await postcode.fill('LS1');
    await pickCountry(f, 'germ');
    await expect(note(f, 'postcode')).toHaveText('Please check: LS1 is not in our list for Germany.');
    await pickCountry(f, 'united k');
    await expect(f.locator('select[data-ref-region]')).toContainText('England');
    await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
    await expect(postcode).toHaveValue('LS1');
  } finally { places.GB.postcodes = {}; }
});

// A region typed by hand is compared with the list all the same.
for (const [typed, at, text] of [
  ['Hessen', 'city', 'Please check: Nuremberg is not in our list for Hessen.'],
  ['Bavaria', '', ''],
  ['Franconia', 'region', 'Please check: Franconia is not in our list for Germany.'],
]) {
  test(`a town of Bayern beside the typed region ${typed}: ${at ? `a note at the ${at}` : 'no note'}`, async ({ page }) => {
    const f = await forms['customer address'](page);
    await pickCountry(f, 'germ');
    const region = f.locator('select[data-ref-region]');
    await expect(region).toContainText('Hessen');
    await region.selectOption({ label: OTHER });
    await f.locator('input[data-ref-region]').fill(typed);
    await f.locator('[data-ref-city]').click();
    await f.getByRole('option', { name: /Nuremberg/ }).click();
    await expect(f.locator('input[data-ref-region]')).toHaveValue(typed);
    expect(await f.locator('[data-addr-note]:visible').allTextContents()).toEqual(at ? [text] : []);
    if (at) await expect(note(f, at)).toHaveText(text);
  });
}

test('a listed region typed by hand gets a note in another country', async ({ page }) => {
  const f = await forms['customer address'](page);
  const region = f.locator('select[data-ref-region]');
  await region.selectOption({ label: OTHER });
  await f.locator('input[data-ref-region]').fill('England');
  await pickCountry(f, 'germ');
  await expect(note(f, 'region')).toHaveText('Please check: England is not in our list for Germany.');
  await expect(region).toHaveValue('England');
});

test('"Not in the list" keeps the text there was, to correct it', async ({ page }) => {
  const { f, region } = await saved(page, 'Franconai');
  const box = f.locator('input[data-ref-region]');
  await region.selectOption({ label: OTHER });
  await expect(box).toHaveValue('Franconai');
  // By arrow key, on a browser that fires change at every step: the text from before
  // the keys, not a row passed on the way.
  await page.reload();
  await expect(region).toHaveValue('Franconai');
  await region.selectOption('Bayern');
  await region.focus();
  await region.evaluate((el: HTMLSelectElement) => {
    for (const i of [2, 3]) { // Hessen, "Not in the list"
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true }));
      el.selectedIndex = i; el.dispatchEvent(new Event('change', { bubbles: true }));
    }
  });
  await expect(box).toBeVisible();
  await expect(box).toHaveValue('Bayern');
});

for (const country of ['DE', '']) {
  test(`a found address clears the notes and checks again (${country || 'without a country'})`, async ({ page }) => {
    let postcode = '';
    await page.route('**/ui/customers/address-lookup**', (route) => route.fulfill({ json: { data: { addresses: [
      { line: '1 Beispielweg, Frankfurt', line1: '1 Beispielweg', city: 'Frankfurt', region: 'Hessen', postcode, country }] }, error: null } }));
    const f = await forms['customer address'](page);
    const region = f.locator('select[data-ref-region]');
    await pickCountry(f, 'germ');
    await expect(region).toContainText('Hessen');
    const find = async () => {
      await f.locator('[data-addr-search]').fill('');
      await f.locator('[data-addr-search]').pressSequentially('beispiel');
      await f.locator('[data-addr-list] [role=option]').first().click();
      await expect(region).toHaveValue('Hessen');
    };
    await f.getByLabel('Postcode', { exact: true }).fill('60311');
    await region.selectOption('Bayern');
    await expect(note(f, 'postcode')).toBeVisible();
    await find();
    await page.waitForTimeout(300);
    await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
    await expect(f.getByLabel('Postcode', { exact: true })).toHaveValue('60311');
    // What stays from before and is elsewhere gets its note.
    await region.selectOption('Bayern');
    await f.getByLabel('Postcode', { exact: true }).fill('80331');
    await find();
    await expect(note(f, 'postcode')).toHaveText('Please check: 80331 is not in our list for Hessen.');
  });
}

test('the account\'s region is taken as it is, in the list or not', async ({ page }) => {
  // The page as the till draws it when the shop account has other values.
  const pick = (v: string) => `<div class="sd-conflict"><button type="button" class="btn" data-sd-pick="region" data-value="${v}">Use ${v}</button></div>`;
  await page.route(/\/settings$/, async (route) => {
    const res = await route.fetch();
    const html = await res.text();
    const at = html.indexOf('>', html.indexOf('id="shop-details-form"')) + 1;
    await route.fulfill({ response: res, body: html.slice(0, at) + pick('Yorkshire') + pick('Scotland') + html.slice(at) });
  });
  const f = await forms['shop details'](page);
  const region = f.locator('select[data-ref-region]');
  await expect(region).toBeVisible();
  await region.selectOption('England');
  await page.getByRole('button', { name: 'Use Yorkshire' }).click();
  await expect(region).toHaveValue('Yorkshire');
  await expect(region.locator('option')).toHaveCount(5);
  await page.getByRole('button', { name: 'Use Scotland' }).click();
  await expect(region).toHaveValue('Scotland');
  await expect(region.locator('option')).toHaveCount(5);
});

test('a change of country or region cancels the check before it', async ({ page }) => {
  let release = () => {};
  let held = new Promise<void>((ok) => { release = ok; });
  await page.route('**/ui/refdata/lookup?kind=known**', async (route) => { await held; await route.fallback(); });
  const f = await forms['customer address'](page);
  const town = f.locator('[data-ref-city]'), region = f.locator('select[data-ref-region]');
  await expect(region).toBeVisible();
  await town.fill('Leeds');
  // To Germany and back before the answer.
  await pickCountry(f, 'germ');
  await expect(region.locator('option')).toHaveCount(4);
  await pickCountry(f, 'united k');
  await expect(region).toContainText('England');
  release();
  await page.waitForTimeout(400);
  await expect(town).toHaveValue('Leeds');
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  // Hessen, then "Not in the list" before the answer.
  await pickCountry(f, 'germ');
  await expect(region).toContainText('Hessen');
  await town.fill('Munich');
  held = new Promise<void>((ok) => { release = ok; });
  await region.selectOption('Hessen');
  await region.selectOption({ label: 'Not in the list: type it' });
  release();
  await page.waitForTimeout(400);
  await expect(town).toHaveValue('Munich');
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
});

// Opens the edit page of a customer saved with this region.
async function saved(page: Page, region: string) {
  const r = await page.request.post('/ui/customers', { form: { name: `Saved ${region} ${Date.now()}`, add_address: '1', kind: 'address', address_line1: '1 Weg', address_city: 'Hof', address_postcode: '95028', address_country: 'DE', address_region: region } });
  await page.goto(((await r.text()).match(/\/customers\/[^"' ]+\/addresses\/[^"' ]+\/edit/) || [''])[0]);
  const f = page.locator('[data-address-form]');
  await expect(f.locator('select[data-ref-region]')).toBeVisible();
  return { f, region: f.locator('select[data-ref-region]'), town: f.locator('[data-ref-city]') };
}

test('a saved region of the person\'s own is kept when a town is picked, with a note', async ({ page }) => {
  const { f, region, town } = await saved(page, 'Franconia');
  await expect(region).toHaveValue('Franconia');
  await town.fill('');
  await town.pressSequentially('Nur');
  await f.getByRole('option', { name: /Nuremberg/ }).click();
  await expect(town).toHaveValue('Nuremberg');
  await expect(region).toHaveValue('Franconia');
  await expect(note(f, 'region')).toHaveText('Please check: Franconia is not in our list for Germany.');
});

test('a saved "Bavaria" stays "Bavaria" and narrows the towns like Bayern', async ({ page }) => {
  const { f, region, town } = await saved(page, 'Bavaria');
  await expect(region).toHaveValue('Bavaria');
  await town.fill('');
  await town.click();
  await expect.poll(() => towns(f)).toEqual(['Munich', 'Nuremberg', 'Hof']);
  await f.getByRole('option', { name: 'Nuremberg' }).click();
  await expect(region).toHaveValue('Bavaria');
  await expect(f.locator('[data-addr-note]:visible')).toHaveCount(0);
  const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().includes('/addresses/'));
  await page.getByRole('button', { name: 'Save' }).click();
  expect(new URLSearchParams((await sent).postData() || '').get('address_region')).toBe('Bavaria');
});

test('a postcode answer for the country before fills nothing', async ({ page }) => {
  let release = () => {};
  const held = new Promise<void>((ok) => { release = ok; });
  await page.route('**/ui/refdata/lookup?kind=postcode**', async (route) => { await held; await route.fulfill({ json: { data: { places: [{ place: 'Munich', region: 'Bayern', region_code: '02' }] }, error: null } }); });
  const { f, town, postcode } = await germany(page);
  await postcode.fill('80331');
  await postcode.blur();
  await pickCountry(f, 'united k');
  await expect(f.locator('select[data-ref-region]')).toContainText('England');
  release();
  await page.waitForTimeout(400);
  await expect(town).toHaveValue('');
  await expect(f.locator('select[data-ref-region]')).toHaveValue('');
});

test('a region\'s own name wins over another region\'s second name', async ({ page }) => {
  also.Bayern = ['Bavaria', 'Hessen']; // Bayern comes first in the list
  try {
    await page.route('**/ui/customers/address-lookup**', (route) => route.fulfill({ json: { data: { addresses: [{ line: '1 Weg, Frankfurt', line1: '1 Weg', city: 'Frankfurt', region: 'Hessen', country: 'DE' }] }, error: null } }));
    const { f, region } = await germany(page);
    await f.locator('[data-addr-search]').pressSequentially('weg');
    await f.locator('[data-addr-list] [role=option]').first().click();
    await expect(region).toHaveValue('Hessen');
    const s = await saved(page, 'hessen'); // not the list's spelling, so it is matched
    await s.town.fill('');
    await s.town.click();
    await expect.poll(() => towns(s.f)).toEqual(['Frankfurt']);
  } finally { also.Bayern = ['Bavaria']; }
});

test('"This is required" waits until the box is left', async ({ page }) => {
  await setOskMode(page, 'on');
  try {
    await page.goto('/settings#settings-shop-details');
    await oskReady(page);
    const f = page.locator('#settings-shop-details [data-address-form]');
    const town = f.locator('[data-ref-city]'), error = f.locator('.sd-field:has([data-ref-city]) [data-sd-error]');
    await town.evaluate((el: HTMLInputElement) => { el.value = ''; });
    await town.click();
    await expect(page.locator('#osk.osk-open')).toBeVisible();
    // The on-screen keyboard may leave a box just tapped and enter it again.
    await town.evaluate((el: HTMLElement) => { el.blur(); el.focus(); });
    await page.waitForTimeout(500);
    await expect(error).toBeHidden();
    await f.getByLabel('Postcode', { exact: true }).focus();
    await expect(error).toBeVisible();
  } finally { await setOskMode(page, 'auto'); }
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
