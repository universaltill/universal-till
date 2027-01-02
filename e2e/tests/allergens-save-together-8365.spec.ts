import { test, expect } from './fixtures';
import { execFileSync, spawn, type ChildProcess } from 'child_process';
import fs from 'fs';
import os from 'os';
import path from 'path';
import type { Page } from '@playwright/test';
import { PREBUILT_BIN, REPO_ROOT, isHealthy } from './worker-till';

// ut-docs#8365, food safety: the item form's green Save dropped ticked
// allergens without a word, so an item stayed "none" although Nuts was ticked.
// Every save on the screen now saves the edited allergens too, or says why not.
// The editor needs the shop's cloud switch, so this file boots its own till.

const PORT = Number(process.env.UT_E2E_ALLERGENS_PORT) || 9471;
const URL = `http://127.0.0.1:${PORT}`;
let child: ChildProcess;
let dataDir = '';

test.beforeAll(async () => {
  test.setTimeout(180_000);
  expect(await isHealthy(URL), 'port already serving a till').toBe(false);
  dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'ut-allergens-'));
  const env = { ...process.env, UT_DATA_DIR: dataDir, UT_AUTH: 'off' };
  const go = (...a: string[]) => execFileSync('go', ['run', ...a], { cwd: REPO_ROOT, env, stdio: ['ignore', 'ignore', 'inherit'] });
  go('./e2e/seed_demo');
  go('./e2e/till_setting', 'set', 'entitlement.catalog_allergens', 'true');
  const bin = fs.existsSync(PREBUILT_BIN) ? PREBUILT_BIN : path.join(dataDir, '.ut-bin');
  if (bin !== PREBUILT_BIN) execFileSync('go', ['build', '-o', bin, REPO_ROOT], { cwd: REPO_ROOT, stdio: 'inherit' });
  child = spawn(bin, [], {
    cwd: dataDir, stdio: 'ignore',
    env: { ...env, UT_LISTEN_ADDR: `127.0.0.1:${PORT}`, UT_OPEN_BROWSER: '0', UT_LAN_DISCOVERY: '0', UT_UPDATE_CHECK: '0', UT_NEVER_REGISTER: '1' },
  });
  for (let i = 0; i < 120 && !(await isHealthy(URL)); i++) await new Promise((r) => setTimeout(r, 500));
});

test.afterAll(async () => {
  if (child) {
    const exited = new Promise<void>((r) => child.once('exit', () => r()));
    child.kill('SIGTERM'); // our own child, by handle
    await Promise.race([exited, new Promise((r) => setTimeout(r, 5000))]);
  }
  if (dataDir) fs.rmSync(dataDir, { recursive: true, force: true });
});

async function openItem(page: Page, n: number) {
  await page.goto(`${URL}/catalog`);
  await page.locator('.catalog-row').nth(n).click();
  const rec = page.locator('#item-allergens .allergen-record').first();
  await rec.locator('summary').click();
  return rec;
}
const box = (rec: import('@playwright/test').Locator, code: string) => rec.locator(`input[name="allergens"][value="${code}"]`);

test('the green Save saves the ticked allergens with the item', async ({ page }) => {
  let rec = await openItem(page, 0);
  await rec.locator('input[name="state"][value="none"]').check();
  await page.locator('#item-form-submit').click();
  await expect(page.locator('#item-form-msg .pos-notice.success')).toBeVisible();

  rec = await openItem(page, 0);
  await expect(rec.locator('input[name="state"][value="none"]')).toBeChecked();
  await box(rec, 'nuts').check();
  // Ticking an allergen answers the question above it.
  await expect(rec.locator('input[name="state"][value="list"]')).toBeChecked();
  await page.locator('#item-form-submit').click();
  await expect(page.locator('#item-form-msg .pos-notice.success')).toBeVisible();

  rec = await openItem(page, 0);
  await expect(box(rec, 'nuts')).toBeChecked();
});

test('refused allergens keep the item open and say why', async ({ page }) => {
  const rec = await openItem(page, 1);
  await box(rec, 'milk').check();
  await rec.locator('input[name="state"][value="none"]').check();
  const saves: string[] = [];
  page.on('request', (r) => { if (r.url().includes('/api/catalog/item/update')) saves.push(r.url()); });
  await page.locator('#item-form-submit').click();
  await expect(page.locator('#item-form-msg')).toContainText('do not match');
  await expect(box(rec, 'milk')).toBeChecked();
  expect(saves).toEqual([]);
  await expect(page.locator('#item-form-submit')).toBeEnabled();
});

test('the labels are big enough to touch', async ({ page }) => {
  const rec = await openItem(page, 2);
  for (const l of [rec.locator('label', { hasText: 'Milk' }).first(), rec.locator('label').first(), rec.locator('summary')]) {
    expect((await l.boundingBox())!.height).toBeGreaterThanOrEqual(44);
  }
});

test("an option's own Save saves its ticked allergens too", async ({ page }) => {
  await page.goto(`${URL}/modifiers`);
  await page.locator('form[hx-post="/api/catalog/modifier-group"] input[name="name"]').first().fill('Milk choice');
  await page.locator('form[hx-post="/api/catalog/modifier-group"] button[type="submit"]').first().click();
  const add = page.locator('.modifier-admin-options > form').last();
  await add.locator('input[name="name"]').fill('Oat milk');
  await add.locator('button[type="submit"]').click();
  let details = page.locator('details:has(.allergen-slot)').first();
  const reveal = async () => {
    await details.evaluate((d) => { for (let p = d.parentElement; p; p = p.parentElement) if (p instanceof HTMLDetailsElement) p.open = true; });
    await details.locator('> summary').click();
    await expect(details.locator('[data-testid="allergen-panel"]')).toBeVisible();
  };
  await reveal();
  await details.locator('input[name="allergens"][value="milk"]').check();
  await details.locator('xpath=preceding-sibling::form[1]').locator('button[type="submit"]').click();
  await expect(page.locator('.allergen-slot [data-testid="allergen-panel"]')).toHaveCount(0); // the list was drawn again
  details = page.locator('details:has(.allergen-slot)').first();
  await reveal();
  await expect(details.locator('input[name="allergens"][value="milk"]')).toBeChecked();
});

// ut-docs#9079: the allergens panel was loaded from the item form's own
// request queue, which keeps only one waiting request: after a quick switch it
// pushed out the second item's variants.
test('after a quick switch the second item has its own variants and allergens', async ({ page }) => {
  await page.goto(`${URL}/catalog`);
  const cards = page.locator('.catalog-row');
  const first = await cards.nth(0).getAttribute('data-id');
  const second = (await cards.nth(1).getAttribute('data-id'))!;
  let release = () => {};
  const gate = new Promise<void>((r) => { release = r; });
  await page.route((u) => u.searchParams.get('item_id') === first, async (route) => { await gate; await route.continue(); });
  await cards.nth(0).click();
  await page.locator('#item-form-modal').evaluate((d: HTMLDialogElement) => d.close());
  await cards.nth(1).click();
  release();
  await expect(page.locator('#catalog-variants')).toHaveAttribute('data-item-id', second);
  await expect(page.locator(`#item-allergens-slot input[value="${second}"]`).first()).toBeAttached();
  await expect(page.locator(`#item-allergens-slot input[value="${first}"]`)).toHaveCount(0);
});
