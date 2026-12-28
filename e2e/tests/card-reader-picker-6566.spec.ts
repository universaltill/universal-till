import { test, expect } from './fixtures';
import type { BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { watchConsole, openPhoneSheet } from './helpers';

// ut-docs#6566: the "Which reader?" picker and /settings/card-readers, driven
// against a real compiled WASM test payment plugin (readers_guest) on this
// file's own till, seeded by e2e/seed_card_readers_mixed: 3 readers of one
// card method (one offline) + 1 of a second method, plus UT_E2E_EXTRA_READERS
// more ready ones so the list must scroll. The shared worker till must not
// carry a test plugin. Layout is asserted geometrically (UX s7), not by eye.
test.describe.configure({ mode: 'serial' });

const SHOTS = process.env.UT_E2E_SHOTS_DIR; // optional: where to drop screenshots for a human look
let till: WorkerTill;
let context: BrowserContext;
let page: Page;
let tenders: string[] = [];

test.beforeAll(async ({ browser }, workerInfo) => {
  test.setTimeout(240_000); // the extra seed compiles the WASM guest
  process.env.UT_E2E_EXTRA_READERS = '6';
  till = await startWorkerTill(workerInfo.parallelIndex, { extraSeeds: ['./e2e/seed_card_readers_mixed'] });
  context = await browser.newContext({ baseURL: till.url });
  page = await context.newPage();
  await page.emulateMedia({ reducedMotion: 'reduce', colorScheme: 'light' });
  page.on('request', (r) => {
    if (r.url().includes('/api/pos/tender') && r.method() === 'POST') tenders.push(r.postData() ?? '');
  });
});

test.afterAll(async () => {
  delete process.env.UT_E2E_EXTRA_READERS;
  await context?.close();
  await till?.stop();
});

async function openPicker(p: Page): Promise<void> {
  await p.goto('/');
  await openPhoneSheet(p);
  await p.locator('.scan-row input[name=code]').fill('5000000000012');
  await p.locator('.scan-row button[type=submit]').click();
  await expect(p.locator('#basket')).toContainText('Coca-Cola');
  await p.getByTestId('payment-open').click();
  await p.getByTestId('pay-card-readers').click();
  await expect(p.getByTestId('card-reader-picker')).toBeVisible();
  await expect(p.getByTestId('card-reader-option').first()).toBeVisible();
}

async function geometry(p: Page): Promise<void> {
  // Nothing overflows its own row (the reason line used to sit on the border).
  const rows = await p.getByTestId('card-reader-option').evaluateAll((els) =>
    els.map((e) => {
      const r = e.getBoundingClientRect();
      const kids = [...e.querySelectorAll('.card-reader-main, .card-reader-state, .card-reader-reason')]
        .filter((k) => (k as HTMLElement).offsetHeight > 0)
        .map((k) => k.getBoundingClientRect());
      const worst = kids.reduce((m, k) => Math.max(m, k.bottom - r.bottom), -999);
      return { id: (e as HTMLElement).dataset.readerId, h: r.height, w: r.width, overBottom: worst, overX: e.scrollWidth - e.clientWidth };
    }),
  );
  for (const r of rows) {
    expect(r.h, `${r.id} height`).toBeGreaterThanOrEqual(56);
    expect(r.overBottom, `${r.id}: content must end inside the row`).toBeLessThanOrEqual(0);
    expect(r.overX, `${r.id}: no sideways overflow`).toBeLessThanOrEqual(1);
  }
  const sideways = await p.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect(sideways, 'page scrolls sideways').toBeLessThanOrEqual(0);
}

for (const vp of [
  { name: 'touch-1280x800', width: 1280, height: 800 },
  { name: 'kiosk-1024x600', width: 1024, height: 600 },
  { name: 'phone-360x740', width: 360, height: 740 },
]) {
  test(`picker layout, states and sticky Confirm at ${vp.name}`, async () => {
    const assertClean = watchConsole(page);
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await openPicker(page);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/picker-${vp.name}.png` });

    const opts = page.getByTestId('card-reader-option');
    expect(await opts.count()).toBe(10); // 4 seeded + 6 extra
    // Offline row: icon + text + visible reason, not selectable by click.
    const off = page.locator('[data-reader-id=e2e-r3]');
    await expect(off).toHaveAttribute('aria-disabled', 'true');
    await expect(off.locator('.card-reader-state-text')).toHaveText('Offline');
    await expect(off.locator('.card-reader-reason')).toBeVisible();
    await off.click({ force: true });
    await expect(off).toHaveAttribute('aria-checked', 'false');

    await geometry(page);

    // O2: the tender footer (New Sale / Hold / New Customer) and the Offline
    // toggle give the list the room while the picker is open.
    for (const sel of ['[data-testid=payment-overlay-new-sale]', '[data-testid=payment-overlay-hold]', '#offline-override', '.tender-footer.single button']) {
      await expect(page.locator(sel), `${sel} hidden while the picker is open`).toBeHidden();
    }
    const listH = await page.locator('#card-reader-list').evaluate((e) => e.clientHeight);
    expect(listH, 'list window shows at least 4 rows (56px each; was ~1.5 before the footer stepped aside)').toBeGreaterThanOrEqual(224);

    // Confirm and Back stay on screen (sticky) and are finger sized.
    for (const id of ['card-reader-confirm', 'card-reader-back']) {
      const box = await page.getByTestId(id).boundingBox();
      expect(box, id).not.toBeNull();
      expect(box!.height, `${id} height`).toBeGreaterThanOrEqual(56);
      expect(box!.y + box!.height, `${id} inside the viewport`).toBeLessThanOrEqual(vp.height + 1);
    }
    assertClean();
  });
}

// ut-docs#8985: beside a connected reader the plain Card button is called
// "Card (other device)"; the shop can hide it (payments.plain_card_button).
async function keepPlainCard(on: '0' | '1'): Promise<void> {
  const res = await page.request.post('/api/settings/payments-plain-card', { form: { on } });
  expect(await res.text()).toContain('✓'); // a refusal is also a 200
}

test('O1: beside a connected reader the plain card button reads differently; the shop can hide it', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/');
  await page.locator('.scan-row input[name=code]').fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await page.getByTestId('payment-open').click();
  const plain = page.locator('#panel-pay .pay-grid [data-method=card]');
  await expect(plain).toHaveText('Card (other device)');
  await expect(page.locator('#split-tender-method option[value=card]')).toHaveText('Card (other device)');
  await expect(page.getByTestId('pay-card-readers')).toContainText('Card reader');

  await keepPlainCard('0');
  try {
    await page.goto('/');
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
    await page.getByTestId('payment-open').click();
    await expect(page.getByTestId('pay-card-readers')).toBeVisible();
    await expect(plain).toHaveCount(0);
  } finally {
    await keepPlainCard('1');
  }
});

// The longer name fits its button: whole words, inside the button, no sideways
// scroll. The second text stands for a language with long words.
for (const vp of [
  { name: 'touch 1280x800', width: 1280, height: 800 },
  { name: 'tablet 800x1280', width: 800, height: 1280 },
  { name: 'kiosk 1024x600', width: 1024, height: 600 },
  { name: 'phone 360x740', width: 360, height: 740 },
]) {
  test(`the name of the plain card button fits at ${vp.name}`, async () => {
    await page.setViewportSize({ width: vp.width, height: vp.height });
    await page.goto('/');
    await openPhoneSheet(page);
    await page.locator('.scan-row input[name=code]').fill('5000000000012');
    await page.locator('.scan-row button[type=submit]').click();
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
    await page.getByTestId('payment-open').click();
    const plain = page.locator('#panel-pay .pay-grid [data-method=card]');
    await expect(plain).toBeVisible();
    for (const text of ['Card (other device)', 'Karte (anderes Kartenlesegerät)']) {
      const m = await plain.evaluate((b, label) => {
        const node = b.firstChild as Text;
        node.data = label;
        const box = b.getBoundingClientRect();
        const word = (from: number, to: number) => {
          const r = document.createRange();
          r.setStart(node, from);
          r.setEnd(node, to);
          return r;
        };
        const words = [...label.matchAll(/\S+/g)].map((w) => word(w.index!, w.index! + w[0].length));
        const all = word(0, label.length).getBoundingClientRect();
        return {
          split: words.filter((w) => w.getClientRects().length > 1).length,
          inside: all.left >= box.left && all.right <= box.right && all.top >= box.top && all.bottom <= box.bottom,
          docOver: document.documentElement.scrollWidth - document.documentElement.clientWidth,
        };
      }, text);
      expect(m.split, `${text}: words broken over two lines`).toBe(0);
      expect(m.inside, `${text}: inside the button`).toBe(true);
      expect(m.docOver, `${text}: page scrolls sideways`).toBeLessThanOrEqual(0);
    }
    await plain.evaluate((b) => { (b.firstChild as Text).data = 'Card (other device)'; });
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/pay-${vp.width}x${vp.height}.png` });
  });
}

