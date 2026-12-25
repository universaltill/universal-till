import { test, expect, type Page, type BrowserContext, type Browser } from '@playwright/test';
import { probeField, KEYBOARD_FIELD } from './osk-probe';

// Owner 2026-12-16: on an Android tablet, the first-run (install-time) setup
// showed TWO keyboards, ours and Android's. Owner decision the same day: while
// our on-screen keyboard is on (auto on a touch screen, or forced on), the
// system keyboard must never show, on any page or field.
//
// The browser decides whether to open its own keyboard AT FOCUS TIME, so every
// text-like field must already carry inputmode="none" when it is first
// focused. This walks the first-run wizard as a touch tablet and records, from
// a focusin listener installed before any page script, the inputmode each
// field had when its focus dispatch finished. It fails on any field
// that was focused (or exists) without the guard, and on our keyboard opening
// with no keys.
//
// Two ways this broke, both covered:
//  - setup.html/login.html (standalone documents, no base.html) loaded osk.js
//    without the layout data, so the keyboard opened with no letters and the
//    text fields stayed unguarded;
//  - a UI language with no keyboard layout of its own: osk.js left its text
//    fields unguarded but still opened our keyboard, so both showed.
//
// Own fresh till (run-till-firstrun.sh, project `firstrun-osk`), never the
// `auth` till: login.spec.ts completes the wizard there. This spec never
// submits the wizard, so its till stays at first boot for every test.

const TOUCH_TABLET = {
  viewport: { width: 1280, height: 800 },
  deviceScaleFactor: 1,
  isMobile: true,
  hasTouch: true,
};

const TEXT_TYPES = ['text', 'search', 'password', 'email', 'url', 'number', 'tel'];

async function tabletPage(browser: Browser): Promise<{ ctx: BrowserContext; p: Page }> {
  const ctx = await browser.newContext(TOUCH_TABLET);
  const p = await ctx.newPage();
  await p.emulateMedia({ reducedMotion: 'reduce' });
  await p.addInitScript((types: string[]) => {
    (window as any).__oskFocus = [];
    // Read at the END of the focus dispatch (window, bubble phase): the
    // browser picks its keyboard after the focus handlers ran, so a guard
    // set by a capture-phase focusin handler still counts.
    window.addEventListener('focusin', (e) => {
      const t = e.composedPath()[0] as HTMLElement;
      if (!t || !t.tagName) return;
      const isText = t.tagName === 'TEXTAREA' ||
        (t.tagName === 'INPUT' && types.indexOf((t as HTMLInputElement).type) !== -1);
      if (!isText) return;
      (window as any).__oskFocus.push({
        field: (t as HTMLInputElement).name || t.id || t.getAttribute('data-testid') || t.outerHTML.slice(0, 60),
        inputmode: t.getAttribute('inputmode'),
      });
    });
  }, TEXT_TYPES);
  return { ctx, p };
}

// Waits for osk.js to have run (it publishes window.UTOSK).
async function oskReady(p: Page) {
  await p.waitForFunction(() => !!(window as any).UTOSK);
}

// Every text-like field in the document that a keyboard could type in.
async function unguardedFields(p: Page): Promise<string[]> {
  return p.evaluate((types: string[]) => {
    const bad: string[] = [];
    document.querySelectorAll('input, textarea').forEach((n) => {
      const el = n as HTMLInputElement;
      if (el.tagName === 'INPUT' && types.indexOf(el.type) === -1) return;
      if (el.readOnly || el.disabled || el.dataset.osk === 'off') return;
      if (el.getAttribute('inputmode') !== 'none') bad.push(el.name || el.id || el.outerHTML.slice(0, 60));
    });
    return bad;
  }, TEXT_TYPES);
}

async function focusLog(p: Page): Promise<{ field: string; inputmode: string | null }[]> {
  return p.evaluate(() => (window as any).__oskFocus);
}

