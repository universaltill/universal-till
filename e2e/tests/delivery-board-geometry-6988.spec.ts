import { test, expect } from './fixtures';

// ut-docs#6988 Tester D1: at 1024x600 (the primary till size) a delivery
// card was wider than its board column: the column's grid track took the
// card's min-content width (an unbreakable platform name, the Accept button),
// so the card overlapped the next column and the Accept button was cut off.
// Markup tests cannot see this; this measures the real layout.
//
// Runs in the `delivery` project (own till on 8108 with seeded delivery
// orders, run-till-delivery.sh), workers: 1.

const SIZES = [
  { width: 1024, height: 600 },
  { width: 1280, height: 800 },
];

for (const viewport of SIZES) {
  for (const kiosk of [false, true]) {
    test(`every delivery card fits its column at ${viewport.width}x${viewport.height}${kiosk ? ' (kiosk)' : ''}`, async ({ page }) => {
      await page.setViewportSize(viewport);
      await page.goto('/channel-orders?view=delivery');
      if (kiosk) {
        await page.evaluate(() => document.body.classList.add('kiosk'));
      }
      const cards = page.locator('#delivery-board .delivery-card');
      await expect(cards.first()).toBeVisible();
      const misfits = await page.evaluate(() => {
        const out: string[] = [];
        for (const card of Array.from(document.querySelectorAll<HTMLElement>('#delivery-board .delivery-card'))) {
          const col = card.closest<HTMLElement>('.delivery-col');
          if (!col) continue;
          const c = col.getBoundingClientRect();
          const k = card.getBoundingClientRect();
          if (k.left < c.left - 0.5 || k.right > c.right + 0.5) {
            out.push(`${card.id}: card ${k.left.toFixed(0)}..${k.right.toFixed(0)} outside column ${c.left.toFixed(0)}..${c.right.toFixed(0)}`);
          }
          for (const b of Array.from(card.querySelectorAll<HTMLElement>('button'))) {
            const r = b.getBoundingClientRect();
            if (r.width === 0) continue; // a closed panel's button
            if (r.right > k.right + 0.5 || r.left < k.left - 0.5) {
              out.push(`${card.id}: button "${b.textContent?.trim()}" ${r.left.toFixed(0)}..${r.right.toFixed(0)} outside card ${k.left.toFixed(0)}..${k.right.toFixed(0)}`);
            }
          }
        }
        return out;
      });
      expect(misfits).toEqual([]);
      // The seed's accept button is really there (the test must measure it).
      await expect(page.locator('#delivery-board [data-delivery-action="accept"]').first()).toBeVisible();
    });
  }
}

// The delivery till never hears from a cloud (dummy credentials, closed port),
// so ten minutes after it boots (cloudSyncStaleAfter) the strip grows its
// "Delivery orders may not reach this till" row and the strip is ~60px taller.
// CI boots every till up front and reaches this project last, so the compact
// height budget below would depend on the run's wall-clock. These geometry
// tests measure the normal strip: serve it without the silent row (the same
// route-swap the no-deadline test uses). The silent row itself is covered by
// the Go template tests.
async function withoutSilentRow(page: import('@playwright/test').Page) {
  await page.route('**/ui/delivery/strip', async (route) => {
    const res = await route.fetch();
    const body = await res.text();
    await route.fulfill({
      response: res,
      body: body.replace(/<span class="delivery-strip-silent"[^>]*>(?:<span[^>]*>[^<]*<\/span>|[^<])*<\/span>/, '').replace(' is-silent', ''),
    });
  });
}

// ut-docs#7486 D1/D2: on a phone the delivery strip rendered ABOVE the top bar
// (it precedes the nav in #ut-page), pushing the bar down ~285px while the
// sale toolbar's fixed Search/Edit icons stayed at y=4..52 over the strip
// title. The bar must be first, the strip compact, nothing overlapping; and
// no raw plugin key anywhere an operator reads.
for (const lang of ['en', 'fa']) {
  test(`phone 360x740 sale screen: strip sits under the bar, compact, no overlap (${lang})`, async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await withoutSilentRow(page);
    await page.goto(`/?lang=${lang}`);
    const strip = page.locator('#delivery-strip [data-testid="delivery-strip"]');
    await expect(strip).toBeVisible();
    const m = await page.evaluate(() => {
      const box = (el: Element | null) => {
        if (!el) return null;
        const r = el.getBoundingClientRect();
        return { top: r.top, bottom: r.bottom, left: r.left, right: r.right, width: r.width, height: r.height };
      };
      const hit = (el: Element | null) => {
        if (!el) return false;
        const r = el.getBoundingClientRect();
        const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
        return !!at && !!at.closest('#delivery-strip');
      };
      const s = document.querySelector('#delivery-strip [data-testid="delivery-strip"]');
      const open = document.querySelector('#delivery-strip [data-testid="delivery-strip-open"]');
      const title = document.querySelector('#delivery-strip [data-strip-title]');
      return {
        strip: box(s), nav: box(document.querySelector('.nav')),
        search: box(document.querySelector('.products-strip-search')),
        edit: box(document.querySelector('.products-strip-edit')),
        open: box(open), titleHit: hit(title), openHit: hit(open),
        scrollW: document.documentElement.scrollWidth, clientW: document.documentElement.clientWidth,
      };
    });
    const overlap = (a: any, b: any) => !!a && !!b && b.width > 0 && a.left < b.right && a.right > b.left && a.top < b.bottom && a.bottom > b.top;
    expect(m.nav!.top).toBe(0); // (f)
    expect(overlap(m.strip, m.nav)).toBe(false); // (a)
    expect(overlap(m.strip, m.search)).toBe(false);
    expect(overlap(m.strip, m.edit)).toBe(false);
    expect(m.titleHit).toBe(true); // (b)
    expect(m.openHit).toBe(true);
    expect(m.strip!.height).toBeLessThanOrEqual(185); // (c)
    expect(m.open!.width).toBeGreaterThanOrEqual(44); // (d)
    expect(m.open!.height).toBeGreaterThanOrEqual(44);
    expect(m.scrollW).toBeLessThanOrEqual(m.clientW); // (e)
  });
}