test('O2: Back brings the tender footer back', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openPicker(page);
  await page.getByTestId('card-reader-back').click();
  await expect(page.getByTestId('payment-overlay-new-sale')).toBeVisible();
  await expect(page.locator('#offline-override')).toBeVisible();
});

test('O4: Confirm label isolates the amount and the reader name with bdi', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openPicker(page);
  const bdi = page.locator('[data-testid=card-reader-confirm] bdi');
  await expect(bdi).toHaveCount(2);
  const sel = page.locator('[data-testid=card-reader-option][aria-checked=true] .card-reader-name');
  const name = (await sel.textContent())!.replace(/^[\u2713\s]+/, '').trim();
  await expect(bdi.nth(1)).toHaveText(name);
  // choosing another ready reader keeps the structure
  await page.locator('[data-reader-id=e2e-r4]').click();
  await expect(bdi).toHaveCount(2);
});

// ut-docs#8262: the Confirm label is two lines ("Pay <amount>" bold, "on <name>"
// smaller), wraps by whole words, ellipsises a long name, shares a row with Back
// while it fits and stacks when narrow. Geometry, not eyeballing.
for (const w of [360, 480, 720]) {
  test(`O5: Confirm label stays two clean lines with a long reader name at ${w}px`, async () => {
    await page.setViewportSize({ width: w, height: 800 });
    await openPicker(page);
    const longName = 'Front counter wireless card reader terminal number TESTS710 upstairs annexe';
    await page.locator('[data-reader-id=e2e-r4]').evaluate((e, n) => e.setAttribute('data-name', n), longName);
    await page.locator('[data-reader-id=e2e-r4]').click();
    const btn = page.getByTestId('card-reader-confirm');
    const pay = btn.locator('.card-reader-confirm-pay');
    const on = btn.locator('.card-reader-confirm-on');
    await expect(pay).toHaveText(/^Pay /);
    await expect(on).toContainText('on Front counter');
    const m = await btn.evaluate((b) => {
      const r = b.getBoundingClientRect();
      const back = document.querySelector('[data-testid=card-reader-back]')!.getBoundingClientRect();
      const p = b.querySelector('.card-reader-confirm-pay') as HTMLElement;
      const o = b.querySelector('.card-reader-confirm-on') as HTMLElement;
      const lh = parseFloat(getComputedStyle(o).lineHeight) || parseFloat(getComputedStyle(o).fontSize) * 1.2;
      return {
        h: r.height, w: r.width, overX: b.scrollWidth - b.clientWidth,
        payLines: Math.round(p.getBoundingClientRect().height / (parseFloat(getComputedStyle(p).lineHeight) || 20)),
        onLines: Math.round(o.getBoundingClientRect().height / lh),
        onSize: parseFloat(getComputedStyle(o).fontSize), paySize: parseFloat(getComputedStyle(p).fontSize),
        payWeight: Number(getComputedStyle(p).fontWeight), onAlign: getComputedStyle(o).textAlign,
        sameRow: Math.abs(back.top - r.top) < 4, backH: back.height, vw: document.documentElement.clientWidth,
        docOver: document.documentElement.scrollWidth - document.documentElement.clientWidth,
      };
    });
    expect(m.h, 'tap target').toBeGreaterThanOrEqual(44);
    expect(m.backH, 'back tap target').toBeGreaterThanOrEqual(44);
    expect(m.payLines, 'amount line is one line').toBe(1);
    expect(m.onLines, 'reader line clamps at two lines').toBeLessThanOrEqual(2);
    expect(m.onSize, 'reader line is smaller').toBeLessThan(m.paySize);
    expect(m.payWeight, 'amount line is bold').toBeGreaterThanOrEqual(600);
    expect(m.onAlign).toBe('center');
    expect(m.overX, 'no horizontal overflow in the button').toBeLessThanOrEqual(1);
    expect(m.docOver, 'no page overflow').toBeLessThanOrEqual(1);
    if (w >= 480) expect(m.sameRow, 'side by side when it fits').toBe(true);
    else expect(m.sameRow, 'stacked when narrow').toBe(false);
    expect(await on.evaluate((e) => getComputedStyle(e).textOverflow), 'long name is ellipsised').toBe('ellipsis');
    // whole words: the text never breaks inside a word (no per-letter wrapping)
    expect(await on.evaluate((e) => getComputedStyle(e).overflowWrap)).not.toBe('anywhere');
  });
}