async function expectOurKeyboardOnly(p: Page, field: ReturnType<Page['locator']>) {
  await field.tap();
  await expect(p.locator('#osk')).toBeVisible();
  // Never an empty keyboard: it must have keys to type with.
  await expect.poll(() => p.locator('#osk .osk-key').count()).toBeGreaterThan(9);
  await expect(field).toHaveAttribute('inputmode', 'none');
}

async function walkWizard(p: Page) {
  const step = (n: number) => p.locator(`[data-step="${n}"]`);
  expect(await unguardedFields(p), 'fields without inputmode="none" at load').toEqual([]);

  await step(1).locator('.setup-nav button').last().tap();
  await step(2).locator('h1').waitFor();
  const showAll = step(2).locator('button', { hasText: 'Show all countries' });
  if (await showAll.isVisible()) await showAll.tap();
  // Step 2 has two search boxes: the country search (only with the full
  // country list open) and the currency search.
  const search = step(2).locator('[data-testid=setup-country-search]');
  if (await search.isVisible()) await expectOurKeyboardOnly(p, search);
  await expectOurKeyboardOnly(p, step(2).locator('[data-testid=setup-currency-search]'));
  await step(2).locator('button.picker-tile[value="GB"]').tap();
  await expectOurKeyboardOnly(p, step(2).locator('input[name=city]'));
  await step(2).locator('input[name=city]').fill('Leeds');
  await step(2).locator('.setup-nav button').last().tap();

  const storeName = p.locator('input[name=store_name]');
  await storeName.waitFor();
  await expectOurKeyboardOnly(p, storeName);
  await storeName.fill('test-osk-first-run');
  await expectOurKeyboardOnly(p, p.locator('input[name=till_name]'));
  await p.locator('input[name=till_name]').fill('Front');

  // Anything added later (htmx swaps, dialogs, script) is guarded before focus too.
  await p.evaluate(() => {
    const d = document.createElement('dialog');
    d.innerHTML = '<input id="late-text"><textarea id="late-area"></textarea><input id="late-mail" type="email">';
    document.body.appendChild(d);
    d.show();
  });
  for (const id of ['late-text', 'late-area', 'late-mail']) {
    await expect(p.locator('#' + id)).toHaveAttribute('inputmode', 'none');
  }

  expect(await unguardedFields(p), 'fields without inputmode="none" after the walk').toEqual([]);
  const log = await focusLog(p);
  expect(log.length, 'the walk focused text fields').toBeGreaterThan(2);
  expect(log.filter((f) => f.inputmode !== 'none'), 'fields focused WITHOUT the guard (the system keyboard opens on these)').toEqual([]);
}

