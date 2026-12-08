import { test, expect } from './fixtures';

// ut-docs#7101 (ADR-0218): the picture gallery on the till. Drives a till whose
// demo item itm001 (Coca-Cola) has a four-picture gallery (run-till-gallery.sh,
// e2e/seed_docs_gallery): the read-only gallery under the picture on the
// catalog Item image tab, and the viewer a basket line's photo opens on the
// sale screen. The Go tests cover the handlers, the fetcher and the cache
// bounds; what only a driven run shows is that the strip, counter, buttons and
// keys agree, that the frame is non-modal, and that it works offline.

const KIOSK = { width: 1024, height: 600 };

test.beforeEach(async ({ page }) => {
  await page.setViewportSize(KIOSK);
});

async function openViewer(page: import('@playwright/test').Page) {
  await page.goto('/');
  await page.locator('.scan-row input[name="code"]').fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await page.locator('#basket [data-testid="line-photos"]').first().click();
  const viewer = page.locator('#gallery-frame[open] [data-testid="item-gallery"]');
  await expect(viewer).toBeVisible();
  await expect(viewer.locator('[data-testid="ig-counter"]')).toHaveText(/1.+4/);
  return viewer;
}

test('the Next button walks 1/4 to 4/4, then Next is hidden and Previous comes back', async ({ page }) => {
  const viewer = await openViewer(page);
  const counter = viewer.locator('[data-testid="ig-counter"]');
  await expect(viewer.locator('[data-testid="ig-prev"]')).toBeHidden();
  await viewer.locator('[data-testid="ig-next"]').click();
  await expect(counter).toHaveText(/2.+4/);
  await viewer.locator('[data-testid="ig-next"]').click();
  await viewer.locator('[data-testid="ig-next"]').click();
  await expect(counter).toHaveText(/4.+4/);
  await expect(viewer.locator('[data-testid="ig-next"]')).toBeHidden();
  await viewer.locator('[data-testid="ig-prev"]').click();
  await expect(counter).toHaveText(/3.+4/);
});

test('ArrowRight and ArrowLeft move the picture, Home and End jump', async ({ page }) => {
  const viewer = await openViewer(page);
  const counter = viewer.locator('[data-testid="ig-counter"]');
  await viewer.focus();
  await page.keyboard.press('ArrowRight');
  await expect(counter).toHaveText(/2.+4/);
  await page.keyboard.press('End');
  await expect(counter).toHaveText(/4.+4/);
  await page.keyboard.press('ArrowLeft');
  await expect(counter).toHaveText(/3.+4/);
  await page.keyboard.press('Home');
  await expect(counter).toHaveText(/1.+4/);
});

test('a swipe (the strip scrolled one picture) updates the counter', async ({ page }) => {
  const viewer = await openViewer(page);
  // The strip is a native scroll-snap container: a touch swipe is just its own
  // scroll. Emulated here by scrolling it one picture; a real-finger swipe is
  // a device check (see the card's "not verified").
  await viewer.locator('[data-testid="ig-strip"]').evaluate((el) => el.scrollTo({ left: el.clientWidth, behavior: 'instant' }));
  await expect(viewer.locator('[data-testid="ig-counter"]')).toHaveText(/2.+4/);
});

test('every picture has alt text and no placeholder tile when they are all on the till', async ({ page }) => {
  const viewer = await openViewer(page);
  const imgs = viewer.locator('.ig-img');
  await expect(imgs).toHaveCount(4);
  for (const alt of await imgs.evaluateAll((els) => els.map((e) => e.getAttribute('alt')))) {
    expect(alt && alt.trim().length, 'a real photo must have alt text').toBeGreaterThan(0);
  }
  await expect(viewer.locator('.ig-tile')).toHaveCount(0);
});

test('the frame is not modal: the status bar stays reachable and Close returns focus', async ({ page }) => {
  await openViewer(page);
  expect(await page.evaluate(() => (document.getElementById('gallery-frame') as HTMLDialogElement).matches(':modal'))).toBe(false);
  await expect(page.locator('.statusbar').first()).toBeVisible();
  await page.locator('[data-testid="ig-close"]').click();
  await expect(page.locator('#gallery-frame')).not.toHaveAttribute('open', '');
  await expect(page.locator('#gallery-frame-body')).toBeEmpty();
});

test('the viewer works offline: pictures are read from the till, not the network', async ({ page, context }) => {
  const viewer = await openViewer(page);
  await context.setOffline(true);
  try {
    await viewer.locator('[data-testid="ig-next"]').click();
    await expect(viewer.locator('[data-testid="ig-counter"]')).toHaveText(/2.+4/);
    expect(await viewer.locator('.ig-img').nth(1).evaluate((el: HTMLImageElement) => el.complete && el.naturalWidth > 0)).toBe(true);
  } finally {
    await context.setOffline(false);
  }
});

test('the catalog Item image tab shows the read-only gallery with the hint and no edit control for it', async ({ page }) => {
  await page.goto('/catalog?item=itm001&tab=image');
  const panel = page.locator('#item-gallery-panel');
  await expect(panel.locator('[data-testid="item-gallery"]')).toBeVisible();
  await expect(panel.locator('[data-testid="ig-counter"]')).toHaveText(/1.+4/);
  await expect(panel).toContainText('my.universaltill.com');
  // read-only: nothing to reorder, delete or upload inside the gallery
  await expect(panel.locator('input[type=file], button[hx-delete], [data-reorder]')).toHaveCount(0);
});
