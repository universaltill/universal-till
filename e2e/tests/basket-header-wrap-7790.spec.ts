import { test, expect, type Page } from './fixtures';
import { watchConsole } from './helpers';

// ut-docs#7790 (end-user report, German UI): the basket's Price/Total headers
// broke "GESAMT" mid-word, leaving a lone "T" on a second line. Header words
// now never wrap; a word too long for the column is clipped with an ellipsis
// inside its own cell. Pinned on the rendered layout, not the CSS text: the
// real header cells are given the longest shipped one-word headers (German,
// Turkish, Arabic) and measured at every till tier, ui_scale and direction.
// Independent of the German overlay, so it holds whether or not CI loaded it.
const WIDTHS = [1280, 1024, 901, 600, 481, 360];
const SCALES = ['1', '1.5', '2'];
const FITS = [
  { dir: 'ltr', lang: 'de', price: 'PREIS', total: 'GESAMT' },
  { dir: 'ltr', lang: 'tr', price: 'FIYAT', total: 'TOPLAM' },
  { dir: 'rtl', lang: 'ar', price: 'السعر', total: 'الإجمالي' },
];

type Cell = { text: string; lines: number; clipped: boolean; rect: { l: number; r: number; t: number; b: number } };

async function measure(page: Page, scale: string, dir: string, lang: string, price: string, total: string) {
  return page.evaluate(({ scale, dir, lang, price, total }) => {
    const html = document.documentElement;
    html.style.setProperty('--ui-scale', scale);
    html.dir = dir;
    html.lang = lang;
    const ths = document.querySelectorAll<HTMLElement>('.basket thead th');
    ths[2].textContent = price;
    ths[3].textContent = total;
    const cell = (th: HTMLElement) => {
      const cs = getComputedStyle(th);
      const r = th.getBoundingClientRect();
      // Lines the text occupies, read from a probe that may wrap at word
      // boundaries only would hide the bug; read the cell's own line boxes.
      const range = document.createRange();
      range.selectNodeContents(th);
      const tops = new Set([...range.getClientRects()].map((x) => Math.round(x.top)));
      return {
        text: th.textContent || '',
        lines: tops.size,
        clipped: th.scrollWidth > th.clientWidth,
        wraps: cs.whiteSpace !== 'nowrap',
        rect: { l: r.left, r: r.right, t: r.top, b: r.bottom },
      };
    };
    return [cell(ths[2]), cell(ths[3])];
  }, { scale, dir, lang, price, total });
}

function overlap(a: Cell['rect'], b: Cell['rect']) {
  return Math.min(a.r, b.r) - Math.max(a.l, b.l) > 0.5 && Math.min(a.b, b.b) - Math.max(a.t, b.t) > 0.5;
}

test('basket Price/Total headers never break mid-word (ut-docs#7790)', async ({ page }) => {
  test.setTimeout(120_000);
  const assertClean = watchConsole(page);
  await page.goto('/');
  await page.waitForSelector('.basket thead th');
  for (const width of WIDTHS) {
    await page.setViewportSize({ width, height: 800 });
    for (const scale of SCALES) {
      for (const f of FITS) {
        const ctx = `${width}px scale ${scale} ${f.lang}`;
        const [p, t] = await measure(page, scale, f.dir, f.lang, f.price, f.total);
        for (const c of [p, t]) {
          expect(c.lines, `${ctx}: "${c.text}" on one line`).toBe(1);
          expect(c.clipped, `${ctx}: "${c.text}" fits its column`).toBe(false);
        }
        expect(overlap(p.rect, t.rect), `${ctx}: Price and Total headers do not overlap`).toBe(false);
      }
      // A translation longer than the column: clipped in its own cell,
      // still one line, never painted over the neighbouring header.
      const [p, t] = await measure(page, scale, 'ltr', 'de', 'EINZELPREIS', 'ZWISCHENSUMME');
      expect(p.lines, `${width}px scale ${scale}: overlong price stays one line`).toBe(1);
      expect(t.lines, `${width}px scale ${scale}: overlong total stays one line`).toBe(1);
      expect(overlap(p.rect, t.rect), `${width}px scale ${scale}: overlong headers do not overlap`).toBe(false);
    }
  }
  assertClean();
});
