import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { ensureOperator, markTourDone, userIdByUsername } from './helpers';

// ut-docs#8130: the manager-PIN prompt (#elevation-modal) sat at 8vh with no
// phone rule and no height cap, so at 360px it covered the 56px top bar (the
// only route to Lock/exit, the drawer, #6118) and, when tall, the status bar.
// Fixed in app.css: under the top bar, capped above the status row. The
// over-the-Users-dialog case is pinned in users-elevation-dialog-7495.spec.ts.
// Chromium touch emulation only, NOT real Pi / iOS Safari hardware.

const RUN = Date.now().toString(36).toUpperCase();
const CASHIER_USERNAME = `cashier8130${RUN}`;
const CASHIER_PIN = '246813';

async function setup(page: Page) {
  await ensureOperator(page);
  const createResp = await page.request.post('/api/users', {
    form: { username: CASHIER_USERNAME, display_name: 'Cashier 8130', role: 'cashier' },
  });
  expect(createResp.ok(), 'create cashier user').toBe(true);
  await page.goto('/users');
  const id = await userIdByUsername(page, CASHIER_USERNAME);
  const pinResp = await page.request.post(`/api/users/${id}/pin`, { form: { pin: CASHIER_PIN } });
  expect(pinResp.ok(), 'set cashier PIN').toBe(true);
  await page.request.post('/api/auth/logout');
  await page.goto('/login');
  for (const d of CASHIER_PIN.split('')) {
    await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await page.locator('button[type=submit].pin-key').click();
  await page.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(page);
}

async function openPrompt(page: Page) {
  await page.evaluate(() => {
    (window as any).htmx.ajax('POST', '/api/buttons/recategorize', { target: 'body', swap: 'none', values: { item_id: 'x', category_id: '' } });
  });
  const dlg = page.locator('#elevation-modal');
  await expect(dlg).toHaveJSProperty('open', true);
  return dlg;
}

async function hit(page: Page, sel: string) {
  return page.evaluate((s) => {
    const el = document.querySelector(s) as HTMLElement | null;
    if (!el) return { hit: false, at: 'missing' };
    const r = el.getBoundingClientRect();
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return { hit: !!at && (at === el || el.contains(at)), at: at ? (at.id || at.className || at.tagName) : null };
  }, sel);
}

// true when the prompt's box overlaps the element's box.
async function overlaps(page: Page, sel: string) {
  return page.evaluate((s) => {
    const el = document.querySelector(s) as HTMLElement | null;
    if (!el) return false;
    const a = document.getElementById('elevation-modal')!.getBoundingClientRect();
    const b = el.getBoundingClientRect();
    if (b.width === 0 || b.height === 0) return false;
    return !(a.bottom <= b.top || a.top >= b.bottom || a.right <= b.left || a.left >= b.right);
  }, sel);
}

async function approveReachable(page: Page) {
  const dlg = page.locator('#elevation-modal');
  await dlg.locator('button[type=submit]').scrollIntoViewIfNeeded();
  const r = await page.evaluate(() => {
    const el = document.querySelector('#elevation-modal button[type=submit]') as HTMLElement;
    const b = el.getBoundingClientRect();
    const at = document.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2);
    return { hit: !!at && el.contains(at), inView: b.top >= 0 && b.bottom <= innerHeight };
  });
  expect(r, 'Approve is a hit target inside the viewport').toEqual({ hit: true, inView: true });
}

async function injectLongSummary(page: Page) {
  await page.evaluate(() => {
    const d = document.getElementById('elevation-modal')!;
    const p = document.createElement('p');
    p.className = 'elevation-summary';
    p.textContent = 'Lange Zusammenfassung '.repeat(60);
    d.querySelector('form')!.prepend(p);
  });
}

