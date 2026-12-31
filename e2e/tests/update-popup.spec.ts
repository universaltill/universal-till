import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';

// The one update popup (owner order 2026-12-31): one press on anything that
// offers an update opens it, "Update now" starts, the page behind is blocked
// until the new version answers. The till's answers are played back here: a
// test till can never really replace itself. UT_SHOTS=<dir> keeps pictures.
const pop = (page: Page) => page.getByTestId('update-progress');
const id = (page: Page, name: string) => page.getByTestId(`update-${name}`);
const OFFER = {
  kind: 'install', via: 'apply', version: '9.9.9', running: '1.0.0', pin: false, blocked: '', active: false, url: '',
  text: 'Install version 9.9.9 now? The till restarts, then this screen comes back by itself. Nobody can sell until then.',
};

async function shot(page: Page, name: string) {
  if (process.env.UT_SHOTS) await page.screenshot({ path: `${process.env.UT_SHOTS}/${name}.png` });
}
async function open(page: Page, offer: object = {}, path = '/settings', attrs: Record<string, string> = {}) {
  await page.route('**/api/update/offer?**', (r) => r.fulfill({ json: { data: { ...OFFER, ...offer }, error: null } }));
  await page.goto(path);
  await plant(page, attrs);
  await page.locator('#planted').click();
  await expect(pop(page)).toBeVisible();
}
// Stands for any of the real places (TestEveryUpdateOfferOpensTheOnePopup).
async function plant(page: Page, attrs: Record<string, string> = {}) {
  await page.evaluate((a) => {
    const b = document.createElement('button');
    b.id = 'planted'; b.type = 'button'; b.textContent = 'Update';
    b.style.cssText = 'position:fixed;inset-block-start:0;inset-inline-start:0;z-index:400';
    b.setAttribute('data-update-open', '');
    for (const k of Object.keys(a)) b.setAttribute(k, a[k]);
    document.body.appendChild(b);
  }, attrs);
}
// The till's own answers, one after the other; the last one stays.
async function status(page: Page, states: (object | 'down')[], url = '**/api/update/status') {
  await page.route(url, (r) => {
    const s = states.length > 1 ? states.shift()! : states[0];
    return s === 'down' ? r.abort() : r.fulfill({ json: { data: { running_version: '1.0.0', ...s }, error: null } });
  });
}
const accept = (page: Page) => page.route('**/api/update/apply', (r) => r.fulfill({ status: 202, json: { data: { started: true, version: '9.9.9' }, error: null } }));
const tell = (page: Page, s: object) => page.evaluate((v) => (window as any).utAndroidUpdate(v), s);

test('one press asks, Update now shows progress, blocks the page, and ends on "Updated"', async ({ page }) => {
  await accept(page);
  const states: any[] = [{ step: 'downloading', bytes_done: 42_000_000, bytes_total: 100_000_000 }];
  await status(page, states);
  let posts = 0;
  page.on('request', (r) => { if (r.url().endsWith('/api/update/apply')) posts++; });
  await open(page);
  await expect(id(page, 'text')).toContainText('version 9.9.9');
  await expect(id(page, 'later')).toBeFocused(); // a scanner's Enter must not start it
  expect(posts).toBe(0);
  await id(page, 'go').click();
  await expect(pop(page)).toContainText('42%');
  await expect(pop(page)).toContainText('42.0 MB / 100.0 MB');
  expect(posts).toBe(1);

  // Blocked: no way out by key, by a press outside, or by Tab.
  await page.keyboard.press('Escape');
  await page.mouse.click(5, 5);
  await expect(pop(page)).toBeVisible();
  await expect(pop(page).getByRole('button')).toHaveCount(0);
  for (let i = 0; i < 4; i++) await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement === document.body || !!document.activeElement!.closest('#update-progress'))).toBe(true);
  expect(await page.evaluate(() => [...document.body.children].filter((e) => !(e as HTMLElement).inert && !['update-progress', 'ut-scrim'].includes(e.id)).map((e) => e.tagName))).toEqual([]);

  states.splice(0, 1, { step: 'installing' });
  await expect(id(page, 'text')).toHaveText('Installing…');
  states.splice(0, 1, 'down');
  await expect(id(page, 'text')).toHaveText('Restarting…');
  const loaded = page.waitForEvent('load');
  states.splice(0, 1, { step: 'idle', running_version: '9.9.9' });
  await expect(id(page, 'text')).toHaveText('✓ Updated to version 9.9.9');
  await shot(page, 'updated');
  await loaded; // the new version's page, by itself
  await expect(pop(page)).toBeHidden();
});

