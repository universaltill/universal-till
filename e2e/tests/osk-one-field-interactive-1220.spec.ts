import { test, expect, type Page, type Locator } from './fixtures';
import { setOskMode, gotoSettled, TILL_GET_ROUTES } from './helpers';
import { HANDOFF_FIELDS, KEYBOARD_FIELD, installSpy, spyState, oskReady, probeField, probeVisibleIn } from './osk-probe';

// Owner 2026-12-20, "one thing, one code, one field everywhere". The sibling
// sweep (osk-one-field-every-page-1220.spec.ts) loads every GET route and looks
// at the fields that are there at load. This spec closes what it cannot see:
//  1. the routes it skipped (no field at load / numeric pad): the field behind
//     an action is driven and typed in;
//  2. fields that only exist after an interaction (dialogs, sheets, overlays,
//     Settings sections, record dialogs);
//  3. fields inserted after load (htmx swap, plain DOM insertion);
//  4. mode off / auto: nothing is canonicalised;
//  5. the editing itself (caret, selection, backspace, signed/decimal, maxlength);
//  6. RTL and German.
// Every "type a key" step goes through probeField (osk-probe.ts): real tap, a
// spy on script writes to the focused field's value, and the field's type read
// at the moment of the input event.

test.describe.configure({ timeout: 120_000 });

async function oskOn(page: Page, path = '/') {
  await page.goto(path);
  await oskReady(page);
}

