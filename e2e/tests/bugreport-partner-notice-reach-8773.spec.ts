import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { openPhoneDrawer, setOskMode } from './helpers';

// ut-docs#8773, third review: a person who can reach the box ticks it at the
// first tap, wherever the panel is scrolled, and what draws over the text or
// changes it still keeps the tick from counting. On the till of
// run-till-partner-notice.sh, like the other partner notice specs.
const box = (page: Page) => page.locator('#ir-partner-confirm');
// !important on every declaration: the till's light effects mode (CI runs it)
// forces filter and text-shadow off with !important, and the test style must win.
const important = (css: string) => css.replace(/;?\s*}/g, ' !important; }').replace(/;(?!\s*!)(?=\s*[a-z-]+\s*:)/g, ' !important;');
const panel = (page: Page) => page.getByTestId('bugreport-panel');

test.afterEach(async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await setOskMode(page, 'auto');
});

async function openPanel(page: Page) {
  await page.goto('/');
  if ((page.viewportSize()?.width ?? 1280) < 700) await openPhoneDrawer(page);
  await page.getByTestId('bugreport-toggle').click();
  await expect(box(page)).toBeAttached();
  await page.waitForTimeout(300);
}

// The middle of the box, when a finger can reach it there.
async function reach(page: Page) {
  return page.evaluate(() => {
    const b = document.getElementById('ir-partner-confirm')!;
    const r = b.getBoundingClientRect();
    const x = r.left + r.width / 2, y = r.top + r.height / 2;
    return document.elementFromPoint(x, y) === b ? { x, y } : null;
  });
}

async function save(page: Page) {
  await page.evaluate(() => {
    (document.getElementById('ir-note') as HTMLTextAreaElement).value = 'reach';
    (document.getElementById('ir-contact-email') as HTMLInputElement).value = 'owner@shop.example';
  });
  const req = page.waitForRequest((r) => r.url().includes('/api/issue-reports') && r.method() === 'POST');
  await page.evaluate(() => document.getElementById('ir-save-btn')!.click());
  await req;
  await expect(page.locator('#ir-note')).toHaveValue('');
}

// How much of the text lies below the phone's sticky head and inside the panel.
async function shareInSight(page: Page) {
  return page.evaluate(() => {
    const p = document.getElementById('bugreport-panel')!.getBoundingClientRect();
    const head = document.querySelector('#bugreport-panel .bugreport-head')!.getBoundingClientRect();
    const top = Math.max(p.top, head.bottom);
    const range = document.createRange();
    range.selectNodeContents(document.getElementById('ir-partner-notice')!);
    let all = 0, seen = 0;
    for (const l of Array.from(range.getClientRects())) { all += l.height; seen += Math.max(0, Math.min(l.bottom, p.bottom) - Math.max(l.top, top)); }
    return all ? seen / all : 0;
  });
}

// With at least half of the text in sight the first tap counts. With less,
// the first tap brings the text in and the second counts: nobody is stuck.
test('phone 360x640: wherever the panel is scrolled, a box a finger reaches ticks at the first tap, or the second when most of the text was out of sight', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 640 });
  await openPanel(page);
  const max = await panel(page).evaluate((p) => p.scrollHeight - p.clientHeight);
  const refused: number[] = [];
  let tried = 0;
  for (let top = 0; top <= max; top += 6) {
    await panel(page).evaluate((p, t) => { p.scrollTop = t; }, top);
    await page.waitForTimeout(30);
    const at = await reach(page);
    if (!at) continue;
    tried++;
    const mostlyInSight = (await shareInSight(page)) >= 0.5;
    await page.mouse.click(at.x, at.y);
    if (!(await box(page).isChecked()) && !mostlyInSight) {
      await page.waitForTimeout(100);
      const again = await reach(page);
      if (again) await page.mouse.click(again.x, again.y);
    }
    if (!(await box(page).isChecked())) refused.push(top);
    else await box(page).evaluate((b) => (b as HTMLElement).click()); // untick (a script's click may untick)
    await expect(box(page)).not.toBeChecked();
  }
  expect(tried).toBeGreaterThan(5);
  expect(refused, 'scroll positions where the tick did not hold').toEqual([]);
});

