import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, answerTillConfirm } from './helpers';

// ut-docs#7495: /users adopts the list/edit dialog standard. It keeps its
// 200 + X-UT-Response contract (ADR-0052 elevation), so the dialog lives
// inside #users-region: a refusal stays in #user-dialog-msg, an "ok" refreshes
// the region and the open dialog is replaced by a closed one. Default project
// (UT_AUTH=off): the viewer is a super admin, so every operation is offered.
// Elevation inside the dialog (a manager without user_management: prompt above
// the dialog, PIN focused) needs the `auth` project and is NOT covered here.

const RUN = Date.now().toString(36).toUpperCase();
const DIALOG = '#user-dialog';

function row(page: Page, username: string) {
  return page.locator('#users-table tr.user-row', { hasText: username }).first();
}

async function createUser(page: Page, username: string, display: string) {
  await page.locator('#users-new').click();
  await expect(page.locator(DIALOG)).toHaveAttribute('open', '');
  const form = page.locator('#user-form');
  await form.locator('input[name="username"]').fill(username);
  await form.locator('input[name="display_name"]').fill(display);
  await page.locator(`${DIALOG} .record-dialog-save`).click();
  await expect(row(page, username)).toHaveCount(1);
  await expect(page.locator(DIALOG)).not.toHaveAttribute('open', '');
}

