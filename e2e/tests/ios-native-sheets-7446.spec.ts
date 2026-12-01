import { test, expect } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#7446 (share sheet) and #7453 (print sheet): in the iOS app a blob
// export could not be downloaded and window.print() did nothing. The iOS
// shell (ios/UniversalTill/Shell/) registers two script-message handlers when
// the build's UT_NATIVE_SHEETS switch is on: utShare ({name, data: base64} ->
// Promise<boolean>) and utPrint ('print' -> Promise<boolean>). The Swift runs
// only on the macOS ios-ci runner / a simulator; here the page's JS side is
// driven with stub handlers installed before the page's scripts run, the same
// technique as ios-screenshot-bridge-3355.spec.ts. Touch is not involved.

type Stub = 'ok' | 'false' | 'reject' | 'none' | 'screenshot-only';

function installStub(mode: Stub) {
  return `
    window.__shares = []; window.__prints = []; window.__printNative = 0;
    var __orig = window.print; window.print = function () { window.__printNative++; };
    if (${JSON.stringify(mode)} !== 'none') {
      window.webkit = { messageHandlers: {} };
    }
    if (${JSON.stringify(mode)} === 'screenshot-only') {
      window.webkit.messageHandlers.utScreenshot = { postMessage: function () { return Promise.resolve(''); } };
    } else if (${JSON.stringify(mode)} !== 'none') {
      var answer = function () {
        if (${JSON.stringify(mode)} === 'reject') return Promise.reject(new Error('simulated'));
        return Promise.resolve(${JSON.stringify(mode)} === 'ok');
      };
      window.webkit.messageHandlers.utShare = { postMessage: function (m) { window.__shares.push(m); return answer(); } };
      window.webkit.messageHandlers.utPrint = { postMessage: function (m) { window.__prints.push(m); return answer(); } };
    }
  `;
}

async function openEodRange(page: import('@playwright/test').Page) {
  await page.goto('/reports');
  await page.locator('#report-tab-eod').click();
  const today = new Date().toISOString().slice(0, 10);
  await page.locator('#eod-range-from').fill(today);
  await page.locator('#eod-range-to').fill(today);
}

test.describe('UT.saveFile / EOD range export through the iOS utShare bridge', () => {
  test('a utShare stub receives the server file name and base64, and the page claims no download', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.addInitScript(installStub('ok'));
    let downloads = 0;
    page.on('download', () => downloads++);
    await openEodRange(page);
    await page.locator('#eod-range-run-btn').click();
    await expect.poll(async () => (await page.evaluate(() => (window as any).__shares.length))).toBe(1);
    const share = await page.evaluate(() => (window as any).__shares[0]);
    expect(share.name).toMatch(/\.json$/);
    expect(typeof share.data).toBe('string');
    expect(share.data.length).toBeGreaterThan(0);
    expect(() => Buffer.from(share.data, 'base64')).not.toThrow();
    // The sheet is the feedback: no "downloaded" line, button usable again.
    await expect(page.locator('#eod-range-msg')).toHaveText('');
    await expect(page.locator('#eod-range-run-btn')).toBeEnabled();
    expect(downloads).toBe(0);
    assertClean();
  });

  test('a utShare stub that replies false shows the share-failed notice', async ({ page }) => {
    await page.addInitScript(installStub('false'));
    await openEodRange(page);
    await page.locator('#eod-range-run-btn').click();
    await expect(page.locator('#eod-range-msg')).toContainText("The file couldn't be shared, so nothing was saved.");
    await expect(page.locator('#eod-range-msg')).not.toContainText('downloaded');
    await expect(page.locator('#eod-range-run-btn')).toBeEnabled();
  });

  test('a utShare stub that rejects shows the share-failed notice', async ({ page }) => {
    await page.addInitScript(installStub('reject'));
    await openEodRange(page);
    await page.locator('#eod-range-run-btn').click();
    await expect(page.locator('#eod-range-msg')).toContainText("The file couldn't be shared");
  });

  test('our iOS shell with the sheets off (only utScreenshot): unavailable notice, no download', async ({ page }) => {
    await page.addInitScript(installStub('screenshot-only'));
    let downloads = 0;
    page.on('download', () => downloads++);
    await openEodRange(page);
    await page.locator('#eod-range-run-btn').click();
    await expect(page.locator('#eod-range-msg')).toContainText("Files can't be saved from this app yet. Nothing was exported.");
    await expect(page.locator('#eod-range-msg')).not.toContainText('downloaded');
    await page.waitForTimeout(300);
    expect(downloads).toBe(0);
  });

  test('no webkit handlers (any other shell): a real download and the old notice', async ({ page }) => {
    await page.addInitScript(installStub('none'));
    await openEodRange(page);
    const download = page.waitForEvent('download');
    await page.locator('#eod-range-run-btn').click();
    expect((await download).suggestedFilename()).toMatch(/\.json$/);
    await expect(page.locator('#eod-range-msg')).toContainText('downloaded');
  });
});

test.describe('UT.shareFailed (called by the shell when a link export fails)', () => {
  test('shows the share-failed text in #pos-alert', async ({ page }) => {
    await page.goto('/');
    await page.evaluate(() => (window as any).UT.shareFailed());
    const alert = page.locator('#pos-alert');
    await expect(alert).toBeVisible();
    await expect(alert.locator('.notice-text')).toHaveText(
      "The file couldn't be shared, so nothing was saved. Try again, or pick a shorter date range.");
  });

  test('on a page without #pos-alert it does nothing and does not throw', async ({ page }) => {
    await page.goto('/');
    const threw = await page.evaluate(() => {
      document.getElementById('pos-alert')?.remove();
      try { (window as any).UT.shareFailed(); return false; } catch { return true; }
    });
    expect(threw).toBe(false);
  });
});

test.describe('UT.print through the iOS utPrint bridge', () => {
  test('with a utPrint stub it posts once and never calls window.print', async ({ page }) => {
    await page.addInitScript(installStub('ok'));
    await page.goto('/');
    await page.evaluate(() => (window as any).UT.print());
    await expect.poll(() => page.evaluate(() => (window as any).__prints.length)).toBe(1);
    expect(await page.evaluate(() => (window as any).__prints[0])).toBe('print');
    expect(await page.evaluate(() => (window as any).__printNative)).toBe(0);
    await expect(page.locator('#ut-print-unavailable')).toBeHidden();
  });

  test('a false reply shows #ut-print-unavailable, still not window.print', async ({ page }) => {
    await page.addInitScript(installStub('false'));
    await page.goto('/');
    await page.evaluate(() => (window as any).UT.print());
    await expect(page.locator('#ut-print-unavailable')).toBeVisible();
    expect(await page.evaluate(() => (window as any).__printNative)).toBe(0);
  });

  test('without the bridge window.print is called (existing behaviour)', async ({ page }) => {
    await page.addInitScript(installStub('none'));
    await page.goto('/');
    await page.evaluate(() => (window as any).UT.print());
    expect(await page.evaluate(() => (window as any).__printNative)).toBe(1);
  });
});