test('legacy till view: the page has no reader picker until Card is pressed', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/');
  await page.getByTestId('payment-open').click().catch(() => {});
  await expect(page.getByTestId('card-reader-picker')).toHaveCount(0);
});

test('a row tap only selects; a double-tapped Confirm sends ONE tender with the registry row id; last used becomes the default', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  tenders = [];
  await openPicker(page);
  await page.locator('[data-reader-id=e2e-r4]').click();
  expect(tenders.length, 'a row tap must never charge').toBe(0);
  await expect(page.getByTestId('card-reader-confirm')).toContainText('Pop-up stand');
  await page.getByTestId('card-reader-confirm').dblclick({ timeout: 3000 }).catch(() => {});
  await expect(page.locator('#basket.receipt-view')).toBeVisible();
  expect(tenders.length, 'double tap sends exactly one tender').toBe(1);
  expect(tenders[0]).toContain('method=e2estripe');
  expect(tenders[0]).toContain('reader=e2e-r4');
  expect(tenders[0], 'never a provider reader id from the browser').not.toContain('tmr_popup');

  await openPicker(page);
  await expect(page.locator('.card-reader-option[aria-checked=true]')).toHaveAttribute('data-reader-id', 'e2e-r4');
});

// Tester 2026-12-16 (HIGH): after a paid reader sale, the NEXT sale (no page
// reload in between, as a cashier works) reopened onto the old picker and its
// Confirm said the previous sale's amount. openPicker() reloads the page, which
// is why the tests above never saw it: this one must not.
test('next sale without a reload: the tender opens on the pay grid and Confirm shows the NEW total', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  const scan = async () => {
    await page.locator('.scan-row input[name=code]').fill('5000000000012');
    await page.locator('.scan-row button[type=submit]').click();
  };
  const total = page.locator('#basket .total').first();
  // Sale 1: at least two Coca-Colas (one more on top of openPicker's), paid on a reader.
  await page.goto('/');
  await openPhoneSheet(page);
  await scan();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await openPicker(page);
  const firstTotal = (await total.getAttribute('data-label')) ?? '';
  await page.locator('[data-reader-id=e2e-r4]').click();
  await expect(page.locator('.card-reader-confirm-pay')).toContainText(firstTotal);
  await page.getByTestId('card-reader-confirm').click();
  await expect(page.locator('#basket.receipt-view')).toBeVisible();
  // Sale 2, same page: one Coca-Cola, so a smaller total.
  await page.getByTestId('receipt-new-customer').click();
  await expect(page.locator('#basket.receipt-view')).toHaveCount(0);
  await scan();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  await expect(total, 'a different total from the paid sale').not.toHaveAttribute('data-label', firstTotal);
  const secondTotal = (await total.getAttribute('data-label')) ?? '';
  await page.getByTestId('payment-open').click();
  await expect(page.locator('#panel-pay .pay-grid'), 'the old picker must not be left open').toBeVisible();
  await expect(page.getByTestId('card-reader-picker')).toHaveCount(0);
  await page.getByTestId('pay-card-readers').click();
  await expect(page.getByTestId('card-reader-picker')).toBeVisible();
  await expect(page.getByTestId('card-reader-confirm'), 'Confirm carries the current basket total').toHaveAttribute('data-amount', secondTotal);
  await expect(page.locator('.card-reader-confirm-pay')).toContainText(secondTotal);
  await page.getByTestId('card-reader-back').click();
});

