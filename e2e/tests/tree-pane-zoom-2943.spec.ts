import { test, expect, type Page } from './fixtures';
import { watchConsole } from './helpers';
import { WORKER_TILL_EFFECTS_LEVEL } from './worker-till';

// ut-docs#2943 / ADR-0122 §4: a tree tap (the /items rail) zooms the
// swapped #items-panel out of the tapped rail item -- a TRANSIENT Web
// Animations transform (fill 'none'), finished on any tap and before any
// popup opens, so a position:fixed dialog in the pane is never shown inside
// a transformed ancestor (the #2338 hazard). Light (ADR-0119) = no
// animation at all. The static half is internal/pages/transitions_test.go.
//
// The e2e suite runs as a reduced-motion user (fixtures.ts), under which
// motion is off at every level: every test that expects motion emulates
// 'no-preference' first, and the Light test does too, so it cannot pass
// vacuously.

async function setLevel(page: Page, level: string) {
  const res = await page.request.post('/api/settings/effects-level', { form: { level } });
  expect(res.status(), `POST effects-level=${level}`).toBe(204);
}

type Rec = {
  first: string; opacity: number; fill: string; duration: number;
  pane: { l: number; t: number; w: number; h: number };
  // ut-docs#2988: the viewport size at the moment of the call, needed to
  // reproduce zoomPane()'s own viewport-clipped ("visible box") maths --
  // Catalog/Inventory panes are routinely taller than the viewport.
  vw: number; vh: number;
};

// Record every Element.animate() call on the pane: its first keyframe and
// timing, plus the pane's own (untransformed) box and the viewport size
// when the call was made.
async function instrument(page: Page) {
  await page.evaluate(() => {
    const w = window as unknown as { __zooms: Rec[] };
    w.__zooms = [];
    const orig = Element.prototype.animate;
    Element.prototype.animate = function (this: Element, kf: Keyframe[] | PropertyIndexedKeyframes | null, opts?: number | KeyframeAnimationOptions) {
      if (['items-panel', 'admin-panel', 'manual-panel'].includes(this.id) && Array.isArray(kf)) {
        const r = this.getBoundingClientRect();
        const o = (typeof opts === 'object' ? opts : {}) as KeyframeAnimationOptions;
        w.__zooms.push({
          first: String(kf[0].transform), opacity: Number(kf[0].opacity), fill: String(o.fill), duration: Number(o.duration),
          pane: { l: r.left, t: r.top, w: r.width, h: r.height },
          vw: window.innerWidth, vh: window.innerHeight,
        });
      }
      return orig.call(this, kf, opts as KeyframeAnimationOptions);
    };
  });
}

async function openItems(page: Page, level: string) {
  await setLevel(page, level);
  await page.goto('/items');
  await expect(page.locator('#items-panel')).toBeVisible();
  await expect(page.locator('html')).toHaveClass(new RegExp(`(^|\\s)fx-${level}(\\s|$)`));
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  // WebKit applies the emulated media asynchronously: until the page's own
  // matchMedia flips, UT.motionOff() is still true and a swap would skip the
  // zoom (flaky on a loaded CI runner). Wait for the page's own media query.
  await page.waitForFunction(() => !window.matchMedia('(prefers-reduced-motion: reduce)').matches);
  await instrument(page);
}

function parse(first: string) {
  const m = /translate\((-?[\d.e-]+)px, (-?[\d.e-]+)px\) scale\(([\d.e-]+)\)/.exec(first);
  expect(m, `first keyframe is a uniform translate+scale, got ${first}`).not.toBeNull();
  return { dx: Number(m![1]), dy: Number(m![2]), s: Number(m![3]) };
}

// ut-docs#2988 / #3010: mirrors app.js's zoomPane() maths -- the origin is
// pinned at the visible (viewport-clipped) centre V, so the start transform
// is just translate(O - V) scale(s). (The independent geometric check is the
// t=0 matrix test below.)
function expectedZoom(
  pane: { l: number; t: number; w: number; h: number },
  vw: number, vh: number,
  origin: { x: number; y: number; w: number; h: number },
) {
  const visLeft = Math.max(pane.l, 0);
  const visTop = Math.max(pane.t, 0);
  const visRight = Math.min(pane.l + pane.w, vw);
  const visBottom = Math.min(pane.t + pane.h, vh);
  const visW = visRight - visLeft;
  const visH = visBottom - visTop;
  expect(visW, 'pane has a non-empty on-screen intersection').toBeGreaterThan(0);
  expect(visH, 'pane has a non-empty on-screen intersection').toBeGreaterThan(0);
  const s = Math.min(1, Math.max(0.1, origin.w / visW));
  const vx = visLeft + visW / 2, vy = visTop + visH / 2;
  const ox = origin.x + origin.w / 2, oy = origin.y + origin.h / 2;
  return { dx: ox - vx, dy: oy - vy, s };
}