test.describe('first run on a touch tablet: our keyboard only, never the system one', () => {
  test('setup wizard in English', async ({ browser }) => {
    const { ctx, p } = await tabletPage(browser);
    try {
      await p.goto('/setup?lang=en');
      await oskReady(p);
      await walkWizard(p);
    } finally {
      await ctx.close();
    }
  });

  // A UI language with no keyboard layout of its own (a language plugin can
  // ship any locale). The page is served as-is with only <html lang> changed,
  // so this needs no language plugin installed.
  test('setup wizard in a language with no keyboard layout of its own', async ({ browser }) => {
    const { ctx, p } = await tabletPage(browser);
    try {
      await p.route('**/setup?lang=en', async (route) => {
        const res = await route.fetch();
        const body = (await res.text()).replace(/<html lang="[^"]*"/, '<html lang="zz"');
        await route.fulfill({ response: res, body });
      });
      await p.goto('/setup?lang=en');
      await oskReady(p);
      expect(await p.evaluate(() => document.documentElement.lang)).toBe('zz');
      await walkWizard(p);
    } finally {
      await ctx.close();
    }
  });

  // A field focused before osk.js ran (autofocus, or a script's .focus() on
  // a slow first boot) is guarded as soon as osk.js runs.
  test('a field already focused before the keyboard script runs is guarded', async ({ browser }) => {
    const { ctx, p } = await tabletPage(browser);
    try {
      let release!: () => void;
      const gate = new Promise<void>((r) => { release = r; });
      await p.route('**/public/osk.js*', async (route) => { await gate; await route.continue(); });
      // Deferred scripts hold DOMContentLoaded back, so wait for the parsed field only.
      await p.goto('/setup?lang=en', { waitUntil: 'commit' });
      await p.locator('input[name=store_name]').waitFor({ state: 'attached' });
      const focused = await p.evaluate(() => {
        const el = document.querySelector('input[name=store_name]') as HTMLInputElement;
        for (let a: HTMLElement | null = el; a; a = a.parentElement) {
          a.removeAttribute('x-cloak');
          a.removeAttribute('hidden');
          a.style.display = 'block';
        }
        el.focus();
        return document.activeElement === el && !(window as any).UTOSK;
      });
      expect(focused, 'the field took focus before osk.js ran').toBe(true);
      release();
      await oskReady(p);
      const active = p.locator('input[name=store_name]');
      await expect(active).toHaveAttribute('inputmode', 'none');
      // The keyboard decision was taken at the unguarded focus: osk.js must
      // re-focus the field once guarded so the browser decides again.
      await expect.poll(async () => (await focusLog(p)).map((f) => f.field + ':' + f.inputmode))
        .toEqual(['store_name:null', 'store_name:none']);
      await expect(active).toBeFocused();
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1220 (one field form): every wizard step the first run walks, every
  // keyboard field on it typed in with a real key tap: no page script may write
  // the focused field, and no email/number type may be left at input time. The
  // step list is read from the page (country-dependent steps only show for some
  // countries); the contact-details step (step 9) carries the real email, tel
  // and url fields. Never submits the wizard (this till stays at first boot).
  test('setup wizard: every step, every field takes keys with no page write and no email/number type', async ({ browser }) => {
    const { ctx, p } = await tabletPage(browser);
    try {
      await p.goto('/setup?lang=en');
      await oskReady(p);
      const seen: string[] = [];
      const typed: string[] = [];
      for (let guard = 0; guard < 14; guard++) {
        const section = p.locator('#setup-form section[data-step]:visible').first();
        await section.waitFor();
        const n = await section.getAttribute('data-step');
        if (seen.includes(n!)) break;
        seen.push(n!);
        const fields = section.locator(KEYBOARD_FIELD);
        const count = await fields.count();
        for (let i = 0; i < count; i++) {
          const f = fields.nth(i);
          if (!(await f.isVisible())) continue;
          typed.push(`${n}:` + (await probeField(p, f)));
        }
        if (n === '7') break; // the done step: submitting would leave first boot
        // answer the step so Next is accepted
        const set = async (sel: string, v: string) => { const l = p.locator(sel); if (await l.isVisible().catch(() => false)) await l.fill(v); };
        // the probe left its key in the country search, which filters GB out: clear it first
        if (n === '2') { await set('[data-testid=setup-country-search]', ''); const t = section.locator('button.picker-tile[value="GB"]'); if (await t.count()) await t.first().tap(); await set('input[name=city]', 'Leeds'); }
        if (n === '4') { await set('input[name=store_name]', 'osk-wizard'); await set('input[name=till_name]', 'Front'); }
        if (n === '5') { const tile = section.locator('.picker-tile, [data-shop-type]').first(); if (await tile.count()) await tile.tap(); }
        if (n === '6') { await set('input[name=pin]', '4829'); await set('input[name=pin_confirm]', '4829'); }
        const skip = section.getByTestId('setup-details-skip');
        const next = n === '9' && (await skip.count()) ? skip : section.locator('[data-next]').last().or(section.locator('.setup-nav button').last()).first();
        await next.tap();
        await p.waitForTimeout(300);
      }
      console.log('WIZARD steps visited: ' + seen.join(',') + ' | fields typed: ' + typed.join(', '));
      expect(seen.length, 'the wizard walked several steps').toBeGreaterThan(3);
      expect(typed.length, 'fields typed in').toBeGreaterThan(3);
    } finally {
      await ctx.close();
    }
  });
});
