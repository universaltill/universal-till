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
