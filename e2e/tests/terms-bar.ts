import { expect, type Locator, type Page } from '@playwright/test';

// ADR-0289: the two answers to the question about the terms are equal. Both
// buttons, and the box above them, are on the screen at every size without
// scrolling, equal in size, weight and colour; a shop is never led to the one
// answer that happens to be visible.

export const SIZES = [
  { width: 1280, height: 800 },
  { width: 1024, height: 600 },
  { width: 1920, height: 1200 },
  { width: 390, height: 844 },
];

export type Answers = { accept: Locator; without: Locator; tick: Locator; name: Locator; undecided?: Locator };

// Inside the viewport AND the topmost thing there: a button under the status
// bar or under the keyboard has a box inside the viewport too.
async function expectOnScreen(l: Locator, what: string) {
  const r = await l.evaluate((el) => {
    const b = el.getBoundingClientRect();
    const at = (x: number, y: number) => { const t = document.elementFromPoint(x, y); return !!t && (el === t || el.contains(t)); };
    return {
      box: [b.left, b.top, b.right, b.bottom].map(Math.round), view: [window.innerWidth, window.innerHeight],
      inside: b.width > 0 && b.left >= 0 && b.top >= 0 && b.right <= window.innerWidth + 0.5 && b.bottom <= window.innerHeight + 0.5,
      hit: at(b.left + b.width / 2, b.top + 3) && at(b.left + b.width / 2, b.bottom - 3),
    };
  });
  expect.soft(r.inside && r.hit, `${what} is on the screen: ${JSON.stringify(r)}`).toBe(true);
}

export async function expectBothAnswers(page: Page, a: Answers, when: string) {
  await expectOnScreen(a.accept, `${when}: Accept`);
  await expectOnScreen(a.without, `${when}: without the cloud`);
  await expectOnScreen(a.tick, `${when}: the box`);
  if (a.undecided) await expectOnScreen(a.undecided, `${when}: I may not decide this`);
  const look = (l: Locator) => l.evaluate((el) => { const c = getComputedStyle(el); return [c.backgroundColor, c.color, c.fontWeight, c.fontSize, c.borderColor, c.opacity].join(' '); });
  expect.soft(await look(a.without), `${when}: equal weight and colour`).toBe(await look(a.accept));
  const [yes, no, tick] = [await a.accept.boundingBox(), await a.without.boundingBox(), await a.tick.boundingBox()];
  if (!yes || !no || !tick) throw new Error(`${when}: an answer has no box`);
  expect.soft(Math.abs(yes.width - no.width), `${when}: equal width`).toBeLessThanOrEqual(1);
  expect.soft(Math.abs(yes.height - no.height), `${when}: equal height`).toBeLessThanOrEqual(1);
  expect.soft(tick.y + tick.height, `${when}: the box is above both`).toBeLessThanOrEqual(Math.min(yes.y, no.y));
  if (page.viewportSize()!.width > 480) expect.soft(Math.abs(yes.y - no.y), `${when}: side by side`).toBeLessThanOrEqual(1);
  else expect.soft(Math.abs(yes.x - no.x), `${when}: one above the other`).toBeLessThanOrEqual(1);
  const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  expect.soft(wide, `${when}: no sideways scroll`).toBeLessThanOrEqual(0);
}

// The last line of the text can be read above the bar.
export async function expectTextReachable(last: Locator, bar: Locator, when: string) {
  await last.evaluate((el) => el.scrollIntoView({ block: 'end' }));
  await last.page().mouse.move(0, 0);
  await last.evaluate((el) => { for (let p = el.parentElement; p; p = p.parentElement) p.scrollTop = p.scrollHeight; });
  const [t, b] = [await last.boundingBox(), await bar.boundingBox()];
  expect.soft(t!.y + t!.height, `${when}: the last text ends above the bar`).toBeLessThanOrEqual(b!.y + 1);
}
