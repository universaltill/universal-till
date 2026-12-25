import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import http from 'http';
import net from 'net';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { markTourDone } from './helpers';

// ut-docs#8587: a card refund whose answer was lost, on a real till with a
// compiled card plugin and a fake provider that pays out and hangs up. The
// manager says what happened, corrects a wrong answer, and the customer is paid
// once. UT_8587_SHOT_DIR=<dir> keeps the pictures.
test.describe.configure({ mode: 'serial' });

const SHOTS = process.env.UT_8587_SHOT_DIR;
const BARCODE = '5000000000012';
const SIZES = [{ name: 'till', width: 1024, height: 600 }, { name: 'phone', width: 360, height: 740 }];
let till: WorkerTill;
let provider: http.Server;
const made: { id: string; amount: number }[] = [];
let lose = false;
let ctx: BrowserContext;
let page: Page;
let receipt = '';
let price = 0;
const paid = () => made.reduce((n, r) => n + r.amount, 0);

test.beforeAll(async ({ browser }, workerInfo) => {
  test.setTimeout(240_000); // the extra seed compiles the WASM guest
  provider = http.createServer((req, res) => {
    if (req.method !== 'POST') { res.end(JSON.stringify(made)); return; }
    let body = '';
    req.on('data', (b) => { body += b; });
    req.on('end', () => {
      made.push(JSON.parse(body));
      if (lose) { lose = false; req.socket.destroy(); return; }
      res.end('{}');
    });
  });
  await new Promise<void>((ok) => provider.listen(0, '127.0.0.1', ok));
  process.env.UT_E2E_REFUND_PROVIDER = `http://127.0.0.1:${(provider.address() as net.AddressInfo).port}`;
  till = await startWorkerTill(workerInfo.parallelIndex, { auth: true, extraSeeds: ['./e2e/seed_refund_ledger'] });
  ctx = await browser.newContext({ baseURL: till.url });
  page = await ctx.newPage();
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await page.goto('/login');
  for (const d of till.adminPin!.split('')) {
    await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
  }
  await page.locator('button[type=submit].pin-key').click();
  await page.waitForURL((u) => !u.pathname.includes('/login'));
  await markTourDone(page);
});

test.afterAll(async () => {
  delete process.env.UT_E2E_REFUND_PROVIDER;
  await ctx?.close();
  await till?.stop();
  provider?.close();
});

const card = () => page.getByTestId('pay-attention');

async function shot(name: string) {
  for (const s of SIZES) {
    await page.setViewportSize({ width: s.width, height: s.height });
    const over = await card().or(page.locator('#refund-msg')).first().evaluate((el) => el.scrollWidth - el.clientWidth);
    expect(over, `${name} fits ${s.name}`).toBeLessThanOrEqual(1);
    if (SHOTS) await card().or(page.locator('#refund-form')).first().screenshot({ path: `${SHOTS}/${name}-${s.name}.png` });
  }
  await page.setViewportSize({ width: 1024, height: 600 });
}

async function refund(qty: number, method = 'e2eledger') {
  await page.goto(`/refund/${receipt}`);
  await page.locator('input[name=qty_0]').fill(String(qty));
  await page.selectOption('select[name=method]', method);
  const answered = page.waitForResponse((r) => r.url().endsWith('/api/refund') && r.request().method() === 'POST');
  await page.locator('#refund-form button[type=submit]').click();
  return (await answered).status();
}

// answer presses a button of the row and approves with the manager's PIN.
async function answer(testid: string) {
  await card().getByTestId(testid).first().click();
  const pin = page.locator('#elevation-modal');
  await expect(pin.locator('.elevation-summary')).toBeVisible();
  await pin.locator('input[name=override_pin]').fill(till.adminPin!);
  const answered = page.waitForResponse((r) => r.url().endsWith('/api/pay/legs/resolve'));
  await pin.locator('button[type=submit]').click();
  const res = await answered;
  await expect(page.locator('#elevation-modal')).toBeHidden();
  return res.status();
}

test('a lost refund: the manager decides, corrects a wrong answer, and the customer is paid once', async () => {
  test.setTimeout(120_000);
  for (let i = 0; i < 3; i++) {
    expect((await page.request.post('/api/pos/scan', { form: { code: BARCODE, qty: '1' } })).ok()).toBe(true);
  }
  await page.goto('/');
  const total = Number(await page.locator('.totals .total[data-minor]').first().getAttribute('data-minor'));
  price = total / 3;
  expect(price, 'price of one').toBeGreaterThan(0);
  const sale = await page.request.post('/api/pos/tender', { data: { payments: [{ method: 'e2eledger', amount: total }] } });
  expect(sale.ok(), await sale.text()).toBe(true);
  await page.goto('/journal');
  receipt = (await page.locator('a[href^="/journal/"]').first().getAttribute('href'))!.replace('/journal/', '');

  lose = true;
  expect(await refund(1)).toBe(402);
  expect(paid()).toBe(price);

  await page.goto('/settings#settings-payments');
  await expect(card().getByTestId('pay-attention-row')).toHaveCount(1);
  await expect(card().getByRole('button', { name: 'Mark as handled' })).toHaveCount(0);
  await expect(card()).toContainText('Cash is not checked: if this answer is wrong, the customer is paid twice.');
  await shot('1-decide');

  // Wrong answer: the plugin asks the provider and sends nothing.
  expect(await answer('pay-attention-not-refunded')).toBe(200);
  await expect(card()).toContainText('Closed as not refunded');
  for (const qty of [1, 2]) expect(await refund(qty)).toBe(402);
  await expect(page.locator('#refund-msg')).toContainText('This refund was not sent.');
  await expect(page.locator('#refund-msg')).not.toContainText('another payment method');
  expect(paid()).toBe(price);
  await shot('2-not-sent');

  // The correction books the return once.
  await page.goto('/settings#settings-payments');
  await card().getByTestId('pay-attention-decided').locator('summary').click();
  await expect(card().getByTestId('pay-attention-decided-row')).toHaveAttribute('data-decision', 'not_refunded');
  await shot('3-change');
  expect(await answer('pay-attention-refunded')).toBe(200);
  await expect(card()).toContainText('Return recorded. Receipt');
  await card().getByTestId('pay-attention-decided').locator('summary').click();
  await expect(card().getByTestId('pay-attention-decided-row')).toHaveAttribute('data-decision', 'refunded');
  await expect(card().getByTestId('pay-attention-refunded')).toHaveCount(0);
  await expect(card()).toContainText('it cannot be changed to Not refunded');
  await shot('4-recorded');
  expect(paid()).toBe(price);

  // What is left can be refunded, once.
  expect(await refund(2)).toBe(200);
  await page.waitForURL(/\/journal\//);
  expect(paid()).toBe(3 * price);
});

test('a refund the till never knew about: nothing is sent, and no word of cash or trying again', async () => {
  await page.request.post('/api/pos/scan', { form: { code: BARCODE, qty: '1' } });
  const sale = await page.request.post('/api/pos/tender', { data: { payments: [{ method: 'e2eledger', amount: price }] } });
  expect(sale.ok(), await sale.text()).toBe(true);
  await page.goto('/journal');
  receipt = (await page.locator('a[href^="/journal/"]').first().getAttribute('href'))!.replace('/journal/', '');
  const before = paid(); // the ledger still holds the first sale's refunds: more than this till booked here
  expect(await refund(1)).toBe(402);
  await expect(page.locator('#refund-msg')).toContainText('Nothing was sent now. An earlier refund of this payment may already have paid the customer. Do not give cash');
  await shot('5-not-known');
  expect(paid()).toBe(before);
});
