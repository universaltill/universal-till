import type { Locator, Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { answerTillConfirm, openPhoneDrawer, setOskMode } from './helpers';

// ut-docs#8773: a support partner may read a report only when a person really
// saw who can read it and said so. The text counts when nothing lies over it
// at the moment the person ticks the box beside it, not when it is merely
// inside the panel. The till's own covering screens are used here, on the
// till of run-till-partner-notice.sh (the shipped build has the notice off).
const TILLS = [[1024, 600], [1280, 800]] as const;
const MARKER = /name="partner_notice"\r?\n\r?\n1\r?\n/;
const box = (page: Page) => page.locator('#ir-partner-confirm');

test.beforeEach(async ({ page }) => { await page.request.post('/api/pos/reset'); });
test.afterEach(async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 }); // a phone's sheet covers the settings
  await setOskMode(page, 'auto');
  await page.request.post('/api/pos/reset');
});

// Opens the panel under whatever is on screen: a click by the pointer would
// need the cover away.
async function openPanelBehind(page: Page) {
  await page.evaluate(() => document.getElementById('bugreport-toggle')!.click());
  await expect(page.locator('#ir-contact-email')).toHaveCount(1);
  await page.waitForTimeout(400); // anything that watches the text has seen it by now
}

// What a person can still do to a covered box: reach it by Tab and press Space.
async function tickByKeyboard(page: Page) {
  if (!(await box(page).count())) return;
  await box(page).evaluate((el) => (el as HTMLElement).focus({ preventScroll: true }));
  await page.keyboard.press('Space');
}

async function save(page: Page): Promise<string> {
  await page.evaluate(() => {
    (document.getElementById('ir-note') as HTMLTextAreaElement).value = 'covered notice';
    (document.getElementById('ir-contact-email') as HTMLInputElement).value = 'owner@shop.example';
  });
  const req = page.waitForRequest((r) => r.url().includes('/api/issue-reports') && r.method() === 'POST');
  await page.evaluate(() => document.getElementById('ir-save-btn')!.click());
  const body = (await req).postData() ?? '';
  await expect(page.locator('#ir-note')).toHaveValue(''); // saved: the draft is gone
  return body;
}

// What a person with a finger does. The keyboard closes when another field
// gets the focus, and then the text is in sight: only the tap is a fair try.
async function tapWhereTheBoxIs(page: Page) {
  if (!(await box(page).count())) return;
  const b = (await box(page).boundingBox())!;
  await page.mouse.click(b.x + b.width / 2, b.y + b.height / 2);
}

type Cover = { name: string; still?: (page: Page) => Locator; attempt?: (page: Page) => Promise<void>; before?: (page: Page) => Promise<void>; cover: (page: Page) => Promise<void>; uncover: (page: Page) => Promise<void> };
const COVERS: Cover[] = [
  {
    name: 'a question dialog and its dimmed page',
    cover: async (page) => {
      await page.evaluate(() => { void (window as any).UT.confirm('Remove this line?', { ok: 'Remove' }); });
      await expect(page.locator('#ut-confirm')).toBeVisible();
    },
    uncover: async (page) => { await answerTillConfirm(page, 'cancel'); },
  },
  {
    name: 'the payment screen',
    cover: async (page) => {
      await page.getByRole('textbox').first().fill('5000000000012');
      await page.locator('.scan-row button[type=submit]').click();
      await expect(page.locator('#basket')).toContainText('Coca-Cola');
      await page.getByTestId('payment-open').click();
      await expect(page.locator('#payment-overlay')).toBeVisible();
    },
    uncover: async (page) => {
      await page.evaluate(() => (document.getElementById('payment-overlay') as HTMLDialogElement).close());
      await expect(page.locator('#payment-overlay')).toBeHidden();
    },
  },
  {
    // The panel can be dragged, and keeps its place: here behind the keyboard.
    name: 'the on-screen keyboard',
    still: (page) => page.locator('#osk.osk-open'),
    attempt: tapWhereTheBoxIs,
    before: async (page) => {
      await setOskMode(page, 'on');
      await page.goto('/');
      await page.getByTestId('bugreport-toggle').click();
      const head = (await page.locator('.bugreport-head h2').boundingBox())!;
      await page.mouse.move(head.x + 20, head.y + 8);
      await page.mouse.down();
      await page.mouse.move(head.x + 20, page.viewportSize()!.height - 200, { steps: 5 });
      await page.mouse.up();
      await page.getByTestId('bugreport-close').click();
    },
    cover: async (page) => {
      await page.getByRole('textbox').first().click();
      await expect(page.locator('#osk.osk-open')).toBeVisible();
    },
    uncover: async (page) => {
      await setOskMode(page, 'off');
      await page.reload();
      await page.getByTestId('bugreport-toggle').click();
    },
  },
  {
    // Its dimming lets every tap through, so a hit test alone misses it.
    name: 'the guided tour',
    still: (page) => page.getByTestId('tour-ring'),
    cover: async (page) => {
      await page.goto('/?tour=1');
      await expect(page.getByTestId('tour-ring')).toBeAttached();
    },
    uncover: async (page) => {
      await page.goto('/');
      await page.getByTestId('bugreport-toggle').click();
    },
  },
  {
    name: 'another notice over a few words',
    cover: async (page) => {
      await page.evaluate(() => {
        const t = document.createElement('div');
        t.className = 'toast info';
        t.id = 'e2e-toast';
        t.textContent = 'Saved';
        t.style.cssText = 'pointer-events:none;min-width:0;width:60px;padding:2px;transform:none;visibility:hidden';
        document.body.appendChild(t);
      });
      // Over the text as soon as there is one on screen.
      await page.evaluate(() => {
        const t = document.getElementById('e2e-toast')!;
        const place = () => {
          const r = document.getElementById('ir-partner-notice')!.getBoundingClientRect();
          if (r.width) { t.style.left = `${r.left + r.width / 2}px`; t.style.top = `${r.top}px`; t.style.visibility = 'visible'; }
          if (t.isConnected) requestAnimationFrame(place);
        };
        place();
      });
    },
    uncover: async (page) => { await page.evaluate(() => document.getElementById('e2e-toast')!.remove()); },
  },
];

