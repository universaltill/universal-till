import { test, expect, type Page } from './fixtures';
import { watchConsole } from './helpers';
import { WORKER_TILL_EFFECTS_LEVEL } from './worker-till';

// ut-docs#7449 / ADR-0122 §4: the Settings tree (a tap on a section grows
// #settings-panel) and the category tiles (a tap grows #settings-shell) zoom
// from the tapped element, through app.js's one zoomPane, while the per-till
// switch display.effects_zoom_extended is on. Off (the default), Light and
// reduced motion start nothing. Search typing, the initial load, a hash
// restore and the back links never zoom.
//
// The e2e suite runs as a reduced-motion user (fixtures.ts): every test
// emulates 'no-preference' first, the control cases too, so none passes
// vacuously. Runs in the WebKit lane too (name ends -zoom-<n>).

const KEY = 'display.effects_zoom_extended';

async function setZoom(page: Page, on: boolean) {
  const res = await page.request.post('/api/settings/upsert', { form: { key: KEY, value: on ? 'true' : 'false' } });
  expect(res.status(), `POST upsert ${KEY}=${on}`).toBe(204);
}
async function setLevel(page: Page, level: string) {
  const res = await page.request.post('/api/settings/effects-level', { form: { level } });
  expect(res.status(), `POST effects-level=${level}`).toBe(204);
}

type Rec = { id: string; first: string; opacity: number; fill: string; duration: number; pane: { l: number; t: number; w: number; h: number }; vw: number; vh: number };
type W = { __zooms: Rec[] };

// Installed BEFORE the page's scripts run, so the initial load is observed too.
async function instrumentOnLoad(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as W;
    w.__zooms = [];
    const orig = Element.prototype.animate;
    Element.prototype.animate = function (this: Element, kf: Keyframe[] | PropertyIndexedKeyframes | null, opts?: number | KeyframeAnimationOptions) {
      if (['settings-panel', 'settings-shell'].includes(this.id) && Array.isArray(kf)) {
        const r = this.getBoundingClientRect();
        const o = (typeof opts === 'object' ? opts : {}) as KeyframeAnimationOptions;
        w.__zooms.push({
          id: this.id, first: String(kf[0].transform), opacity: Number(kf[0].opacity), fill: String(o.fill), duration: Number(o.duration),
          pane: { l: r.left, t: r.top, w: r.width, h: r.height }, vw: window.innerWidth, vh: window.innerHeight,
        });
      }
      return orig.call(this, kf, opts as KeyframeAnimationOptions);
    };
  });
}
const zooms = (page: Page) => page.evaluate(() => (window as unknown as W).__zooms);

async function openSettings(page: Page, opts: { on: boolean; level?: string; hash?: string; width?: number; height?: number }) {
  await page.setViewportSize({ width: opts.width ?? 1024, height: opts.height ?? 600 });
  await setZoom(page, opts.on);
  await setLevel(page, opts.level ?? 'full');
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await instrumentOnLoad(page);
  await page.goto('/settings' + (opts.hash ?? ''));
  await expect(page.locator('html')).toHaveClass(new RegExp(`(^|\\s)fx-${opts.level ?? 'full'}(\\s|$)`));
  if (opts.on) await expect(page.locator('html')).toHaveAttribute('data-zoom-ext', 'on');
  else await expect(page.locator('html')).not.toHaveAttribute('data-zoom-ext', /.*/);
}

function parse(first: string) {
  const m = /translate\((-?[\d.e-]+)px, (-?[\d.e-]+)px\) scale\(([\d.e-]+)\)/.exec(first);
  expect(m, `first keyframe is a uniform translate+scale, got ${first}`).not.toBeNull();
  return { dx: Number(m![1]), dy: Number(m![2]), s: Number(m![3]) };
}
// app.js zoomPane maths: anchored on the viewport-clipped centre of the pane.
function expectedZoom(p: Rec['pane'], vw: number, vh: number, o: { x: number; y: number; w: number; h: number }) {
  const l = Math.max(p.l, 0), t = Math.max(p.t, 0), r = Math.min(p.l + p.w, vw), b = Math.min(p.t + p.h, vh);
  const visW = r - l, visH = b - t;
  expect(visW).toBeGreaterThan(0);
  expect(visH).toBeGreaterThan(0);
  return { dx: o.x + o.w / 2 - (l + visW / 2), dy: o.y + o.h / 2 - (t + visH / 2), s: Math.min(1, Math.max(0.1, o.w / visW)) };
}
async function settled(page: Page, id: string) {
  await expect.poll(() => page.evaluate((i) => document.getElementById(i)!.getAnimations().length)).toBe(0);
}

