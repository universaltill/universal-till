import { test, expect } from './fixtures';
import { setOskMode, TILL_GET_ROUTES } from './helpers';

// Owner 2026-12-20: "one thing, one code, one field everywhere". The keyboard
// blink (Android's own keyboard flashing on every key) came from email and
// number fields being edited a different way from text fields. This sweeps
// EVERY till page with the on-screen keyboard on and fails if any field the
// keyboard serves is not in the one canonical form (type text, inputmode none,
// real type in data-osk-type), and if typing one key on the first such field
// makes any page script write that field's value (a script write to a focused
// field restarts Android's input connection).

// Reviewed exceptions: a script write that is a deliberate hand-off, the focus
// moving to another field in the same step. (The Android host also refuses the
// system keyboard for the whole page while ours is on, so such a write cannot
// show it.) Add a field here only with that reason.
const HANDOFF_FIELDS = ['settings-home-q'];

const OSK_TYPES = ['text', 'search', 'password', 'email', 'url', 'number', 'tel'];

test.describe('one keyboard field form on every page', () => {
  test.beforeAll(async ({ browser }) => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    await setOskMode(page, 'on');
    await ctx.close();
  });
  test.afterAll(async ({ browser }) => {
    const ctx = await browser.newContext();
    const page = await ctx.newPage();
    await setOskMode(page, 'auto');
    await ctx.close();
  });

  for (const route of TILL_GET_ROUTES) {
    test(`${route}: every keyboard field is in the one canonical form`, async ({ page }) => {
      await page.goto(route);
      await page.waitForFunction(() => !!(window as any).UTOSK);
      await page.waitForTimeout(300);
      const bad = await page.evaluate((types) => {
        const out: string[] = [];
        document.querySelectorAll('input, textarea').forEach((el) => {
          const f = el as HTMLInputElement;
          if (f.tagName === 'INPUT' && types.indexOf(f.type) === -1) return;
          if (f.readOnly || f.disabled || f.dataset.osk === 'off') return;
          const id = f.name || f.id || f.outerHTML.slice(0, 60);
          if (f.type === 'email' || f.type === 'number') out.push(`${id}: still type=${f.type}`);
          if (f.getAttribute('inputmode') !== 'none') out.push(`${id}: inputmode=${f.getAttribute('inputmode')}`);
        });
        return out;
      }, OSK_TYPES);
      expect(bad, `fields not in the canonical keyboard form on ${route}`).toEqual([]);
    });

    test(`${route}: typing a key does not make a page script write the field`, async ({ page }) => {
      await page.goto(route);
      await page.waitForFunction(() => !!(window as any).UTOSK);
      await page.waitForTimeout(300);
      const target = page.locator('input[type="text"]:visible:not([readonly]):not([disabled]):not([data-osk="off"]), input[type="search"]:visible:not([readonly]):not([disabled]), textarea:visible:not([readonly]):not([disabled])').first();
      if ((await target.count()) === 0) test.skip(true, 'no keyboard field on this page');
      await page.evaluate(() => {
        const w = window as any;
        w.__valueWrites = [];
        const d = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!;
        Object.defineProperty(HTMLInputElement.prototype, 'value', {
          configurable: true,
          get: d.get,
          set(v) {
            if (document.activeElement === this) w.__valueWrites.push(String(this.name || this.id) + '=' + String(v).slice(0, 20) + ' ' + (new Error().stack || '').split('\n').slice(2, 4).join(' | '));
            d.set!.call(this, v);
          },
        });
      });
      await target.click({ trial: false }).catch(() => {});
      const key = page.locator('#osk button[data-k="a"]');
      if (!(await key.isVisible().catch(() => false))) test.skip(true, 'keyboard did not open on this field');
      await page.evaluate(() => { (window as any).__valueWrites.length = 0; });
      await key.click();
      await page.waitForTimeout(150);
      const all = await page.evaluate(() => (window as any).__valueWrites as string[]);
      const writes = all.filter((w) => !HANDOFF_FIELDS.some((f) => w.startsWith(f + '=')));
      expect(writes, `page scripts wrote the focused field on ${route}`).toEqual([]);
    });
  }
});
