import { test, expect } from './fixtures';
import type { Page } from '@playwright/test';
import { answerTillConfirm } from './helpers';

// ut-docs#126 (L3): after "Allow card taps" the card is replaced; focus moves to
// the new title, but only when the answer carries data-focus-after-action
// (the grant's 200). There is no devicepay bridge on desktop, so a fixture
// card is injected and /settings/tap-to-pay/grant is answered by page.route.

const TITLE = (marker: boolean) =>
  `<section id="tap-settings" class="card tap-settings"><div id="tap-status"><h2 id="tap-settings-title" tabindex="-1"${marker ? ' data-focus-after-action' : ''}>Ready</h2></div>` +
  `<div class="tap-actions"><button type="button" id="tap-grant" hx-post="/settings/tap-to-pay/grant" hx-target="#tap-settings" hx-swap="outerHTML">Allow</button></div></section>`;

async function fixture(page: Page, confirm: boolean) {
  await page.goto('/settings');
  await page.evaluate(({ h, c }) => {
    const host = document.createElement('div');
    host.innerHTML = h;
    if (c) {
      const b = host.querySelector('#tap-grant') as HTMLElement;
      b.setAttribute('hx-confirm', 'Allow card taps?');
      b.setAttribute('data-confirm-ok', 'Allow');
    }
    document.body.appendChild(host);
    (window as any).htmx.process(host);
  }, { h: TITLE(false), c: confirm });
}

const activeId = (page: Page) => page.evaluate(() => document.activeElement && (document.activeElement as HTMLElement).id);

test.describe('tap settings focus after grant (ut-docs#126)', () => {
  test('grant 200 with the marker focuses the title', async ({ page }) => {
    await page.route('**/settings/tap-to-pay/grant', (r) => r.fulfill({ status: 200, contentType: 'text/html', body: TITLE(true) }));
    await fixture(page, false);
    await page.locator('#tap-grant').click();
    await expect.poll(() => activeId(page)).toBe('tap-settings-title');
    await expect(page.locator('#tap-settings-title')).not.toHaveAttribute('data-focus-after-action', '');
  });

  test('grant 200 through the real confirm dialog, keyboard OK, still focuses the title', async ({ page }) => {
    await page.route('**/settings/tap-to-pay/grant', (r) => r.fulfill({ status: 200, contentType: 'text/html', body: TITLE(true) }));
    await fixture(page, true);
    await page.locator('#tap-grant').focus();
    await page.keyboard.press('Enter');
    await answerTillConfirm(page, 'confirm');
    await expect.poll(() => activeId(page)).toBe('tap-settings-title');
  });

  test('409 without the marker does not focus the title', async ({ page }) => {
    await page.route('**/settings/tap-to-pay/grant', (r) => r.fulfill({ status: 409, contentType: 'text/html', body: TITLE(false) }));
    await fixture(page, false);
    await page.locator('#tap-grant').click();
    await page.waitForTimeout(300);
    expect(await activeId(page)).not.toBe('tap-settings-title');
  });

  test('poll-shaped answers without the marker, swapped twice, never take focus', async ({ page }) => {
    await page.route('**/settings/tap-to-pay/grant', (r) => r.fulfill({ status: 200, contentType: 'text/html', body: TITLE(false) }));
    await fixture(page, false);
    await page.locator('#tap-grant').click();
    await page.waitForTimeout(300);
    await page.locator('#tap-grant').click();
    await page.waitForTimeout(300);
    expect(await activeId(page)).not.toBe('tap-settings-title');
  });
});