test.describe('Settings zoom (ut-docs#7449, ADR-0122 §4)', () => {
  test.afterEach(async ({ page }) => {
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await setZoom(page, false);
    await setLevel(page, WORKER_TILL_EFFECTS_LEVEL);
  });

  test('switch ON, Full: a category tile tap grows #settings-shell from the tile, once, and leaves no transform', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: true });
    expect(await zooms(page), 'the initial load starts no zoom').toHaveLength(0);
    const tile = page.locator('.settings-cat-tile[data-cat="look"]');
    await tile.scrollIntoViewIfNeeded(); // Playwright would scroll it at the click; measure where the tap lands
    const src = (await tile.boundingBox())!;
    await tile.click();
    await expect(page.locator('#settings-shell')).toBeVisible();
    await expect.poll(async () => (await zooms(page)).length).toBeGreaterThan(0);
    await page.waitForTimeout(100);
    const z = await zooms(page);
    expect(z.length, 'exactly one zoom per tile tap').toBe(1);
    expect(z[0].id).toBe('settings-shell');
    const { dx, dy, s } = parse(z[0].first);
    const exp = expectedZoom(z[0].pane, z[0].vw, z[0].vh, { x: src.x, y: src.y, w: src.width, h: src.height });
    expect(Math.abs(dx - exp.dx)).toBeLessThan(1.5);
    expect(Math.abs(dy - exp.dy)).toBeLessThan(1.5);
    expect(s).toBeCloseTo(exp.s, 3);
    expect(z[0].opacity).toBeGreaterThanOrEqual(0.4);
    expect(z[0].fill).toBe('none');
    await page.waitForTimeout(450);
    const after = await page.locator('#settings-shell').evaluate((el) => ({ running: el.getAnimations().length, transform: getComputedStyle(el).transform, origin: (el as HTMLElement).style.transformOrigin }));
    expect(after.running).toBe(0);
    expect(after.origin).toBe('');
    expect(after.transform).toBe('none');
    assertClean();
  });

  test('switch ON, Full: a tree item tap grows #settings-panel from the tapped row, once', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: true, hash: '#cat-look' });
    const row = page.locator('#settings-tree a[data-section="settings-theme"]');
    await expect(row).toBeVisible();
    await row.scrollIntoViewIfNeeded();
    const src = (await row.boundingBox())!;
    await row.click();
    await expect(page).toHaveURL(/#settings-theme$/);
    await expect.poll(async () => (await zooms(page)).length).toBeGreaterThan(0);
    await page.waitForTimeout(100);
    const z = await zooms(page);
    expect(z.length, 'exactly one zoom per tree tap (hash restore on load started none)').toBe(1);
    expect(z[0].id).toBe('settings-panel');
    const { dx, dy, s } = parse(z[0].first);
    const exp = expectedZoom(z[0].pane, z[0].vw, z[0].vh, { x: src.x, y: src.y, w: src.width, h: src.height });
    expect(Math.abs(dx - exp.dx)).toBeLessThan(1.5);
    expect(Math.abs(dy - exp.dy)).toBeLessThan(1.5);
    expect(s).toBeCloseTo(exp.s, 3);
    await page.waitForTimeout(450);
    const after = await page.locator('#settings-panel').evaluate((el) => ({ running: el.getAnimations().length, transform: getComputedStyle(el).transform, origin: (el as HTMLElement).style.transformOrigin }));
    expect(after).toEqual({ running: 0, transform: 'none', origin: '' });
    assertClean();
  });

  test('switch ON: search typing, the back link, hash restore and a deep link start no zoom', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: true, hash: '#cat-look' });
    expect(await zooms(page), 'hash restore on load').toHaveLength(0);
    await page.locator('#settings-q').fill('theme');
    await page.waitForTimeout(150);
    expect(await zooms(page), 'typing in the search box').toHaveLength(0);
    await page.locator('#settings-q').fill('');
    await page.locator('#settings-home-link').click();
    await expect(page.locator('#settings-home')).toBeVisible();
    await page.waitForTimeout(150);
    expect(await zooms(page), 'the back link to the category grid').toHaveLength(0);
    await page.goBack();
    await page.waitForTimeout(150);
    expect(await zooms(page), 'browser Back').toHaveLength(0);
    await page.goto('/settings#registration');
    await page.waitForTimeout(150);
    expect(await zooms(page), 'a status-bar deep link').toHaveLength(0);
    assertClean();
  });

  test('switch OFF (the default), Full: tile and tree taps start no zoom and html has no data-zoom-ext', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: false });
    await page.locator('.settings-cat-tile[data-cat="look"]').click();
    await expect(page.locator('#settings-shell')).toBeVisible();
    await page.locator('#settings-tree a[data-section="settings-theme"]').click();
    await expect(page).toHaveURL(/#settings-theme$/);
    await page.waitForTimeout(200);
    expect(await zooms(page)).toHaveLength(0);
    assertClean();
  });

  test('switch ON, Light: tile and tree taps start no zoom (control: Full does, above)', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: true, level: 'light' });
    await page.locator('.settings-cat-tile[data-cat="look"]').click();
    await expect(page.locator('#settings-shell')).toBeVisible();
    await page.locator('#settings-tree a[data-section="settings-theme"]').click();
    await expect(page).toHaveURL(/#settings-theme$/);
    await page.waitForTimeout(200);
    expect(await zooms(page)).toHaveLength(0);
    assertClean();
  });

  test('switch ON at 360 px: a tile tap and a tree tap each zoom once, no horizontal scrollbar', async ({ page }) => {
    const assertClean = watchConsole(page);
    await openSettings(page, { on: true, width: 360, height: 740 });
    await page.locator('.settings-cat-tile[data-cat="look"]').click();
    await expect.poll(async () => (await zooms(page)).length).toBe(1);
    await page.locator('#settings-tree a[data-section="settings-theme"]').click();
    await expect.poll(async () => (await zooms(page)).length).toBe(2);
    await page.waitForTimeout(450);
    expect((await zooms(page)).map((z) => z.id)).toEqual(['settings-shell', 'settings-panel']);
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= document.documentElement.clientWidth)).toBe(true);
    assertClean();
  });
});