test.describe('phone 360x640: PIN prompt leaves the top bar and status bar free (#8130)', () => {
  test.use({ viewport: { width: 360, height: 640 }, hasTouch: true, isMobile: true });

  test('sale page: top bar and ☰ stay the hit target; ☰ -> Lock logs out', async ({ page }) => {
    await setup(page);
    await page.goto('/');
    await openPrompt(page);
    expect(await overlaps(page, '.nav'), 'prompt clear of the top bar').toBe(false);
    expect(await overlaps(page, '.statusbar'), 'prompt clear of the status bar').toBe(false);
    expect((await hit(page, '.nav-drawer-toggle')).hit, 'toggle is the hit target').toBe(true);
    await page.locator('.nav-drawer-toggle').tap();
    await expect(page.locator('body')).toHaveClass(/nav-drawer-open/);
    await expect.poll(async () => (await hit(page, '.session-lock .btn-lock')).hit).toBe(true);
    await page.locator('.session-lock .btn-lock').tap();
    await page.waitForURL(/\/login/);
  });

  test('sale page: a tall prompt ends above the status row over the pay bar', async ({ page }) => {
    // Review of #8130: on Sell the row sits above the pay bar, not at the edge.
    await setup(page);
    await page.goto('/');
    await openPrompt(page);
    await injectLongSummary(page);
    expect(await overlaps(page, '.statusbar'), 'prompt clear of the status row').toBe(false);
    expect((await hit(page, '.statusbar')).hit, 'status row is the hit target').toBe(true);
    await approveReachable(page);
  });

  test('plain page: prompt clear of top bar and status bar, tall content scrolls', async ({ page }) => {
    await setup(page);
    await page.goto('/help');
    await openPrompt(page);
    await injectLongSummary(page);
    expect(await overlaps(page, '.nav'), 'prompt clear of the top bar').toBe(false);
    expect(await overlaps(page, '.statusbar'), 'prompt clear of the status bar').toBe(false);
    expect((await hit(page, '.nav-drawer-toggle')).hit).toBe(true);
    expect((await hit(page, '.statusbar')).hit, 'status bar is the hit target').toBe(true);
    const m = await page.locator('#elevation-modal').evaluate((el) => ({ sh: el.scrollHeight, ch: el.clientHeight }));
    expect(m.sh).toBeGreaterThan(m.ch);
    await approveReachable(page);
  });

  test('OSK open: Cancel and Approve still above the OSK (#5304)', async ({ page }) => {
    await setup(page);
    await page.goto('/help');
    await openPrompt(page);
    await page.locator('#elevation-modal [data-osk-toggle]').click();
    await expect(page.locator('#osk')).toBeVisible();
    await expect(page.locator('body')).toHaveClass(/osk-padded/);
    await expect.poll(() => page.evaluate(() => {
      const dlg = document.getElementById('elevation-modal')!;
      const oskTop = document.getElementById('osk')!.getBoundingClientRect().top;
      const out: Record<string, boolean> = {};
      for (const [n, s] of [['cancel', '[data-action="close-closest"]'], ['confirm', 'button[type=submit]']]) {
        const el = dlg.querySelector(s) as HTMLElement;
        const r = el.getBoundingClientRect();
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        out[n] = r.top >= 0 && r.bottom <= oskTop && !!at && el.contains(at);
      }
      return out;
    })).toMatchObject({ cancel: true, confirm: true });
  });

  test('RTL: still clear of the top bar and status bar', async ({ page }) => {
    await setup(page);
    await page.goto('/help');
    await page.evaluate(() => { document.documentElement.dir = 'rtl'; });
    await openPrompt(page);
    expect(await overlaps(page, '.nav')).toBe(false);
    expect(await overlaps(page, '.statusbar')).toBe(false);
    await page.screenshot({ path: 'test-results/8130-360-rtl.png' });
  });
});

test.describe('kiosk 1024x600: PIN prompt never covers the status bar or Lock (#8130)', () => {
  test.use({ viewport: { width: 1024, height: 600 }, hasTouch: true });

  test('plain page: status bar and rail Lock are hit targets, tall content scrolls', async ({ page }) => {
    await setup(page);
    await page.goto('/help');
    await openPrompt(page);
    await injectLongSummary(page);
    expect(await overlaps(page, '.statusbar'), 'prompt clear of the status bar').toBe(false);
    expect((await hit(page, '.statusbar')).hit, 'status bar is the hit target').toBe(true);
    expect((await hit(page, '.session-lock .btn-lock')).hit, 'rail Lock is the hit target').toBe(true);
    await approveReachable(page);
    await page.screenshot({ path: 'test-results/8130-1024.png' });
  });
});

// Below ~600px of height 8vh is under 48px, so only the phone cap keeps a tall
// prompt off the status row (the Tester's surviving mutant M5).
test.describe('phone 360x568: the phone cap, not the base cap, holds (#8130)', () => {
  test.use({ viewport: { width: 360, height: 568 }, hasTouch: true, isMobile: true });

  for (const path of ['/', '/help']) {
    test(`${path}: tall prompt clear of the top bar and status row`, async ({ page }) => {
      await setup(page);
      await page.goto(path);
      await openPrompt(page);
      await injectLongSummary(page);
      expect(await overlaps(page, '.nav'), 'prompt clear of the top bar').toBe(false);
      expect(await overlaps(page, '.statusbar'), 'prompt clear of the status row').toBe(false);
      expect((await hit(page, '.statusbar')).hit, 'status row is the hit target').toBe(true);
      await approveReachable(page);
    });
  }
});
