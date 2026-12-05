import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { watchConsole, markTourDone, userIdByUsername } from './helpers';

// ut-docs#7831: the bug-report panel's DRAFT (note, contact email, open state,
// screenshots) belongs to the signed-in operator, not to the browser tab.
// Before this card it lived in sessionStorage for the whole tab, so the next
// manager to sign in on a single-tab till opened the panel on the previous
// manager's note and address. Needs real sign-in, so it drives an AUTH-ON
// worker till (like plugin-confirm-5466.spec.ts), signing in through /login.
//
// The till has no separate "switch user": the operator-switch path is Lock
// (POST /api/auth/logout) followed by the PIN pad, so AC1 and AC2 are the
// same flow; the second test covers the same manager signing back in.
test.describe.configure({ mode: 'serial' });

const RUN = Date.now().toString(36).toLowerCase();
const MANAGER_B_PIN = '735186'; // differs from the admin PIN: the pad identifies the user by PIN
const MANAGER_B = 'manager7831' + RUN;
const NOTE = 'e2e 7831: note typed by manager A';
const EMAIL = 'manager.a@example.com';
const SHOP_EMAIL = 'shop@example.com';

let till: WorkerTill;
let context: BrowserContext;
let page: Page;

async function pinLogin(p: Page, pin: string) {
  await p.goto('/login');
  for (const d of pin.split('')) {
    await p.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await p.locator('button[type=submit].pin-key').click();
  await p.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(p);
}

// The real Lock control in the rail's session chip (full navigation to /login).
async function lock(p: Page) {
  await p.goto('/');
  const btn = p.locator('.session-lock button.btn-lock');
  await btn.scrollIntoViewIfNeeded();
  await Promise.all([p.waitForURL((u) => u.pathname.includes('/login')), btn.click()]);
}

async function openPanel(p: Page) {
  await p.goto('/');
  // The open state is part of the draft: only press 🐞 when it is closed.
  const toggle = p.getByTestId('bugreport-toggle');
  if ((await toggle.getAttribute('aria-expanded')) !== 'true') await toggle.click();
  await expect(p.getByTestId('bugreport-panel')).toBeVisible();
  await expect(p.locator('#ir-contact-email')).toBeVisible();
}

test.beforeAll(async ({ browser }, workerInfo) => {
  till = await startWorkerTill(workerInfo.parallelIndex, { auth: true });
  context = await browser.newContext({ baseURL: till.url, viewport: { width: 1280, height: 800 } });
  page = await context.newPage();
  await page.emulateMedia({ reducedMotion: 'reduce', colorScheme: 'light' });
  await pinLogin(page, till.adminPin!);
  const created = await page.request.post('/api/users', {
    form: { username: MANAGER_B, display_name: 'Manager 7831', role: 'manager' },
  });
  expect(created.ok(), 'create manager B').toBe(true);
  await page.goto('/users');
  const id = await userIdByUsername(page, MANAGER_B);
  const pin = await page.request.post(`/api/users/${id}/pin`, { form: { pin: MANAGER_B_PIN } });
  expect(pin.ok(), 'set manager B PIN').toBe(true);
  await page.request.post('/api/auth/logout');
});

test.afterAll(async () => {
  await context?.close();
  await till?.stop();
});

test('AC3: the same operator keeps the draft across full page loads', async () => {
  const assertClean = watchConsole(page);
  await pinLogin(page, till.adminPin!);
  await openPanel(page);
  await page.locator('#ir-note').fill(NOTE);
  await page.locator('#ir-contact-email').fill(EMAIL);

  await page.goto('/settings'); // a full document load, same session
  await expect(page.getByTestId('bugreport-panel')).toBeVisible();
  await expect(page.locator('#ir-note')).toHaveValue(NOTE);
  await expect(page.locator('#ir-contact-email')).toHaveValue(EMAIL);
  assertClean();
});

test('AC1/AC2: lock, then another manager signs in: note empty, email back to the prefill', async () => {
  const assertClean = watchConsole(page);
  // The prefill is whatever a fresh panel shows for this shop.
  const fresh = await context.browser()!.newContext({ baseURL: till.url });
  const fp = await fresh.newPage();
  await pinLogin(fp, till.adminPin!);
  await openPanel(fp);
  const prefill = await fp.locator('#ir-contact-email').inputValue();
  await fresh.close();
  expect(prefill, 'the prefill is not the typed address').not.toBe(EMAIL);

  // Manager A's draft from the previous test is still in this tab's storage.
  await page.goto('/');
  await expect(page.getByTestId('bugreport-panel')).toBeVisible();
  await expect(page.locator('#ir-note')).toHaveValue(NOTE);

  await lock(page);
  await pinLogin(page, MANAGER_B_PIN);

  await page.goto('/');
  await expect(page.getByTestId('bugreport-toggle')).toHaveAttribute('aria-expanded', 'false');
  await page.getByTestId('bugreport-toggle').click();
  await expect(page.getByTestId('bugreport-panel')).toBeVisible();
  await expect(page.locator('#ir-contact-email')).toBeVisible();
  await expect(page.locator('#ir-note')).toHaveValue('');
  await expect(page.locator('#ir-contact-email')).toHaveValue(prefill);
  assertClean();
});

test('a draft the next operator started is theirs: it survives their own reload, not the next lock', async () => {
  const assertClean = watchConsole(page);
  await page.locator('#ir-note').fill('e2e 7831: manager B note');
  await page.reload();
  await expect(page.locator('#ir-note')).toHaveValue('e2e 7831: manager B note');

  await lock(page);
  await pinLogin(page, till.adminPin!); // the first manager again: a new session, a new draft
  await openPanel(page);
  await expect(page.locator('#ir-note')).toHaveValue('');
  assertClean();
});

test('AC4: a discarded draft leaves no blobs in IndexedDB', async () => {
  const assertClean = watchConsole(page);
  await page.addInitScript(
    `window.AndroidKiosk = { captureScreenshot: function () { return 'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=='; } };`,
  );
  await openPanel(page);
  await page.locator('#ir-screenshot-btn').click();
  await expect(page.locator('#ir-screenshot-thumbs .bugreport-thumb')).toHaveCount(1);
  const blobCount = () =>
    page.evaluate(
      () =>
        new Promise<number>((resolve) => {
          const open = indexedDB.open('ut-bugreport', 1);
          open.onsuccess = () => {
            const req = open.result.transaction('blobs').objectStore('blobs').count();
            req.onsuccess = () => resolve(req.result);
          };
          open.onerror = () => resolve(-1);
        }),
    );
  expect(await blobCount()).toBeGreaterThan(0);

  await lock(page);
  await pinLogin(page, MANAGER_B_PIN);
  await page.goto('/');
  await expect.poll(blobCount).toBe(0);
  assertClean();
});

// ut-docs#7914 (AC11): the email is required now, so a draft whose address was
// cleared (the old "cleared on purpose" state of ut-docs#7815) restores the
// shop prefill after a reload instead of an unsendable blank.
test('a draft with a cleared email restores the prefill; a typed one is kept', async () => {
  const assertClean = watchConsole(page);
  await lock(page); // the previous test left a session open
  await pinLogin(page, till.adminPin!);
  // Seed a shop email: with none, the prefill is '' and the old #7815 code
  // restored '' too, so this test would pass without the fix (review I3).
  const seeded = await page.request.post('/api/settings/shop-details', {
    form: { city: 'Leeds', details_email: SHOP_EMAIL, share_details_shown: '1' },
  });
  expect(seeded.ok()).toBe(true);
  await openPanel(page);
  const email = page.locator('#ir-contact-email');
  const prefill = await email.evaluate((el) => (el as HTMLInputElement).defaultValue);
  expect(prefill).toBe(SHOP_EMAIL);

  await email.fill('');
  await page.reload();
  await expect(page.getByTestId('bugreport-panel')).toBeVisible();
  await expect(email).toBeVisible();
  await expect(email).toHaveValue(prefill);

  await email.fill('   ');
  await page.reload();
  await expect(email).toBeVisible();
  await expect(email).toHaveValue(prefill);

  await email.fill(EMAIL);
  await page.reload();
  await expect(email).toBeVisible();
  await expect(email).toHaveValue(EMAIL);
  assertClean();
});