test('Not now and Escape leave everything as it was', async ({ page }) => {
  await open(page);
  await id(page, 'later').click();
  await expect(pop(page)).toBeHidden();
  await expect(page.locator('#planted')).toBeFocused();
  await page.keyboard.press('Enter'); // keyboard only
  await expect(id(page, 'go')).toBeVisible();
  await page.keyboard.press('Tab');
  await expect(id(page, 'go')).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(pop(page)).toBeHidden();
  expect(await page.evaluate(() => [...document.querySelectorAll('[inert]')].length)).toBe(0);
});

// "close" is told a moment later: it must not throw away what was opened since.
test('closed and opened again at once, the popup still asks', async ({ page }) => {
  await open(page);
  await expect(id(page, 'go')).toBeVisible();
  await page.evaluate(() => {
    (document.querySelector('[data-testid="update-later"]') as HTMLElement).click();
    document.getElementById('planted')!.click();
  });
  await expect(id(page, 'text')).toContainText('9.9.9');
  await expect(id(page, 'go')).toBeVisible();
});

test('an open sale: the popup says so and nothing can be started', async ({ page }) => {
  await open(page, { blocked: 'A sale is open. Finish or park it first, then try again.' });
  await expect(id(page, 'error')).toContainText('A sale is open');
  await shot(page, 'blocked');
  await expect(id(page, 'go')).toBeHidden();
  await page.unroute('**/api/update/offer?**');
  await page.route('**/api/update/offer?**', (r) => r.fulfill({ json: { data: OFFER, error: null } }));
  await id(page, 'retry').click();
  await expect(id(page, 'go')).toBeVisible();
});

test('a failure: one sentence, Try again and Close, and the till is usable', async ({ page }) => {
  await accept(page);
  await status(page, [{ step: 'checking' }, { step: 'failed', error: 'The update could not be installed. Try again later.' }]);
  await open(page);
  await id(page, 'go').click();
  await expect(id(page, 'error')).toHaveText('The update could not be installed. Try again later.');
  await expect(id(page, 'retry')).toBeVisible();
  await id(page, 'close').click();
  await expect(pop(page)).toBeHidden();
  expect(await page.evaluate(() => document.querySelectorAll('[inert]').length)).toBe(0);
});

test('an order that comes first can be finished: the popup lets go and says why', async ({ page }) => {
  await accept(page);
  await status(page, [{ step: 'installing', waiting: 'A payment is in progress. Try again once it has finished.' }]);
  await open(page);
  await id(page, 'go').click();
  await expect(id(page, 'text')).toContainText('A payment is in progress');
  await id(page, 'close').click();
  await expect(page.locator('[inert]')).toHaveCount(0);
});

test('a reload in the middle shows the progress again; a started app says Updated', async ({ page }) => {
  await accept(page);
  const states: any[] = [{ step: 'downloading', bytes_done: 5, bytes_total: 10 }];
  await status(page, states);
  await open(page);
  await id(page, 'go').click();
  await expect(pop(page)).toContainText('50%');
  await page.reload();
  await expect(pop(page)).toContainText('50%');
  // The app was closed and opened again on the new version (Mac, Android).
  const running = await pop(page).getAttribute('data-running');
  await page.evaluate((v) => { const k = 'utUpdateRun', r = JSON.parse(localStorage.getItem(k)!); r.version = v!.replace(/^v/, ''); localStorage.setItem(k, JSON.stringify(r)); }, running);
  await page.reload();
  await expect(id(page, 'text')).toContainText('Updated to version');
  await expect(pop(page)).toBeHidden({ timeout: 6000 });
});

test('the PIN is asked only where the till asks for it, and a wrong one is said', async ({ page }) => {
  let body = '';
  await page.route('**/api/power/update', (r) => { body = r.request().postData() || ''; return r.fulfill({ status: 403, json: { data: null, error: { code: 'pin_invalid', message: 'Wrong PIN.' } } }); });
  await open(page, { via: 'power', pin: true });
  await id(page, 'go').click();
  await expect(id(page, 'error')).toContainText('PIN');
  expect(body).toBe('');
  await shot(page, 'pin');
  await id(page, 'pin').fill('1234');
  await id(page, 'pin').press('Enter');
  await expect(id(page, 'error')).toHaveText('Wrong PIN.');
  expect(body).toContain('manager_pin=1234');
  await expect(id(page, 'pin')).toHaveValue('');
});

