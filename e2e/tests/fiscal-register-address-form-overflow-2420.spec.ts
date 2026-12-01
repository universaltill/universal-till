import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, clickThenReload } from './helpers';

// ut-docs#2420: found while writing e2e coverage for ut-docs#2186's
// record_dialog work (ut-docs#2403) -- real, reproduced, unrelated to that
// dialog. The per-location address-edit form (.users-inline in
// web/ui/pages/fiscal_register.html) has no intrinsic ability to shrink;
// once its location group also renders a table with a real row, the
// whole document overflows horizontally by ~184px at the 360px floor
// (an empty group -- heading + address form, no rows, no table -- never
// reaches this). Same measurement approach as
// catalog-tax-codes-standalone-overflow-2113.spec.ts (scrollWidth vs
// clientWidth, not trusting the CSS by eye). Reuses this page's own
// createRegister/createLocation/createFiscalEntry helpers, same shape as
// fiscal-register-record-dialog-2186.spec.ts.

const DIALOG = '#fiscal-register-dialog';
const FORM = '#fiscal-register-form';
const REGISTER_SELECT = `${FORM} select[name="register_id"]`;

async function createRegister(page: Page, name: string, locationLabel?: string): Promise<void> {
  await page.goto('/registers');
  await page.locator('#registers-new').click();
  const dlg = page.locator('#register-dialog');
  await expect(dlg).toBeVisible();
  await page.locator('#register-form input[name="name"]').fill(name);
  if (locationLabel) {
    await page.locator('#register-form select[name="location_id"]').selectOption({ label: locationLabel });
  }
  await clickThenReload(page, () => dlg.locator('.record-dialog-save').click());
  await page.waitForLoadState('networkidle');
}

async function createLocation(page: Page, name: string): Promise<void> {
  await page.goto('/locations');
  await page.locator('#locations-new').click();
  const dlg = page.locator('#location-dialog');
  await expect(dlg).toBeVisible();
  await page.locator('#location-form input[name="name"]').fill(name);
  await clickThenReload(page, () => dlg.locator('.record-dialog-save').click());
  await page.waitForLoadState('networkidle');
}

async function createFiscalEntry(page: Page, registerLabel: string, easSerial: string): Promise<void> {
  await page.goto('/fiscal-register');
  await page.locator('#fiscalregister-new').click();
  const dlg = page.locator(DIALOG);
  await expect(dlg).toBeVisible();
  await page.locator(REGISTER_SELECT).selectOption({ label: registerLabel });
  await page.locator(`${FORM} input[name="eas_software"]`).fill('E2E Software');
  await page.locator(`${FORM} input[name="eas_serial"]`).fill(easSerial);
  await page.locator(`${FORM} input[name="tse_serial"]`).fill('TSE-' + easSerial);
  await page.locator(`${FORM} input[name="tse_certification_id"]`).fill('CERT-' + easSerial);
  await page.locator(`${FORM} input[name="tse_type"]`).fill('Cloud-TSE');
  await page.locator(`${FORM} input[name="acquired_on"]`).fill('2020-01-01');
  await clickThenReload(page, () => page.locator(`${DIALOG} .record-dialog-save`).click());
  await page.waitForLoadState('networkidle');
}

