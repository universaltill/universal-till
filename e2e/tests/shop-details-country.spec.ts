import { test, expect } from './fixtures';
import type { Locator, Page } from '@playwright/test';
import { watchConsole } from './helpers';

// Owner request 2026-12-30: Settings > Shop details has the address form of a
// customer address, the searchable country included. The country is the shop's
// one country, so a change is asked about before anything is sent.

const card = '#settings-shop-details';
const setCountry = (page: Page, value: string) => page.request.post('/api/settings/upsert', { form: { key: 'store.country', value } });

async function open(page: Page) {
  await page.goto(`/settings${card}`);
  const c = page.locator(card);
  await c.scrollIntoViewIfNeeded();
  return c;
}

// osk.js leaves and re-enters a field once, right after it gets the focus; text
// typed at machine speed before that is put back, so type until it stays.
async function search(country: Locator, text: string) {
  await country.click();
  await expect(async () => {
    await country.fill(text);
    await country.page().waitForTimeout(120);
    expect(await country.inputValue()).toBe(text);
  }).toPass();
}

async function fill(page: Page) {
  const values = { line1: '1 High Street', postcode: '00100', contact_name: 'Ann', phone: '0123', email: 'a@example.com' };
  for (const [k, v] of Object.entries(values)) await page.locator(`${card} [name="details_${k}"]`).fill(v);
  await page.locator(`${card} [name="city"]`).fill('Leeds');
}

test.beforeEach(async ({ page }) => { await setCountry(page, 'GB'); });
test.afterEach(async ({ page }) => {
  await page.request.post('/api/settings/shop-details', { form: { city: 'Leeds', share_details_shown: '1' } });
  await setCountry(page, 'GB');
});

for (const [name, viewport] of [['desktop', { width: 1280, height: 900 }], ['phone', { width: 390, height: 844 }]] as const) {
  test(`${name}: the shop's country is picked by name and changed only after a yes`, async ({ page }) => {
    await page.setViewportSize(viewport);
    const assertClean = watchConsole(page);
    let c = await open(page);
    const country = c.getByRole('combobox', { name: 'Country' });
    await expect(country).toHaveValue('United Kingdom');
    await fill(page);

    // Text that is no country is refused in words and leaves the shop's own one in place.
    const unknown = c.locator('[data-country-unknown]');
    await expect(unknown).toBeHidden();
    await search(country, 'zzz');
    await page.locator(`${card} [name="city"]`).click();
    await expect(country).toHaveValue('United Kingdom');
    await expect(unknown).toBeVisible();

    await search(country, 'finl');
    const row = c.getByRole('option', { name: 'Finland' });
    await expect(row).toBeInViewport({ ratio: 1 });
    await row.click();
    await expect(country).toHaveValue('Finland');

    const posts: string[] = [];
    page.on('request', (r) => { if (r.method() === 'POST' && r.url().endsWith('/api/settings/shop-details')) posts.push(r.postData() || ''); });
    const ask = page.locator('#ut-confirm');
    await c.getByTestId('shop-details-save').click();
    await expect(ask).toContainText('Finland');
    await ask.locator('[data-ut-confirm="cancel"]').click();
    await expect(ask).toBeHidden();
    expect(posts).toHaveLength(0);

    await c.getByTestId('shop-details-save').click();
    await expect(ask).toHaveAttribute('data-armed', '');
    const reloaded = page.waitForEvent('load');
    await ask.locator('[data-ut-confirm="ok"]').click();
    await reloaded;
    expect(posts).toHaveLength(1);
    c = page.locator(card);
    await expect(c.getByRole('combobox', { name: 'Country' })).toHaveValue('Finland');
    await expect(c.locator('[name="details_line1"]')).toHaveValue('1 High Street');
    assertClean();
  });
}

test('an address save asks nothing, and a found address keeps the shop\'s country', async ({ page }) => {
  await page.route('**/api/settings/shop-details/lookup', (r) => r.fulfill({ json: { data: { addresses: [{ line1: '2 Low Street', city: 'York', postcode: 'YO1 1AA', country: 'FI' }] }, error: null } }));
  const c = await open(page);
  await fill(page);
  await c.getByTestId('shop-details-search').pressSequentially('2 low');
  await c.locator('[data-addr-list] [role=option]').first().click();
  await expect(c.locator('[name="details_line1"]')).toHaveValue('2 Low Street');
  await expect(c.getByRole('combobox', { name: 'Country' })).toHaveValue('United Kingdom');
  await c.locator('#settings-shop-details-region').evaluate((el) => el.setAttribute('data-old', '1'));
  const saved = page.waitForResponse('**/api/settings/shop-details');
  await c.getByTestId('shop-details-save').click();
  expect((await saved).status()).toBe(204);
  await expect(page.locator('#ut-confirm')).toBeHidden();
  // The card is drawn again in place and its picker still works.
  await expect(c.locator('#settings-shop-details-region:not([data-old])')).toBeVisible();
  await expect(c.locator('[name="city"]')).toHaveValue('York');
  const country = c.getByRole('combobox', { name: 'Country' });
  await search(country, 'finl');
  await expect(c.getByRole('option', { name: 'Finland' })).toBeVisible();
  // The best match is marked, so Enter takes it: Germany, not Algeria.
  await search(country, 'ger');
  await country.press('Enter');
  await expect(country).toHaveValue('Germany');
});

