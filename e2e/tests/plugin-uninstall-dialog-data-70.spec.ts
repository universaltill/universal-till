import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { noNativeDialogs } from './helpers';

// #70: the generic plugin uninstall dialog decides in JS whether to delete the
// plugin's saved data: only when the shop ticked the box (unticked by default).
// /plugins is served with one fake plugin that has data and exports; every
// plugin API call is answered locally, so nothing reaches the real server.
const PLUGIN = { id: 'fake-70', name: 'Fake Plugin 70', version: '1.0.0', enabled: true, trust: 'verified',
  state: 'installed', hasUpdate: false, latest: '', versionUnknown: false, docsRoute: '',
  hasData: true, hasExports: true };

async function setup(page: Page, deleteStatus = 200, deleteBody = '{"data":{},"error":null}', plugin: Record<string, unknown> = PLUGIN) {
  await page.route('**/plugins', async (route) => {
    if (route.request().method() !== 'GET' || route.request().resourceType() !== 'document') return route.fallback();
    const res = await route.fetch();
    const html = (await res.text()).replace(
      /(<script id="plugins-data" type="application\/json">)[\s\S]*?(<\/script>)/,
      `$1${JSON.stringify({ items: [plugin], q: '' })}$2`);
    await route.fulfill({ response: res, body: html, headers: { ...res.headers(), 'content-length': String(Buffer.byteLength(html)) } });
  });
  const hits = { uninstall: 0, del: [] as (string | null)[], order: [] as string[] };
  await page.route('**/api/plugins/fake-70/uninstall', async (route) => {
    hits.uninstall++; hits.order.push('uninstall');
    await route.fulfill({ status: 200, contentType: 'application/json', body: '{"data":{},"error":null}' });
  });
  await page.route('**/api/plugins/fake-70/data/delete', async (route) => {
    hits.del.push(route.request().postData()); hits.order.push('delete');
    await route.fulfill({ status: deleteStatus, contentType: 'application/json', body: deleteBody });
  });
  return hits;
}

test.describe('/plugins uninstall dialog: saved data is deleted only when ticked (#70)', () => {
  test('default unticked: uninstall posts, data/delete does not', async ({ page }) => {
    const none = noNativeDialogs(page);
    const hits = await setup(page);
    await page.goto('/plugins');
    await page.getByTestId('plugin-uninstall').click();
    const box = page.getByTestId('plugin-uninstall-delete-data');
    await expect(box).not.toBeChecked();
    await page.getByTestId('plugin-uninstall-ok').click();
    await expect.poll(() => hits.uninstall).toBe(1);
    // Uninstall success reloads /plugins and leaves a note; wait for that
    // (the point where a ticked box would already have posted), then assert.
    await page.waitForURL('**/plugins');
    await expect(page.locator('#manage-msg')).toContainText('recovery period');
    expect(hits.del).toHaveLength(0);
    none();
  });

  test('ticked: exactly one data/delete with confirm=yes, after the uninstall', async ({ page }) => {
    const hits = await setup(page);
    await page.goto('/plugins');
    await page.getByTestId('plugin-uninstall').click();
    await page.getByTestId('plugin-uninstall-delete-data').check();
    await page.getByTestId('plugin-uninstall-ok').click();
    await expect.poll(() => hits.del.length).toBe(1);
    expect(hits.del[0]).toBe('confirm=yes');
    expect(hits.uninstall).toBe(1);
    expect(hits.order).toEqual(['uninstall', 'delete']);
  });

  test('cancel with the box ticked posts nothing, and the box is unticked on reopen', async ({ page }) => {
    const hits = await setup(page);
    await page.goto('/plugins');
    const open = page.getByTestId('plugin-uninstall');
    await open.click();
    await page.getByTestId('plugin-uninstall-delete-data').check();
    await page.locator('#plugin-uninstall-dialog [data-uninstall="cancel"]').click();
    await expect(page.locator('#plugin-uninstall-dialog')).toBeHidden();
    await open.click();
    await expect(page.getByTestId('plugin-uninstall-delete-data')).not.toBeChecked();
    expect(hits.uninstall).toBe(0);
    expect(hits.del).toHaveLength(0);
  });

  test('409 from data/delete: the server reason is shown after the reload', async ({ page }) => {
    const reason = 'Kept for 6 years: legal retention period';
    await setup(page, 409, JSON.stringify({ data: null, error: reason }));
    await page.goto('/plugins');
    await page.getByTestId('plugin-uninstall').click();
    await page.getByTestId('plugin-uninstall-delete-data').check();
    await page.getByTestId('plugin-uninstall-ok').click();
    await expect(page.locator('#manage-msg')).toContainText(reason);
  });

  test('retained plugin: no delete tick, the retention reason is shown, uninstall still works', async ({ page }) => {
    const reason = 'Kept for 6 years: legal retention period';
    const hits = await setup(page, 200, '{"data":{},"error":null}', { ...PLUGIN, retained: true, retainedReason: reason });
    await page.goto('/plugins');
    await page.getByTestId('plugin-uninstall').click();
    await expect(page.getByTestId('plugin-uninstall-delete-data')).toBeHidden();
    await expect(page.getByTestId('plugin-uninstall-retained')).toHaveText(reason);
    await page.getByTestId('plugin-uninstall-ok').click();
    await expect.poll(() => hits.uninstall).toBe(1);
    await page.waitForURL('**/plugins');
    await expect(page.locator('#manage-msg')).toContainText(reason);
    await expect(page.locator('#manage-msg')).not.toContainText('recovery period');
    expect(hits.del).toHaveLength(0);
  });

  test('Escape closes the dialog and returns focus to the Uninstall button that opened it', async ({ page }) => {
    await setup(page);
    await page.goto('/plugins');
    const open = page.getByTestId('plugin-uninstall');
    await open.click();
    await page.keyboard.press('Escape');
    await expect(page.locator('#plugin-uninstall-dialog')).toBeHidden();
    await expect(open).toBeFocused();
  });

  test('touch targets: the export link row and the checkbox row are at least 44px tall', async ({ page }) => {
    await setup(page);
    await page.goto('/plugins');
    await page.getByTestId('plugin-uninstall').click();
    for (const sel of ['[data-testid="plugin-uninstall-export-link"]', '#plugin-uninstall-dialog label']) {
      const box = await page.locator(sel).boundingBox();
      expect(box!.height, sel).toBeGreaterThanOrEqual(44);
    }
  });
});