test('1024x600: a refused tick, Save a moment later, then the next report ticks at the first tap', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 600 });
  await openPanel(page);
  await page.addStyleTag({ content: '#ir-partner-notice { opacity: 0 }' }).then((h) => h.evaluate((e) => { e.id = 'e2e-hide'; }));
  await box(page).focus();
  await page.keyboard.press('Space');
  await expect(page.locator('#ir-partner-refused')).not.toBeEmpty();
  await page.evaluate(() => document.getElementById('e2e-hide')!.remove());
  await page.waitForTimeout(80);
  await save(page);
  // The person sees the text again without scrolling, and the first tap counts.
  await expect(page.locator('#ir-partner-notice')).toBeInViewport({ ratio: 1 });
  const at = await reach(page);
  expect(at).not.toBeNull();
  await page.mouse.click(at!.x, at!.y);
  await expect(box(page)).toBeChecked();
});

for (const osk of ['off', 'on'] as const) {
  for (const [w, h] of [[1024, 600], [1280, 800]] as const) {
    test(`${w}x${h}, on-screen keyboard ${osk}: after typing the email address the first tap on the box counts, or the second when most of the text was out of sight`, async ({ page }) => {
      await page.setViewportSize({ width: w, height: h });
      await setOskMode(page, osk);
      await openPanel(page);
      await page.locator('#ir-contact-email').click();
      await page.waitForTimeout(300);
      const at = await reach(page);
      test.skip(!at, 'the keyboard covers the box: nothing to tap');
      const mostlyInSight = (await shareInSight(page)) >= 0.5;
      await page.mouse.click(at!.x, at!.y);
      if (!mostlyInSight) { // the first tap brought the text in, the second counts
        await page.waitForTimeout(100);
        const again = await reach(page);
        expect(again).not.toBeNull();
        if (!(await box(page).isChecked())) await page.mouse.click(again!.x, again!.y);
      }
      await expect(box(page)).toBeChecked();
    });
  }
}

const COVER = 'position:fixed;inset:0;z-index:99999;pointer-events:none;';
const CASES: [string, string, string][] = [
  ['a cover drawn only by ::before', '#e2e-cov::before{content:"";position:absolute;inset:0;background:#fff}', `d.style.cssText='${COVER}'`],
  ['a cover drawn only by a thick border', '', `d.style.cssText='${COVER}box-sizing:border-box;border:400px solid #fff'`],
  ['a cover inside a shadow root', '', `d.style.cssText='${COVER}';d.attachShadow({mode:'open'}).innerHTML='<div style="position:absolute;inset:0;background:#fff"></div>'`],
  ['a picture in the colour of the text behind it', '#bugreport-panel .bugreport-partner-confirm{background-image:linear-gradient(rgb(100,116,139),rgb(100,116,139))}', ''],
  ['a thick line through the text', '#ir-partner-notice{text-decoration:line-through;text-decoration-thickness:1.1em}', ''],
  ['a smear of text shadow', '#ir-partner-notice{text-shadow:0 0 6px rgb(100,116,139),2px 0 6px rgb(100,116,139)}', ''],
  ['letters shown as dots', '#ir-partner-notice{-webkit-text-security:disc}', ''],
  ['text clipped away', '#bugreport-panel .bugreport-partner-confirm > span{clip-path:inset(0 0 0 100%)}', ''],
  ['the last letters in a zero-size font', '', `n.innerHTML=n.textContent.slice(0,-30)+'<span style="font-size:0">'+n.textContent.slice(-30)+'</span>'`],
  ['a hidden part', '', `n.innerHTML='<span style="visibility:hidden">'+n.textContent+'</span>'`],
  ['a part in the colour of the panel', '', `n.innerHTML='<span style="color:#fff">'+n.textContent+'</span>'`],
  ['another text in its place', '', `n.textContent='Tick here so that support can answer you faster, thank you very much.'`],
];
for (const [name, css, js] of CASES) {
  test(`${name}: the tick does not count`, async ({ page }) => {
    await openPanel(page);
    if (css) await page.addStyleTag({ content: important(css) });
    await page.evaluate((js) => {
      const d = document.createElement('div'); d.id = 'e2e-cov'; document.body.appendChild(d);
      const n = document.getElementById('ir-partner-notice')!;
      // eslint-disable-next-line no-eval
      if (js) eval(js);
      void n;
    }, js);
    const at = await reach(page);
    if (at) await page.mouse.click(at.x, at.y);
    else { await box(page).focus(); await page.keyboard.press('Space'); }
    await expect(box(page)).not.toBeChecked();
  });
}

test('control: nothing over the text, the tick counts', async ({ page }) => {
  await openPanel(page);
  const at = await reach(page);
  await page.mouse.click(at!.x, at!.y);
  await expect(box(page)).toBeChecked();
});
