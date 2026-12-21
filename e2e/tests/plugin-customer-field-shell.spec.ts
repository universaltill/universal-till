import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { watchConsole } from './helpers';
import en from '../../web/locales/en.json';

// Owner 2026-12-16 (booking customers, hand test on a debug till): in the
// sale-screen popup "Appointments today" the customer field's "New customer"
// button did nothing. Cause: customer-field.js was loaded inside #ut-page, so
// the persistent shell (ADR-0098) dropped its document listeners when that
// page was swapped away, and its run-once guard kept it from adding them
// again when a page with a customer field arrived in the same document
// (plugin page -> Sell -> popup, or plugin page -> Menu -> plugin page). The
// field drew, but nothing in it reacted. A fresh load always worked, which is
// why the first hand test passed.
//
// Real compiled WASM guest (internal/plugins/testdata/views_guest, seeded by
// e2e/seed_plugin_views): view e2eviews.customer is a form with one customer
// field (query "Dan"), on a plugin page AND as the sale-screen popup (button
// open-cust). The guest echoes whether a customer id reached it.
test.describe.configure({ mode: 'serial' });

let till: WorkerTill;
let context: BrowserContext;
let page: Page;

test.beforeAll(async ({ browser }, workerInfo) => {
  test.setTimeout(240_000); // the extra seed compiles the WASM guest
  till = await startWorkerTill(workerInfo.parallelIndex, { extraSeeds: ['./e2e/seed_plugin_views'] });
  context = await browser.newContext({ baseURL: till.url, viewport: { width: 1024, height: 600 } });
  page = await context.newPage();
  await page.emulateMedia({ reducedMotion: 'reduce', colorScheme: 'light' });
});

test.afterAll(async () => {
  await context?.close();
  await till?.stop();
});

const NEW = en['customers.pickfield.new'];

async function markDocument(p: Page) {
  await p.evaluate(() => { (window as unknown as { __shellDoc: number }).__shellDoc = 1; });
}
async function sameDocument(p: Page) {
  return p.evaluate(() => (window as unknown as { __shellDoc?: number }).__shellDoc === 1);
}

// newCustomerWorks: press New customer in root, type a name and phone, save;
// the plugin must receive a verified customer id.
async function newCustomerWorks(p: Page, root: string, name: string, phone: string) {
  const field = p.locator(`${root} [data-testid="customer-field"]`);
  await expect(field).toBeVisible();
  // Nothing red before the operator acted.
  await expect(p.locator(`${root} .plugin-view-notice.error, ${root} [role="alert"]`)).toHaveCount(0);
  await field.getByRole('button', { name: NEW }).click();
  const nm = field.locator('[data-cust-new-name]');
  await expect(nm).toBeVisible();
  await expect(field.locator('[data-cust-new-phone]')).toBeVisible();
  await expect(nm).toHaveValue('Dan'); // the typed search carries over
  await nm.fill(name);
  await field.locator('[data-cust-new-phone]').fill(phone);
  await p.locator(`${root} form:has([data-testid="customer-field"]) button[type="submit"]`).click();
  await expect(p.locator(root)).toContainText('E2E-CUSTOMER-LINKED');
  // The new customer now shows as the chosen one.
  await expect(p.locator(`${root} [data-testid="customer-field-chosen"]`)).toContainText(name);
}

test('fresh plugin page: New customer opens the fields and saves', async () => {
  const assertNoConsoleErrors = watchConsole(page);
  await page.goto('/plugin/e2e-views/customer');
  await newCustomerWorks(page, '#plugin-view', 'Dan Fresh', '07700 900301');
  assertNoConsoleErrors();
});

test('plugin page -> Menu -> plugin page in the same document: New customer still works', async () => {
  await page.goto('/plugin/e2e-views/customer');
  await expect(page.locator('[data-testid="customer-field"]')).toBeVisible();
  await markDocument(page);
  await page.locator('a[href="/menu"]:visible').first().click();
  await page.waitForURL(/\/menu$/);
  await page.locator('a[href="/plugin/e2e-views/customer"]:visible').first().click();
  await page.waitForURL(/\/plugin\/e2e-views\/customer$/);
  expect(await sameDocument(page)).toBe(true); // a boosted swap, not a reload
  await newCustomerWorks(page, '#plugin-view', 'Dan Again', '07700 900302');
});

test('plugin page -> Sell -> popup: New customer works in the popup', async () => {
  await page.goto('/plugin/e2e-views/customer');
  await expect(page.locator('[data-testid="customer-field"]')).toBeVisible();
  await markDocument(page);
  await page.locator('a[href="/"]:visible').first().click();
  await page.waitForURL((u) => new URL(u).pathname === '/');
  expect(await sameDocument(page)).toBe(true);
  await page.locator('#plugin-buttons .btn', { hasText: 'Sample customer popup' }).click();
  await expect(page.locator('#plugin-overlay')).toBeVisible();
  await newCustomerWorks(page, '#plugin-overlay', 'Dan Popup', '07700 900303');
});