test('names that start with the typed text come first, on both address forms', async ({ page }) => {
  const names = (l: Locator) => l.locator('[data-country-list] [role=option]:visible').allTextContents();
  const c = await open(page);
  const country = c.getByRole('combobox', { name: 'Country' });
  await search(country, 'ger');
  expect(await names(c)).toEqual(['Germany', 'Algeria', 'Niger', 'Nigeria']);
  await country.press('ArrowDown');
  await country.press('Enter');
  await expect(country).toHaveValue('Algeria');
  // Opened again, the list is in its own order.
  await c.locator('[name="city"]').click();
  await country.click();
  const all = await names(c);
  expect(all.indexOf('Algeria')).toBeLessThan(all.indexOf('Germany'));

  await page.goto('/customers/new');
  await page.locator('[data-toggle-block]').evaluateAll((bs) => bs.forEach((b) => { if (b.getAttribute('aria-expanded') !== 'true') (b as HTMLElement).click(); }));
  const pick = page.locator('[data-country-pick]').first();
  await search(pick.locator('[data-country-input]'), 'ger');
  expect(await names(pick)).toEqual(['Germany', 'Algeria', 'Niger', 'Nigeria']);
});

test('Enter on text that is no country sends nothing; a full name typed is taken', async ({ page }) => {
  const c = await open(page);
  await fill(page);
  let posts = 0;
  page.on('request', (r) => { if (r.method() === 'POST' && r.url().endsWith('/api/settings/shop-details')) posts++; });
  const country = c.getByRole('combobox', { name: 'Country' });
  await search(country, 'zzz');
  await country.press('Enter');
  await expect(c.locator('[data-country-unknown]')).toBeVisible();
  await expect(page.locator('#ut-confirm')).toBeHidden();
  expect(posts).toBe(0);
  await search(country, 'germany');
  await country.press('Tab');
  await expect(country).toHaveValue('Germany');
  await expect(c.locator('[name="country"]')).toHaveValue('DE');
  await expect(c.locator('[data-country-unknown]')).toBeHidden();
});

test('region, town and postcode suggestions follow the country in the form', async ({ page }) => {
  await page.route('**/ui/refdata/lookup?**', (r) => {
    const q = new URL(r.request().url()).searchParams;
    const fi = q.get('country') === 'FI';
    const data = q.get('kind') === 'regions' ? { regions: fi ? [{ code: '18', name: 'Uusimaa' }] : [] }
      : q.get('kind') === 'cities' ? { cities: fi ? [{ name: 'Helsinki', region: 'Uusimaa' }] : [] } : { places: [] };
    return r.fulfill({ json: { data, error: null } });
  });
  const c = await open(page);
  const country = c.getByRole('combobox', { name: 'Country' });
  await search(country, 'finl');
  await country.press('Enter');
  await expect(c.locator('select[name="details_region"]')).toBeVisible();
  await c.locator('[name="city"]').fill('');
  await c.locator('[name="city"]').pressSequentially('hel');
  await c.getByRole('option', { name: 'Helsinki, Uusimaa' }).click();
  await expect(c.locator('[name="city"]')).toHaveValue('Helsinki');
  await expect(c.locator('select[name="details_region"]')).toHaveValue('Uusimaa');
});

test('editing a customer address in place has the country picker too', async ({ page }) => {
  const made = await page.request.post('/ui/customers', { form: { name: 'Country Picker', add_address: '1', kind: 'address', address_line1: '1 High Street', address_city: 'Leeds', address_country: 'GB' } });
  await page.goto(made.url());
  await page.locator('a[href*="/addresses/"][href$="/edit"]').first().click();
  const country = page.getByRole('combobox', { name: 'Country' });
  await search(country, 'finl');
  await country.press('Enter');
  await expect(page.locator('[data-country-code]')).toHaveValue('FI');
});
