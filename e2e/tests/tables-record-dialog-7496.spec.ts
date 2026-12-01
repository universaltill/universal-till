import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { watchConsole, deactivateAllTables, createTable, clickThenReload, answerTillConfirm } from './helpers';

// ut-docs#7496: /tables adopts the list/edit dialog standard. Create / edit /
// deactivate are in #table-dialog (success = HX-Redirect to /tables, a refusal
// stays in the dialog); QR and Free table stay on the row (operational, not
// editing). Tap-to-place is covered in tables-tap-to-add-1025.spec.ts. Real
// touch hardware and an occupied table held by a foreign till are NOT covered.

const DIALOG = '#table-dialog';

function row(page: Page, label: string) {
  return page.locator('#tables-table tr.table-row', { hasText: label }).first();
}

test.describe('tables list + record dialog (ut-docs#7496)', () => {
  test('+ opens the dialog in create mode; create, edit and deactivate round-trip', async ({ page }) => {
    const assertClean = watchConsole(page);
    await deactivateAllTables(page);
    const newBtn = page.locator('#tables-new');
    await expect(newBtn).toHaveAttribute('aria-label', /.+/);
    await expect(newBtn).toHaveAttribute('title', /.+/);
    await newBtn.click();
    const dlg = page.locator(DIALOG);
    await expect(dlg).toHaveAttribute('open', '');
    await expect(page.locator('#table-form input[name="label"]')).toBeFocused();
    await expect(page.locator('#table-help-new')).toBeVisible();
    await expect(page.locator('#table-form input[name="pos_x"]')).toHaveValue('');
    await page.keyboard.press('Escape');
    await expect(dlg).not.toHaveAttribute('open', '');

    await createTable(page, 'E2E Dlg 7496');
    await expect(row(page, 'E2E Dlg 7496')).toHaveCount(1);

    // Edit: row tap prefills; rename saves.
    await row(page, 'E2E Dlg 7496').locator('[data-record-edit]').click();
    await expect(dlg).toHaveAttribute('open', '');
    await expect(page.locator('#table-form input[name="label"]')).toHaveValue('E2E Dlg 7496');
    await expect(page.locator('#table-form input[name="seat_count"]')).toHaveValue('4');
    await expect(page.locator('#table-help-new')).toBeHidden();
    await page.locator('#table-form input[name="label"]').fill('E2E Dlg 7496 B');
    await clickThenReload(page, () => dlg.locator('.record-dialog-save').click());
    await expect(row(page, 'E2E Dlg 7496 B')).toHaveCount(1);

    // Deactivate asks first, then the row reads inactive.
    await row(page, 'E2E Dlg 7496 B').locator('[data-record-edit]').click();
    await dlg.locator('form[data-record-when="active=1"] button[type=submit]').click();
    await answerTillConfirm(page, 'confirm');
    await expect(page.locator('#tables-table')).toContainText('E2E Dlg 7496 B');
    await expect(row(page, 'E2E Dlg 7496 B')).toHaveAttribute('data-field-active', '0');
    await deactivateAllTables(page);
    assertClean();
  });

  test('a refusal (name too long) stays in the dialog with the input kept', async ({ page }) => {
    // No console-error check: the 400 refusal is logged by the browser by design.
    await page.goto('/tables');
    await page.locator('#tables-new').click();
    // maxlength=64 stops the browser; post the over-long value from the page so
    // the SERVER refusal path (400 fragment into #table-dialog-msg) is the one tested.
    const long = 'x'.repeat(80);
    await page.locator('#table-form input[name="label"]').evaluate((el: HTMLInputElement, v) => {
      el.removeAttribute('maxlength'); el.value = v;
    }, long);
    await page.locator(`${DIALOG} .record-dialog-save`).click();
    await expect(page.locator('#table-dialog-msg')).not.toBeEmpty();
    await expect(page.locator(DIALOG)).toHaveAttribute('open', '');
    await expect(page.locator('#table-form input[name="label"]')).toHaveValue(long);
  });

  test('QR stays on the row (enabled tables) and does not open the edit dialog', async ({ page }) => {
    const assertClean = watchConsole(page);
    await deactivateAllTables(page);
    await createTable(page, 'E2E Qr 7496');
    const qr = row(page, 'E2E Qr 7496').locator('[data-testid="table-qr-open"]');
    await expect(qr).toBeVisible();
    await expect(qr).toHaveAttribute('aria-label', /E2E Qr 7496/);
    expect((await qr.boundingBox())!.height).toBeGreaterThanOrEqual(40);
    await qr.click();
    await expect(page.locator(DIALOG)).not.toHaveAttribute('open', '');
    await expect(page.locator('#table-qr-modal')).toHaveAttribute('open', '');
    await deactivateAllTables(page);
    assertClean();
  });

  for (const vp of [
    { width: 1024, height: 600, label: 'kiosk floor 1024x600' },
    { width: 360, height: 740, label: 'phone 360px' },
  ]) {
    test(`geometry at ${vp.label}: list fits, dialog head and body on screen`, async ({ page }) => {
      const assertClean = watchConsole(page);
      await page.setViewportSize({ width: vp.width, height: vp.height });
      await deactivateAllTables(page);
      await createTable(page, `E2E Geo 7496 ${vp.width}`);
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
      await row(page, `E2E Geo 7496 ${vp.width}`).locator('[data-record-edit]').scrollIntoViewIfNeeded();
      await row(page, `E2E Geo 7496 ${vp.width}`).locator('[data-record-edit]').click();
      const dlg = page.locator(DIALOG);
      await expect(dlg).toHaveAttribute('open', '');
      for (const sel of [`${DIALOG} .record-dialog-close`, `${DIALOG} .record-dialog-save`,
        `${DIALOG} form[data-record-when="active=1"] button`]) {
        const b = (await page.locator(sel).first().boundingBox())!;
        expect(b, sel).not.toBeNull();
        expect(b.x, sel).toBeGreaterThanOrEqual(0);
        expect(b.x + b.width, sel).toBeLessThanOrEqual(vp.width + 0.5);
        expect(b.y + b.height, sel).toBeLessThanOrEqual(vp.height + 0.5);
      }
      await deactivateAllTables(page);
      assertClean();
    });
  }
});
