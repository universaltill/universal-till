import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import http from 'http';
import net from 'net';
import path from 'path';
import { execFileSync } from 'child_process';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { markTourDone } from './helpers';

// ut-docs#8587: a card refund whose answer was lost, on a real till with a
// compiled card plugin and a fake provider that pays out and hangs up. The
// manager enters the total of the provider, corrects a wrong one, and the customer is paid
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
const db = (sql: string) => execFileSync('sqlite3', ['-cmd', '.timeout 5000', path.join(till.dataDir!, 'unitill-pos.db'), sql]).toString().trim();

async function shot(name: string, what = card().or(page.locator('#refund-form')).first()) {
  for (const s of SIZES) {
    await page.setViewportSize({ width: s.width, height: s.height });
    const over = await what.evaluate((el) => el.scrollWidth - el.clientWidth);
    expect(over, `${name} fits ${s.name}`).toBeLessThanOrEqual(1);
    if (SHOTS) await what.screenshot({ path: `${SHOTS}/${name}-${s.name}.png` });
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

// approve enters the manager's PIN in the open dialog.
async function approve(picture = '') {
  const pin = page.locator('#elevation-modal');
  await expect(pin.locator('.elevation-summary')).toBeVisible();
  if (picture) await shot(picture, pin);
  await pin.locator('input[name=override_pin]').fill(till.adminPin!);
  const answered = page.waitForResponse((r) => r.url().endsWith('/api/pay/legs/resolve'));
  await pin.locator('button[type=submit]').click();
  const res = await answered;
  await expect(page.locator('#elevation-modal')).toBeHidden();
  return res.status();
}

const major = (minor: number) => (minor / 100).toFixed(2);

// enter types the total of the provider and checks it, without a PIN.
async function enter(total: string) {
  await card().getByTestId('pay-attention-total').first().fill(total);
  const answered = page.waitForResponse((r) => r.url().endsWith('/api/pay/legs/resolve'));
  await card().getByTestId('pay-attention-check').first().click();
  return (await answered).status();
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
  await expect(card().getByTestId('pay-attention-total')).toHaveValue('');
  await expect(card()).toContainText('Add up every refund it shows for it, also those still pending');
  await expect(card()).toContainText(/Ledger Card.*Refunded at the provider \(GBP\)/);
  await expect(card()).not.toContainText('This till has recorded');
  await shot('1-decide');

  // Nothing happens without a total, or with one that answers nothing.
  await card().getByTestId('pay-attention-later').click();
  await expect(card()).toContainText('Nothing was changed. Enter the total when you can see your payment provider.');
  expect(await enter(major(price - 1))).toBe(409);
  await expect(card()).toContainText('does not show if this refund was made');
  await shot('1a-unclear');

  // A wrong total: the plugin asks the provider and sends nothing.
  await enter('0');
  await expect(page.locator('#elevation-modal')).toContainText('So no refund is missing here.');
  expect(await approve('1b-pin')).toBe(200);
  await expect(card()).toContainText('Closed without a return');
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
  await enter(major(price).replace('.', ','));
  await expect(page.locator('#elevation-modal')).toContainText('was made and is missing here');
  expect(await approve('3b-pin')).toBe(200);
  await expect(card()).toContainText('Return recorded. Receipt');
  await card().getByTestId('pay-attention-decided').locator('summary').click();
  await expect(card().getByTestId('pay-attention-decided-row')).toHaveAttribute('data-decision', 'refunded');
  await expect(card().getByTestId('pay-attention-total')).toHaveCount(0);
  await expect(card()).toContainText('so it cannot be taken back');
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
  await expect(page.locator('#refund-msg')).toContainText('Nothing was sent now. Either the card plugin could not send this refund, or an earlier refund of this payment may already have paid the customer. Do not give cash');
  await shot('5-not-known');
  expect(paid()).toBe(before);
});

test('closed with the old button: the refund screen says what blocks it, and another till\'s return is not booked twice', async () => {
  // Same sale as above: its refund is lost, closed as an older version did, and
  // a return of the same amount arrives from another till.
  made.length = 0;
  lose = true;
  expect(await refund(1)).toBe(402);
  const sale = db(`SELECT id FROM sales WHERE receipt_no = '${receipt}'`);
  const leg = `refund:${sale}:e2eledger:`;
  for (const [state, reason] of [['warned', 'till_restarted'], ['resolved', 'manager_resolved']]) {
    db(`INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at)
      SELECT request_id, ask, '${state}', method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, '', '${reason}', strftime('%Y-%m-%dT%H:%M:%f000000Z','now')
      FROM payment_leg_journal WHERE request_id LIKE '${leg}%' ORDER BY seq DESC LIMIT 1`);
  }
  await page.goto(`/refund/${receipt}`);
  await expect(page.getByTestId('refund-open-row')).toHaveCount(1);
  await expect(page.getByTestId('refund-open-row')).toContainText('nobody said if the customer got the money back');
  await shot('6-blocked', page.getByTestId('refund-open-list'));

  // A return of the first sale, copied to this one, stands in for the sync.
  const from = db(`SELECT s.id FROM sales s JOIN payments p ON p.sale_id = s.id WHERE s.sale_type = 'return' AND p.amount = ${price} LIMIT 1`);
  db(`INSERT INTO tills (id, name, last_seen_at) VALUES ('till-2', 'Bar', '2026-01-01T00:00:00Z');
    CREATE TEMP TABLE c AS SELECT * FROM sales WHERE id = '${from}';
    UPDATE c SET id = 'r-2', receipt_no = 'B-000017', till_id = 'till-2', created_at = strftime('%Y-%m-%dT%H:%M:%SZ','now');
    INSERT INTO sales SELECT * FROM c;
    CREATE TEMP TABLE p AS SELECT * FROM payments WHERE sale_id = '${from}';
    UPDATE p SET id = 'p-2', sale_id = 'r-2';
    INSERT INTO payments SELECT * FROM p;
    INSERT INTO sale_links (id, sale_id, original_sale_id, reason) VALUES ('l-2', 'r-2', '${sale}', 'return');`);
  await page.getByTestId('refund-open-link').click();
  await expect(card().getByTestId('pay-attention-other-return')).toContainText(/B-000017 \(Bar, .*\d\d:\d\d.*\)/);
  await expect(card().getByTestId('pay-attention-not-checked')).toBeVisible();
  await shot('7-other-till');
  // The provider shows two, one more than recorded: look at the other till first.
  expect(await enter(major(2 * price))).toBe(409);
  await expect(card()).toContainText('Another till may have made a return of this sale');
  // It shows one: that is the return of the other till.
  await enter(major(price));
  await expect(page.locator('#elevation-modal')).toContainText('So no refund is missing here.');
  expect(await approve('7b-pin')).toBe(200);
  await expect(card()).toContainText('no refund is missing here. The sale can be refunded again.');
  expect(db(`SELECT COUNT(*) FROM sale_links WHERE original_sale_id = '${sale}'`)).toBe('1');
  await page.goto(`/refund/${receipt}`); // the sale is free again
  await expect(page.getByTestId('refund-open-row')).toHaveCount(0);
});

test('a refund made only in part: the row says so and waits for the whole amount', async () => {
  // A split refund cannot be made half with this plugin, so the journal is told.
  await page.request.post('/api/pos/scan', { form: { code: BARCODE, qty: '1' } });
  const sold = await page.request.post('/api/pos/tender', { data: { payments: [{ method: 'e2eledger', amount: price }] } });
  expect(sold.ok(), await sold.text()).toBe(true);
  await page.goto('/journal');
  receipt = (await page.locator('a[href^="/journal/"]').first().getAttribute('href'))!.replace('/journal/', '');
  made.length = 0;
  lose = true;
  expect(await refund(1)).toBe(402);
  const leg = `refund:${db(`SELECT id FROM sales WHERE receipt_no = '${receipt}'`)}:e2eledger:`;
  for (const [state, reason] of [['asked', ''], ['unknown', 'refund_partial']]) {
    db(`INSERT INTO payment_leg_journal (request_id, ask, state, method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, sale_id, reason, at)
      SELECT request_id, ask + 1, '${state}', method_id, amount_minor, currency, tip_minor, reader_ref, transaction_ref, '', '${reason}', strftime('%Y-%m-%dT%H:%M:%f000000Z','now')
      FROM payment_leg_journal WHERE request_id LIKE '${leg}%' ORDER BY seq DESC LIMIT 1`);
  }
  await page.goto('/settings#settings-payments');
  const row = card().getByTestId('pay-attention-row');
  await expect(row).toContainText('Part of this refund was sent to the customer, the rest was not.');
  await expect(row.getByTestId('pay-attention-unrecorded')).toBeVisible();
  await shot('8-part');
  // The shop has another till by now, last seen long ago.
  await card().getByTestId('pay-attention-looked').first().check();
  expect(await enter(major(price - 1))).toBe(409);
  await expect(card()).toContainText('is not the whole amount of this refund');
  await card().getByTestId('pay-attention-looked').first().check();
  await enter(major(price));
  expect(await approve('8b-pin')).toBe(200);
  await expect(card()).toContainText('Return recorded. Receipt');
});

test('a sale paid with two cards: one field for each, and all must be filled', async () => {
  await page.request.post('/api/pos/scan', { form: { code: BARCODE, qty: '2' } });
  const sold = await page.request.post('/api/pos/tender', { data: { payments: [{ method: 'e2eledger', amount: price }, { method: 'e2eledger', amount: price }] } });
  expect(sold.ok(), await sold.text()).toBe(true);
  await page.goto('/journal');
  receipt = (await page.locator('a[href^="/journal/"]').first().getAttribute('href'))!.replace('/journal/', '');
  made.length = 0;
  lose = true;
  await page.goto(`/refund/${receipt}`);
  await page.locator('input[name=qty_0]').fill('1');
  await page.selectOption('select[name=method]', 'e2eledger');
  await page.locator('input[name=refund_leg]').nth(1).check(); // the second card
  const lost = page.waitForResponse((r) => r.url().endsWith('/api/refund') && r.request().method() === 'POST');
  await page.locator('#refund-form button[type=submit]').click();
  expect((await lost).status()).toBe(402);

  await page.goto('/settings#settings-payments');
  const row = () => card().getByTestId('pay-attention-row');
  await expect(row().getByTestId('pay-attention-total')).toHaveCount(2);
  await expect(row()).toContainText('This sale has 2 payments at your payment provider.');
  await shot('9-two-cards');
  const check = async (first: string, second: string) => {
    await row().getByTestId('pay-attention-looked').check(); // the other till is out of contact
    await row().getByTestId('pay-attention-total').nth(0).fill(first);
    await row().getByTestId('pay-attention-total').nth(1).fill(second);
    const answered = page.waitForResponse((r) => r.url().endsWith('/api/pay/legs/resolve'));
    await row().getByTestId('pay-attention-check').click();
    return (await answered).status();
  };
  expect(await check(major(price), '')).toBe(400);
  await expect(card()).toContainText('Enter an amount for every payment');
  expect(await check(major(price), '0')).toBe(409); // on the wrong card
  await check('0', major(price));
  await expect(page.locator('#elevation-modal')).toContainText(`Payment 2: provider £${major(price)}, this till £0.00.`);
  expect(await approve('9b-pin')).toBe(200);
  await expect(card()).toContainText('Return recorded. Receipt');
});
