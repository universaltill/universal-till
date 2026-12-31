import { test, expect, type Page } from '@playwright/test';
import { ADMIN_PIN, ensureOperator, resetBasketWithPIN, watchConsole, userIdByUsername } from './helpers';
const CASHIER_PIN = '135790';

// ut-docs#8118 follow-up: the rail's Power panel (Restart app / Close app /
// Turn off the device), next to Lock. Auth project only: the button lives in
// #session-chip, which renders only for a real session (see
// nav-rail-lock-reachable-1346.spec.ts for why this file imports `test`
// straight from @playwright/test).
//
// This spec NEVER lets an action through: restarting or closing the shared
// e2e till would take the rest of the run down. Every request here is a
// refusal (empty/wrong PIN, or a sale open, which is refused before the PIN
// is looked at), so the PIN flow, the inline refusal text and the
// "nothing was changed" outcome are all driven for real.

test.beforeEach(async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' }); // same as nav-rail-lock-reachable-1346
});

test.afterEach(async ({ page }) => {
  // Keep the shared auth till at the owner's default for following specs.
  await page.request.post('/api/settings/power-pin', { form: { value: '' } }).catch(() => undefined);
});

const powerBtn = (page: Page) => page.locator('[data-testid="nav-power"]');
const panel = (page: Page) => page.locator('#power-panel');

// The till's confirm ignores taps for a moment after it opens (double-tap guard).
async function confirmOk(page: Page) {
  await expect(page.locator('#ut-confirm[data-armed]')).toBeVisible();
  await page.locator('[data-testid="till-confirm-ok"]').click();
}

async function openPanel(page: Page) {
  await powerBtn(page).scrollIntoViewIfNeeded();
  await powerBtn(page).click();
  await expect(panel(page)).toBeVisible();
  await expect(page.locator('[data-testid="power-panel-content"]')).toBeVisible();
}

async function setPowerPIN(page: Page, value: string) {
  const res = await page.request.post('/api/settings/power-pin', { form: { value } });
  expect(res.status()).toBe(204);
}

