import { test, expect } from './fixtures';

// ut-docs#8076 (ADR-0277): after a tender's response is lost, the Pay window
// (or the bar above the sale screen when it is closed) says "Checking with the
// till…" (non-modal) and then the till's real answer, instead of a stale red
// "Connection problem" line. "Did not go through" is only said when the till
// answered `none` with a spent request id; every other doubt is `unknown`.
const BARCODE = '5000000000012';

test.describe('tender checking status (ut-docs#8076)', () => {
  test.beforeEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });

  async function scanItem(page) {
    await page.goto('/');
    await page.waitForSelector('.pos-container');
    await page.locator('.scan-row input[name="code"]').fill(BARCODE);
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
      page.locator('.scan-row button[type=submit]').click(),
    ]);
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
  }

  // The server commits, the browser loses the answer.
  function dropTenderResponse(page): Promise<void> {
    return new Promise((resolve) => {
      void page.route('**/api/pos/tender', async (route) => {
        await route.fetch();
        await route.abort('connectionreset');
        resolve();
      });
    });
  }

  // Delay the first lost re-read so "Checking" is observable; optionally
  // answer it as "still committing" (In-Flight header) or fail it.
  async function slowFirstLostRead(page, mode: 'delay' | 'in-flight' | 'fail') {
    let first = true;
    await page.route('**/ui/basket', async (route) => {
      const req = route.request();
      if (!first || req.headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      first = false;
      await new Promise((r) => setTimeout(r, 800));
      if (mode === 'fail') { await route.abort('connectionreset'); return; }
      if (mode === 'delay') { await route.continue(); return; }
      const res = await route.fetch();
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-in-flight': '1' } });
    });
  }

  async function assertNotModal(page) {
    expect(await page.evaluate(() => document.querySelector('#payment-overlay')!.matches(':modal'))).toBe(false);
  }

  test('still committing: checking line, then the recovered receipt', async ({ page }) => {
    await scanItem(page);
    const dropped = dropTenderResponse(page);
    await slowFirstLostRead(page, 'in-flight');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await dropped;
    await page.unroute('**/api/pos/tender');

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await expect(page.getByText('Connection problem')).toBeHidden();
    await assertNotModal(page);

    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('receipt-recovered-notice')).toBeVisible();
    await expect(page.locator('#payment-overlay')).toBeHidden();
    await expect(page.getByTestId('payment-check')).toBeHidden();
    await expect(page.locator('#payment-notice')).toBeHidden();
    await expect(page.getByText('Connection problem')).toBeHidden();
  });

  test('dropped before the server saw it: did not go through, pay again works', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'delay');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await assertNotModal(page);
    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
    await expect(page.locator('#payment-overlay')).toHaveAttribute('open', '');
    await expect(page.locator('#payment-notice')).toBeHidden();
    await expect(page.locator('#basket')).toContainText('Coca-Cola');

    await page.unroute('**/api/pos/tender');
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    await expect(page.getByTestId('receipt-recovered-notice')).toHaveCount(0);
  });

  test('split tab: did not go through keeps the payments listed', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'delay');
    await page.getByTestId('payment-open').click();
    await page.locator('.tender .tab', { hasText: /split/i }).click();
    await page.locator('#split-tender-form select[name="method"]').selectOption({ index: 0 });
    await page.locator('#split-tender-form input[name="amount"]').fill('100.00');
    await page.locator('#split-tender-add').click();
    await page.waitForSelector('.payment-pill');
    await page.locator('#split-tender-submit').click();

    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
    await expect(page.locator('.payment-pill').first()).toBeVisible();
    await expect(page.locator('#split-tender-status')).not.toContainText('Could not reach the till');
  });

  test('a failed re-read keeps saying checking, then the real outcome', async ({ page }) => {
    await scanItem(page);
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await slowFirstLostRead(page, 'fail');
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();

    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.waitForTimeout(1200);
    await expect(page.getByTestId('payment-check')).not.toContainText('was not paid');
    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
  });

  // ---- ADR-0277: the request id, the deadline and the two slots ----------

  // Short check timings for the spec (read at use time by app.js).
  async function fastCheck(page, ms: { recheck?: number; read?: number; giveUp?: number; pending?: number }) {
    await page.addInitScript((m) => { (window as any).__utTenderCheckMs = m; }, ms);
  }

  // Answer every lost re-read with the real body but the given outcome header
  // (undefined = no outcome header, like a login page or an old binary).
  async function answerReads(page, outcome: string | undefined, counter?: { n: number }) {
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      if (counter) counter.n++;
      const res = await route.fetch();
      const headers = { ...res.headers() };
      delete headers['x-ut-tender-outcome'];
      if (outcome) headers['x-ut-tender-outcome'] = outcome;
      if (outcome === 'pending') headers['x-ut-tender-in-flight'] = '1';
      await route.fulfill({ response: res, headers });
    });
  }

  async function payAndLose(page) {
    await page.route('**/api/pos/tender', (r) => r.abort('connectionreset'));
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
  }

  test('the tender and its re-reads carry the same 32-hex request id', async ({ page }) => {
    await scanItem(page);
    const ids: string[] = [];
    page.on('request', (r) => {
      const h = r.headers()['x-ut-tender-request'];
      if (h !== undefined) ids.push(r.url().includes('/api/pos/tender') ? `T:${h}` : `R:${h}`);
    });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
    const t = ids.find((x) => x.startsWith('T:'))!.slice(2);
    expect(t).toMatch(/^[0-9a-f]{32}$/);
    expect(ids.filter((x) => x.startsWith('R:')).every((x) => x.slice(2) === t)).toBe(true);
    expect(ids.some((x) => x.startsWith('R:'))).toBe(true);
  });

  test('the checking line is still there more than 3 s after a basket swap', async ({ page }) => {
    await fastCheck(page, { recheck: 400, giveUp: 60_000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.evaluate(() => (window as any).htmx.trigger('#basket', 'htmx:afterSwap'));
    await page.waitForTimeout(3500);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
  });

  test('no answer by the deadline: unknown, spoken as an alert', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 1000, giveUp: 2500, pending: 2500 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    await expect(slot).toHaveAttribute('role', 'alert');
    await expect(slot).not.toContainText('was not paid');
  });

  // ut-docs#8740: "pending" means a payment still runs, up to minutes on the
  // card machine. It has its own, longer limit; the short one is for a till
  // that does not answer.
  test('pending answers keep the check going past the no-answer limit, then it ends', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 1000, giveUp: 1200, pending: 5000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('Checking with the till');
    await page.waitForTimeout(3000); // well past giveUp
    await expect(slot).toContainText('Checking with the till');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
  });

  test('a till that goes silent after "pending" is unknown after the no-answer limit', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 500, giveUp: 1500, pending: 60_000 });
    await scanItem(page);
    let n = 0;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      if (++n > 3) { await route.abort('connectionreset'); return; }
      const res = await route.fetch();
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-outcome': 'pending', 'x-ut-tender-in-flight': '1' } });
    });
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('Checking with the till');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    expect(n).toBeGreaterThan(3);
  });

  test('the status bar stays usable while checking', async ({ page }) => {
    await fastCheck(page, { recheck: 400, giveUp: 60_000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    await expect(page.getByTestId('tender-check-bar')).toContainText('Checking with the till');
    await page.getByTestId('status-indicator').click({ trial: true }); // not covered by the line
  });

  test('a split submit while checking sends no second tender', async ({ page }) => {
    await fastCheck(page, { recheck: 400, giveUp: 60_000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    let posts = 0;
    page.on('request', (r) => { if (r.url().includes('/api/pos/tender') && r.method() === 'POST') posts++; });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    expect(posts).toBe(1);
    await page.locator('.tender .tab', { hasText: /split/i }).click();
    await page.locator('#split-tender-form select[name="method"]').selectOption({ index: 0 });
    await page.locator('#split-tender-form input[name="amount"]').fill('100.00');
    await page.locator('#split-tender-add').click();
    await page.waitForSelector('.payment-pill');
    await page.locator('#split-tender-submit').click();
    await expect(page.locator('#split-tender-status')).toContainText('Checking with the till');
    await page.waitForTimeout(500);
    expect(posts).toBe(1);
  });

  test('a saved sale with an empty basket and a "none" answer is unknown, never "did not go through"', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 20_000 });
    await scanItem(page);
    const dropped = dropTenderResponse(page);
    // The till saved the sale, so its basket is empty; claim "none" anyway.
    await page.route('**/ui/basket', async (route) => {
      const h = { ...route.request().headers() };
      if (h['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      delete h['x-ut-tender-lost']; // plain read: the live (empty) basket
      const res = await route.fetch({ headers: h });
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-outcome': 'none' } });
    });
    await page.getByTestId('payment-open').click();
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await dropped;
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    await expect(slot).not.toContainText('was not paid');
  });

  test('a login page or any answer without the outcome header keeps checking, then unknown', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 1000, giveUp: 2500 });
    await scanItem(page);
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      await route.fulfill({ status: 200, contentType: 'text/html', body: '<html><body>Sign in</body></html>' });
    });
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('Checking with the till');
    await expect(slot).not.toContainText('was not paid');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    await expect(slot).not.toContainText('was not paid');
    // The 200 page was not swapped in over the basket (round 2, Tester note).
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
    await expect(page.locator('body')).not.toContainText('Sign in');
  });

  test('a hung re-read is abandoned after the read timeout and asked again', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 700, giveUp: 60_000 });
    await scanItem(page);
    let reads = 0;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      reads++;
      if (reads === 1) return; // never answered
      await route.continue();
    });
    await payAndLose(page);
    await expect.poll(() => reads, { timeout: 10_000 }).toBeGreaterThanOrEqual(2);
    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
  });

  test('closing Pay moves the check to the bar; reopening Pay clears a not-through verdict', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 60_000 });
    await scanItem(page);
    let hold = true;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      const res = await route.fetch();
      const headers = { ...res.headers() };
      if (hold) { headers['x-ut-tender-outcome'] = 'pending'; headers['x-ut-tender-in-flight'] = '1'; }
      await route.fulfill({ response: res, headers });
    });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    const bar = page.getByTestId('tender-check-bar');
    await expect(bar).toContainText('Checking with the till');
    await expect(page.getByTestId('payment-check')).toBeHidden();
    hold = false;
    await expect(bar).toContainText('This sale was not paid', { timeout: 10_000 });
    await page.getByTestId('payment-open').click();
    await expect(page.getByTestId('payment-check')).toBeHidden();
    await expect(bar).toBeHidden();
  });

  test('a re-read whose swap the generation guard dropped does not report recovered', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 60_000 });
    await scanItem(page);
    let first = true;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      if (first) {
        first = false;
        // A basket mutation starts meanwhile: the guard will drop this swap.
        await page.evaluate(() => document.dispatchEvent(new CustomEvent('htmx:beforeRequest', {
          detail: { target: document.getElementById('basket'), requestConfig: { headers: {} }, elt: document.body },
        })));
        await route.fulfill({
          status: 200, contentType: 'text/html',
          headers: { 'x-ut-tender-outcome': 'recovered' },
          body: '<div class="basket receipt-view" id="basket"><p class="receipt-recovered-notice" data-testid="receipt-recovered-notice">x</p></div>',
        });
        return;
      }
      const res = await route.fetch();
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-outcome': 'pending', 'x-ut-tender-in-flight': '1' } });
    });
    await payAndLose(page);
    await page.waitForTimeout(2000);
    await expect(page.getByTestId('receipt-recovered-notice')).toHaveCount(0);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
  });

  // ---- Tester additions (mutation survivors) ------------------------------

  // Records every verdict the page ever reports, so "never said X" is exact.
  async function recordVerdicts(page) {
    await page.addInitScript(() => {
      (window as any).__verdicts = [];
      document.addEventListener('DOMContentLoaded', () => document.body.addEventListener('ut:tender-check',
        (e: any) => (window as any).__verdicts.push(e.detail.state)));
    });
  }
  const verdicts = (page) => page.evaluate(() => (window as any).__verdicts as string[]);

  test('an old till: the real basket with NO outcome header is never "did not go through"', async ({ page }) => {
    await recordVerdicts(page);
    await fastCheck(page, { recheck: 200, read: 1000, giveUp: 2500 });
    await scanItem(page);
    const reads = { n: 0 };
    await answerReads(page, undefined, reads); // the basket still holds its line; only the header is missing
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    expect(reads.n).toBeGreaterThanOrEqual(3); // it kept asking until the deadline
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
    expect(await verdicts(page)).not.toContain('not-through');
  });

  test('"none" with a different number of basket lines is unknown', async ({ page }) => {
    await recordVerdicts(page);
    await fastCheck(page, { recheck: 300, giveUp: 20_000 });
    await scanItem(page);
    let added = false;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      if (!added) { added = true; await page.request.post('/api/pos/scan', { form: { code: '5000000000029' } }); }
      const res = await route.fetch();
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-outcome': 'none' } });
    });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    expect(await page.locator('#basket').getAttribute('data-lines-count')).toBe('2');
    expect(await verdicts(page)).not.toContain('not-through');
  });

  test('"recovered" without the receipt on screen is unknown, never a completed sale', async ({ page }) => {
    await recordVerdicts(page);
    await fastCheck(page, { recheck: 300, giveUp: 20_000 });
    await scanItem(page);
    await page.route('**/ui/basket', async (route) => {
      const h = { ...route.request().headers() };
      if (h['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      delete h['x-ut-tender-lost']; // the live basket, no receipt
      const res = await route.fetch({ headers: h });
      await route.fulfill({ response: res, headers: { ...res.headers(), 'x-ut-tender-outcome': 'recovered' } });
    });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    expect(await verdicts(page)).not.toContain('recovered');
  });

  test('a second tap on a pay button while checking sends no second tender, and pay works after the verdict', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 60_000 });
    await scanItem(page);
    let hold = true;
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      const res = await route.fetch();
      const headers = { ...res.headers() };
      if (hold) { headers['x-ut-tender-outcome'] = 'pending'; headers['x-ut-tender-in-flight'] = '1'; }
      await route.fulfill({ response: res, headers });
    });
    let posts = 0;
    page.on('request', (r) => { if (r.url().includes('/api/pos/tender') && r.method() === 'POST') posts++; });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await page.waitForTimeout(600);
    expect(posts).toBe(1);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    hold = false; // the till now answers for real: the id was never seen
    await expect(page.getByTestId('payment-check')).toContainText('This sale was not paid', { timeout: 10_000 });
    await page.unroute('**/api/pos/tender');
    await page.locator('#payment-overlay').getByTestId('pay-default').click();
    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    expect(posts).toBe(2);
    // The new tender ended the old verdict: it must not reappear over the receipt.
    await expect(page.locator('#payment-overlay')).toBeHidden();
    await expect(page.getByTestId('tender-check-bar')).toBeHidden();
    expect(await page.evaluate(() => document.body.dataset.utTenderCheck || '')).toBe('');
  });

  test('a timed-out re-read shows no network banner while checking', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 600, giveUp: 60_000 });
    await scanItem(page);
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      // never answered: every re-read runs into the read timeout
    });
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('Checking with the till');
    await page.waitForTimeout(2500); // three timeouts
    await expect(slot).toContainText('Checking with the till');
    await expect(page.locator('#pos-alert')).toBeHidden();
    await expect(page.locator('#payment-notice')).toBeHidden();
    await expect(page.getByTestId('tender-check-bar')).toBeHidden(); // one live region
    expect(await page.getByTestId('tender-check-bar').locator('.notice-text').textContent()).toBe('');
  });

  // RED on b4b14d944 (Tester): the button carries `hidden` but `.notice-dismiss
  // { display: flex }` wins, so a dead ✕ shows next to "Checking with the till…".
  test('the dismiss button is not shown while checking (brief §4)', async ({ page }) => {
    await fastCheck(page, { recheck: 400, giveUp: 60_000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    const slot = page.getByTestId('payment-check');
    await expect(slot).toContainText('Checking with the till');
    await expect(slot.locator('.notice-dismiss')).toBeHidden();
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    await expect(page.getByTestId('tender-check-bar')).toContainText('Checking with the till');
    await expect(page.getByTestId('tender-check-bar').locator('.notice-dismiss')).toBeHidden();
  });

  // ---- Round 2 (review M1-M3, UX S1-S5, Tester notes) ---------------------

  test('an unknown verdict stays when Pay is reopened, inside the window, until dismissed', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 800, giveUp: 1500, pending: 1500 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    const inWin = page.getByTestId('payment-check');
    await expect(inWin).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    // ink text, not red (4.5:1)
    await expect(inWin).toHaveCSS('color', 'rgb(15, 23, 42)');
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    const bar = page.getByTestId('tender-check-bar');
    await expect(bar).toContainText('cannot tell if this sale was paid');
    await page.getByTestId('payment-open').click();
    await expect(inWin).toContainText('cannot tell if this sale was paid');
    await expect(bar).toBeHidden();
    await inWin.locator('.notice-dismiss').click();
    await expect(inWin).toBeHidden();
    expect(await page.evaluate(() => document.body.dataset.utTenderCheck || '')).toBe('');
  });

  // R2-L1: an unknown verdict belongs to the sale it was about. New customer
  // (/api/pos/reset) ends it; it must not show in the next sale's Pay window.
  test('an unknown verdict ends at New customer, not in the next sale\'s Pay window', async ({ page }) => {
    await fastCheck(page, { recheck: 200, read: 800, giveUp: 1500, pending: 1500 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    const inWin = page.getByTestId('payment-check');
    await expect(inWin).toContainText('cannot tell if this sale was paid', { timeout: 10_000 });
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    await expect(page.getByTestId('tender-check-bar')).toContainText('cannot tell if this sale was paid');
    // New customer, the same request the button makes
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/reset')),
      page.evaluate(() => (window as any).htmx.ajax('POST', '/api/pos/reset', { target: '#basket', swap: 'outerHTML' })),
    ]);
    await expect(page.getByTestId('tender-check-bar')).toBeHidden();
    expect(await page.evaluate(() => document.body.dataset.utTenderCheck || '')).toBe('');
    await scanItem(page);
    await page.getByTestId('payment-open').click();
    await expect(inWin).toBeHidden();
  });

  test('a scan refused during the check keeps its reason on screen across re-reads, and Pay looks held', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 60_000 });
    await scanItem(page);
    await answerReads(page, 'pending');
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await expect(page.locator('#payment-overlay').getByTestId('pay-default')).toHaveCSS('opacity', '0.55');
    await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
    await page.locator('.scan-row input[name="code"]').fill('5000000000029');
    await page.locator('.scan-row button[type=submit]').click();
    const why = page.locator('#tender-busy-notice');
    await expect(why).toBeVisible();
    await page.waitForTimeout(2500); // several re-reads swap #basket meanwhile
    await expect(why).toBeVisible();
  });

  test('a read result for another request id is ignored', async ({ page }) => {
    await recordVerdicts(page);
    await fastCheck(page, { recheck: 300, read: 20_000, giveUp: 60_000 });
    await scanItem(page);
    await page.route('**/ui/basket', async (route) => {
      if (route.request().headers()['x-ut-tender-lost'] === undefined) { await route.continue(); return; }
      // never answered: the gate stays in its first read
    });
    await payAndLose(page);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    await page.evaluate(() => {
      document.body.dispatchEvent(new CustomEvent('htmx:afterRequest', { detail: {
        requestConfig: { headers: { 'X-UT-Resync': '1', 'X-UT-Tender-Request': 'f'.repeat(32) } },
        xhr: { status: 200, getResponseHeader: () => 'none' }, error: false,
      } }));
    });
    await page.waitForTimeout(500);
    await expect(page.getByTestId('payment-check')).toContainText('Checking with the till');
    expect(await verdicts(page)).not.toContain('not-through');
  });

  test('split: a recovered sale clears the listed payments', async ({ page }) => {
    await fastCheck(page, { recheck: 300, giveUp: 60_000 });
    await scanItem(page);
    const dropped = dropTenderResponse(page);
    await page.getByTestId('payment-open').click();
    await page.locator('.tender .tab', { hasText: /split/i }).click();
    await page.locator('#split-tender-form select[name="method"]').selectOption({ index: 0 });
    await page.locator('#split-tender-form input[name="amount"]').fill('100.00');
    await page.locator('#split-tender-add').click();
    await page.waitForSelector('.payment-pill');
    await page.locator('#split-tender-submit').click();
    await dropped;
    await page.unroute('**/api/pos/tender');
    await expect(page.locator('#basket.receipt-view')).toBeVisible({ timeout: 20_000 });
    await expect(page.locator('.payment-pill')).toHaveCount(0);
  });
});
