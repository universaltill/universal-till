import { test, expect } from './fixtures';
import * as fs from 'fs';
import * as path from 'path';

// 2026-12-13 (Stripe S710, no Google Play services): scanning the join QR killed the whole app because
// the page touched the WebView's native BarcodeDetector. qr-scan.js skips it when <body> has the
// on-reader class, so every page that loads qr-scan.js must carry that class (setup.html did not).
// No till has channel `reader` in e2e, so this drives the REAL qr-scan.js with a recording stub.

const qrScan = fs.readFileSync(path.join(__dirname, '../../web/public/qr-scan.js'), 'utf8');

const page = (bodyClass: string) => `<!doctype html><html><head><meta charset="utf-8">
<script>
  window.__native = 0;
  window.BarcodeDetector = class {
    constructor() { window.__native++; }
    static async getSupportedFormats() { window.__native++; return ['qr_code']; }
  };
</script></head><body class="${bodyClass}"><script>${qrScan}</script></body></html>`;

test('on the reader the native BarcodeDetector is never constructed or probed', async ({ page: p }) => {
  await p.setContent(page('login-screen on-reader'));
  await p.evaluate(() => (window as any).utGetBarcodeDetector().catch(() => null));
  expect(await p.evaluate(() => (window as any).__native)).toBe(0);
});

test('control: off the reader the native detector is probed', async ({ page: p }) => {
  await p.setContent(page('login-screen'));
  await p.evaluate(() => (window as any).utGetBarcodeDetector().catch(() => null));
  expect(await p.evaluate(() => (window as any).__native)).toBeGreaterThan(0);
});
