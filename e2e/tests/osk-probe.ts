import { expect, type Locator, type Page } from '@playwright/test';

// Shared probe for the OSK "one field form" specs (osk-one-field-*-1220).
// Not a spec (no .spec.ts suffix), so no lane picks it up on its own.
//
// What it measures, on the field the keyboard serves:
//  - every script write to a FOCUSED field's .value (Android restarts its input
//    connection on such a write: the per-key keyboard blink). osk.js edits with
//    setRangeText, which is not a .value write, so a clean run has none;
//  - the type of the field at the moment each `input` event fired (capture
//    phase, before any page handler): must be text, never email/number.

// A reviewed hand-off: the focus moves to another field in the same step.
export const HANDOFF_FIELDS = ['settings-home-q'];

// The field types osk.js serves (wantsOSK) and nothing else: a time/date/range
// input is native on purpose.
export const KEYBOARD_FIELD =
  'input:is([type=text],[type=search],[type=password],[type=email],[type=url],[type=number],[type=tel],:not([type])):not([readonly]):not([disabled]):not([data-osk="off"]), textarea:not([readonly]):not([disabled])';

export async function oskReady(page: Page) {
  await page.waitForFunction(() => !!(window as any).UTOSK);
}

export async function installSpy(page: Page) {
  await page.evaluate(() => {
    const w = window as any;
    if (w.__oskSpy) { w.__oskSpy.writes.length = 0; w.__oskSpy.inputs.length = 0; return; }
    w.__oskSpy = { writes: [] as string[], inputs: [] as { id: string; type: string }[] };
    for (const C of [HTMLInputElement, HTMLTextAreaElement]) {
      const d = Object.getOwnPropertyDescriptor(C.prototype, 'value')!;
      Object.defineProperty(C.prototype, 'value', {
        configurable: true,
        get: d.get,
        set(v: string) {
          if (document.activeElement === this) {
            w.__oskSpy.writes.push(String((this as any).name || (this as any).id) + '=' + String(v).slice(0, 20) + ' ' + (new Error().stack || '').split('\n').slice(2, 4).join(' | '));
          }
          d.set!.call(this, v);
        },
      });
    }
    document.addEventListener('input', (e) => {
      const t = e.target as HTMLInputElement;
      w.__oskSpy.inputs.push({ id: String(t.name || t.id), type: t.type });
    }, true);
  });
}

export async function spyState(page: Page): Promise<{ writes: string[]; inputs: { id: string; type: string }[] }> {
  return page.evaluate(() => {
    const s = (window as any).__oskSpy;
    return { writes: s.writes.slice(), inputs: s.inputs.slice() };
  });
}

// The key to press for the keyboard layer the field opened: a letter on the
// letter layer, a digit on the numeric pad.
export async function anyKey(page: Page, before = ''): Promise<string> {
  // Letter layer (has SPACE): first single non-digit key of the page's own layout
  // (fa has no "a"). Numeric pad: a digit that changes the value.
  if ((await page.locator('#osk button[data-k="SPACE"]').count()) > 0) {
    const keys = await page.locator('#osk button[data-k]').evaluateAll((bs) => bs.map((b) => (b as HTMLElement).dataset.k || ''));
    return keys.find((k) => [...k].length === 1 && !/[0-9]/.test(k) && !/[.,;:'"!?@#\-]/.test(k)) || 'a';
  }
  return before === '5' ? '6' : '5';
}

export async function fieldId(f: Locator): Promise<string> {
  return f.evaluate((e) => (e as HTMLInputElement).name || e.id || e.outerHTML.slice(0, 50));
}

// Tap the field, open the keyboard, tap one key, and assert the one-form
// contract. Returns the id for reporting.
export async function probeField(page: Page, field: Locator, label = ''): Promise<string> {
  const id = label || (await fieldId(field));
  await installSpy(page);
  await field.scrollIntoViewIfNeeded().catch(() => {});
  await field.click();
  await expect(page.locator('#osk.osk-open'), `keyboard opens for ${id}`).toBeVisible();
  // Type form: at the moment of focus the field is already canonical.
  const form = await field.evaluate((e) => ({ type: (e as HTMLInputElement).type, im: e.getAttribute('inputmode') }));
  expect(form, `${id} canonical form while focused`).toEqual({ type: expect.stringMatching(/^(text|search|password|tel|url|textarea)$/), im: 'none' });
  const before = await field.inputValue();
  const key = await anyKey(page, before);
  await page.evaluate(() => { const s = (window as any).__oskSpy; s.writes.length = 0; s.inputs.length = 0; });
  await page.locator(`#osk button[data-k="${key}"]`).click();
  await expect.poll(async () => (await spyState(page)).inputs.length, { message: `${id}: an input event fired` }).toBeGreaterThan(0);
  await page.waitForTimeout(100);
  const st = await spyState(page);
  const writes = st.writes.filter((w) => !HANDOFF_FIELDS.some((f) => w.startsWith(f + '=')));
  expect(writes, `${id}: a page script wrote the focused field`).toEqual([]);
  expect(st.inputs.filter((i) => i.type === 'email' || i.type === 'number'), `${id}: type at input time`).toEqual([]);
  const after = await field.inputValue();
  expect(after, `${id}: value changed`).not.toBe(before);
  return id;
}

// Probe every visible keyboard field inside `scope`; returns their ids.
export async function probeVisibleIn(page: Page, scope: Locator): Promise<string[]> {
  const fields = scope.locator(KEYBOARD_FIELD);
  const n = await fields.count();
  const done: string[] = [];
  for (let i = 0; i < n; i++) {
    const f = fields.nth(i);
    if (!(await f.isVisible())) continue;
    done.push(await probeField(page, f));
  }
  return done;
}