// ---------------------------------------------------------------- 1 + 2 + 3 + 5 + 6 (mode on)
test.describe('OSK on: fields behind an action, dynamic fields, editing, locales', () => {
  test.beforeAll(async ({ browser }) => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    await setOskMode(page, 'on');
    await ctx.close();
  });
  test.afterAll(async ({ browser }) => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    await setOskMode(page, 'auto');
    await ctx.close();
  });
  test.afterEach(async ({ page }) => {
    await page.request.post('/api/pos/reset');
  });

  // ---- 1. the 12 routes the sweep skipped
  // Why each was skipped (probed 2026-12-20): every one of them has only the
  // hidden report-an-issue textarea at load, except
  //   /import (file input only), /users/permissions (checkboxes only),
  //   /settings/menu (hidden inputs only)  -> no keyboard field exists, nothing to type;
  //   /menu     (pfand amount lives in a closed dialog, behind a tile);
  //   /shifts   (the opening-cash field opens the NUMERIC pad, which has no "a" key,
  //              so the sweep's key "a" click found nothing and skipped).
  const SKIPPED_WITH_ISSUE_PANEL = ['/backoffice', '/fiscal-device', '/my-reports', '/open-orders', '/orders', '/plugins/store', '/reports', '/shifts', '/menu', '/import', '/settings/menu', '/users/permissions'];
  for (const route of SKIPPED_WITH_ISSUE_PANEL) {
    test(`skipped route ${route}: the report-an-issue note and contact email take the one form`, async ({ page }) => {
      await oskOn(page, route);
      await page.getByTestId('bugreport-toggle').click();
      const panel = page.getByTestId('bugreport-panel');
      await expect(panel).toBeVisible();
      // The contact email field is htmx-swapped in on first open (real htmx swap-in of a type=email field).
      const email = page.locator('#ir-contact-email');
      if (await email.count()) {
        await expect(email).toHaveAttribute('data-osk-type', 'email');
        await expect(email).toHaveJSProperty('type', 'text');
        await expect(email).toHaveAttribute('inputmode', 'none');
      }
      const done = await probeVisibleIn(page, panel);
      expect(done, 'the panel has keyboard fields').toContain('ir-note');
    });
  }

  test('skipped /shifts: opening cash (numeric pad) is driven; shift open: close counts, denominations, skim, note', async ({ page }) => {
    await oskOn(page, '/shifts');
    // closed state first
    const closeForm = page.locator('#close-shift-form');
    if (await closeForm.count()) {
      await page.evaluate(async () => {
        const id = (document.querySelector('#close-shift-form input[name="shift_id"]') as HTMLInputElement).value;
        await fetch('/api/shifts/close', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: new URLSearchParams({ shift_id: id, closing_cash: '0' }) });
      });
      await page.goto('/shifts');
      await oskReady(page);
    }
    await probeField(page, page.locator('#opening-cash'));
    // open the shift through the real form, then the close / adjustment / count fields exist
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/shifts/open')),
      page.locator('#open-shift-form button[type=submit]').click(),
    ]);
    try {
      await gotoSettled(page, '/shifts'); // the open form refreshes its region: WebKit still navigates
      await oskReady(page);
      await expect(page.locator('#close-shift-form')).toBeVisible();
      // details/summary blocks hold the denomination counts and the adjustment form
      await page.evaluate(() => document.querySelectorAll('details').forEach((d) => ((d as HTMLDetailsElement).open = true)));
      const ids = await probeVisibleIn(page, page.locator('body'));
      console.log('SHIFT-OPEN fields probed: ' + ids.join(','));
      expect(ids.length, 'shift-open page has keyboard fields').toBeGreaterThan(2);
    } finally {
      await page.evaluate(async () => {
        const el = document.querySelector('#close-shift-form input[name="shift_id"]') as HTMLInputElement | null;
        if (el) await fetch('/api/shifts/close', { method: 'POST', headers: { 'Content-Type': 'application/x-www-form-urlencoded' }, body: new URLSearchParams({ shift_id: el.value, closing_cash: '0' }) });
      });
    }
  });

  test('skipped /menu: the deposit (pfand) dialog amount', async ({ page }) => {
    await oskOn(page, '/menu');
    const open = page.getByTestId('menu-pfand-open');
    if (await open.count()) await open.click();
    else await page.evaluate(() => (document.getElementById('pfand-modal') as HTMLDialogElement).show()); // tile only shows when the shop has deposits
    await probeField(page, page.locator('#pfand-amount'));
  });

  // ---- 2. sale page overlays
  async function scanCoke(page: Page) {
    await oskOn(page, '/');
    await page.waitForSelector('.pos-container');
    await page.getByRole('textbox').first().fill('5000000000012');
    await page.locator('.scan-row button[type=submit]').click();
    await expect(page.locator('#basket')).toContainText('Coca-Cola');
  }

  test('sale: basket line quantity (text) and line discount (text) after a scan', async ({ page }) => {
    await scanCoke(page);
    const disc = page.locator('#basket input.disc-input');
    // ut-docs#9013: a text box, or typed Arabic digits would read as empty.
    await expect(disc).toHaveAttribute('type', 'text');
    await probeField(page, page.locator('#basket input.qty-input').first(), 'line-qty');
    await probeField(page, disc.first(), 'line-discount');
    await probeField(page, page.locator('form.scan-row input[name="qty"]'), 'scan-qty');
    await probeField(page, page.locator('form.scan-row input[name="code"]'), 'scan-code');
  });

  test('sale: payment overlay, every tab, every field (amount, tip, voucher, change, reference, custom tip)', async ({ page }) => {
    await scanCoke(page);
    await page.getByTestId('payment-open').click();
    const overlay = page.locator('#payment-overlay');
    await expect(overlay).toBeVisible();
    const seen = new Set<string>();
    const tabs = page.locator('.tender .tab');
    const n = await tabs.count();
    for (let i = 0; i < n; i++) {
      await tabs.nth(i).click();
      for (const id of await probeVisibleIn(page, overlay)) seen.add(id);
    }
    console.log('PAYMENT-OVERLAY fields probed: ' + [...seen].join(','));
    expect(seen.size, 'payment overlay exposes keyboard fields').toBeGreaterThan(1); // WebKit shows amount+reference; Chromium also change
  });

  test('sale: payment overlay cash-given field (after the Cash pay button)', async ({ page }) => {
    await scanCoke(page);
    await page.getByTestId('payment-open').click();
    const given = page.getByTestId('cash-given-input');
    if (!(await given.isVisible().catch(() => false))) {
      // cash-given is the "change due" step: tap the cash tile if the overlay offers a custom amount
      const other = page.locator('#payment-overlay').getByRole('button', { name: /other|custom|given/i }).first();
      if (await other.count()) await other.click();
    }
    test.skip(!(await given.isVisible().catch(() => false)), 'not-reachable: cash-given only renders on a flow this till does not offer (see report)');
    await probeField(page, given, 'cash-given');
  });

  test('sale: hold label dialog', async ({ page }) => {
    await scanCoke(page);
    await page.getByTestId('tender-footer-hold').click();
    await probeField(page, page.locator('#hold-label-input'));
  });

  test('sale: customer picker search, and the add-customer form (name, tel, email)', async ({ page }) => {
    await scanCoke(page);
    await page.getByTestId('customer-picker-open').click();
    const q = page.locator('#customer-picker-q');
    await probeField(page, q);
    await q.fill('zzqq-no-such-customer');
    const add = page.locator('#customer-picker-add');
    let driven = true;
    try { await expect(add).toBeVisible({ timeout: 4000 }); await add.click(); } catch {
      driven = false; // the shop does not allow adding here: show the form by hand, like the add button would
      await page.evaluate(() => { document.getElementById('customer-picker-form')!.hidden = false; });
    }
    console.log('CUSTOMER-ADD form reached by the real Add button: ' + driven);
    const form = page.locator('#customer-picker-form');
    const email = form.locator('input[name="email"]');
    await expect(email).toHaveAttribute('data-osk-type', 'email');
    const ids = await probeVisibleIn(page, form);
    expect(ids).toEqual(expect.arrayContaining(['name', 'phone', 'email']));
  });

  test('sale: table picker dialog and order-type prompt have no keyboard field to miss', async ({ page }) => {
    await scanCoke(page);
    const open = page.getByTestId('table-picker-open');
    if (await open.count()) {
      await open.click();
      const fields = await page.locator('#table-modal').locator(KEYBOARD_FIELD).count();
      console.log('TABLE-PICKER keyboard fields: ' + fields);
      if (fields) await probeVisibleIn(page, page.locator('#table-modal'));
    }
  });

  test('sale: gift voucher popup fields and a completed sale refund page (qty per line is type=number)', async ({ page }) => {
    await scanCoke(page);
    await page.getByTestId('payment-open').click();
    await page.locator('.pay-btn', { hasText: 'Cash' }).first().click();
    await expect(page.locator('#basket.receipt-view')).toBeVisible();
    await page.locator('button[data-action*="go:/refund/"]').click();
    await expect(page.locator('#refund-form')).toBeVisible();
    await oskReady(page);
    const qty = page.locator('#refund-form input[name^="qty_"]').first();
    await expect(qty).toHaveAttribute('data-osk-type', 'number');
    await expect(qty).toHaveJSProperty('type', 'text');
    await probeVisibleIn(page, page.locator('#refund-form'));
  });

  // ---- 2b. record dialogs ("Add" / row edit) on every route that has one
  test('record dialogs: open the first opener of every record dialog on every route and type in each field', async ({ page }) => {
    test.setTimeout(480_000);
    const report: string[] = [];
    for (const route of TILL_GET_ROUTES.filter((r) => !r.includes('#'))) {
      await oskOn(page, route);
      const dialogs = await page.evaluate(() => [...document.querySelectorAll('dialog[data-record-dialog]')].map((d) => d.id));
      for (const id of dialogs) {
        const opener = page.locator(`[data-record-open="${id}"]:visible`).first();
        let how = 'opener';
        if (await opener.count()) await opener.click();
        else {
          // no visible opener (empty list, or the button is behind a mode): open it the way the opener would
          how = 'forced .show()';
          await page.evaluate((d) => (document.getElementById(d) as HTMLDialogElement).show(), id);
        }
        const dlg = page.locator('#' + id);
        await expect(dlg, `${route} #${id} opens`).toBeVisible();
        const done = await probeVisibleIn(page, dlg);
        report.push(`${route} #${id} [${how}]: ${done.map((d) => d.slice(0, 24)).join(',')}`);
        await page.goto(route); await oskReady(page);
      }
    }
    console.log('RECORD-DIALOGS\n' + report.join('\n'));
    expect(report.filter((r) => !r.includes('not-reachable')).length, 'some record dialog was driven').toBeGreaterThan(3);
  });

  // ---- 2c. every Settings section, every field
  test('settings: every section card, every visible keyboard field', async ({ page }) => {
    test.setTimeout(480_000);
    await oskOn(page, '/settings');
    const ids = await page.evaluate(() => [...document.querySelectorAll('#settings-grid [id^="settings-"]')].filter((e) => e.classList.contains('card')).map((e) => e.id));
    const report: string[] = [];
    for (const id of ids) {
      await page.goto('/settings#' + id);
      await oskReady(page);
      await page.waitForTimeout(250);
      const card = page.locator('#' + id);
      if (!(await card.isVisible().catch(() => false))) { report.push(`${id}: card not shown (not-reachable)`); continue; }
      const done = await probeVisibleIn(page, card);
      report.push(`${id}: ${done.length} (${done.join(',')})`);
    }
    console.log('SETTINGS-SECTIONS\n' + report.join('\n'));
    expect(report.filter((r) => /: [1-9]/.test(r)).length).toBeGreaterThan(3);
  });

  // ---- 3. dynamically inserted fields
  test('dynamic: a field inserted by an htmx swap is canonical before its first key', async ({ page }) => {
    await oskOn(page, '/');
    await page.route('**/__osk-frag', (route) =>
      route.fulfill({ contentType: 'text/html', body: '<div id="frag"><input type="email" name="swap-mail" maxlength="40"><input type="number" name="swap-num" value="3"><textarea name="swap-area"></textarea></div>' }));
    await page.evaluate(() => {
      const host = document.createElement('div'); host.id = 'swap-host'; document.body.appendChild(host);
      (window as any).htmx.ajax('GET', '/__osk-frag', { target: '#swap-host', swap: 'innerHTML' });
    });
    const mail = page.locator('input[name="swap-mail"]');
    await expect(mail).toBeAttached();
    await expect(mail).toHaveJSProperty('type', 'text');
    await expect(page.locator('input[name="swap-num"]')).toHaveJSProperty('type', 'text');
    for (const n of ['swap-mail', 'swap-num', 'swap-area']) await probeField(page, page.locator(`[name="${n}"]`));
  });

  test('dynamic: plain DOM insertion of type=email and type=number (no htmx)', async ({ page }) => {
    await oskOn(page, '/');
    await page.evaluate(() => {
      const f = document.createElement('form');
      f.innerHTML = '<input type="email" id="dom-mail"><input type="number" id="dom-num">';
      document.body.appendChild(f);
    });
    // canonical by the next microtask turn (MutationObserver), well before any tap
    await expect(page.locator('#dom-mail')).toHaveJSProperty('type', 'text');
    await expect(page.locator('#dom-num')).toHaveJSProperty('type', 'text');
    await expect(page.locator('#dom-num')).toHaveAttribute('data-osk-type', 'number');
    await probeField(page, page.locator('#dom-mail'));
    await probeField(page, page.locator('#dom-num'));
  });

  test('dynamic: a field flipped to type=email later (setAttribute) and one focused in the same task as it is inserted', async ({ page }) => {
    await oskOn(page, '/');
    const r = await page.evaluate(async () => {
      const t = document.createElement('input'); t.id = 'flip'; t.type = 'text'; document.body.appendChild(t);
      await new Promise((res) => setTimeout(res, 50));
      t.setAttribute('type', 'email');
      await new Promise((res) => setTimeout(res, 50));
      const flipped = t.type;
      t.focus();
      // inserted and focused in one task: the capture-phase focusin guard must catch it
      const d = document.createElement('input'); d.id = 'same-task'; d.type = 'number'; document.body.appendChild(d); d.focus();
      await new Promise((res) => setTimeout(res, 100));
      return { flipped, sameTask: d.type, im: d.getAttribute('inputmode') };
    });
    expect(r).toEqual({ flipped: 'text', sameTask: 'text', im: 'none' });
    await probeField(page, page.locator('#flip')); // setRangeText on a left-over email field would throw
  });

  // ---- 5. editing correctness through the one setRangeText path
  async function host(page: Page, html: string) {
    await oskOn(page, '/');
    await page.evaluate((h) => { const f = document.createElement('form'); f.id = 'edit-host'; f.innerHTML = h; document.body.appendChild(f); }, html);
  }
  async function tap(page: Page, ...keys: string[]) {
    for (const k of keys) await page.locator(`#osk button[data-k="${k}"]`).click();
  }
  async function focusWithCaret(page: Page, f: Locator, start: number, end = start) {
    await f.click();
    await expect(page.locator('#osk.osk-open')).toBeVisible();
    await f.evaluate((e, [s, en]) => (e as HTMLInputElement).setSelectionRange(s, en), [start, end]);
  }

  for (const kind of ['text', 'email', 'number'] as const) {
    test(`editing (${kind}): caret in the middle, selection replace, backspace at start/middle/end`, async ({ page }) => {
      const start = kind === 'number' ? '1234' : 'abcd';
      const ins = kind === 'number' ? '9' : 'x';
      await host(page, `<input id="f" type="${kind}" value="${start}">`);
      const f = page.locator('#f');
      await expect(f).toHaveJSProperty('type', 'text');
      // insert in the middle
      await focusWithCaret(page, f, 2);
      await tap(page, ins);
      await expect(f).toHaveValue(start.slice(0, 2) + ins + start.slice(2));
      // caret stays after the inserted char: a second key lands right after it
      await tap(page, ins);
      await expect(f).toHaveValue(start.slice(0, 2) + ins + ins + start.slice(2));
      // selection replace
      await f.fill(start);
      await focusWithCaret(page, f, 1, 3);
      await tap(page, ins);
      await expect(f).toHaveValue(start[0] + ins + start[3]);
      // backspace at the start: nothing; in the middle: deletes before the caret; at the end
      await f.fill(start);
      await focusWithCaret(page, f, 0);
      await tap(page, '⌫');
      await expect(f).toHaveValue(start);
      await focusWithCaret(page, f, 2);
      await tap(page, '⌫');
      await expect(f).toHaveValue(start[0] + start.slice(2));
      await focusWithCaret(page, f, 3);
      await tap(page, '⌫');
      await expect(f).toHaveValue(start[0] + start[2]);
      // backspace over a selection deletes the selection
      await f.fill(start);
      await focusWithCaret(page, f, 1, 3);
      await tap(page, '⌫');
      await expect(f).toHaveValue(start[0] + start[3]);
    });
  }

  test('editing: number keys: decimal key types ".", signed pattern field gets the minus key, type=number never does', async ({ page }) => {
    await host(page, '<input id="plain" type="number" min="0" step="1"><input id="signed" type="text" inputmode="decimal" pattern="-?[0-9]+(\\.[0-9]{1,2})?"><input id="num2" type="number" pattern="-?[0-9]+">');
    await page.locator('#plain').click();
    await expect(page.locator('#osk button[data-k="-"]')).toHaveCount(0);
    await tap(page, '1', '.', '5');
    await expect(page.locator('#plain')).toHaveValue('1.5');
    await page.locator('#num2').click();
    await expect(page.locator('#osk button[data-k="-"]'), 'type=number never gets the minus key').toHaveCount(0);
    await page.locator('#signed').click();
    await expect(page.locator('#osk button[data-k="-"]')).toHaveCount(1);
    await tap(page, '-', '2', '.', '5', '0');
    await expect(page.locator('#signed')).toHaveValue('-2.50');
    // minus mid-value is a plain insert at the caret (the pattern, not the keyboard, judges it)
    await focusWithCaret(page, page.locator('#signed'), 0);
    await tap(page, '-');
    await expect(page.locator('#signed')).toHaveValue('--2.50');
  });

  test('editing: email characters "@" and "." and no automatic capital', async ({ page }) => {
    await host(page, '<input id="m" type="email">');
    const m = page.locator('#m');
    await expect(m).toHaveAttribute('autocapitalize', /^(none|off)$/); // autofill.js rewrites it to off
    await m.click();
    await tap(page, 'a', 'b');
    await tap(page, '?123', '@');
    await tap(page, 'ABC', 'c', 'o', 'm');
    await expect(m).toHaveValue('ab@com');
    await focusWithCaret(page, m, 5);
    // "." is a punct key of the letter layer (or the symbol layer): find it where it is
    if ((await page.locator('#osk button[data-k="."]').count()) === 0) await tap(page, '?123');
    await tap(page, '.');
    await expect(m).toHaveValue('ab@co.m');
    // the first letter typed into an empty email field is lower case (no auto-shift)
    await m.fill('');
    await m.click();
    await tap(page, 'q');
    await expect(m).toHaveValue('q');
  });

  test('editing: maxlength is honoured by the keyboard like a real keystroke', async ({ page }) => {
    await host(page, '<input id="t" type="text" maxlength="3"><input id="e" type="email" maxlength="4"><textarea id="a" maxlength="2"></textarea>');
    for (const [id, key, want] of [['t', 'a', 'aaa'], ['e', 'b', 'bbbb'], ['a', 'c', 'cc']] as const) {
      const f = page.locator('#' + id);
      await f.click();
      await tap(page, key, key, key, key, key, key);
      await expect(f, `${id} stops at its maxlength`).toHaveValue(want);
    }
    // a selection replace at the limit still works
    const t = page.locator('#t');
    await focusWithCaret(page, t, 0, 3);
    await tap(page, 'z');
    await expect(t).toHaveValue('z');
  });

  // ---- 6. RTL and German
  for (const lang of ['fa-ir', 'de']) {
    for (const route of ['/', '/settings#settings-tills-shop', '/shifts']) {
      test(`locale ${lang} ${route}: every field canonical, keys type with no page write`, async ({ page }) => {
        await page.goto(`${route.split('#')[0]}?lang=${lang}${route.includes('#') ? '#' + route.split('#')[1] : ''}`);
        await oskReady(page);
        await page.waitForTimeout(300);
        const dir = await page.evaluate(() => ({ dir: document.documentElement.dir || getComputedStyle(document.body).direction, lang: document.documentElement.lang }));
        console.log(`LOCALE ${lang} ${route}: ${JSON.stringify(dir)}`);
        if (lang.startsWith('fa')) expect(dir.dir).toBe('rtl');
        const bad = await page.evaluate(() => [...document.querySelectorAll('input, textarea')].filter((e) => {
          const f = e as HTMLInputElement;
          return (f.tagName === 'TEXTAREA' || ['text', 'search', 'password', 'email', 'url', 'number', 'tel'].includes(f.type)) && !f.readOnly && !f.disabled && f.dataset.osk !== 'off' && (f.type === 'email' || f.type === 'number' || f.getAttribute('inputmode') !== 'none');
        }).map((e) => (e as HTMLInputElement).name || e.id));
        expect(bad, 'fields not canonical').toEqual([]);
        const target = page.locator(KEYBOARD_FIELD).locator('visible=true').first();
        await expect(target).toBeVisible();
        await probeField(page, target);
        // an email and a number field inserted late behave the same in this locale
        await page.evaluate(() => { const f = document.createElement('form'); f.innerHTML = '<input type="email" id="l-mail"><input type="number" id="l-num">'; document.body.appendChild(f); });
        await probeField(page, page.locator('#l-mail'));
        await probeField(page, page.locator('#l-num'));
      });
    }
  }
});

