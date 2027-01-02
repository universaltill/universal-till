import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { test, expect, type Page } from '@playwright/test';
import { SIZES, expectBothAnswers, expectTextReachable } from './terms-bar';

// ut-docs#9081 (owner, 2 January 2027): the question about the terms is a small
// window that blocks the till for a manager until one of the three answers is
// pressed. Own till with sign-in (run-till-terms-window.sh); before each test the
// question waits again, and each test signs in anew: an opening of its own.
const MANAGER = '482913', CASHIER = '135790';
const SHOTS = process.env.UT_TERMS_SHOTS || '';

function sql(q: string) {
  const dir = readFileSync(join(__dirname, '..', '.terms-window-dir'), 'utf8').trim();
  execFileSync('sqlite3', ['-cmd', '.timeout 5000', join(dir, 'unitill-pos.db'), q], { stdio: ['ignore', 'ignore', 'inherit'] });
}
const win = (p: Page) => p.getByTestId('terms-sign');
const answers = (p: Page) => ({
  accept: p.getByTestId('terms-sign-accept'), without: p.getByTestId('terms-sign-decline'),
  tick: p.getByTestId('terms-sign-tick'), name: p.getByTestId('terms-sign-name'), undecided: p.getByTestId('terms-sign-undecided'),
});
async function signIn(page: Page, pin: string, path = '/') {
  await page.goto('/login?lang=en');
  for (const d of pin) await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
  await page.locator('button[type=submit].pin-key').click();
  await page.waitForURL((u) => !u.pathname.includes('/login'));
  if (path !== '/') await page.goto(path);
}
async function fill(page: Page) {
  await page.getByTestId('terms-sign-name').fill('Sam Example');
  await page.getByTestId('terms-sign-tick').check();
}
// A wedge scanner: every key at once, then Enter.
async function scan(page: Page, code: string) {
  await page.keyboard.type(`${code}\n`, { delay: 2 });
}
async function hit(page: Page, selector: string) {
  return page.locator(selector).first().evaluate((el) => {
    const r = el.getBoundingClientRect(), t = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
    return !!t && (t === el || el.contains(t));
  });
}

test.beforeEach(async ({ page }) => {
  sql("DROP TRIGGER IF EXISTS e2e_full_i; DROP TRIGGER IF EXISTS e2e_full_u; DELETE FROM settings WHERE key LIKE 'marketplace.terms_notice_state%' OR key LIKE 'marketplace.terms_version%' OR key LIKE 'marketplace.terms_accepted%';");
  await page.emulateMedia({ reducedMotion: 'reduce' });
});

test('a cashier sells on and only reads the line', async ({ page }) => {
  await signIn(page, CASHIER);
  await expect(page).not.toHaveURL(/terms-sign/);
  await expect(page.getByText('A manager needs to answer a question from Universal Till')).toBeVisible();
  await page.waitForTimeout(6500); // longer than one poll of the status bar
  await expect(page).not.toHaveURL(/terms-sign/);
  await expect(win(page)).toHaveCount(0);
});

test('nothing behind the window can be reached: taps, Escape, Tab, keys, scans, addresses', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await signIn(page, MANAGER);
  await expect(win(page)).toBeVisible();
  await expect(page.locator('html')).toHaveClass(/ut-scrim-on/);
  const posts: string[] = [];
  page.on('request', (r) => { if (r.method() === 'POST' && !r.url().endsWith('/input-heartbeat')) posts.push(r.url()); });

  await expect(page.locator('.nav a:visible'), 'no menu to press').toHaveCount(0);
  await page.mouse.click(40, 300);
  await page.mouse.click(1270, 300); // the grey till
  await page.keyboard.press('Escape');
  await expect(win(page)).toBeVisible();
  await expect(win(page).getByRole('button', { name: /close/i })).toHaveCount(0);

  for (let i = 0; i < 25; i++) {
    await page.keyboard.press('Tab');
    expect(await page.evaluate(() => !!document.activeElement?.closest('#terms-sign-window')), `Tab ${i + 1} stays inside`).toBe(true);
  }
  // A scan: on the heading, on a button and in the name field.
  await page.evaluate(() => (document.activeElement as HTMLElement).blur());
  await scan(page, '5000000000012');
  for (const id of ['terms-sign-accept', 'terms-sign-decline', 'terms-sign-undecided']) {
    await page.getByTestId(id).focus();
    await scan(page, '5000000000012');
  }
  await page.getByTestId('terms-sign-name').fill('Sam ');
  await scan(page, '5000000000012');
  await expect(page.getByTestId('terms-sign-name')).toHaveValue('Sam ');
  await page.keyboard.type('Example', { delay: 90 });
  await page.keyboard.press('Enter');
  await expect(page.getByTestId('terms-sign-name')).toHaveValue('Sam Example');
  await expect(win(page)).toBeVisible();
  expect(posts, 'nothing was sent').toEqual([]);

  for (const path of ['/', '/settings', '/reports', '/journal', '/orders', '/tables', '/items', '/ui/sync-chip']) {
    await page.goto(path);
    await expect(win(page), `typed ${path}`).toBeVisible();
  }
  await page.goBack();
  await expect(win(page), 'Back').toBeVisible();
});

