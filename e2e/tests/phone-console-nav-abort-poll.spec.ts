import { test, expect } from './fixtures';
import { watchConsole } from './helpers';

// CI flake (PR #2849, UI E2E webkit-phone, phone-orders-cards-3357): the
// status bar polls GET /ui/main-till-status every 5 s. A spec that
// navigates while one poll is in flight makes WebKit abort that XHR and log
// "XMLHttpRequest cannot load ... due to access control checks." plus htmx's
// own "htmx:afterRequest" / "htmx:sendError" console errors. It is the
// browser tearing the old page down, not a page bug, and which spec hits it
// depends only on timing against the 5 s tick. watchConsole must not count
// it, while still failing for a real error.
test.describe('watchConsole ignores an XHR aborted by navigation', () => {
  test('a poll in flight when the page navigates is not a console error', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.route('**/ui/main-till-status', () => { /* never answers: stays in flight */ });
    await page.goto('/');
    // The span's hx-trigger="load" poll is the one left hanging by the route.
    await page.waitForSelector('#sb-main-till-mount.htmx-request', { state: 'attached' });
    await page.goto('/orders');
    await page.waitForTimeout(500);
    assertClean();
  });

  test('a real console error still fails', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/');
    await page.evaluate(() => console.error('boom'));
    expect(assertClean).toThrow();
  });

  test('a cross-origin CORS failure inside the window still fails', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/');
    await page.evaluate(() => {
      void fetch('http://127.0.0.1:1/other-origin').catch(() => {});
      location.href = '/orders';
    });
    await page.waitForURL('**/orders');
    await page.waitForTimeout(500);
    expect(assertClean).toThrow();
  });
});
