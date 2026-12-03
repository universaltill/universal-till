import { test, expect } from './fixtures';
import * as fs from 'fs';
import * as path from 'path';

// ut-docs#7093 (review finding R1): on the on-reader app the shell pings
// window.utReaderResume() from onStart, i.e. when the provider's reader
// screen hands the display back. That is normally BEFORE the tender request
// has answered (confirm and the broker check still run). reader.js used to
// re-read #basket right then: the swap replaced the very node the in-flight
// tender targets, so the verdict was thrown away (htmx:swapError) and the
// cashier saw the old basket after an approved card payment, with the
// "Customer paying" panel and its Cancel already gone.
//
// No till has channel `reader` in e2e (the channel comes from the Android
// shell), so this drives the REAL htmx and the REAL reader.js against a
// stubbed server: the page markup is the minimum the two scripts touch, with
// the same hx-* attributes card_reader_picker.html renders.

const pub = path.join(__dirname, '../../web/public');
const htmx = fs.readFileSync(path.join(pub, 'vendor/htmx.min.js'), 'utf8');
const readerJS = fs.readFileSync(path.join(pub, 'reader.js'), 'utf8');

const html = `<!doctype html><html><head><meta charset="utf-8">
<script>${htmx}</script><script>${readerJS}</script></head>
<body class="on-reader">
<div id="basket">basket-before</div>
<div id="reader-paying" hidden>
  <p class="reader-paying-amount"></p><p class="reader-paying-slow" hidden></p>
  <button type="button" id="reader-paying-cancel">Cancel</button>
</div>
<form id="card-reader-form" hx-post="/api/pos/tender" hx-target="#basket" hx-swap="outerHTML" hx-sync="#basket:replace">
  <button type="submit" id="card-reader-confirm" data-amount="1.20">Pay</button>
</form>
</body></html>`;

type Tender = 'approved' | 'network-error';

async function open(page: import('@playwright/test').Page, tender: Tender, tenderDelayMs: number) {
  const calls = { basket: 0 };
  await page.route('**/*', async (route) => {
    const p = new URL(route.request().url()).pathname;
    if (p === '/') return route.fulfill({ contentType: 'text/html', body: html });
    if (p === '/api/pos/tender') {
      await new Promise((r) => setTimeout(r, tenderDelayMs));
      if (tender === 'network-error') return route.abort('failed');
      return route.fulfill({ contentType: 'text/html', body: '<div id="basket">receipt-approved</div>' });
    }
    if (p === '/ui/basket') {
      calls.basket++;
      return route.fulfill({ contentType: 'text/html', body: '<div id="basket">basket-from-server</div>' });
    }
    return route.fulfill({ status: 404, body: '' });
  });
  await page.goto('http://reader.invalid/');
  return calls;
}

test('a resume while the tender is in flight keeps the paying panel and the verdict lands', async ({ page }) => {
  const errors: string[] = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  const calls = await open(page, 'approved', 1200);

  await page.locator('#card-reader-confirm').click();
  await expect(page.locator('#reader-paying')).toBeVisible();

  // The reader's screen hands the display back: the shell's onStart ping,
  // while the tender request is still waiting for its answer.
  await page.evaluate(() => (window as any).utReaderResume());
  await page.waitForTimeout(300);
  await expect(page.locator('#reader-paying')).toBeVisible(); // Cancel still reachable
  expect(await page.evaluate(() => (window as any).__readerPaying)).toBe(true); // idle lock still suspended
  await expect(page.locator('#basket')).toHaveText('basket-before'); // the tender's target was not replaced

  // The tender answers: the verdict must be on screen.
  await expect(page.locator('#basket')).toHaveText('receipt-approved');
  await expect(page.locator('#reader-paying')).toBeHidden();
  expect(calls.basket).toBe(0);
  expect(errors).toEqual([]);
});

test('a tender request that dies with no answer re-reads the basket from the server', async ({ page }) => {
  const calls = await open(page, 'network-error', 200);

  await page.locator('#card-reader-confirm').click();
  await expect(page.locator('#reader-paying')).toBeVisible();

  // No answer at all (the WebView dropped the request): the page cannot know
  // the outcome, so it shows what the server holds (the pending/attention
  // state lives there), never a guess.
  await expect(page.locator('#basket')).toHaveText('basket-from-server');
  await expect(page.locator('#reader-paying')).toBeHidden();
  expect(calls.basket).toBe(1);
});