// A busy till hears the keys of a scan late: the time they were pressed counts.
test('a scan on a slow till leaves nothing in the name field', async ({ page }) => {
  await signIn(page, MANAGER);
  await page.evaluate(() => { const now = Date.now.bind(Date); let late = 0; Date.now = () => now() + (late += 80); });
  const name = page.getByTestId('terms-sign-name');
  await name.fill('Sam ');
  await name.evaluate((el: HTMLInputElement) => {
    for (const [i, key] of [...'5000000000012', 'Enter'].entries()) {
      const e = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true });
      Object.defineProperty(e, 'timeStamp', { value: 1000 + i * 2 });
      if (el.dispatchEvent(e) && key !== 'Enter') el.value += key;
    }
  });
  await expect(name).toHaveValue('Sam ');
});

test('Lock, Power, the status bar and help stay reachable', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 600 });
  await signIn(page, MANAGER);
  expect((await page.request.post('/api/settings/power-pin', { form: { value: 'on' } })).status()).toBe(204);
  for (const sel of ['[data-testid="nav-power"]', '.session-lock button']) {
    await expect(page.locator(sel)).toBeInViewport({ ratio: 1 });
    expect(await hit(page, sel), sel).toBe(true);
  }
  expect(await hit(page, '.statusbar .sb-item'), 'status bar').toBe(true);
  await page.getByTestId('nav-power').click();
  await expect(page.getByTestId('power-panel')).toBeVisible();
  await page.locator('#power-pin').pressSequentially('12', { delay: 80 });
  await expect(page.locator('#power-pin')).toHaveValue('12');
  await page.getByTestId('power-panel-close').click();
  await expect(win(page)).toBeVisible();
  await win(page).locator('.help-hint').first().click();
  await expect(page).toHaveURL(/\/help\/terms-notice/);
  await page.goto('/');
  await page.locator('.session-lock button').click();
  await expect(page).toHaveURL(/login/);

  await page.setViewportSize({ width: 390, height: 844 });
  await signIn(page, MANAGER);
  await page.locator('.nav-drawer-toggle').click();
  await expect.poll(() => hit(page, '.session-lock button')).toBe(true);
  await page.getByTestId('nav-power').scrollIntoViewIfNeeded();
  expect(await hit(page, '[data-testid="nav-power"]'), 'Power in the drawer').toBe(true);
  expect(await hit(page, '[data-testid="nav-till"]'), 'the menu is dead').toBe(false);
});

