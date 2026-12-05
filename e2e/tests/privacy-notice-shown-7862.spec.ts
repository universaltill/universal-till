import { test, expect, type Page } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#7862 (ADR-0238 amendment 2026-12-04, legal M8): a render of
// /settings no longer marks the check-in notice shown. The page reports it
// (POST /api/settings/privacy/notice-shown) only once the Privacy card's
// notice block is on screen: not on the landing grid, not on another
// section, not on a list-first phone view. The shared till may already have
// marked the notice in another spec, so this pins the requests the page
// sends, not the stored state (the Go handler tests cover storage).

const ROUTE = '/api/settings/privacy/notice-shown';

function track(page: Page) {
  const posts: string[] = [];
  page.on('request', (req) => {
    if (req.method() === 'POST' && req.url().endsWith(ROUTE)) posts.push(req.postData() || '');
  });
  return posts;
}

test.describe('Privacy notice is marked shown only when on screen (ut-docs#7862)', () => {
  test('landing grid and another section send nothing; opening Privacy sends exactly one', async ({ page }) => {
    const assertClean = watchConsole(page);
    const posts = track(page);

    await page.goto('/settings');
    await page.waitForLoadState('networkidle');
    expect(posts, 'landing grid').toHaveLength(0);

    await page.goto('/settings#settings-display');
    await expect(page.locator('#settings-display')).toBeVisible();
    await page.waitForLoadState('networkidle');
    expect(posts, 'another section').toHaveLength(0);

    const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith(ROUTE));
    // A same-page hashchange (the status bar link, back/forward) opens the
    // section without a reload; the tree link of another category is hidden.
    await page.evaluate(() => { location.hash = '#settings-privacy'; });
    const req = await sent;
    expect(req.postData() || '').toContain('version=checkin-notice-v4');
    await page.waitForLoadState('networkidle');
    expect(posts, 'opening Privacy').toHaveLength(1);
    assertClean();
  });

  test('deep link to Privacy sends exactly one', async ({ page }) => {
    const assertClean = watchConsole(page);
    const posts = track(page);
    const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith(ROUTE));
    await page.goto('/settings#settings-privacy');
    const req = await sent;
    expect(req.postData() || '').toContain('version=checkin-notice-v4');
    await page.waitForLoadState('networkidle');
    expect(posts).toHaveLength(1);
    assertClean();
  });

  test('phone width: the list-first category view sends nothing until Privacy is tapped', async ({ page }) => {
    const assertClean = watchConsole(page);
    const posts = track(page);
    await page.setViewportSize({ width: 360, height: 740 });

    // Find the category that holds Privacy from the rendered tree.
    await page.goto('/settings#settings-display');
    const cat = await page.locator('#settings-tree a[data-section="settings-privacy"]').evaluate(
      (a) => (a.closest('li') as HTMLElement | null)?.getAttribute('data-cat') || '');
    expect(cat, 'the Privacy row carries its category').not.toBe('');

    await page.goto('/settings#cat-' + cat);
    await expect(page.locator('#settings-nav')).toBeVisible();
    await expect(page.locator('#settings-panel')).toBeHidden();
    await page.waitForLoadState('networkidle');
    expect(posts, 'list-first view').toHaveLength(0);

    const sent = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith(ROUTE));
    await page.locator('#settings-tree a[data-section="settings-privacy"]').click();
    await sent;
    await page.waitForLoadState('networkidle');
    expect(posts, 'after tapping Privacy').toHaveLength(1);
    assertClean();
  });
});
