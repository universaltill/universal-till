import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { ensureOperator, markTourDone, userIdByUsername } from './helpers';

// ut-docs#7101 (ADR-0218), tester D3/D7: a REAL cashier session (sign-in on)
// opens an item's pictures from the sell screen's tile "Photos" button, on the
// kiosk and on a 360px phone, and cannot change a picture. Drives the
// four-picture itm001 (run-till-gallery-auth.sh, e2e/seed_docs_gallery).

const RUN = Date.now().toString(36).toUpperCase();
const CASHIER_USERNAME = `cashier7101${RUN}`;
const CASHIER_PIN = '135792';

async function loginAsCashier(page: Page): Promise<void> {
  await ensureOperator(page); // admin: first-boot wizard or PIN re-login
  const created = await page.request.post('/api/users', {
    form: { username: CASHIER_USERNAME, display_name: 'Cashier 7101', role: 'cashier' },
  });
  expect(created.ok(), 'create cashier user').toBe(true);
  await page.goto('/users');
  const id = await userIdByUsername(page, CASHIER_USERNAME);
  const pin = await page.request.post(`/api/users/${id}/pin`, { form: { pin: CASHIER_PIN } });
  expect(pin.ok(), 'set cashier PIN').toBe(true);
  await page.request.post('/api/auth/logout');
  await page.goto('/login');
  for (const d of CASHIER_PIN.split('')) {
    await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await page.locator('button[type=submit].pin-key').click();
  await page.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(page);
}

// The tile of the four-picture item: on the sell grid directly, or inside the
// category popup when the shop browses by category tiles.
async function tilePhotos(page: Page) {
  await page.goto('/');
  const btn = page.locator('[data-testid="tile-photos"]').first();
  if (!(await btn.isVisible().catch(() => false))) {
    const cats = page.locator('.category-tile');
    const n = await cats.count();
    for (let i = 0; i < n && !(await btn.isVisible().catch(() => false)); i++) {
      await cats.nth(i).click();
      await page.waitForTimeout(300);
      if (!(await btn.isVisible().catch(() => false))) await page.locator('#category-items-modal').getByRole('button', { name: 'Close' }).first().click();
    }
  }
  await expect(btn).toBeVisible();
  return btn;
}

for (const vp of [
  { name: 'kiosk 1024x600', width: 1024, height: 600 },
  { name: 'phone 360x800', width: 360, height: 800 },
]) {
  test(`cashier opens the item's pictures from the tile Photos button (${vp.name}), view only`, async ({ page }) => {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await loginAsCashier(page);
    await page.setViewportSize({ width: vp.width, height: vp.height });
    const btn = await tilePhotos(page);
    await btn.click();
    const viewer = page.locator('#gallery-frame[open] [data-testid="item-gallery"]');
    await expect(viewer).toBeVisible();
    await expect(viewer.locator('[data-testid="ig-counter"]')).toHaveText(/1.+4/);
    await viewer.locator('[data-testid="ig-next"]').click();
    await expect(viewer.locator('[data-testid="ig-counter"]')).toHaveText(/2.+4/);
    // view only: no edit control anywhere in the viewer, and the basket is untouched
    await expect(viewer.locator('form, input[type=file], [hx-delete]')).toHaveCount(0);
    await expect(page.locator('#basket')).not.toContainText('Coca-Cola');
    // the frame has its settled size right away (no small-then-jump open)
    const box = await page.locator('#gallery-frame').boundingBox();
    expect(box!.height).toBeGreaterThan(Math.min(vp.height - 120, 300));
    expect(box!.width).toBeGreaterThan(Math.min(vp.width - 40, 400));
    // the same session cannot change a picture
    for (const url of ['/api/catalog/item/image', '/api/catalog/item/icon', '/api/catalog/variant/image']) {
      const r = await page.request.post(url, { form: { itemId: 'itm001' } });
      expect(r.status(), `${url} is for managers`).toBe(403);
    }
    // no status chip for a cashier
    await expect(page.locator('[data-testid="sb-gallery"]')).toHaveCount(0);
  });
}