// ut-docs#7486 review #1/#2. The strip's head is the order with the NEAREST
// deadline and an order without one sorts last, so a no-deadline head cannot be
// seeded next to the other orders: the test serves the real strip with the
// countdown swapped for the exact no-deadline markup (template
// delivery_strip.html, `.NoDeadline` branch, real en text).
for (const lang of ['en', 'fa']) {
  test(`phone 360x740: an order with no accept deadline does not scroll the sale screen sideways (${lang})`, async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    const noDeadline = (html: string) =>
      html.replace(
        /<span class="delivery-countdown[^"]*"[^>]*>[\s\S]*?<\/span>\s*<span class="delivery-countdown-urgent"[\s\S]*?<\/span>\s*<\/span>/,
        '<span class="delivery-countdown"><span>Accept as soon as you can</span></span>',
      );
    let swapped = 0;
    const noSilent = (html: string) =>
      html.replace(/<span class="delivery-strip-silent"[^>]*>(?:<span[^>]*>[^<]*<\/span>|[^<])*<\/span>/, '').replace(' is-silent', '');
    await page.route('**/ui/delivery/strip', async (route) => {
      const res = await route.fetch();
      const body = await res.text();
      const out = noSilent(noDeadline(body));
      if (out !== body) swapped++;
      await route.fulfill({ response: res, body: out });
    });
    await page.goto(`/?lang=${lang}`);
    await expect(page.locator('#delivery-strip [data-testid="delivery-strip"]')).toBeVisible();
    await page.waitForResponse((r) => r.url().includes('/ui/delivery/strip'), { timeout: 15000 }).catch(() => {});
    await expect(page.locator('#delivery-strip .delivery-countdown', { hasText: 'Accept as soon as you can' })).toBeVisible();
    expect(swapped).toBeGreaterThan(0);
    const m = await page.evaluate(() => ({
      scrollW: document.documentElement.scrollWidth, clientW: document.documentElement.clientWidth,
      h: document.querySelector('#delivery-strip [data-testid="delivery-strip"]')!.getBoundingClientRect().height,
    }));
    expect(m.scrollW).toBeLessThanOrEqual(m.clientW);
    expect(m.h).toBeLessThanOrEqual(185);
  });
}

// ut-docs#7486 review #2: at 360 the platform cell was one ellipsised line
// ("Delivery pl...") and the order number never showed.
for (const lang of ['en', 'fa']) {
  test(`phone 360x740: the strip shows the order number, not clipped (${lang})`, async ({ page }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await page.goto(`/?lang=${lang}`);
    const from = page.locator('#delivery-strip [data-testid="delivery-strip"] .delivery-strip-from');
    await expect(from).toBeVisible();
    await expect(from).toContainText('E2E-D101');
    const m = await from.evaluate((el: HTMLElement) => ({
      sw: el.scrollWidth, cw: el.clientWidth, sh: el.scrollHeight, ch: el.clientHeight,
      lineH: parseFloat(getComputedStyle(el).lineHeight) || 20,
    }));
    expect(m.sw).toBeLessThanOrEqual(m.cw);
    expect(m.sh).toBeLessThanOrEqual(m.ch + 1);
    expect(m.ch).toBeLessThanOrEqual(m.lineH * 2 + 2); // at most two lines
  });
}

test('1024x600: the strip stays a short row beside the rail, not over it', async ({ page }) => {
  await page.setViewportSize({ width: 1024, height: 600 });
  await page.goto('/');
  const strip = page.locator('#delivery-strip [data-testid="delivery-strip"]');
  await expect(strip).toBeVisible();
  const m = await page.evaluate(() => {
    const r = (q: string) => document.querySelector(q)!.getBoundingClientRect();
    const s = r('#delivery-strip [data-testid="delivery-strip"]');
    const n = r('.nav');
    return { height: s.height, overlap: s.left < n.right && s.right > n.left && s.top < n.bottom && s.bottom > n.top };
  });
  // Wrapping flex row, unchanged by 7486: 128px on main, 140px now (the shorter
  // generic platform label lets Open fit on row 1, leaving Mute alone on row 2).
  expect(m.height).toBeLessThanOrEqual(150);
  expect(m.overlap).toBe(false);
});

test('no raw plugin key on the sale screen or the delivery board; no-platform order says Delivery platform', async ({ page }) => {
  for (const url of ['/', '/channel-orders?view=delivery']) {
    await page.goto(url);
    await expect(page.locator('#delivery-strip [data-testid="delivery-strip"]')).toBeVisible();
    expect(await page.locator('body').innerText()).not.toMatch(/com\.universaltill\./); // (g)
  }
  await page.goto('/channel-orders?view=delivery');
  await expect(page.locator('#delivery-board').getByText('Delivery platform').first()).toBeVisible(); // E2E-D101
  await expect(page.locator('#delivery-board').getByText('deliverect').first()).toBeVisible(); // E2E-D105
});