for (const [w, h] of TILLS) {
  test.describe(`${w}x${h}`, () => {
    test.use({ viewport: { width: w, height: h } });

    for (const c of COVERS) {
      test(`under ${c.name} the text does not count; uncovered and ticked it does`, async ({ page }) => {
        await c.before?.(page);
        await page.goto('/');
        await c.cover(page);
        await openPanelBehind(page);
        await (c.attempt ?? tickByKeyboard)(page);
        if (c.still) await expect(c.still(page), 'the cover is still there').toBeAttached();
        expect(await save(page)).not.toContain('partner_notice');

        await c.uncover(page);
        if (!(await page.getByTestId('bugreport-panel').isVisible())) await page.getByTestId('bugreport-toggle').click();
        await box(page).check();
        expect(await save(page)).toMatch(MARKER);
      });
    }

    test('on screen but not ticked, or ticked and taken back: nothing is sent', async ({ page }) => {
      await page.goto('/');
      await page.getByTestId('bugreport-toggle').click();
      await page.waitForTimeout(400);
      expect(await save(page)).not.toContain('partner_notice');
      await box(page).check();
      await box(page).uncheck();
      expect(await save(page)).not.toContain('partner_notice');
    });

    test('the lock screen ends it: after unlocking the person ticks again', async ({ page }) => {
      await page.goto('/');
      await page.getByTestId('bugreport-toggle').click();
      if (await box(page).count()) await box(page).check();
      await page.goto('/login');
      await page.goto('/');
      if (!(await page.getByTestId('bugreport-panel').isVisible())) await page.getByTestId('bugreport-toggle').click();
      await page.waitForTimeout(400);
      expect(await save(page)).not.toContain('partner_notice');
    });

    test('text and box are both on screen as the panel opens', async ({ page }) => {
      await page.goto('/');
      await page.getByTestId('bugreport-toggle').click();
      const panel = (await page.getByTestId('bugreport-panel').boundingBox())!;
      for (const el of [page.locator('#ir-partner-notice'), box(page)]) {
        const b = (await el.boundingBox())!;
        expect(b.y).toBeGreaterThanOrEqual(panel.y);
        expect(b.y + b.height).toBeLessThanOrEqual(panel.y + panel.height);
      }
    });
  });
}

test('phone: behind the keyboard it does not count', async ({ page }) => {
  await page.setViewportSize({ width: 360, height: 480 });
  await setOskMode(page, 'on');
  await page.goto('/');
  await openPhoneDrawer(page);
  await page.getByTestId('bugreport-toggle').click();
  await page.locator('#ir-note').click();
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  await tapWhereTheBoxIs(page);
  await expect(page.locator('#osk.osk-open')).toBeVisible();
  if (await box(page).count()) await expect(box(page)).not.toBeChecked();
});
