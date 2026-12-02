import { test, expect } from './fixtures';
import { watchConsole, deactivateAllTables, createTable, clickThenReload } from './helpers';

// ut-docs#1173: reported against the real 10.1" till (1920x1200 @ 1.5 scale
// — 1280x800 logical), landscape and short. The floor-plan SVG's viewBox is
// square, and the pre-fix CSS sized it to inline-size:100% with
// block-size:auto — fine on a portrait/desktop screen, but on a wide-short
// viewport that made the plan render as tall as the page is wide, pushing
// the edit toggle, the add-table form and the table list off the bottom.
// The touch-GESTURE half of the same report is #1170 (already fixed); this
// spec covers the LAYOUT half only, same split the ticket itself draws.
//
// deactivateAllTables/createTable come from helpers.ts (this ticket's own
// review found the pair duplicated verbatim across four spec files —
// consolidated there rather than adding a fifth copy).

test.describe('Table designer fits the till\'s real 1280x800 viewport (ut-docs#1173)', () => {
  test.use({ viewport: { width: 1280, height: 800 } });

  test('the floor plan no longer dictates page height, and every designer control stays reachable', async ({ page }) => {
    const assertClean = watchConsole(page);
    await deactivateAllTables(page);
    await createTable(page, 'E2E Viewport Table 1173');

    // The plan must never consume more than a bounded share of the actual
    // viewport height — the pre-fix bug rendered it (viewport width) tall,
    // i.e. ~1280px on an 800px-tall screen, more than the whole screen on
    // its own. min(30rem, 55vh) at 1280x800/16px root is 440px; 600 leaves
    // generous headroom for font-size/rounding/a future cap retune (e.g.
    // aligning to .catalog-list's 62vh sibling, 496px) without letting the
    // real regression class (>=780px, i.e. "as tall as the page is wide")
    // back in unnoticed.
    const svgBox = await page.locator('#floorplan').boundingBox();
    expect(svgBox, 'floor plan must render with a real, measurable box').toBeTruthy();
    expect(
      svgBox!.height,
      `floor plan block-size must be bounded, not driven by viewport width (got ${svgBox!.height}px on an 800px-tall viewport)`,
    ).toBeLessThan(600);

    // No page-level horizontal scroll at the till's real width — the plan's
    // own inline-size:100% cap must still hold now that block-size is capped
    // too (a max-block-size regression could otherwise let preserveAspectRatio
    // overflow the card horizontally instead).
    const viewportWidth = page.viewportSize()!.width;
    const scrollWidth = await page.evaluate(() => document.documentElement.scrollWidth);
    expect(
      scrollWidth,
      `page must not scroll horizontally at the till's real width (scrollWidth ${scrollWidth} vs viewport ${viewportWidth})`,
    ).toBeLessThanOrEqual(viewportWidth);

    // Reachability, proved the same way tender-panel-reachable.spec.ts holds
    // itself to: a real, completing interaction, not just a geometry check.
    // Enter edit mode (the toggle itself may already be off-screen pre-fix).
    const toggle = page.locator('#tables-edit-toggle');
    await toggle.scrollIntoViewIfNeeded();
    await expect(toggle).toBeVisible();
    await toggle.click();
    await expect(page.locator('#floorplan-section')).toHaveClass(/editing/);

    // The add path (ut-docs#7496: the + beside the search box opens the
    // record dialog) must still be reachable and complete at this size.
    const add = page.locator('#tables-new');
    await add.scrollIntoViewIfNeeded();
    await expect(add).toBeVisible();
    await add.click();
    await expect(page.locator('#table-dialog')).toHaveAttribute('open', '');
    await page.locator('#table-form input[name="label"]').fill('E2E Reachable Table 1173');
    const save = page.locator('#table-dialog .record-dialog-save');
    await expect(save).toBeVisible();
    await clickThenReload(page, () => save.click());
    await expect(page.locator('#tables-table', { hasText: 'E2E Reachable Table 1173' })).toBeVisible();

    // The list must not need horizontal scrolling (ut-docs#1173 review
    // finding): the old inline-edit row pushed its Save button behind an
    // in-card scroll a touchscreen operator could not discover. Editing now
    // lives in the dialog, so the row is narrow; the scrollWidth-vs-
    // clientWidth check (same pattern basket-no-horizontal-scroll-391 uses)
    // is what distinguishes "fits" from "technically present, invisibly
    // scrolled" -- .click() alone auto-scrolls and would never notice.
    const scroller = page.locator('#tables-table').locator('xpath=ancestor::div[contains(@class,"list-scroll")]');
    const box = await scroller.evaluate((el) => ({ scrollWidth: el.scrollWidth, clientWidth: el.clientWidth }));
    expect(
      box.scrollWidth,
      `the table list must fit its card without horizontal scroll (scrollWidth ${box.scrollWidth} vs clientWidth ${box.clientWidth})`,
    ).toBeLessThanOrEqual(box.clientWidth + 1); // 1px tolerance: sub-pixel rounding, not a real clip

    // Tapping a row opens the edit dialog; the dialog's Save is a real,
    // completing click.
    await page.locator('#tables-table tbody tr.table-row').first().locator('[data-record-edit]').click();
    await expect(page.locator('#table-dialog')).toHaveAttribute('open', '');
    await expect(page.locator('#table-dialog [data-record-dialog-title]').first()).toBeVisible();
    await clickThenReload(page, () => page.locator('#table-dialog .record-dialog-save').click());

    assertClean();
  });
});