test('Update and close: says the till is closed once it is gone', async ({ page }) => {
  await page.route('**/api/power/update', (r) => r.fulfill({ json: { data: { updating: true, version: '9.9.9', then: 'close' }, error: null } }));
  await status(page, [{ state: 'updating' }, { state: 'finishing', then: 'close' }, 'down'], '**/api/power/update-status');
  await open(page, { via: 'power' }, '/settings', { 'data-update-then': 'close' });
  await id(page, 'go').click();
  await expect(id(page, 'text')).toContainText('Closing the app');
  await expect(id(page, 'text')).toHaveText('The till is updated and closed.', { timeout: 15_000 });
});

test('Android: per cent, the installer, coming back without installing, and the permission', async ({ page }) => {
  await page.addInitScript(() => {
    const w = window as any; w.__n = 0; w.__o = 0;
    w.AndroidKiosk = { installUpdate: () => { w.__n++; }, openInstallPermissionSettings: () => { w.__o++; } };
  });
  await page.route('**/api/update/android-install', (r) => r.fulfill({ json: { data: { ok: true }, error: null } }));
  await open(page, { kind: 'android', via: 'android' });
  await id(page, 'go').click();
  await expect.poll(() => page.evaluate(() => (window as any).__n)).toBe(1);
  await tell(page, { state: 'downloading', percent: 40 });
  await expect(pop(page)).toContainText('40%');
  await tell(page, { state: 'installing', percent: 100 });
  await expect(id(page, 'text')).toContainText('Scan app');
  await shot(page, 'android-installer');
  await tell(page, { state: 'closed' });
  await expect(id(page, 'error')).toContainText('Nothing was changed');
  await shot(page, 'android-closed');
  await id(page, 'retry').click();
  await id(page, 'go').click();
  await expect.poll(() => page.evaluate(() => (window as any).__n)).toBe(2);
  await tell(page, { state: 'needs_permission' });
  await expect(id(page, 'text')).toContainText('Allow from this source');
  await shot(page, 'android-permission');
  await id(page, 'allow').click();
  expect(await page.evaluate(() => (window as any).__o)).toBe(1);
  await tell(page, { state: 'permission_granted' }); // goes on by itself
  await expect.poll(() => page.evaluate(() => (window as any).__n)).toBe(3);
  // A reload while the shell downloads: its next report brings the popup back.
  await tell(page, { state: 'downloading', percent: 60 });
  await page.reload();
  await tell(page, { state: 'downloading', percent: 61 });
  await expect(pop(page)).toContainText('61%');
});

// The first Android run, 2026-12-31. With "Display over other apps" allowed
// Android 12 and later install without a question.
test('Android will not ask: the popup does not say that it asks', async ({ page }) => {
  await page.addInitScript(() => { (window as any).AndroidKiosk = { installUpdate: () => {}, nightUpdateState: () => 'ready' }; });
  await page.route('**/api/update/android-install', (r) => r.fulfill({ json: { data: { ok: true }, error: null } }));
  await open(page, { kind: 'android', via: 'android', text: 'Install version 9.9.9 now? The till downloads it, then Android asks once: tap Update.' });
  await expect(id(page, 'text')).toHaveText('Install version 9.9.9 now? The till restarts, then this screen comes back by itself. Nobody can sell until then.');
  await id(page, 'go').click();
  for (const state of ['ready', 'installing']) {
    await tell(page, { state, percent: 100 });
    await expect(id(page, 'text')).toHaveText('Installing…');
  }
  await shot(page, 'android-silent');
  // Android may still ask after all: the sentence after a while is true both ways.
  await tell(page, { state: 'closed', error: 'timer' });
  await expect(id(page, 'text')).toContainText('If Android still asks');
});