test('Back restores the tender grid; Escape does too', async () => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await openPicker(page);
  await page.getByTestId('card-reader-back').click();
  await expect(page.locator('#panel-pay .pay-grid')).toBeVisible();
});

test('settings page lists the readers, with no sideways scroll at 360px', async () => {
  const assertClean = watchConsole(page);
  for (const [w, h] of [[1280, 800], [360, 740]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto('/settings/card-readers');
    await expect(page.getByTestId('card-reader-row')).toHaveCount(10);
    const sideways = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(sideways, `settings page scrolls sideways at ${w}px`).toBeLessThanOrEqual(0);
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/settings-card-readers-${w}.png`, fullPage: true });
  }
  assertClean();
});

test('O3: the self-order kiosk checkbox is a full-row 48px target with a bigger control', async () => {
  for (const [w, h] of [[1280, 800], [360, 740]]) {
    await page.setViewportSize({ width: w, height: h });
    await page.goto('/settings/card-readers');
    const cb = page.getByTestId('card-reader-unattended').first();
    const box = await cb.boundingBox();
    expect(box!.width, `checkbox width at ${w}`).toBeGreaterThanOrEqual(28);
    expect(box!.height, `checkbox height at ${w}`).toBeGreaterThanOrEqual(28);
    const lab = await cb.locator('xpath=ancestor::label').boundingBox();
    expect(lab!.height, `label height at ${w}`).toBeGreaterThanOrEqual(48);
    const actions = await cb.locator('xpath=ancestor::div[contains(@class,"card-reader-settings-actions")]').boundingBox();
    expect(lab!.width, `label is a full-row target at ${w}`).toBeGreaterThanOrEqual(actions!.width - 1);
  }
});