// ---------------------------------------------------------------- 4. modes off / auto
test.describe('OSK off and auto: the system keyboard is wanted, nothing is canonicalised', () => {
  test.afterEach(async ({ page }) => {
    await setOskMode(page, 'auto');
  });

  async function nativeFieldsStayNative(page: Page) {
    await page.evaluate(() => {
      const f = document.createElement('form');
      f.innerHTML = '<input type="email" id="o-mail"><input type="number" id="o-num" inputmode="decimal"><input type="text" id="o-txt"><input type="tel" id="o-tel">';
      document.body.appendChild(f);
    });
    await page.waitForTimeout(250); // observer turn + any sweep
    const r = await page.evaluate(() => ['o-mail', 'o-num', 'o-txt', 'o-tel'].map((id) => {
      const e = document.getElementById(id) as HTMLInputElement;
      return { id, type: e.type, im: e.getAttribute('inputmode'), osk: e.dataset.oskType ?? null, prev: e.dataset.oskPrevInputmode ?? null };
    }));
    expect(r).toEqual([
      { id: 'o-mail', type: 'email', im: null, osk: null, prev: null },
      { id: 'o-num', type: 'number', im: 'decimal', osk: null, prev: null },
      { id: 'o-txt', type: 'text', im: null, osk: null, prev: null },
      { id: 'o-tel', type: 'tel', im: null, osk: null, prev: null },
    ]);
  }

  test('off: page fields (sale qty number, report-issue email) stay type=number/email, inputmode untouched, no keyboard on tap', async ({ page }) => {
    await setOskMode(page, 'off');
    await page.goto('/');
    await expect(page.locator('body')).toHaveAttribute('data-osk', 'off');
    const qty = page.locator('form.scan-row input[name="qty"]');
    await expect(qty).toHaveJSProperty('type', 'number');
    expect(await qty.getAttribute('data-osk-type')).toBeNull();
    expect(await qty.getAttribute('inputmode')).not.toBe('none');
    // the server-rendered scan field must not carry inputmode=none either (the system keyboard is wanted)
    expect(await page.locator('form.scan-row input[name="code"]').getAttribute('inputmode')).not.toBe('none');
    await qty.click();
    await page.waitForTimeout(200);
    await expect(page.locator('#osk.osk-open')).toHaveCount(0);
    await nativeFieldsStayNative(page);
    await page.getByTestId('bugreport-toggle').click();
    const mail = page.locator('#ir-contact-email');
    if (await mail.count()) {
      await expect(mail).toHaveJSProperty('type', 'email');
      expect(await mail.getAttribute('data-osk-type')).toBeNull();
      expect(await mail.getAttribute('inputmode')).toBe('email'); // its normal inputmode, the native email keyboard
    }
  });

  test('off: a htmx swap inserts email/number fields and they stay native', async ({ page }) => {
    await setOskMode(page, 'off');
    await page.goto('/');
    await page.route('**/__osk-frag', (route) => route.fulfill({ contentType: 'text/html', body: '<input type="email" id="s-mail"><input type="number" id="s-num">' }));
    await page.evaluate(() => { const h = document.createElement('div'); h.id = 'h'; document.body.appendChild(h); (window as any).htmx.ajax('GET', '/__osk-frag', { target: '#h', swap: 'innerHTML' }); });
    await expect(page.locator('#s-mail')).toBeAttached();
    await page.waitForTimeout(250);
    await expect(page.locator('#s-mail')).toHaveJSProperty('type', 'email');
    await expect(page.locator('#s-num')).toHaveJSProperty('type', 'number');
    expect(await page.locator('#s-num').getAttribute('data-osk-type')).toBeNull();
  });

  test('auto on a mouse-only desktop: nothing is canonicalised until a real touch happens, then the page is swept', async ({ page }) => {
    await setOskMode(page, 'auto');
    await page.goto('/');
    await expect(page.locator('body')).toHaveAttribute('data-osk', 'auto');
    const touchy = await page.evaluate(() => matchMedia('(pointer: coarse)').matches || matchMedia('(any-pointer: coarse)').matches || (navigator.maxTouchPoints || 0) > 0 || 'ontouchstart' in window);
    test.skip(touchy, 'this browser reports touch, auto == on here');
    const qty = page.locator('form.scan-row input[name="qty"]');
    await expect(qty).toHaveJSProperty('type', 'number');
    await nativeFieldsStayNative(page);
    // the first real touch turns the keyboard on (osk.js: enabled flips, guardSweep)
    await page.evaluate(() => window.dispatchEvent(new Event('touchstart')));
    await expect(qty).toHaveJSProperty('type', 'text');
    await expect(qty).toHaveAttribute('data-osk-type', 'number');
    await expect(page.locator('#o-mail')).toHaveJSProperty('type', 'text');
    await expect(page.locator('#o-mail')).toHaveAttribute('inputmode', 'none');
  });

  test('auto on a touch device: same canonical form as on', async ({ browser }) => {
    const ctx = await browser.newContext({ hasTouch: true, isMobile: true, viewport: { width: 1280, height: 800 } });
    const page = await ctx.newPage();
    try {
      await setOskMode(page, 'auto');
      await page.goto('/');
      await oskReady(page);
      await expect(page.locator('form.scan-row input[name="qty"]')).toHaveJSProperty('type', 'text');
      await page.evaluate(() => { const f = document.createElement('form'); f.innerHTML = '<input type="email" id="t-mail">'; document.body.appendChild(f); });
      await expect(page.locator('#t-mail')).toHaveJSProperty('type', 'text');
    } finally {
      await ctx.close();
    }
  });
});

// keep these imported helpers referenced for the type checker / future use
void HANDOFF_FIELDS; void installSpy; void spyState;