test.describe('Power panel (ut-docs#8118 follow-up)', () => {
  test('the Power button sits under Lock; the panel opens non-modally and closes', async ({ page }) => {
    const assertClean = watchConsole(page);
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/settings');

    const lock = page.locator('.session-lock button.btn-lock');
    await expect(powerBtn(page)).toBeVisible();
    const lb = (await lock.boundingBox())!;
    const pb = (await powerBtn(page).boundingBox())!;
    expect(pb.y, 'Power sits below Lock').toBeGreaterThan(lb.y);

    await openPanel(page);
    // .show(), not showModal(): the status bar stays interactive and the
    // shared scrim, not the top layer, covers the page.
    expect(await panel(page).evaluate((el) => (el as HTMLDialogElement).matches(':modal'))).toBe(false);
    await expect(lock).toBeEnabled();

    // Only what this till can do is listed; restart always. The rest depends
    // on the machine the till runs on, so when drawn it must be visible:
    // - Close app is hidden under systemd (INVOCATION_ID set, as on a
    //   GitHub-hosted runner, whose runner service passes it on).
    // - Turn off the device needs Linux and a sudo that really allows
    //   `systemctl poweroff`. A hosted runner's user has passwordless sudo
    //   for everything, so the till correctly offers it there; elsewhere
    //   (macOS, or Linux without the grant, which ships OFF) it is absent.
    //   This spec never presses it.
    await expect(page.locator('[data-testid="power-restart"]')).toBeVisible();
    for (const id of ['power-close', 'power-off']) {
      if (await page.locator(`[data-testid="${id}"]`).count()) {
        await expect(page.locator(`[data-testid="${id}"]`)).toBeVisible();
      }
    }
    if (process.platform !== 'linux') {
      await expect(page.locator('[data-testid="power-off"]')).toHaveCount(0);
    }

    await page.locator('[data-testid="power-panel-close"]').click();
    await expect(panel(page)).toBeHidden();
    await openPanel(page);
    await page.keyboard.press('Escape');
    await expect(panel(page)).toBeHidden();
    assertClean();
  });

  test('PIN flow: an empty PIN and a wrong PIN are refused inline, nothing happens, the field is cleared', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    await resetBasketWithPIN(page.request, ADMIN_PIN); // a sale left open would refuse before the PIN is checked
    await page.goto('/settings');
    await openPanel(page);

    await page.locator('[data-testid="power-restart"]').click();
    await expect(page.locator('[data-testid="power-msg"]')).toContainText('Enter a manager PIN');

    const pin = page.locator('[data-testid="power-pin"]');
    await pin.fill('000000');
    await page.locator('[data-testid="power-restart"]').click();
    // The till's own confirm (UT.confirm), never a native dialog.
    await confirmOk(page);
    await expect(page.locator('[data-testid="power-msg"]')).toContainText('Incorrect PIN');
    await expect(pin).toHaveValue('');
    // Still up: the shared till answers (a restart would have dropped this).
    expect((await page.request.get('/healthz')).ok()).toBe(true);
  });

  test('a refusal while a sale is open shows its reason and changes nothing', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    const SKU = `PWR8118${Date.now().toString(36).toUpperCase()}`;
    const item = await page.request.post('/api/catalog/item', { form: { name: `Power8118 ${SKU}`, price: '150', sku: SKU } });
    expect(item.ok(), 'create catalog item').toBe(true);
    await page.goto('/');
    await page.waitForSelector('.pos-container');
    await page.locator('.scan-row input[name="code"]').fill(SKU);
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/pos/scan')),
      page.locator('.scan-row button[type=submit]').click(),
    ]);
    await expect(page.locator('#basket')).toContainText(SKU);

    await openPanel(page);
    // The sale refusal comes BEFORE the PIN is looked at, so even the right
    // PIN cannot get an action through while the sale is open.
    // Close app is only drawn where the process may close (see above).
    const actions = ['restart'];
    if (await page.locator('[data-testid="power-close"]').count()) actions.push('close');
    for (const action of actions) {
      await page.locator('[data-testid="power-pin"]').fill(ADMIN_PIN);
      await page.locator(`[data-testid="power-${action}"]`).click();
      await confirmOk(page);
      await expect(page.locator('[data-testid="power-msg"]')).toContainText('A sale is open');
      await expect(page.locator('[data-testid="power-pin"]')).toHaveValue('');
      await expect(page.locator(`[data-testid="power-${action}"]`)).toBeEnabled();
    }
    expect((await page.request.get('/healthz')).ok()).toBe(true);
    await resetBasketWithPIN(page.request, ADMIN_PIN); // leave the shared till empty
  });

  test('unset setting means no PIN for this shop; signed-in staff can start an action', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, '');
    await page.route('**/api/power/restart', (route) => route.fulfill({ json: { data: { restarting: true }, error: null } }));
    await page.goto('/settings');
    await powerBtn(page).click();
    await expect(page.getByTestId('power-pin')).toHaveCount(0);
    await page.getByTestId('power-restart').click();
    await confirmOk(page);
    await expect(page.getByTestId('power-msg')).toContainText('Restarting the app');
  });

  test('wrong PIN refusal stays visible above a simulated open keyboard', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    await page.setViewportSize({ width: 800, height: 1280 });
    await page.goto('/settings');
    await powerBtn(page).click();
    await page.evaluate(() => {
      document.body.classList.add('osk-padded');
      document.body.style.setProperty('--osk-reserved-height', '560px');
    });
    await page.getByTestId('power-pin').fill('000000');
    await page.getByTestId('power-restart').click();
    await confirmOk(page);
    const msg = page.getByTestId('power-msg');
    await expect(msg).toContainText('Incorrect PIN');
    const box = (await msg.boundingBox())!;
    expect(box.y).toBeGreaterThanOrEqual(0);
    expect(box.y + box.height).toBeLessThanOrEqual(720);
  });

  test('cashier PIN gets the specific authorization refusal', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    const username = `powercash${Date.now().toString(36)}`;
    expect((await page.request.post('/api/users', { form: { username, display_name: 'Power cashier', role: 'cashier' } })).ok()).toBe(true);
    await page.goto('/users');
    const id = await userIdByUsername(page, username);
    expect((await page.request.post(`/api/users/${id}/pin`, { form: { pin: CASHIER_PIN } })).ok()).toBe(true);
    await page.goto('/settings');
    await powerBtn(page).click();
    await page.getByTestId('power-pin').fill(CASHIER_PIN);
    await page.getByTestId('power-restart').click();
    await confirmOk(page);
    await expect(page.getByTestId('power-msg')).toHaveText("This PIN is right, but this person may not close the till. Use a manager's PIN.");
  });

  test('manager PIN and Enter start Close app through the same confirmation', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    let body = '';
    await page.route('**/api/power/close', async (route) => {
      body = route.request().postData() || '';
      await route.fulfill({ json: { data: { closing: true, mechanism: 'process' }, error: null } });
    });
    await page.goto('/settings');
    await powerBtn(page).click();
    await expect(page.getByTestId('power-pin')).toBeVisible(); // the panel's content loads after the press
    // Hosted runners may supervise the app and omit Close app. Add an
    // equivalent offered action so the test never stops the shared server.
    await page.evaluate(() => {
      const actions = document.querySelector('#power-panel-content .power-actions')!;
      const button = document.createElement('button');
      button.type = 'button'; button.className = 'btn power-action';
      button.dataset.powerAction = 'close'; button.dataset.testid = 'power-close';
      button.dataset.confirmQ = 'Close the app now?'; button.dataset.confirmOk = 'Close now';
      button.innerHTML = '<span data-power-label>Close app</span>';
      actions.append(button);
    });
    const pin = page.getByTestId('power-pin');
    await pin.fill(ADMIN_PIN);
    await pin.press('Enter');
    await expect(page.locator('#ut-confirm[data-armed]')).toBeVisible();
    await page.getByTestId('till-confirm-ok').click();
    await expect(page.getByTestId('power-msg')).toContainText('Closing the app');
    expect(body).toContain(`manager_pin=${ADMIN_PIN}`);
  });

  test('self-order customer pages carry no Power button and no panel (same rule as Lock)', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    const r = await page.goto('/self-order');
    expect(r!.status()).toBe(200);
    expect(page.url()).toContain('/self-order');
    await expect(powerBtn(page)).toHaveCount(0);
    await expect(page.locator('#power-panel')).toHaveCount(0);
    await expect(page.locator('.session-lock')).toHaveCount(0);
  });

  test('RTL: the panel mirrors with logical properties and stays inside the viewport', async ({ page }) => {
    await ensureOperator(page);
    await setPowerPIN(page, 'on');
    await page.setViewportSize({ width: 1024, height: 600 });
    try {
      await page.goto('/settings?lang=fa');
      await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
      await openPanel(page);
      const box = (await panel(page).boundingBox())!;
      expect(box.x).toBeGreaterThanOrEqual(0);
      expect(box.x + box.width).toBeLessThanOrEqual(1024);
      expect(box.y).toBeGreaterThanOrEqual(0);
      expect(box.y + box.height).toBeLessThanOrEqual(600);
      // Text starts at the inline-start edge (right in RTL).
      const align = await page.locator('.power-actions .btn').first().evaluate((el) => getComputedStyle(el).textAlign);
      expect(['start', 'right']).toContain(align);
    } finally {
      // The language sticks to the till: reset it even when an assert failed,
      // or every later spec runs in Persian.
      await page.goto('/settings?lang=en');
    }
  });
});
