import { test, expect, type Page } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#7900: the hidden registration-refresh span re-reads /settings when
// the subscription changes and swaps the Privacy card out of band
// (hx-select-oob="#settings-privacy"). The fresh card arrives without the
// two-pane `settings-section-hidden` class, and the nav kept a reference to
// the detached old node. A swap must leave the current section alone, hide
// the new Privacy card unless Privacy is current, and let the tree drive the
// new node.

// Marks the live Privacy card, fires the event the subscription chip fires,
// and waits until the refresh span's GET /settings has swapped in a new node.
async function swapPrivacy(page: Page) {
  await page.evaluate(() => {
    (window as any).__oldPrivacy = document.getElementById('settings-privacy');
  });
  const refreshed = page.waitForResponse(
    (r) => r.request().method() === 'GET' && new URL(r.url()).pathname === '/settings' && r.request().headers()['hx-request'] === 'true',
    { timeout: 30_000 });
  await page.evaluate(() => { document.body.dispatchEvent(new CustomEvent('ut-subscription-changed')); });
  await refreshed;
  await expect.poll(
    () => page.evaluate(() => {
      const el = document.getElementById('settings-privacy');
      return !!el && el !== (window as any).__oldPrivacy && document.body.contains(el);
    }), { timeout: 10_000, message: 'the out-of-band swap replaced #settings-privacy' }).toBe(true);
  await expect(page.locator('#settings-privacy')).toHaveCount(1);
}

// Open a section the way the status bar link does: a same-page hashchange.
async function open(page: Page, id: string) {
  await page.evaluate((h) => { location.hash = '#' + h; }, id);
}

test.describe('Privacy card after the subscription refresh swap (ut-docs#7900)', () => {
  test('another section current: Privacy stays hidden, the section stays current, the tree drives the new card', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/settings#settings-display');
    await expect(page.locator('#settings-display')).toBeVisible();
    await page.waitForLoadState('networkidle');
    const hashBefore = await page.evaluate(() => location.hash);

    await swapPrivacy(page);

    await expect(page.locator('#settings-privacy')).toBeHidden();
    await expect(page.locator('#settings-privacy')).toHaveClass(/settings-section-hidden/);
    await expect(page.locator('#settings-display')).toBeVisible();
    await expect(page.locator('#settings-tree a[data-section="settings-display"]')).toHaveAttribute('aria-current', 'page');
    await expect(page.locator('#settings-tree a[data-section="settings-privacy"]')).not.toHaveAttribute('aria-current', 'page');
    expect(await page.evaluate(() => location.hash), 'no hash change').toBe(hashBefore);

    // The nav drives the NEW node: open Privacy, then go back to Display.
    await open(page, 'settings-privacy');
    await expect(page.locator('#settings-privacy')).toBeVisible();
    await expect(page.locator('#settings-display')).toBeHidden();
    await open(page, 'settings-display');
    await expect(page.locator('#settings-privacy')).toBeHidden();
    await expect(page.locator('#settings-display')).toBeVisible();
    assertClean();
  });

  test('Privacy current: the fresh card is visible after the swap', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/settings#settings-privacy');
    await expect(page.locator('#settings-privacy')).toBeVisible();
    await page.waitForLoadState('networkidle');

    await swapPrivacy(page);

    await expect(page.locator('#settings-privacy')).toBeVisible();
    await expect(page.locator('#settings-display')).toBeHidden();
    await expect(page.locator('#settings-tree a[data-section="settings-privacy"]')).toHaveAttribute('aria-current', 'page');
    assertClean();
  });

  test('search results on screen across the swap: tapping the Privacy hit reveals it inside the live card', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/settings#settings-display');
    await expect(page.locator('#settings-display')).toBeVisible();
    await page.waitForLoadState('networkidle');
    const title = (await page.locator('#settings-tree a[data-section="settings-privacy"]').first().textContent() || '').trim();
    expect(title).not.toBe('');
    // Search BEFORE the swap: builds the index over the old nodes, and the
    // results (whose links carry indexes into it) stay on screen.
    await page.locator('#settings-q').fill(title);
    const hit = page.locator('#settings-tree a[data-section="settings-privacy"][data-hit]').first();
    await expect(hit).toBeVisible();

    await swapPrivacy(page);

    await hit.click();
    await expect(page.locator('#settings-privacy')).toBeVisible();
    await expect(page.locator('#settings-privacy .settings-hit-target')).toHaveCount(1);
    expect(await page.evaluate(() => {
      const t = document.querySelector('.settings-hit-target');
      return !!t && t.isConnected && !!t.closest('#settings-privacy') && document.getElementById('settings-privacy')!.isConnected;
    }), 'highlight is inside the connected Privacy card').toBe(true);
    assertClean();
  });

  // AC4: the shop-type template's "Recommended" tag above a card's title is
  // restored when htmx swaps that card (same rule as the initial build).
  test('a swapped tagged card gets its tag back exactly once', async ({ page, request }) => {
    const set = async (to: string) => expect((await request.post('/api/settings/shop-type', { form: { to } })).ok()).toBe(true);
    await set('retail');
    try {
      const assertClean = watchConsole(page);
      await page.goto('/settings#settings-display');
      await expect(page.locator('#settings-display')).toBeVisible();
      await page.waitForLoadState('networkidle');
      const id = 'settings-stock-tracking';
      await expect(page.locator(`#${id} [data-testid="settings-card-tag"]`)).toHaveCount(1);
      await page.evaluate((cid) => {
        (window as any).__old = document.getElementById(cid);
        return (window as any).htmx.ajax('GET', '/settings', { target: '#' + cid, select: '#' + cid, swap: 'outerHTML' });
      }, id);
      await expect.poll(() => page.evaluate((cid) => {
        const e = document.getElementById(cid);
        return !!e && e !== (window as any).__old;
      }, id), { timeout: 10_000 }).toBe(true);
      await expect(page.locator(`#${id} [data-testid="settings-card-tag"]`)).toHaveCount(1);
      await expect(page.locator(`#${id}`)).toBeHidden();
      await open(page, id);
      await expect(page.locator(`#${id}`)).toBeVisible();
      await expect(page.locator(`#${id} [data-testid="settings-card-tag"]`)).toBeVisible();
      assertClean();
    } finally {
      await set('other'); // the worker till is shared: back to the neutral type
    }
  });
});
