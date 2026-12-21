import { test, expect, Page } from './fixtures';
import { watchConsole } from './helpers';

// Owner report (ut-docs#8240): the blue "1 device waiting to pair" banner (Review) and the
// orange dot on the sidebar sync icon must land on the screen that holds
// Approve and Deny, and Other tills shows the same waiting card at its top.
// The card is one stacked item per till: nothing may scroll sideways.

const SEED_COMMITMENT = 'c'.repeat(64);
const SEED_DEVICE = 'android-till-with-a-rather-long-device-name-from-the-lan';

async function seed(page: Page): Promise<string> {
  const r = await page.request.post('/api/sync/pair-request', {
    data: { device_name: SEED_DEVICE, commitment: SEED_COMMITMENT },
  });
  expect(r.status(), 'seeding a pending pair request').toBe(200);
  return (await r.json()).data.id;
}

async function noSideScroll(page: Page, scope: string) {
  const m = await page.evaluate((sel) => {
    const card = document.querySelector(sel) as HTMLElement;
    const items = Array.from(card.querySelectorAll('.pairing-item')) as HTMLElement[];
    const box = card.getBoundingClientRect();
    return {
      card: [card.scrollWidth, card.clientWidth],
      doc: [document.documentElement.scrollWidth, document.documentElement.clientWidth],
      clipped: items.flatMap((i) => Array.from(i.querySelectorAll('button, select, input, a'))
        .map((e) => e.getBoundingClientRect())
        .filter((b) => b.width > 0 && (b.right > box.right + 1 || b.left < box.left - 1)).map(() => 1)).length,
      items: items.length,
    };
  }, scope);
  expect(m.items).toBeGreaterThan(0);
  expect(m.card[0], 'card scrollWidth').toBeLessThanOrEqual(m.card[1]);
  expect(m.doc[0], 'document scrollWidth').toBeLessThanOrEqual(m.doc[1]);
  expect(m.clipped, 'controls outside the card').toBe(0);
}

// ONE seeded request for every check: pair-request is rate limited per source
// and the till is shared with the other specs.
test('waiting-to-pair links land on Approve/Deny, Other tills shows the card, no sideways scroll (ut-docs#8240)', async ({ page }) => {
  const id = await seed(page);
  try {
    const assertClean = watchConsole(page);

    // The banner's Review link.
    await page.goto('/');
    const link = page.getByTestId('pairing-notice-review');
    await expect(link).toBeVisible({ timeout: 15000 });
    await link.click();
    await expect(page.locator('#settings-tills-add')).toBeVisible();
    await expect(page.locator('#settings-tills-others')).toBeHidden();
    await expect(page.locator('#tills-pairing-card').getByTestId('pending-approve')).toBeVisible();
    await expect(page.locator('#tills-pairing-card').getByTestId('pending-deny')).toBeVisible();

    // The sidebar sync chip with the dot.
    await page.goto('/');
    const chip = page.locator('a.nav-toggle[href="/settings#settings-tills-add"]');
    await expect(chip).toBeVisible({ timeout: 15000 });
    await chip.click();
    await expect(page.locator('#tills-pairing-card').getByTestId('pending-approve')).toBeVisible();

    // Other tills shows the same card above the list.
    await page.goto('/settings#settings-tills-others');
    const card = page.locator('#tills-pairing-card-o');
    await expect(card.getByTestId('pending-approve')).toBeVisible();
    await expect(card.getByTestId('pending-deny')).toBeVisible();
    const top = await page.evaluate(() => {
      const c = document.querySelector('#tills-pairing-card-o') as HTMLElement;
      const o = document.querySelector('#tills-others') as HTMLElement;
      return !!(c.compareDocumentPosition(o) & Node.DOCUMENT_POSITION_FOLLOWING);
    });
    expect(top).toBe(true);

    // No sideways scroll or clipped control on either card at three widths.
    for (const w of [1000, 1300, 1846]) {
      await page.setViewportSize({ width: w, height: 800 });
      await page.goto('/settings#settings-tills-add');
      await expect(page.locator('#tills-pairing-card').getByTestId('pending-approve')).toBeVisible();
      await noSideScroll(page, '#tills-pairing-card');
      await page.goto('/settings#settings-tills-others');
      await expect(page.locator('#tills-pairing-card-o').getByTestId('pending-approve')).toBeVisible();
      await noSideScroll(page, '#tills-pairing-card-o');
    }
    assertClean();
  } finally {
    await page.request.post(`/api/sync/pair-requests/${id}/deny`);
  }
});