test('Android: the till itself knows it was updated, and the app says it once', async ({ page }) => {
  let mark = '9.9.9@1798750000';
  await page.route((u) => u.pathname === '/settings', async (r) => {
    const res = await r.fetch();
    await r.fulfill({ response: res, body: (await res.text()).replace(/data-updated="[^"]*"/, `data-updated="${mark}"`) });
  });
  await page.goto('/settings');
  await expect(pop(page)).toBeHidden(); // another browser that looks at this till
  await page.addInitScript(() => { (window as any).AndroidKiosk = {}; });
  await page.reload();
  await expect(id(page, 'text')).toContainText('Updated to version');
  await expect(pop(page)).toBeHidden({ timeout: 6000 });
  await page.reload();
  await page.waitForTimeout(500);
  await expect(pop(page)).toBeHidden();
  mark = '9.9.9@1798760000'; // updated again later
  await page.reload();
  await expect(id(page, 'text')).toContainText('Updated to version');
});

test('store builds lead to the store and never start an install', async ({ page }) => {
  await open(page, { kind: 'play', via: '', version: '', url: 'https://play.google.com/store/apps/details?id=com.universaltill.pos', text: 'Google Play installs new versions of this app. Open it here to see if one is ready, then tap Update there.' });
  await expect(id(page, 'link')).toHaveText('Open Google Play');
  await expect(id(page, 'link')).toHaveAttribute('href', /play\.google\.com/);
  await expect(id(page, 'go')).toBeHidden();
  await shot(page, 'store-play');
});

test('first setup: the same popup, with nothing of the wizard sent', async ({ page }) => {
  let body: string | null = 'none';
  await page.route('**/api/setup/update-apply', (r) => { body = r.request().postData(); return r.fulfill({ status: 202, json: { data: { started: true, version: '9.9.9' }, error: null } }); });
  await status(page, [{ step: 'downloading', bytes_done: 1, bytes_total: 4 }], '**/api/setup/update-status');
  await page.goto('/settings');
  await plant(page, { 'data-update-open': 'setup', 'data-kind': 'install', 'data-version': '9.9.9', 'data-text': OFFER.text });
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect(pop(page)).toContainText('25%');
  expect(body || '').toBe('');
});

// --- the independent review of 2026-12-31 ----------------------------------

test('a till that hangs lets go after three minutes, by the clock', async ({ page }) => {
  await page.clock.install();
  await accept(page);
  let hang = false;
  await page.route('**/api/update/status', (r) => (hang ? undefined : r.fulfill({ json: { data: { running_version: '1.0.0', step: 'downloading', bytes_done: 1, bytes_total: 2 }, error: null } })));
  await open(page);
  await id(page, 'go').click();
  await expect(pop(page)).toContainText('50%');
  hang = true;
  for (let i = 0; i < 20; i++) await page.clock.runFor(11_000);
  await expect(id(page, 'error')).toContainText('does not answer');
  await expect(id(page, 'retry')).toBeVisible();
  expect(await page.evaluate(() => document.querySelectorAll('[inert]').length)).toBe(0);
});

test('a start that is never answered ends, and so does a silent Android shell', async ({ page }) => {
  await page.addInitScript(() => { (window as any).AndroidKiosk = { installUpdate: () => {} }; });
  await page.clock.install();
  await page.route('**/api/update/apply', () => undefined);
  await open(page);
  await id(page, 'go').click();
  await page.clock.runFor(61_000);
  await expect(id(page, 'retry')).toBeVisible();
  await id(page, 'close').click();

  await page.route('**/api/update/android-install', (r) => r.fulfill({ json: { data: { ok: true }, error: null } }));
  await page.unroute('**/api/update/offer?**');
  await page.route('**/api/update/offer?**', (r) => r.fulfill({ json: { data: { ...OFFER, kind: 'android', via: 'android' }, error: null } }));
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect(id(page, 'go')).toBeHidden();
  await page.clock.runFor(181_000);
  await expect(id(page, 'retry')).toBeVisible();
});

test('Android: the 12 second timer claims nothing and "Updated" can still come', async ({ page }) => {
  await page.addInitScript(() => { (window as any).AndroidKiosk = { installUpdate: () => {} }; });
  await page.clock.install();
  await page.route('**/api/update/android-install', (r) => r.fulfill({ json: { data: { ok: true }, error: null } }));
  await open(page, { kind: 'android', via: 'android' });
  await id(page, 'go').click();
  await tell(page, { state: 'downloading', percent: 99 });
  await tell(page, { state: 'installing', percent: 100 });
  await page.clock.runFor(12_500);
  await expect(id(page, 'text')).toContainText('If Android still asks');
  await expect(id(page, 'error')).toHaveText('');
  await expect(id(page, 'retry')).toBeVisible();
  await shot(page, 'android-still-open');
  const running = await pop(page).getAttribute('data-running');
  const keptRun = await page.evaluate(() => localStorage.getItem('utUpdateRun'));
  expect(keptRun).toContain('android');
  // The installer really went away without installing: now it is said.
  await tell(page, { state: 'closed' });
  await expect(id(page, 'error')).toContainText('Nothing was changed');
  // Or it did install, and the app opened again on the new version.
  await page.evaluate(([k, v]) => { const r = JSON.parse(k!); r.version = v!.replace(/^v/, ''); localStorage.setItem('utUpdateRun', JSON.stringify(r)); }, [keptRun, running]);
  await page.reload();
  await expect(id(page, 'text')).toContainText('Updated to version');
});

test('the old version came back: said as it is, not "up to date"', async ({ page }) => {
  await accept(page);
  const states: any[] = [{ step: 'installing' }];
  await status(page, states);
  await open(page);
  await id(page, 'go').click();
  await expect(id(page, 'text')).toHaveText('Installing…');
  states.splice(0, 1, 'down');
  await expect(id(page, 'text')).toHaveText('Restarting…');
  states.splice(0, 1, { step: 'idle' });
  await expect(id(page, 'error')).toContainText('still runs version 1.0.0');
  await expect(id(page, 'retry')).toBeVisible();
  await shot(page, 'old-version');
});

test('only while it downloads: "Stop, update later" gives the till back', async ({ page }) => {
  await accept(page);
  let stops = 0;
  await page.route('**/api/update/stop', (r) => { stops++; return r.fulfill(stops === 1 ? { status: 409, json: { data: null, error: 'busy' } } : { json: { data: { stopped: true }, error: null } }); });
  const states: any[] = [{ step: 'downloading', bytes_done: 1, bytes_total: 4, can_stop: true }];
  await status(page, states);
  await open(page);
  await id(page, 'go').click();
  await expect(id(page, 'stop')).toBeVisible();
  await expect(id(page, 'stop')).not.toBeFocused(); // a scanner's Enter must not stop it either
  await page.keyboard.press('Escape');
  await expect(pop(page)).toBeVisible();
  await shot(page, 'progress-stop');
  await id(page, 'stop').click(); // too late: the install had begun
  await expect.poll(() => stops).toBe(1);
  await expect(pop(page)).toBeVisible();
  await expect(id(page, 'stop')).toBeVisible();
  await id(page, 'stop').click();
  await expect(pop(page)).toBeHidden();
  // The page is freed on the dialog's close event, which comes just after it is hidden.
  await expect.poll(() => page.evaluate(() => [document.querySelectorAll('[inert]').length, localStorage.getItem('utUpdateRun')])).toEqual([0, null]);

  states.splice(0, 1, { step: 'installing', can_stop: false });
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect(id(page, 'text')).toHaveText('Installing…');
  await expect(pop(page).getByRole('button')).toHaveCount(0);
});

test('closed while the update waits: not opened on every page, and "Updated" still comes', async ({ page }) => {
  await accept(page);
  await status(page, [{ step: 'installing', waiting: 'The update is ready, but something is still open.' }]);
  await open(page);
  await id(page, 'go').click();
  await expect(id(page, 'text')).toContainText('still open');
  await shot(page, 'waiting');
  await id(page, 'close').click();
  await page.reload();
  await page.waitForLoadState('networkidle');
  await expect(pop(page)).toBeHidden();
  const running = await pop(page).getAttribute('data-running');
  await page.evaluate((v) => { const r = JSON.parse(localStorage.getItem('utUpdateRun')!); r.version = v!.replace(/^v/, ''); localStorage.setItem('utUpdateRun', JSON.stringify(r)); }, running);
  await page.reload();
  await expect(id(page, 'text')).toContainText('Updated to version');
});

test('Android: stopped, it stays away, and the next press asks the till again', async ({ page }) => {
  await page.addInitScript(() => { const w = window as any; w.__n = 0; w.AndroidKiosk = { installUpdate: () => { w.__n++; } }; });
  let asked = 0;
  await page.route('**/api/update/android-install', (r) => { asked++; return r.fulfill({ json: { data: { ok: true }, error: null } }); });
  await page.route('**/api/update/stop', (r) => r.fulfill({ json: { data: { stopped: true }, error: null } }));
  await open(page, { kind: 'android', via: 'android' });
  await id(page, 'go').click();
  await expect.poll(() => page.evaluate(() => (window as any).__n)).toBe(1);
  await tell(page, { state: 'downloading', percent: 10 });
  await id(page, 'stop').click();
  await expect(pop(page)).toBeHidden();
  await tell(page, { state: 'downloading', percent: 11 }); // the shell cannot stop its download
  await expect(pop(page)).toBeHidden();
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect.poll(() => page.evaluate(() => (window as any).__n)).toBe(2);
  expect(asked).toBe(2);
});

// Delta review: the page may load again between Stop and the next press.
test('Android: after Stop and a reload, the next press still asks the till', async ({ page }) => {
  await page.addInitScript(() => { const w = window as any; w.__n = 0; w.AndroidKiosk = { installUpdate: () => { w.__n++; } }; });
  let asked = 0;
  await page.route('**/api/update/android-install', (r) => { asked++; return r.fulfill({ json: { data: { ok: true }, error: null } }); });
  await page.route('**/api/update/stop', (r) => r.fulfill({ json: { data: { stopped: true }, error: null } }));
  await open(page, { kind: 'android', via: 'android' });
  await id(page, 'go').click();
  await expect.poll(() => asked).toBe(1);
  await tell(page, { state: 'downloading', percent: 10 });
  await id(page, 'stop').click();
  await expect(pop(page)).toBeHidden();
  await page.reload();
  await plant(page);
  await tell(page, { state: 'downloading', percent: 20 });
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect.poll(() => asked).toBe(2);
});

test('Android, first setup: Stop after a reload uses the route without a sign-in', async ({ page }) => {
  await page.addInitScript(() => { (window as any).AndroidKiosk = { installUpdate: () => {} }; });
  const stops: string[] = [];
  await page.route('**/api/setup/update-stop', (r) => { stops.push(r.request().postData() || 'stop'); return r.fulfill({ json: { data: { stopped: true }, error: null } }); });
  await page.route('**/api/update/stop', (r) => { stops.push('wrong route'); return r.fulfill({ status: 403, body: '' }); });
  await page.goto('/settings');
  await plant(page, { 'data-update-open': 'setup', 'data-kind': 'android', 'data-version': '9.9.9', 'data-text': OFFER.text });
  await page.locator('#planted').click();
  await id(page, 'go').click();
  await expect.poll(() => page.evaluate(() => localStorage.getItem('utUpdateRun'))).toContain('9.9.9');
  await page.reload();
  await tell(page, { state: 'downloading', percent: 20 });
  await id(page, 'stop').click();
  await expect(pop(page)).toBeHidden();
  expect(stops).toEqual(['resume=1', 'stop']);
});

const SIZES = [['1024x600', 1024, 600], ['1280x800', 1280, 800], ['1920x1200', 1920, 1200], ['phone', 360, 740]] as const;
for (const [name, width, height] of SIZES) for (const look of ['light', 'dark', 'rtl'] as const) {
  test(`fits the screen: ${name} ${look}`, async ({ page }) => {
    await page.setViewportSize({ width, height });
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await accept(page);
    const states: any[] = [{ step: 'downloading', bytes_done: 42_000_000, bytes_total: 100_000_000 }];
    await status(page, states);
    await page.route('**/api/update/offer?**', (r) => r.fulfill({ json: { data: OFFER, error: null } }));
    await page.goto('/');
    if (look === 'dark') await page.addStyleTag({ url: '/public/themes/dark.css' });
    if (look === 'rtl') await page.evaluate(() => { document.documentElement.dir = 'rtl'; });
    await plant(page);
    const fits = async (state: string) => {
      const b = (await pop(page).boundingBox())!;
      expect(b.x).toBeGreaterThanOrEqual(0); expect(b.y).toBeGreaterThanOrEqual(0);
      expect(b.x + b.width).toBeLessThanOrEqual(width); expect(b.y + b.height).toBeLessThanOrEqual(height);
      expect(await pop(page).evaluate((d) => d.scrollWidth <= d.clientWidth && d.scrollHeight <= d.clientHeight)).toBe(true);
      await shot(page, `${state}-${name}-${look}`);
    };
    await page.locator('#planted').click();
    await expect(id(page, 'go')).toBeVisible();
    await fits('ask');
    await id(page, 'go').click();
    await expect(pop(page)).toContainText('42%');
    await fits('progress');
    states.splice(0, 1, 'down');
    await expect(id(page, 'text')).toHaveText('Restarting…');
    await fits('restarting');
    states.splice(0, 1, { step: 'failed', error: 'The update could not be installed. Try again later.' });
    await expect(id(page, 'retry')).toBeVisible();
    await fits('failed');
  });
}