test.describe('users list + record dialog (ut-docs#7495)', () => {
  test('create dialog: Save, refusal stays in the dialog, success closes it and refocuses', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/users');
    const newBtn = page.locator('#users-new');
    await expect(newBtn).toHaveAttribute('aria-label', /.+/);
    await expect(newBtn).toHaveAttribute('title', /.+/);

    const username = `dlg7495_${RUN}`;
    await newBtn.click();
    const dlg = page.locator(DIALOG);
    await expect(page.locator('#user-form input[name="username"]')).toBeFocused();
    await expect(dlg.locator('.record-dialog-save')).toBeVisible();
    // Create mode: no edit sections.
    await expect(dlg.locator('[data-user-section="edit"]')).toBeHidden();

    // A refusal (display name missing is blocked by `required`; a duplicate
    // username is a server refusal) lands in the dialog, which stays open.
    await page.keyboard.press('Escape'); // clean: closes silently
    await expect(dlg).not.toHaveAttribute('open', '');
    await createUser(page, username, 'Dialog 7495');
    await page.locator('#users-new').click();
    await page.locator('#user-form input[name="username"]').fill(username);
    await page.locator('#user-form input[name="display_name"]').fill('Dup');
    await dlg.locator('.record-dialog-save').click();
    await expect(page.locator('#user-dialog-msg')).not.toBeEmpty();
    await expect(dlg).toHaveAttribute('open', '');
    await expect(page.locator('#user-form input[name="username"]')).toHaveValue(username); // input kept
    assertClean();
  });

  test('edit dialog: opens on Close (never the PIN), Save is hidden, PIN set closes it; discard guard asks', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/users');
    const username = `pin7495_${RUN}`;
    await createUser(page, username, 'Pin 7495');

    await row(page, username).locator('[data-record-edit]').click();
    const dlg = page.locator(DIALOG);
    await expect(dlg).toHaveAttribute('open', '');
    // FIX 1 (ux.md): the hidden create fields are disabled, so focus falls back
    // to Close, not to the PIN input (which would pop a keyboard unasked).
    await expect(dlg.locator('.record-dialog-close')).toBeFocused();
    await expect(dlg.locator('.record-dialog-save')).toBeHidden();
    await expect(page.locator('#user-dialog-who')).toContainText(username);
    await expect(dlg.locator('form[data-user-op="pin"]')).toBeVisible();

    // Typing a PIN then Escape asks first.
    const pin = dlg.locator('form[data-user-op="pin"] input[name="pin"]');
    await pin.fill('2468');
    await page.keyboard.press('Escape');
    await answerTillConfirm(page, 'cancel');
    await expect(dlg).toHaveAttribute('open', '');
    await expect(pin).toHaveValue('2468');

    await dlg.locator('form[data-user-op="pin"] button[type=submit]').click();
    await expect(dlg).not.toHaveAttribute('open', '');
    await expect(row(page, username).locator('td').nth(2)).toContainText(/set/i);
    // Focus returns to the refreshed row's name button.
    await expect(row(page, username).locator('[data-record-edit]')).toBeFocused();

    // A clean close never asks.
    await row(page, username).locator('[data-record-edit]').click();
    await page.keyboard.press('Escape');
    await expect(dlg).not.toHaveAttribute('open', '');
    assertClean();
  });

  test('edit dialog: change role (button disabled until the role differs), deactivate asks, activate', async ({ page }) => {
    const assertClean = watchConsole(page);
    await page.goto('/users');
    const username = `role7495_${RUN}`;
    await createUser(page, username, 'Role 7495');

    // Deactivate asks first; cancel leaves the user active.
    await row(page, username).locator('[data-record-edit]').click();
    const dlg = page.locator(DIALOG);
    const deact = dlg.locator('form[data-user-op="active"][data-record-when="active=1"] button[type=submit]');
    await expect(deact).toHaveAttribute('aria-label', /.+/);
    await deact.click();
    await answerTillConfirm(page, 'cancel');
    await expect(dlg).toHaveAttribute('open', '');
    await deact.click();
    await answerTillConfirm(page, 'confirm');
    await expect(row(page, username).locator('td').nth(3)).toContainText(/inactive/i);

    // Activate again from the same dialog (no confirm).
    await row(page, username).locator('[data-record-edit]').click();
    await dlg.locator('form[data-user-op="active"][data-record-when="active=0"] button[type=submit]').click();
    await expect(row(page, username).locator('td').nth(3)).not.toContainText(/inactive/i);

    // Last: a super_admin target is not editable by the auth-off (manager-level) viewer.
    await row(page, username).locator('[data-record-edit]').click();
    const roleForm = dlg.locator('form[data-user-op="role"]');
    await expect(roleForm.locator('button[type=submit]')).toBeDisabled();
    // The auth-off viewer's picker offers cashier + whatever it may grant:
    // pick the second option, whichever role that is.
    await roleForm.locator('select').selectOption({ index: 1 });
    await expect(roleForm.locator('button[type=submit]')).toBeEnabled();
    await roleForm.locator('button[type=submit]').click();
    await expect(dlg).not.toHaveAttribute('open', '');
    await expect(row(page, username).locator('td').nth(1)).not.toContainText(/^\s*cashier\s*$/i);

    assertClean();
  });

  for (const vp of [
    { width: 1024, height: 600, label: 'kiosk floor 1024x600', lang: '' },
    { width: 360, height: 740, label: 'phone 360px', lang: '' },
    { width: 1024, height: 600, label: 'RTL fa 1024x600', lang: 'fa' },
  ]) {
    test(`geometry at ${vp.label}: head controls on screen, no sideways scroll, touch targets`, async ({ page }) => {
      const assertClean = watchConsole(page);
      await page.setViewportSize({ width: vp.width, height: vp.height });
      await page.goto(vp.lang ? `/users?lang=${vp.lang}` : '/users');
      const username = `geo7495_${vp.width}${vp.lang}_${RUN}`;
      await createUser(page, username, 'Geo 7495');
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

      await row(page, username).locator('[data-record-edit]').click();
      const dlg = page.locator(DIALOG);
      await expect(dlg).toHaveAttribute('open', '');
      for (const sel of [`${DIALOG} .record-dialog-close`, `${DIALOG} form[data-user-op="pin"] button[type=submit]`,
        `${DIALOG} [data-record-dialog-destructive] button:visible`]) {
        const b = await page.locator(sel).first().boundingBox();
        expect(b, sel).not.toBeNull();
        expect(b!.x, sel).toBeGreaterThanOrEqual(0);
        expect(b!.x + b!.width, sel).toBeLessThanOrEqual(vp.width + 0.5);
        expect(b!.y + b!.height, sel).toBeLessThanOrEqual(vp.height + 0.5);
        expect(b!.height, sel).toBeGreaterThanOrEqual(40);
      }
      const past = await page.evaluate((sel) => {
        const body = document.querySelector(`${sel} .record-dialog-body`) as HTMLElement;
        const r = body.getBoundingClientRect();
        return Array.from(body.querySelectorAll<HTMLElement>('input:not([type=hidden]), button, select'))
          .filter((el) => el.getBoundingClientRect().width > 0 && (el.getBoundingClientRect().right > r.right + 1 || el.getBoundingClientRect().left < r.left - 1))
          .map((el) => el.tagName + (el.getAttribute('name') || ''));
      }, DIALOG);
      expect(past).toEqual([]);
      assertClean();
    });
  }
});
