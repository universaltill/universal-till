import { test, expect, type Page } from '@playwright/test';

// ut-docs#9054: on Android the first setup asks for what a silent night update
// needs. The Android shell is a stub here; own till that stays at first boot.
const SHOTS = process.env.UT_E2E_SHOTS;

async function androidShell(page: Page, state: string) {
  await page.addInitScript((first) => {
    const w = window as any;
    w.__state = first; w.__calls = [];
    w.AndroidKiosk = {
      nightUpdateState: () => w.__state,
      openReopenSettings: () => w.__calls.push('reopen'),
      openInstallPermissionSettings: () => w.__calls.push('install'),
      openAppInfo: () => w.__calls.push('info'),
    };
  }, state);
}
const back = (page: Page, state: string) => page.evaluate((s) => {
  (window as any).__state = s;
  document.dispatchEvent(new Event('visibilitychange'));
}, state);
const next = (page: Page, n: number) => page.locator(`[data-step="${n}"] [data-next]`);

for (const size of [{ width: 800, height: 1280 }, { width: 1280, height: 800 }]) {
  test(`Android setup asks, helps with the grey switch and sees the permission (${size.width}x${size.height})`, async ({ page }) => {
    await page.setViewportSize(size);
    await androidShell(page, 'needs_reopen');
    await page.goto('/setup?lang=en');
    await next(page, 1).click();
    const step = page.locator('[data-step="10"]');
    await expect(step).toBeVisible();
    await expect(step.locator('h1')).toHaveText('Let this till update itself at night');
    await expect(next(page, 10)).toHaveText('Later');
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-${size.width}.png` });

    await step.getByRole('button', { name: 'Open Android settings' }).click();
    await back(page, 'needs_reopen'); // the switch was grey
    await expect(step.locator('li').first()).toBeVisible();
    for (const b of [next(page, 10), step.getByRole('button', { name: 'Open App info' })]) await expect(b).toBeInViewport({ ratio: 1 });
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-grey-${size.width}.png` });
    await step.getByRole('button', { name: 'Open App info' }).click();

    await back(page, 'needs_install');
    await expect(step).toContainText('Allow from this source');
    await expect(step.locator('details')).toBeHidden();
    await step.getByRole('button', { name: 'Open Android settings' }).click();
    expect(await page.evaluate(() => (window as any).__calls)).toEqual(['reopen', 'info', 'install']);

    // No event at all (split screen): the page still notices.
    await page.evaluate(() => { (window as any).__state = 'ready'; });
    await expect(step).toContainText('Night updates are on.');
    await expect(next(page, 10)).toHaveText('Next');
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-ready-${size.width}.png` });
    await next(page, 10).click();
    await expect(page.locator('[data-step="2"]')).toBeVisible();
    await expect(page.locator('input[name=night_update_asked]')).toHaveValue('1');
  });
}

test('Later goes on, also offline', async ({ page, context }) => {
  await androidShell(page, 'needs_reopen');
  await page.goto('/setup?lang=en');
  await context.setOffline(true);
  await next(page, 1).click();
  await next(page, 10).click();
  await expect(page.locator('[data-step="2"]')).toBeVisible();
  await context.setOffline(false);
});

for (const [name, state] of [['no Android shell', null], ['a store build', ''], ['an old Android', 'unsupported'], ['nothing missing', 'ready']] as const) {
  test(`the step is not shown: ${name}`, async ({ page }) => {
    if (state !== null) await androidShell(page, state);
    await page.goto('/setup?lang=en');
    await next(page, 1).click();
    await expect(page.locator('[data-step="2"]')).toBeVisible();
    await expect(page.locator('[data-step="10"]')).toBeHidden();
    await expect(page.locator('input[name=night_update_asked]')).toHaveValue('0');
  });
}

for (const lang of ['en', 'ar']) {
  test(`the step fits 360 px with long words (${lang})`, async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await androidShell(page, 'needs_reopen');
    await page.goto(`/setup?lang=${lang}`);
    await next(page, 1).click();
    const step = page.locator('[data-step="10"]');
    await expect(step).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('dir', lang === 'ar' ? 'rtl' : 'ltr');
    // The translations come later: stand in words as long as German makes them.
    await step.evaluate((el) => {
      el.querySelector('h1')!.textContent = 'Automatische Nachtaktualisierung dieser Kasse erlauben';
      el.querySelector('[data-night-message]')!.textContent = 'Universal Till auswählen und „Über anderen Apps einblenden“ einschalten (auf manchen Tablets „Im Vordergrund anzeigen“).';
      el.querySelector('[data-night-open]')!.textContent = 'Android-Berechtigungseinstellungen öffnen';
      el.querySelector('[data-night-info]')!.textContent = 'Anwendungsinformationen öffnen';
      el.querySelector('details')!.open = true;
      el.querySelectorAll('li').forEach((li) => { li.textContent = '„Eingeschränkte Einstellungen zulassen“ in den Anwendungsinformationen antippen.'; });
    });
    const out = await step.evaluate((el) => {
      const w = document.documentElement.clientWidth;
      const bad = [...el.querySelectorAll('*')].filter((e) => {
        const b = e.getBoundingClientRect();
        return b.width > 0 && (b.left < -0.5 || b.right > w + 0.5 || e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== 'inline');
      }).map((e) => `${e.tagName} ${e.textContent!.trim().slice(0, 30)}`);
      return { bad, page: document.documentElement.scrollWidth - w };
    });
    if (SHOTS) await page.screenshot({ path: `${SHOTS}/setup-360-${lang}.png`, fullPage: true });
    expect(out).toEqual({ bad: [], page: 0 });
  });
}

// First Android run of the update popup, 2026-12-31: /setup never loads
// ut-motion.js, so nothing showed the grey layer behind the popup and the
// wizard could still be pressed while the popup asked. On the real first-run
// page (run-till-firstrun.sh): the other popup tests use /settings.
test('first setup: the wizard behind the update popup is grey and cannot be pressed', async ({ page }) => {
  await page.goto('/setup');
  await page.evaluate(() => {
    const b = document.createElement('button');
    b.id = 'planted'; b.type = 'button'; b.textContent = 'Update';
    b.style.cssText = 'position:fixed;inset-block-start:0;inset-inline-start:0;z-index:400';
    for (const [k, v] of Object.entries({ open: 'setup', kind: 'android', version: '9.9.9', text: 'Install version 9.9.9 now?' })) {
      b.setAttribute(k === 'open' ? 'data-update-open' : `data-${k}`, v);
    }
    document.body.appendChild(b);
  });
  const scrim = page.locator('#ut-scrim');
  await expect(scrim).toBeHidden();
  await page.locator('#planted').click();
  await expect(page.getByTestId('update-later')).toBeVisible();
  await expect(scrim).toBeVisible();
  // What a finger beside the popup lands on.
  expect(await page.evaluate(() => document.elementFromPoint(4, 4)!.id)).toBe('ut-scrim');
  await page.getByTestId('update-later').click();
  await expect(page.getByTestId('update-progress')).toBeHidden();
  await expect(scrim).toBeHidden();
  // Escape is "Not now" here too, although this page has no ut-motion.js.
  await page.locator('#planted').click();
  await expect(page.getByTestId('update-later')).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(page.getByTestId('update-progress')).toBeHidden();
  await expect(scrim).toBeHidden();
});
