import { test, expect, Page } from './fixtures';
import { ADMIN_PIN, markTourDone } from './helpers';

// ADR-0298 (ut-docs architecture/fiskaltrust-easy-connect.md): three taps and no
// id, key or PIN. Drives the `signing` till (run-till-signing.sh).
//
// FISCAL_EASY_PICTURES=<folder> also saves a picture of each screen.
const PAGE = '/ui/settings/fiscal-provider';
const LIST = `${PAGE}/cashboxes`;
const SIZES = { '1024x600': [1024, 600], '1280x800': [1280, 800], phone: [390, 844] } as const;

async function signIn(page: Page) {
  const setup = await page.request.post('/api/setup', {
    form: { store_name: 'Example Shop', till_name: 'Till 1', country: 'DE', city: 'Berlin', pin: ADMIN_PIN, pin_confirm: ADMIN_PIN },
    maxRedirects: 0,
  });
  expect([200, 204, 302, 303, 403, 409]).toContain(setup.status());
  await page.goto('/login');
  if (page.url().includes('/login')) {
    for (const d of ADMIN_PIN) await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
    await page.locator('button[type=submit].pin-key').click();
    await page.waitForURL((u) => !u.pathname.includes('/login'));
  }
  await markTourDone(page);
}

// Nothing hangs over the side, every button is big enough for a finger, and no
// id, key or PIN field can be seen.
async function checkScreen(page: Page, name: string) {
  const main = page.locator('.fiscal-easy');
  await expect(main).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${name}: sideways scroll`).toBeLessThanOrEqual(0);
  const width = page.viewportSize()!.width;
  for (const el of await main.locator('a.easy-card, button.easy-card, .easy-main').all()) {
    const box = (await el.boundingBox())!;
    expect(box.height, `${name}: height`).toBeGreaterThanOrEqual(48);
    expect(box.x, `${name}: start`).toBeGreaterThanOrEqual(0);
    expect(box.x + box.width, `${name}: end`).toBeLessThanOrEqual(width);
  }
  await expect(main.locator('input:visible')).toHaveCount(0);
  expect(await main.innerText()).not.toMatch(/[0-9a-f]{8}-[0-9a-f]{4}/);
  const dir = process.env.FISCAL_EASY_PICTURES;
  if (dir) await page.screenshot({ path: `${dir}/${name}.png` });
}

for (const [size, [width, height]] of Object.entries(SIZES)) {
  for (const lang of ['en', 'ar']) {
    test(`provider, CashBox, connected: ${size} ${lang}`, async ({ page }) => {
      await page.setViewportSize({ width, height });
      await signIn(page);
      await page.goto(`${PAGE}?lang=${lang}`);
      await expect(page.locator('html')).toHaveAttribute('dir', lang === 'ar' ? 'rtl' : 'ltr');
      await checkScreen(page, `${size}-${lang}-1-provider`);

      await page.locator('#easy-provider').click();
      await expect(page).toHaveURL(new RegExp(`${LIST}$`));
      await expect(page.locator('button.easy-card')).toHaveCount(3);
      await checkScreen(page, `${size}-${lang}-2-cashboxes`);

      await page.locator('button.easy-card', { hasText: 'Counter 2' }).click();
      await expect(page).toHaveURL(/done=1/);
      await expect(page.locator('.easy-done .easy-tick')).toBeVisible();
      await expect(page.locator('.easy-done')).toContainText('Counter 2');
      await checkScreen(page, `${size}-${lang}-3-connected`);

      await page.locator('.easy-done a.easy-main').click();
      await expect(page.locator('#easy-provider .easy-ok')).toBeVisible();
    });
  }
}

test('the keyboard alone is enough', async ({ page }) => {
  await signIn(page);
  await page.goto(`${PAGE}?lang=en`);
  const tabTo = async (selector: string) => {
    for (let i = 0; i < 60; i++) {
      await page.keyboard.press('Tab');
      if (await page.evaluate((s) => document.activeElement?.matches(s), selector)) return;
    }
    throw new Error(`Tab never reaches ${selector}`);
  };
  await tabTo('#easy-provider');
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(new RegExp(`${LIST}$`));
  await tabTo('button.easy-card');
  const ring = await page.evaluate(() => {
    const s = getComputedStyle(document.activeElement!);
    return s.outlineStyle !== 'none' || s.boxShadow !== 'none';
  });
  expect(ring, 'the focused button can be seen').toBe(true);
  await page.keyboard.press('Enter');
  await expect(page.locator('.easy-done')).toContainText('Counter 1');
});

test('a second tap while it connects is not sent', async ({ page }) => {
  await signIn(page);
  await page.goto(`${LIST}?lang=en`);
  let posts = 0;
  page.on('request', (r) => { if (r.method() === 'POST' && r.url().includes('/cashboxes/select')) posts++; });
  const box = page.locator('button.easy-card').first();
  await box.evaluate((b: HTMLButtonElement) => { b.click(); b.click(); });
  await expect(page.locator('.easy-done .easy-tick')).toBeVisible();
  expect(posts).toBe(1);
});
