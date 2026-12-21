import { test, expect } from './fixtures';
import * as fs from 'fs';
import * as path from 'path';

// Booking tester round 2 (2026-12-17): on the plugin-view time grid,
// dragging free time from 12:00 to the 13:00 line showed and booked 90 min,
// and the resize grip was ~5% off: the drag measured from the column's
// border box (0.7rem transparent border) and scaled by its clientHeight.
// The real app.css, time-grid-math.js and app.js run here on the markup
// core's calendar.html draws; one hour of pointer travel must be 60 min.
// The maths itself: e2e/unit/time-grid-math_test.js.
const pub = (f: string) => fs.readFileSync(path.join(__dirname, '../../web/public', f), 'utf8');

function grid(): string {
  let slots = '';
  for (let f = 0; f < 600; f += 15) {
    if (f >= 60 && f < 90) continue; // a block sits at 08:00-08:30
    slots += `<button type="submit" class="tg-slot" name="_row" value="t${f}" style="--f:${f};--d:15" aria-label="Book ${f}"></button>`;
  }
  return `<!doctype html><html dir="ltr"><body>
  <section class="tg" data-tg-select="%d min" style="--tg-min:600;--tg-step:15;--tg-cols:1">
   <div class="tg-scroll"><div class="tg-grid"><div class="tg-corner"></div><div class="tg-colhead">A</div>
    <div class="tg-axis"></div>
    <div class="tg-col" role="group" aria-label="A">
     <form class="tg-layer" method="post" action="/x"><input type="hidden" name="_action" value="pick">${slots}</form>
     <form class="tg-layer" method="post" action="/x"><input type="hidden" name="_action" value="open">
      <button type="submit" class="tg-block tg-tone-1" name="_row" value="b1" style="--f:60;--d:30;--l:0;--n:1" aria-label="Tom">
       <span class="tg-block-title">Tom</span><span class="tg-resize" data-tg-resize aria-hidden="true"></span></button></form>
    </div></div></div>
   <form class="tg-resize-form" hidden method="post" action="/x"><input type="hidden" name="_action" value="size"><input type="hidden" name="_row" value=""><input type="hidden" name="minutes" value=""></form>
   <form class="tg-select-form" hidden method="post" action="/x"><input type="hidden" name="_action" value="sel"><input type="hidden" name="_row" value=""><input type="hidden" name="minutes" value=""></form>
  </section></body></html>`;
}

test.describe('time grid drag scale', () => {
  test.use({ viewport: { width: 1366, height: 900 } });

  test.beforeEach(async ({ page }) => {
    await page.setContent(grid());
    await page.addStyleTag({ content: pub('app.css') });
    await page.addScriptTag({ content: pub('time-grid-math.js') });
    await page.addScriptTag({ content: pub('app.js') });
    // record what the grid posts instead of leaving the page
    await page.evaluate(() => {
      (window as any).posted = [];
      document.addEventListener('submit', (e) => {
        const f = e.target as HTMLFormElement;
        (window as any).posted.push({ action: (f.querySelector('[name=_action]') as HTMLInputElement).value,
          row: (f.querySelector('[name=_row]') as HTMLInputElement)?.value, minutes: (f.querySelector('[name=minutes]') as HTMLInputElement)?.value });
        e.preventDefault();
      }, true);
    });
  });

  test('dragging free time over exactly one hour picks 60 min', async ({ page }) => {
    const start = await page.locator('.tg-slot[value="t180"]').boundingBox(); // 12:00 on a 09:00 axis
    const end = await page.locator('.tg-slot[value="t240"]').boundingBox();   // the 13:00 line
    expect(start && end).toBeTruthy();
    const x = start!.x + start!.width / 2;
    await page.mouse.move(x, start!.y + 2);
    await page.mouse.down();
    await page.mouse.move(x, start!.y + 20, { steps: 3 });
    await page.mouse.move(x, end!.y, { steps: 8 });
    await expect(page.locator('.tg-ghost')).toHaveText('60 min');
    await page.mouse.up();
    const posted = await page.evaluate(() => (window as any).posted);
    expect(posted).toEqual([{ action: 'sel', row: 't180', minutes: '60' }]);
  });

  test('dragging the resize grip down one hour adds 60 min', async ({ page }) => {
    const grip = await page.locator('.tg-resize').boundingBox();
    const a = await page.locator('.tg-slot[value="t180"]').boundingBox();
    const b = await page.locator('.tg-slot[value="t240"]').boundingBox();
    const hour = b!.y - a!.y; // one hour as drawn
    const x = grip!.x + grip!.width / 2, y = grip!.y + grip!.height / 2;
    await page.mouse.move(x, y);
    await page.mouse.down();
    await page.mouse.move(x, y + hour / 2, { steps: 4 });
    await page.mouse.move(x, y + hour, { steps: 4 });
    await page.mouse.up();
    const posted = await page.evaluate(() => (window as any).posted);
    expect(posted).toEqual([{ action: 'size', row: 'b1', minutes: '90' }]);
  });
});