test.describe('tree-pane zoom (ut-docs#2943, ADR-0122 §4)', () => {
  test.afterEach(async ({ page }) => {
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await setLevel(page, WORKER_TILL_EFFECTS_LEVEL);
  });

  test('Full: the pane grows from the tapped rail item and leaves no transform behind', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openItems(page, 'full');
    const link = page.locator('#items-rail a[href="/categories"]');
    const src = await link.boundingBox();
    expect(src).not.toBeNull();
    await link.click();
    await expect(page).toHaveURL(/\/categories$/);
    await expect.poll(() => page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length)).toBeGreaterThan(0);
    const rec = await page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms[0]);

    const { dx, dy, s } = parse(rec.first);
    // Centred on the tapped item's centre (ADR-0122 §1), within a pixel --
    // via the viewport-clipped visible-centre formula (ut-docs#2988). Even
    // the Categories pane runs past the bottom of the 720px viewport, which
    // is why the old pane-centre maths was ~64px off here.
    const exp = expectedZoom(rec.pane, rec.vw, rec.vh, { x: src!.x, y: src!.y, w: src!.width, h: src!.height });
    expect(Math.abs(dx - exp.dx)).toBeLessThan(1.5);
    expect(Math.abs(dy - exp.dy)).toBeLessThan(1.5);
    // Uniform start scale = source width / VISIBLE pane width, clamped 0.1..1.
    expect(s).toBeCloseTo(exp.s, 3);
    expect(rec.opacity).toBeGreaterThanOrEqual(0.4);
    expect(rec.fill).toBe('none');
    expect(rec.duration).toBe(300);

    // Transient: once it ends, nothing is left on the pane.
    await page.waitForTimeout(450);
    const after = await page.locator('#items-panel').evaluate((el) => ({
      running: el.getAnimations().length, transform: getComputedStyle(el).transform, origin: (el as HTMLElement).style.transformOrigin,
    }));
    expect(after.running).toBe(0);
    expect(after.origin, 'inline transform-origin cleared (ut-docs#3010)').toBe('');
    expect(after.transform).toBe('none');
    assertClean();
  });

  // ut-docs#2988: every rail row's response carries an out-of-band swap of
  // #items-rail (itemsnav.WriteRailOOB) alongside the pane's own swap, and
  // htmx 1.9.12 fires one htmx:afterSettle per settled element -- both
  // sharing the SAME detail.target -- so before this fix EVERY tap zoomed
  // the pane TWICE: once from the tapped row's real origin, then again
  // (the later, visually-winning animation) from the bottom-centre fallback
  // at scale 0.1, because the origin had already been consumed by the
  // first call. Catalog and Inventory additionally made the pane taller
  // than the viewport, so even the first call's "grow from" math was
  // anchored on a centre that was off screen. This covers all five rail
  // destinations, not just Categories (the only one short enough that
  // ADR-0122 §4's original assertions happened to look right).
  test('every rail row zooms exactly once, from its own on-screen visible centre', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openItems(page, 'full');
    const rows: Array<{ href: string; other: string }> = [
      { href: '/catalog', other: '/categories' },
      { href: '/categories', other: '/catalog' },
      { href: '/inventory', other: '/categories' },
      { href: '/modifiers', other: '/categories' },
      { href: '/catalog/option-sets', other: '/categories' },
    ];
    for (const { href, other } of rows) {
      // A rail row is a plain <a href>: going straight from /items to e.g.
      // /categories renders that standalone page with no #items-panel at
      // all (task note), and re-tapping the row already showing is a
      // same-page no-op, not a fresh activation -- so land on a DIFFERENT
      // row first, then tap the one under test.
      // htmx pushes the URL BEFORE the settle step (default settleDelay
      // 20 ms), and zoomPane() runs in htmx:afterSettle -- so the `other`
      // pane's OWN zoom is recorded after toHaveURL resolves. Resetting
      // __zooms right away let that late, legitimate zoom land in the
      // tapped row's count (ut-docs#5720). So clear __zooms before tapping
      // `other` (else the previous row's record would satisfy the first
      // poll at once), wait until `other`'s zoom is recorded and finished
      // and the rail row is back, then reset again: what remains is only
      // what the tap under test causes.
      await page.evaluate(() => { (window as unknown as { __zooms: Rec[] }).__zooms = []; });
      await page.locator(`#items-rail a[href="${other}"]`).click();
      await expect(page).toHaveURL(new RegExp(`${other.replace(/\//g, '\\/')}$`));
      await expect.poll(() => page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length),
        `${other}: its own zoom is recorded before the count is reset`).toBeGreaterThan(0);
      await expect.poll(() => page.evaluate(() => document.getElementById('items-panel')!.getAnimations().length),
        `${other}: its zoom has finished`).toBe(0);
      await expect(page.locator(`#items-rail a[href="${href}"]`), `${href}: rail row is visible`).toBeVisible();
      await page.evaluate(() => { (window as unknown as { __zooms: Rec[] }).__zooms = []; });

      const link = page.locator(`#items-rail a[href="${href}"]`);
      const src = await link.boundingBox();
      expect(src, `${href}: rail row has a box`).not.toBeNull();
      await link.click();
      await expect(page).toHaveURL(new RegExp(`${href.replace(/\//g, '\\/')}$`));
      await expect.poll(() => page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length),
        `${href}: at least one zoom is recorded`).toBeGreaterThan(0);
      // Give a (buggy) second animate() call -- the OOB rail's own settle
      // re-triggering zoomPane -- a moment to land before counting.
      await page.waitForTimeout(100);
      const zooms = await page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms);
      expect(zooms.length, `${href}: exactly one zoom per tap (ut-docs#2988)`).toBe(1);

      const { dx, dy, s } = parse(zooms[0].first);
      const exp = expectedZoom(zooms[0].pane, zooms[0].vw, zooms[0].vh, { x: src!.x, y: src!.y, w: src!.width, h: src!.height });
      expect(Math.abs(dx - exp.dx), `${href}: dx`).toBeLessThan(1.5);
      expect(Math.abs(dy - exp.dy), `${href}: dy`).toBeLessThan(1.5);
      expect(s, `${href}: scale`).toBeCloseTo(exp.s, 3);
    }
    assertClean();
  });

  // ut-docs#3010: formula-independent check. Does NOT reuse expectedZoom:
  // pause the pane's running zoom at t=0, then push the pane's on-screen
  // (viewport-clipped) centre through the browser's own computed transform
  // matrix about the computed transform-origin, and require it to land on
  // the tapped row's centre. Holds even if the pane resizes mid-zoom
  // (/inventory fills #low-stock-list on load).
  test('t=0 the visible pane centre sits on the tapped row centre, via the computed matrix (ut-docs#3010)', async ({ page }) => {
    await openItems(page, 'full');
    await page.evaluate(() => document.documentElement.style.setProperty('--ut-zoom-small-ms', '3000ms'));
    const rows: Array<{ href: string; other: string }> = [
      { href: '/catalog', other: '/categories' },
      { href: '/categories', other: '/catalog' },
      { href: '/inventory', other: '/categories' },
      { href: '/modifiers', other: '/categories' },
      { href: '/catalog/option-sets', other: '/categories' },
    ];
    for (const { href, other } of rows) {
      await page.locator(`#items-rail a[href="${other}"]`).click();
      await expect(page).toHaveURL(new RegExp(`${other.replace(/\//g, '\\/')}$`));
      const link = page.locator(`#items-rail a[href="${href}"]`);
      await expect(link, `${href}: rail row is visible`).toBeVisible();
      await page.waitForTimeout(150);
      await page.evaluate(() => { document.getAnimations().forEach((a) => a.finish()); });
      const src = await link.boundingBox();
      expect(src, `${href}: rail row has a box`).not.toBeNull();
      await link.click();
      await expect(page).toHaveURL(new RegExp(`${href.replace(/\//g, '\\/')}$`));
      const got = await page.evaluate(() => {
        const el = document.getElementById('items-panel')!;
        const anim = el.getAnimations().find((a) => a.playState === 'running');
        if (!anim) return null;
        anim.pause();
        // Untransformed box: jump to the end (fill none => no transform).
        anim.currentTime = Number(anim.effect!.getComputedTiming().endTime);
        const b = el.getBoundingClientRect();
        anim.currentTime = 0;
        const cs = getComputedStyle(el);
        const m = new DOMMatrix(cs.transform);
        const [ox, oy] = cs.transformOrigin.split(' ').map(parseFloat);
        const ax = b.left + ox, ay = b.top + oy;
        const l = Math.max(b.left, 0), t = Math.max(b.top, 0);
        const r = Math.min(b.right, window.innerWidth), bt = Math.min(b.bottom, window.innerHeight);
        const p = new DOMPoint((l + r) / 2 - ax, (t + bt) / 2 - ay).matrixTransform(m);
        anim.finish();
        return { x: ax + p.x, y: ay + p.y };
      });
      expect(got, `${href}: a running zoom was found`).not.toBeNull();
      expect(Math.abs(got!.x - (src!.x + src!.width / 2)), `${href}: x`).toBeLessThan(1.5);
      expect(Math.abs(got!.y - (src!.y + src!.height / 2)), `${href}: y`).toBeLessThan(1.5);
    }
    await page.evaluate(() => document.documentElement.style.removeProperty('--ut-zoom-small-ms'));
  });

  test('Balanced: the same zoom at 200 ms', async ({ page }) => {
    await openItems(page, 'balanced');
    await page.locator('#items-rail a[href="/categories"]').click();
    await expect.poll(() => page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length)).toBeGreaterThan(0);
    expect(await page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms[0].duration)).toBe(200);
  });

  test('Light: no animation is created at all', async ({ page }) => {
    await openItems(page, 'light');
    await page.locator('#items-rail a[href="/categories"]').click();
    await expect(page).toHaveURL(/\/categories$/);
    await expect(page.locator('#items-panel .list-header')).toBeVisible();
    await page.waitForTimeout(400);
    expect(await page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length)).toBe(0);
    const transforms = await page.evaluate(() => document.getAnimations()
      .filter((a) => ((a.effect as KeyframeEffect | null)?.getKeyframes() || []).some((k) => 'transform' in k)).length);
    expect(transforms).toBe(0);
  });

  test('typing in the help search swaps #manual-panel without a zoom per keystroke', async ({ page }) => {
    await setLevel(page, 'full');
    await page.goto('/help');
    await page.emulateMedia({ reducedMotion: 'no-preference' });
    await instrument(page);
    const q = page.locator('#manual-q');
    await q.click();
    await page.evaluate(() => { (window as unknown as { __zooms: Rec[] }).__zooms = []; });
    const swapped = page.waitForResponse((r) => r.url().includes('/help/search'));
    await q.pressSequentially('pay', { delay: 30 });
    await swapped;
    await page.waitForTimeout(500);
    expect(await page.evaluate(() => (window as unknown as { __zooms: Rec[] }).__zooms.length)).toBe(0);
  });

  test('a mouse tap during the zoom finishes it and lands on the control at its final position', async ({ page }) => {
    await tapDuringZoom(page, 'mouse');
  });

  test('a touch tap during the zoom finishes it and lands on the control at its final position', async ({ browser, baseURL }) => {
    const ctx = await browser.newContext({ baseURL, hasTouch: true });
    const page = await ctx.newPage();
    try {
      await tapDuringZoom(page, 'touch');
    } finally {
      await setLevel(page, WORKER_TILL_EFFECTS_LEVEL);
      await ctx.close();
    }
  });

  async function tapDuringZoom(page: Page, how: 'mouse' | 'touch') {
    await openItems(page, 'full');
    // Learn where the Categories "New" button sits once the pane is still.
    await page.locator('#items-rail a[href="/categories"]').click();
    const newBtn = page.locator('#items-panel .list-header [data-record-dialog-open]').first();
    await expect(newBtn).toBeVisible();
    await page.waitForTimeout(450);
    const box = await newBtn.boundingBox();
    expect(box).not.toBeNull();

    // Go elsewhere, come back, and tap the button's final position while
    // the pane is still zooming.
    await page.locator('#items-rail a[href="/catalog"]').click();
    await expect(page).toHaveURL(/\/catalog$/);
    await page.waitForTimeout(450);
    // A slow zoom, so the press provably lands while the pane is still
    // displaced (zoomPane reads the duration per call).
    await page.evaluate(() => document.documentElement.style.setProperty('--ut-zoom-small-ms', '3000ms'));
    await page.locator('#items-rail a[href="/categories"]').click();
    await page.waitForFunction(() => {
      const el = document.getElementById('items-panel');
      return !!el && el.getAnimations().some((a) => a.playState === 'running');
    }, undefined, { polling: 'raf', timeout: 5_000 });
    const x = box!.x + box!.width / 2, y = box!.y + box!.height / 2;
    const under = await page.evaluate(([px, py]) => {
      const el = document.elementFromPoint(px, py);
      return !!el && !!el.closest('[data-record-dialog-open]');
    }, [x, y]);
    expect(under, 'mid-zoom, the New button is not yet under its final position').toBe(false);
    if (how === 'mouse') await page.mouse.click(x, y);
    else await page.touchscreen.tap(x, y);

    await expect(page.locator('#category-dialog')).toBeVisible();
    // The tap finished the zoom: the dialog is not shown inside a
    // transformed pane (the #2338 hazard).
    const pane = await page.locator('#items-panel').evaluate((el) => ({
      running: el.getAnimations().filter((a) => a.playState === 'running').length, transform: getComputedStyle(el).transform,
    }));
    expect(pane.running).toBe(0);
    expect(pane.transform).toBe('none');
    await page.keyboard.press('Escape');
    await page.evaluate(() => document.documentElement.style.removeProperty('--ut-zoom-small-ms'));
  }

  test('opening a dialog programmatically finishes a running pane zoom first', async ({ page }) => {
    await openItems(page, 'full');
    await page.locator('#items-rail a[href="/categories"]').click();
    await page.waitForFunction(() => {
      const el = document.getElementById('items-panel');
      return !!el && el.getAnimations().some((a) => a.playState === 'running');
    }, undefined, { polling: 'raf', timeout: 5_000 });
    const state = await page.evaluate(() => {
      const d = document.getElementById('category-dialog') as HTMLDialogElement;
      d.show();
      const el = document.getElementById('items-panel')!;
      const r = { open: d.open, running: el.getAnimations().filter((a) => a.playState === 'running').length };
      d.close();
      return r;
    });
    expect(state.open).toBe(true);
    expect(state.running).toBe(0);
  });

  // ut-docs#3010 review: two pane swaps back to back with no pointerdown in
  // between (keyboard/switch activation, a JS click) -- the second swap's
  // htmx:beforeSwap -> UT.finishZooms() finishes the first zoom, whose
  // 'finish' event lands a frame AFTER the second zoomPane() set its own
  // inline origin. Only the latest zoom may clear it.
  test('back-to-back pane swaps keep the new zoom pinned origin', async ({ page }) => {
    await openItems(page, 'full');
    // 10 s, not 3: a loaded WebKit runner must not see the first zoom end
    // before it is observed (finishZooms on the second swap ends it anyway).
    await page.evaluate(() => document.documentElement.style.setProperty('--ut-zoom-small-ms', '10000ms'));
    await page.evaluate(() => (document.querySelector('#items-rail a[href="/categories"]') as HTMLElement).click());
    await expect(page).toHaveURL(/\/categories$/);
    // The first zoom provably started (recorded by instrument() at the
    // Element.animate call, so it cannot be missed) and is running.
    await page.waitForFunction(() => (window as unknown as { __zooms: unknown[] }).__zooms.length === 1, undefined, { polling: 'raf', timeout: 10_000 });
    await page.waitForFunction(() => document.getElementById('items-panel')!.getAnimations().filter((a) => a.playState === 'running').length === 1,
      undefined, { polling: 'raf', timeout: 10_000 });
    await page.evaluate(() => (document.querySelector('#items-rail a[href="/modifiers"]') as HTMLElement).click());
    await expect(page).toHaveURL(/\/modifiers$/);
    const got = await page.evaluate(async () => {
      const el = document.getElementById('items-panel')!;
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
      await new Promise((r) => setTimeout(r, 50));
      return { origin: el.style.transformOrigin, running: el.getAnimations().filter((a) => a.playState === 'running').length };
    });
    await page.evaluate(() => document.documentElement.style.removeProperty('--ut-zoom-small-ms'));
    expect(got.running, 'the second zoom is still running').toBe(1);
    expect(got.origin, 'the second zoom keeps its inline px origin').toMatch(/px .*px/);
  });
});
