import { test, expect, type Page } from './fixtures';
import { watchConsole, gotoTillsSection } from './helpers';
import { WORKER_TILL_EFFECTS_LEVEL } from './worker-till';

// ut-docs#7449 / ADR-0122 §5: the camera overlays (not <dialog>s) carry
// data-ut-overlay and, while display.effects_zoom_extended is on, grow from
// the tapped button and shrink back into it (data-ut-closing + inert) through
// ut-motion.js's ONE observer -- the same code a <dialog> uses. They keep
// data-ut-no-scrim, so the shared #ut-scrim never appears. Off (default),
// Light: instant, no data-ut-closing, as before. Covered here: the sell-screen
// scanner (#barcode-scan-overlay) and the Settings > Tills & devices join
// scanner (#tills-join-scan-overlay); the other four ride the same observer
// and the static guard (internal/pages/popup_zoom_guard_test.go). The camera
// is stubbed to reject: the assertions are on the overlay, never the stream.
//
// The e2e suite runs as a reduced-motion user (fixtures.ts): every test
// emulates 'no-preference' first, the control cases too. Runs in WebKit too.

const KEY = 'display.effects_zoom_extended';

async function setZoom(page: Page, on: boolean) {
  const res = await page.request.post('/api/settings/upsert', { form: { key: KEY, value: on ? 'true' : 'false' } });
  expect(res.status(), `POST upsert ${KEY}=${on}`).toBe(204);
}
async function setLevel(page: Page, level: string) {
  const res = await page.request.post('/api/settings/effects-level', { form: { level } });
  expect(res.status(), `POST effects-level=${level}`).toBe(204);
}

async function stubCamera(page: Page) {
  await page.addInitScript(() => {
    (window as any).BarcodeDetector = class { static async getSupportedFormats() { return ['qr_code']; } async detect() { return []; } };
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: { getUserMedia: async () => { throw new DOMException('x', 'NotFoundError'); } },
    });
  });
}

type Rec = { id: string; first: string; opacity: number; fill: string; duration: number; box: { l: number; t: number; w: number; h: number } };
type W = { __oz: Rec[]; __closingSeen: string[]; __scrimSeen: number; __tap: { x: number; y: number; width: number; height: number } | null };

async function instrument(page: Page) {
  await page.addInitScript(() => {
    const w = window as unknown as W;
    w.__oz = []; w.__closingSeen = []; w.__scrimSeen = 0; w.__tap = null;
    // The button's box at the moment of the tap (the page may scroll or reflow between measuring and clicking).
    window.addEventListener('pointerdown', (e) => {
      const b = (e.target as Element).closest('button');
      if (b) { const r = b.getBoundingClientRect(); w.__tap = { x: r.left, y: r.top, width: r.width, height: r.height }; }
    }, true);
    const orig = Element.prototype.animate;
    Element.prototype.animate = function (this: Element, kf: Keyframe[] | PropertyIndexedKeyframes | null, opts?: number | KeyframeAnimationOptions) {
      if (this.classList.contains('ai-identify-overlay') && Array.isArray(kf) && 'transform' in kf[0]) {
        const r = this.getBoundingClientRect();
        const o = (typeof opts === 'object' ? opts : {}) as KeyframeAnimationOptions;
        w.__oz.push({ id: this.id, first: String(kf[0].transform), opacity: Number(kf[0].opacity), fill: String(o.fill), duration: Number(o.duration), box: { l: r.left, t: r.top, w: r.width, h: r.height } });
      }
      return orig.call(this, kf, opts as KeyframeAnimationOptions);
    };
    document.addEventListener('DOMContentLoaded', () => {
      new MutationObserver((ms) => {
        for (const m of ms) {
          const el = m.target as Element;
          if (m.attributeName === 'data-ut-closing' && el.hasAttribute('data-ut-closing')) w.__closingSeen.push(el.id);
        }
        if (document.documentElement.classList.contains('ut-scrim-on')) w.__scrimSeen++;
      }).observe(document.documentElement, { attributes: true, subtree: true, attributeFilter: ['data-ut-closing', 'class'] });
    });
  });
}
const recs = (page: Page) => page.evaluate(() => (window as unknown as W).__oz);
const closing = (page: Page) => page.evaluate(() => (window as unknown as W).__closingSeen);
const scrim = (page: Page) => page.evaluate(() => (window as unknown as W).__scrimSeen);

function parse(first: string) {
  const m = /^translate\((-?[\d.e-]+)px, (-?[\d.e-]+)px\) scale\(([\d.e-]+)\)/.exec(first);
  expect(m, `first keyframe is a uniform translate+scale, got ${first}`).not.toBeNull();
  return { dx: Number(m![1]), dy: Number(m![2]), s: Number(m![3]) };
}

