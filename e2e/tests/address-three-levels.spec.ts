import { test, expect } from './fixtures';
import type { Locator, Page } from '@playwright/test';
import { watchConsole } from './helpers';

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
    if (p && q.get('kind') === 'regions') data = { regions: Object.entries(p.regions).map(([code, name]) => ({ code, name, also: also[name] })) };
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