test.describe('fiscal-register per-location address form stays inside the viewport at phone width (ut-docs#2420)', () => {
  test('/fiscal-register never needs horizontal document scroll at 360x800 once a location group has an entry', async ({ page }) => {
    const assertClean = watchConsole(page);
    const locationName = 'E2E Overflow Location ' + Date.now();
    const regName = 'E2E Overflow Till ' + Date.now();
    const serial = 'OVERFLOW-' + Date.now();

    await createLocation(page, locationName);
    await createRegister(page, regName, locationName);
    await createFiscalEntry(page, regName, serial);

    await page.setViewportSize({ width: 360, height: 800 });
    await page.goto('/fiscal-register');
    // The row (and its group's address-edit form) must actually be on
    // screen for this repro -- an empty group never overflowed.
    await expect(page.locator('#fiscal-register-groups .entry-row', { hasText: serial })).toBeVisible();
    await expect(page.locator('.fiscal-register-group .users-inline').first()).toBeVisible();

    const overflow = await page.evaluate(() => ({
      scrollWidth: document.documentElement.scrollWidth,
      clientWidth: document.documentElement.clientWidth,
    }));
    expect(
      overflow.scrollWidth,
      `document is ${overflow.scrollWidth - overflow.clientWidth}px wider than the viewport ` +
        `(scrollWidth=${overflow.scrollWidth}, clientWidth=${overflow.clientWidth})`,
    ).toBeLessThanOrEqual(overflow.clientWidth);

    // The address form's own box must not be wider than the viewport
    // either -- it wraps rather than merely being clipped by some
    // ancestor's overflow:hidden.
    const formWidth = await page.evaluate(() => {
      const form = document.querySelector('.fiscal-register-group .users-inline');
      return form ? form.getBoundingClientRect().width : null;
    });
    expect(formWidth).not.toBeNull();
    expect(formWidth!).toBeLessThanOrEqual(360);

    assertClean();
  });

  test('/users role row is unaffected (ut-docs#898 regression guard)', async ({ page }) => {
    // ut-docs#2420's fix is deliberately scoped to
    // .fiscal-register-group .users-inline, not the shared .users-inline
    // class -- a bare flex-wrap: wrap on .users-inline itself was already
    // tried and reverted because it made the /users role-select +
    // "Change role" row wrap even at full desktop width (ut-docs#898).
    // Since ut-docs#7495 the /users PIN/role forms live in the record dialog
    // (#user-dialog) and no longer carry .users-inline: the role row is
    // form[data-user-op="role"] with select.users-role-pick. The intent is
    // unchanged: at 1280x800 nothing about the role row is forced to wrap
    // or spill: the select + "Change role" button fit the dialog and the page
    // has no horizontal overflow.
    const assertClean = watchConsole(page);
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/users');
    // No .users-inline remains on /users, so the #2420 scoping cannot leak here.
    await expect(page.locator('#users-region .users-inline, #user-dialog .users-inline')).toHaveCount(0);
    // Create a throwaway user (the seeded operator's own role is not
    // changeable by themselves), then open its edit dialog.
    const username = `test-7495-r898-${Date.now().toString(36)}`;
    await page.locator('#users-new').click();
    await page.locator('#user-form input[name="username"]').fill(username);
    await page.locator('#user-form input[name="display_name"]').fill('Role 898');
    await page.locator('#user-dialog .record-dialog-save').click();
    const userRow = page.locator('#users-table tr.user-row', { hasText: username }).first();
    await expect(userRow).toHaveCount(1);
    await expect(page.locator('#user-dialog')).not.toHaveAttribute('open', '');
    await userRow.locator('[data-record-edit]').click();
    const dlg = page.locator('#user-dialog');
    await expect(dlg).toHaveAttribute('open', '');
    const roleForm = dlg.locator('form[data-user-op="role"]');
    await expect(roleForm).toBeVisible();
    const g = await roleForm.evaluate((el: HTMLElement) => {
      const sel = el.querySelector('select')!.getBoundingClientRect();
      const btn = el.querySelector('button')!.getBoundingClientRect();
      const d = document.getElementById('user-dialog')!;
      return { selTop: sel.top, selBottom: sel.bottom, btnTop: btn.top, btnBottom: btn.bottom,
               btnRight: btn.right, dlgRight: d.getBoundingClientRect().right,
               dlgScroll: d.scrollWidth, dlgClient: d.clientWidth };
    });
    // The dialog stacks label+select above the button by design (no flex row
    // left to wrap); what must hold is that both stay inside the dialog.
    expect(g.btnRight).toBeLessThanOrEqual(g.dlgRight);
    expect(g.dlgScroll).toBeLessThanOrEqual(g.dlgClient);
    const overflow = await page.evaluate(() => ({
      s: document.documentElement.scrollWidth, c: document.documentElement.clientWidth }));
    expect(overflow.s).toBeLessThanOrEqual(overflow.c);
    assertClean();
  });

  test('#2420 wrap stays scoped: a .users-inline outside .fiscal-register-group keeps nowrap at desktop and phone width', async ({ page }) => {
    // /users no longer renders .users-inline (ut-docs#7495); the leak guard moves to the
    // /kitchen-stations item search form (rendered once a station exists). If the #2420 rule
    // loses its .fiscal-register-group scope (the reverted ut-docs#898 regression), the phone-width check flips to "wrap".
    const assertClean = watchConsole(page);
    const created = await page.request.post('/api/kitchen-stations', {
      form: { name: `test-7495-station-${Date.now()}`, destination_type: 'printer', printer_address: '127.0.0.1:9100' },
      maxRedirects: 0,
    });
    expect([200, 303]).toContain(created.status());
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto('/kitchen-stations');
    const searchForm = page.locator('form.users-inline[action="/kitchen-stations"]');
    await expect(searchForm).toBeVisible();
    expect(await searchForm.evaluate((el) => el.closest('.fiscal-register-group'))).toBeNull();
    expect(await searchForm.evaluate((el) => getComputedStyle(el).flexWrap)).toBe('nowrap');
    // The #2420 rule only exists inside @media (max-width: 480px), so the leak can only show
    // at phone width: re-check there (this is the assertion that flips if the scope is lost).
    await page.setViewportSize({ width: 400, height: 800 });
    expect(await searchForm.evaluate((el) => getComputedStyle(el).flexWrap)).toBe('nowrap');
    assertClean();
  });
});