type Case = { name: string; overlay: string; open: string; close: string; go: (page: Page) => Promise<void> };
const CASES: Case[] = [
  {
    name: 'sell-screen scanner', overlay: '#barcode-scan-overlay', open: '#barcode-scan-open', close: '#barcode-scan-close',
    go: async (page) => { await page.goto('/'); },
  },
  {
    name: 'join scanner (Settings > Tills & devices)', overlay: '#tills-join-scan-overlay', open: '#tills-join-scan', close: '#tills-join-scan-close',
    go: async (page) => { await gotoTillsSection(page, 'add', '?need=join'); await page.locator('#tills-tab-code').click(); },
  },
];

async function prepare(page: Page, c: Case, on: boolean, level = 'full') {
  await page.setViewportSize({ width: 1024, height: 600 });
  await setZoom(page, on);
  await setLevel(page, level);
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await stubCamera(page);
  await instrument(page);
  await c.go(page);
  await expect(page.locator('html')).toHaveClass(new RegExp(`(^|\\s)fx-${level}(\\s|$)`));
  await expect(page.locator(c.open)).toBeVisible();
}

for (const c of CASES) {
  test.describe(`overlay zoom: ${c.name} (ut-docs#7449, ADR-0122 §5)`, () => {
    test.afterEach(async ({ page }) => {
      await page.emulateMedia({ reducedMotion: 'reduce' });
      await setZoom(page, false);
      await setLevel(page, WORKER_TILL_EFFECTS_LEVEL);
      await page.request.post('/api/pos/reset');
    });

    test('switch ON, Full: grows from its button, shrinks on close with data-ut-closing + inert, never raises the scrim', async ({ page }) => {
      const assertClean = watchConsole(page);
      await prepare(page, c, true);
      await expect(page.locator(c.overlay)).toHaveAttribute('data-ut-no-scrim', '');
      await page.locator(c.open).click();
      await expect(page.locator(c.overlay)).toBeVisible();
      await expect.poll(async () => (await recs(page)).length).toBe(1);
      const open = (await recs(page))[0];
      expect(open.id).toBe(c.overlay.slice(1));
      const src = (await page.evaluate(() => (window as unknown as W).__tap))!;
      const { dx, dy, s } = parse(open.first);
      // Centred on the button's centre (ADR-0122 §1): uniform scale = button width / overlay width, clamped.
      const exp = { dx: src.x + src.width / 2 - (open.box.l + open.box.w / 2), dy: src.y + src.height / 2 - (open.box.t + open.box.h / 2), s: Math.min(1, Math.max(0.1, src.width / open.box.w)) };
      expect(Math.abs(dx - exp.dx)).toBeLessThan(1.5);
      expect(Math.abs(dy - exp.dy)).toBeLessThan(1.5);
      expect(s).toBeCloseTo(exp.s, 3);
      expect(open.opacity).toBeGreaterThanOrEqual(0.4);
      expect(open.fill).toBe('none');
      expect(open.duration).toBe(300);

      // Live through the open motion: a tap on Close lands and closes it.
      await page.locator(c.close).click();
      await expect(page.locator(c.overlay)).toBeHidden({ timeout: 1000 }).catch(() => undefined);
      await expect.poll(async () => (await closing(page)).length, 'the closing shrink marks the overlay data-ut-closing').toBeGreaterThan(0);
      const during = await page.locator(c.overlay).evaluate((el) => ({ inert: el.hasAttribute('inert'), aria: el.getAttribute('aria-hidden'), closing: el.hasAttribute('data-ut-closing') }));
      if (during.closing) expect(during).toEqual({ inert: true, aria: 'true', closing: true });
      await page.waitForTimeout(700);
      const after = await page.locator(c.overlay).evaluate((el) => ({ closing: el.hasAttribute('data-ut-closing'), inert: el.hasAttribute('inert'), hidden: (el as HTMLElement).hidden, running: el.getAnimations().length, style: (el as HTMLElement).getAttribute('style') || '' }));
      expect(after).toEqual({ closing: false, inert: false, hidden: true, running: 0, style: '' });
      expect(await scrim(page), 'the shared scrim never appeared').toBe(0);
      assertClean();
    });

    test('switch OFF (the default), Full: instant open and close, no data-ut-closing, no animation', async ({ page }) => {
      const assertClean = watchConsole(page);
      await prepare(page, c, false);
      await page.locator(c.open).click();
      await expect(page.locator(c.overlay)).toBeVisible();
      await page.locator(c.close).click();
      await expect(page.locator(c.overlay)).toBeHidden();
      await page.waitForTimeout(500);
      expect(await recs(page)).toHaveLength(0);
      expect(await closing(page)).toHaveLength(0);
      assertClean();
    });

    test('switch ON, Light: instant open and close, no data-ut-closing, no animation', async ({ page }) => {
      const assertClean = watchConsole(page);
      await prepare(page, c, true, 'light');
      await page.locator(c.open).click();
      await expect(page.locator(c.overlay)).toBeVisible();
      await page.locator(c.close).click();
      await expect(page.locator(c.overlay)).toBeHidden();
      await page.waitForTimeout(500);
      expect(await recs(page)).toHaveLength(0);
      expect(await closing(page)).toHaveLength(0);
      assertClean();
    });
  });
}