for (const size of SIZES) {
  for (const lang of ['en', 'ar']) {
    test(`short, with every sentence behind it, at ${size.width}x${size.height} (${lang})`, async ({ browser }) => {
      const ctx = await browser.newContext({ viewport: size, hasTouch: true, isMobile: size.width < 700, reducedMotion: 'reduce' });
      const page = await ctx.newPage();
      await signIn(page, MANAGER);
      await page.goto(`/terms-sign?lang=${lang}`);
      await expect(page.locator('html')).toHaveAttribute('dir', lang === 'ar' ? 'rtl' : 'ltr');
      await expect(win(page)).toBeVisible();
      await expectBothAnswers(page, answers(page), 'on arrival');
      // Legal, 2 January 2027: both QR buttons and the named day stand whole above the answers.
      const bar = (await page.getByTestId('terms-sign-bar').boundingBox())!;
      for (const id of ['terms-sign-qr-button-terms', 'terms-sign-qr-button-dpa', 'terms-sign-day']) {
        const b = (await page.getByTestId(id).boundingBox())!;
        expect.soft(b.y + b.height, `${id} is not cut by the answers`).toBeLessThanOrEqual(bar.y);
      }
      if (SHOTS) await page.screenshot({ path: join(SHOTS, `window-${size.width}x${size.height}-${lang}.png`) });
      for (const part of ['without', 'nobody', 'why']) {
        const more = page.getByTestId(`terms-sign-more-${part}`);
        await expect(more.locator('p').first()).toBeHidden();
        await more.locator('summary').tap();
        await expect(more.locator('p').first()).toBeVisible();
      }
      if (SHOTS) await page.screenshot({ path: join(SHOTS, `open-${size.width}x${size.height}-${lang}.png`) });
      for (const doc of ['terms', 'dpa']) {
        await expect(page.getByTestId(`terms-sign-doc-${doc}`)).toHaveAttribute('href', /^https:\/\//);
        await expect(page.getByTestId(`terms-sign-qr-${doc}`)).toBeHidden();
        await page.getByTestId(`terms-sign-qr-button-${doc}`).tap();
        await expect(page.getByTestId(`terms-sign-qr-${doc}`)).toBeVisible();
      }
      await expectBothAnswers(page, answers(page), 'everything open');
      await expectTextReachable(page.getByTestId('terms-sign-text-end'), page.getByTestId('terms-sign-bar'), 'everything open');
      await page.getByTestId('terms-sign-name').tap();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
      await page.waitForTimeout(300);
      await expectBothAnswers(page, answers(page), 'keyboard open');
      await expect(page.getByTestId('terms-sign-name')).toBeInViewport({ ratio: 1 });
      if (SHOTS) await page.screenshot({ path: join(SHOTS, `keyboard-${size.width}x${size.height}-${lang}.png`) });
      await ctx.close();
    });
  }
}

test('Accept: a spinner, one request for two presses, "Accepted", and back to the page', async ({ page }) => {
  await signIn(page, MANAGER, '/orders');
  await fill(page);
  let posts = 0;
  await page.route('**/api/terms-sign', async (r) => { posts++; await new Promise((f) => setTimeout(f, 1200)); await r.continue(); });
  await page.getByTestId('terms-sign-accept').dblclick();
  await expect(page.locator('.terms-sign-sending')).toHaveText('Sending…');
  await expect(page.getByTestId('terms-sign-accept')).toBeDisabled();
  await expect(page.getByTestId('terms-sign-decline')).toBeDisabled();
  if (SHOTS) await page.screenshot({ path: join(SHOTS, 'sending.png') });
  const done = page.getByTestId('terms-signed');
  await expect(done).toContainText('Accepted, thank you');
  await expect(done).toContainText('Merchant Terms');
  await expect(done).toContainText('Data Processing Agreement');
  if (SHOTS) await page.screenshot({ path: join(SHOTS, 'signed.png') });
  await expect(page).toHaveURL(/\/orders$/, { timeout: 8000 });
  await expect(win(page)).toHaveCount(0);
  await expect(page.locator('#ut-scrim')).toBeHidden();
  expect(posts).toBe(1);
});

test('no answer, a slow answer and a failed write never lock the window', async ({ page }) => {
  await page.addInitScript(() => { (window as unknown as { __utPromptTimeoutMs: number }).__utPromptTimeoutMs = 1500; });
  await signIn(page, MANAGER);
  await fill(page);
  const error = page.locator('#terms-sign-msg [role="alert"]');
  await page.route('**/api/terms-sign', (r) => r.abort());
  await page.getByTestId('terms-sign-accept').click();
  await expect(error).toHaveText('No answer from the till. Press the button again.');
  await expect(page.getByTestId('terms-sign-accept')).toBeEnabled();
  await expect(page.getByTestId('terms-sign-name')).toHaveValue('Sam Example');
  await page.unroute('**/api/terms-sign');

  // The till takes longer than the page waits; what it stored counts at the next press.
  await page.route('**/api/terms-sign', async (r) => { const a = await r.fetch(); await new Promise((f) => setTimeout(f, 2500)); await r.fulfill({ response: a }).catch(() => undefined); });
  await page.getByTestId('terms-sign-accept').click();
  await expect(error).toHaveText('No answer from the till. Press the button again.');
  await page.unroute('**/api/terms-sign', undefined);
  await page.unrouteAll({ behavior: 'ignoreErrors' });
  // Answered by then: the window leaves by itself, or the next press says "Accepted".
  await expect(page).not.toHaveURL(/terms-sign/, { timeout: 12000 });
});

test('a till that cannot store the answer says so and opens', async ({ page }) => {
  await signIn(page, MANAGER);
  await fill(page);
  sql("CREATE TRIGGER e2e_full_i BEFORE INSERT ON settings BEGIN SELECT RAISE(ABORT,'disk full'); END; CREATE TRIGGER e2e_full_u BEFORE UPDATE ON settings BEGIN SELECT RAISE(ABORT,'disk full'); END;");
  await page.getByTestId('terms-sign-accept').click();
  await expect(page.locator('#terms-sign-msg [role="alert"]')).toContainText('could not store your answer');
  await page.getByTestId('terms-sign-go-on').click();
  await expect(page).not.toHaveURL(/terms-sign/);
  await expect(page.locator('#basket')).toBeVisible();
});

for (const button of ['terms-sign-undecided', 'terms-sign-accept']) {
  test(`two browser windows: answered in one (${button}), the other one closes too`, async ({ page, context }) => {
    await signIn(page, MANAGER);
    const second = await context.newPage();
    await second.goto('/reports');
    await expect(win(second)).toBeVisible();
    await fill(page);
    await page.getByTestId(button).click();
    await expect(page).not.toHaveURL(/terms-sign/, { timeout: 8000 });
    // To Reports, or to the next notice that stands before it.
    await expect(second).toHaveURL(/(\/|%2F)reports$/, { timeout: 12000 });
    await expect(win(second)).toHaveCount(0);
  });
}

test('signed out meanwhile: a press leads to the sign-in', async ({ page }) => {
  await signIn(page, MANAGER);
  await fill(page);
  await page.request.post('/api/auth/logout');
  // The status bar's own poll may be first; both end at the sign-in.
  await page.getByTestId('terms-sign-accept').click({ timeout: 4000 }).catch(() => undefined);
  await expect(page).toHaveURL(/login/);
});

// Parks nothing for the next test, also when one fails half way.
test.afterEach(async ({ page }) => { await page.request.post('/api/pos/reset').catch(() => {}); });

test('an open sale is finished first, then the window comes by itself', async ({ page }) => {
  await signIn(page, CASHIER);
  await page.context().clearCookies();
  await signIn(page, MANAGER);
  await page.getByTestId('terms-sign-undecided').click();
  await expect(page).not.toHaveURL(/terms-sign/);
  const res = await page.request.post('/api/catalog/item', { form: { name: 'Window tea', price: '150', barcode: '5000000000029' } });
  expect(res.ok()).toBe(true);
  expect((await page.request.post('/api/pos/scan', { form: { code: '5000000000029' } })).ok()).toBe(true);

  // Another opening in the middle of the sale.
  await page.context().clearCookies();
  await signIn(page, MANAGER);
  await expect(page.locator('#basket')).toContainText('Window tea');
  await page.waitForTimeout(6500);
  await expect(page).not.toHaveURL(/terms-sign/);
  // The rest of the till is closed, with a way back to the sale.
  await page.goto('/settings');
  await expect(win(page)).toBeVisible();
  await page.getByTestId('terms-sign-back-to-sale').click();
  await expect(page.locator('#basket')).toContainText('Window tea');
  await page.request.post('/api/pos/reset');
  await expect(win(page)).toBeVisible({ timeout: 15000 });
});

test('"Open list" of the card payments line: the list comes after the answer', async ({ page }) => {
  await signIn(page, CASHIER);
  await page.context().clearCookies();
  // The red line as the till draws it, on a page that is open before the answer.
  await page.route('**/ui/payment-attention-line', (r) => r.fulfill({ contentType: 'text/html', body: '<div class="pay-attn-line"><a class="btn" href="/settings#settings-payments" data-testid="open-list">Open list</a></div>' }));
  await signIn(page, MANAGER, '/help/terms-notice');
  await page.getByTestId('open-list').click();
  await expect(win(page)).toBeVisible();
  await fill(page);
  await page.getByTestId('terms-sign-accept').click();
  await expect(page).toHaveURL(/\/settings#settings-payments$/, { timeout: 10000 });
  await expect(page.locator('#settings-payments')).toBeVisible();
  await expect(page.locator('#settings-payments')).toBeInViewport();
});

test('a typed address with a place on the page keeps that place', async ({ page }) => {
  await signIn(page, MANAGER);
  await page.goto('/settings#settings-payments');
  await expect(win(page)).toBeVisible();
  await page.getByTestId('terms-sign-undecided').click();
  await expect(page).toHaveURL(/\/settings#settings-payments$/);
  await expect(page.locator('#settings-payments')).toBeVisible();
});

// A WebView before 108 does not know dvh (Android 7 is allowed): the answers stay in sight.
for (const size of [SIZES[0], SIZES[1], SIZES[3]]) {
  test(`without dvh the answers stay in sight at ${size.width}x${size.height}`, async ({ page }) => {
    await page.route('**/public/app.css*', async (r) => {
      const a = await r.fetch();
      await r.fulfill({ response: a, body: (await a.text()).replaceAll('dvh', 'dvhx') });
    });
    await page.setViewportSize(size);
    await signIn(page, MANAGER);
    await expect(win(page)).toBeVisible();
    await expectBothAnswers(page, answers(page), 'closed');
    for (const part of ['without', 'nobody', 'why']) await page.getByTestId(`terms-sign-more-${part}`).locator('summary').click();
    await expectBothAnswers(page, answers(page), 'open');
    await expectTextReachable(page.getByTestId('terms-sign-text-end'), page.getByTestId('terms-sign-bar'), 'open');
    await page.evaluate(() => { document.body.classList.add('osk-padded'); document.documentElement.style.setProperty('--osk-reserved-height', '288px'); });
    const bar = (await page.getByTestId('terms-sign-bar').boundingBox())!;
    expect(bar.y + bar.height, 'above the keyboard').toBeLessThanOrEqual(size.height - 288);
  });
}

test('a refusal says its own reason, not "no answer"', async ({ page }) => {
  await signIn(page, MANAGER);
  await fill(page);
  const error = page.locator('#terms-sign-msg [role="alert"]');
  for (const [status, headers, body, says] of [
    [409, { 'X-UT-Response': 'refused' }, 'Do this on the main till.', 'Do this on the main till.'],
    [403, {}, 'forbidden', 'This till did not take your answer, so nothing was accepted or changed. Ask a manager, or answer on the main till.'],
    [429, {}, 'rate', 'Too many tries. Wait a minute, then press the button again.'],
  ] as const) {
    await page.route('**/api/terms-sign', (r) => r.fulfill({ status, headers: { ...headers, 'Content-Type': 'text/plain' }, body }));
    await page.getByTestId('terms-sign-accept').click();
    await expect(error).toHaveText(says);
    await expect(page.getByTestId('terms-sign-accept')).toBeEnabled();
    await expect(page.getByTestId('terms-sign-go-on')).toBeHidden();
    await page.unroute('**/api/terms-sign');
  }
});

test('the answer got lost on its way: the window says what was recorded', async ({ page }) => {
  await signIn(page, MANAGER);
  await fill(page);
  await page.route('**/api/terms-sign', async (r) => { await r.fetch(); await r.abort(); });
  await page.getByTestId('terms-sign-accept').click();
  await expect(page.locator('#terms-sign-msg [role="alert"]')).toHaveText('No answer from the till. Press the button again.');
  await page.getByTestId('terms-sign-decline').click();
  await expect(page.getByTestId('terms-signed')).toContainText('Already recorded: the Merchant Terms and the Data Processing Agreement are accepted for this shop.');
  await expect(page).not.toHaveURL(/terms-sign/, { timeout: 8000 });
});

test('the answer got lost and nobody presses again: the window still says it', async ({ page }) => {
  await signIn(page, MANAGER);
  await fill(page);
  let lost = false;
  await page.route('**/api/terms-sign', async (r) => { if (lost) return r.continue(); lost = true; await r.fetch(); await r.abort(); });
  await page.getByTestId('terms-sign-accept').click();
  await expect(page.getByTestId('terms-signed')).toContainText('Accepted, thank you', { timeout: 9000 });
});

test('half-typed text on the sale screen is not lost to the window', async ({ page }) => {
  await signIn(page, MANAGER);
  await page.getByTestId('terms-sign-undecided').click();
  await expect(page).not.toHaveURL(/terms-sign/);
  await page.request.post('/api/catalog/item', { form: { name: 'Window milk', price: '150', barcode: '5000000000036' } });
  expect((await page.request.post('/api/pos/scan', { form: { code: '5000000000036' } })).ok()).toBe(true);
  await page.context().clearCookies();
  await signIn(page, MANAGER);
  await page.evaluate(() => { const i = document.createElement('input'); i.id = 'half'; document.querySelector('main')!.prepend(i); });
  await page.waitForTimeout(1000); // the page puts its own focus first
  await page.locator('#half').pressSequentially('No sugar', { delay: 120 }); // a person, not a scanner
  await page.request.post('/api/pos/reset');
  await page.waitForTimeout(12000);
  await expect(page).not.toHaveURL(/terms-sign/);
  await expect(page.locator('#half')).toHaveValue('No sugar');
  await page.locator('#half').fill('');
  await expect(win(page)).toBeVisible({ timeout: 15000 });
});
