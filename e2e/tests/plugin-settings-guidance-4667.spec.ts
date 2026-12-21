import { test, expect } from './fixtures';
import type { Browser, BrowserContext, Page } from '@playwright/test';
import { startWorkerTill, type WorkerTill } from './worker-till';
import { watchConsole } from './helpers';
import en from '../../web/locales/en.json';

// ut-docs#4667 (ADR-0121 S6): the "Where do I find this?" guide popover and
// the Paste button on a plugin settings page, against a till seeded with a
// plugin that declares them (e2e/seed_guidance_plugin: "account" is text with
// guide + guide_url + paste, "token" a secret with paste). The Clipboard API
// is stubbed per context: missing, denied, empty and a real value; the
// Popover API is removed in one context to drive the fallback. Core strings
// come from web/locales/en.json. Serial: one till, a fresh context per test.
test.describe.configure({ mode: 'serial' });

const URL = '/plugins/com.example.e2e-guidance/settings';

let till: WorkerTill;

test.beforeAll(async ({}, workerInfo) => {
  test.setTimeout(240_000);
  till = await startWorkerTill(workerInfo.parallelIndex, { extraSeeds: ['./e2e/seed_guidance_plugin'] });
});

test.afterAll(async () => {
  await till?.stop();
});

type Clip = 'missing' | 'denied' | 'empty' | 'ok';

// openWith opens the page in a fresh context whose navigator.clipboard (and,
// with noPopover, the Popover API) is replaced before any page script runs.
async function openWith(browser: Browser, clip: Clip | null, opts: { noPopover?: boolean } = {}): Promise<{ context: BrowserContext; page: Page }> {
  const context = await browser.newContext({ baseURL: till.url, viewport: { width: 1024, height: 600 } });
  await context.addInitScript(({ clip, noPopover }) => {
    if (noPopover) delete (HTMLElement.prototype as { popover?: unknown }).popover;
    if (!clip) return;
    if (clip === 'missing') {
      Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true });
      return;
    }
    const readText = clip === 'denied'
      ? () => Promise.reject(new DOMException('Read permission denied.', 'NotAllowedError'))
      : () => Promise.resolve(clip === 'empty' ? '  \n' : '  pasted-value \n');
    Object.defineProperty(navigator, 'clipboard', { value: { readText }, configurable: true });
  }, { clip, noPopover: !!opts.noPopover });
  const page = await context.newPage();
  await page.emulateMedia({ reducedMotion: 'reduce', colorScheme: 'light' });
  await page.goto(URL);
  await expect(page.locator('#ps-form')).toBeVisible();
  return { context, page };
}

const field = (p: Page, key: string) => p.locator('.ps-field').filter({ has: p.locator(`[name="setting_${key}"]`) });
const pasteBtn = (p: Page, key: string) => p.locator(`[data-ps-paste="${key}"]`);

test('no Clipboard API: the Paste buttons stay hidden', async ({ browser }) => {
  const { context, page } = await openWith(browser, 'missing');
  const done = watchConsole(page);
  await expect(pasteBtn(page, 'account')).toBeHidden();
  await expect(pasteBtn(page, 'token')).toBeHidden();
  done();
  await context.close();
});

test('a refused read hides the button and says why; the field keeps its value', async ({ browser }) => {
  const { context, page } = await openWith(browser, 'denied');
  const done = watchConsole(page);
  const input = page.locator('[name="setting_account"]');
  await expect(input).toHaveValue('acct-1');
  await pasteBtn(page, 'account').click();
  await expect(field(page, 'account').locator('[data-ps-paste-msg]')).toHaveText(en['plugins.settings.paste_denied']);
  await expect(pasteBtn(page, 'account')).toBeHidden();
  await expect(input).toHaveValue('acct-1');
  // Fable re-review: one refusal means this screen cannot read the clipboard
  // at all, so every Paste button goes, and stays gone after an htmx swap.
  await expect(pasteBtn(page, 'token')).toBeHidden();
  await page.evaluate(() => document.dispatchEvent(new CustomEvent('htmx:afterSwap', { bubbles: true })));
  await expect(pasteBtn(page, 'account')).toBeHidden();
  await expect(pasteBtn(page, 'token')).toBeHidden();
  done();
  await context.close();
});

test('an empty clipboard never wipes the field', async ({ browser }) => {
  const { context, page } = await openWith(browser, 'empty');
  const done = watchConsole(page);
  const input = page.locator('[name="setting_account"]');
  await pasteBtn(page, 'account').click();
  // Let the resolved read settle before asserting nothing changed.
  await page.evaluate(() => new Promise((r) => setTimeout(r, 100)));
  await expect(input).toHaveValue('acct-1');
  await expect(pasteBtn(page, 'account')).toBeVisible();
  done();
  await context.close();
});

test('a pasted value is trimmed into its own field only', async ({ browser }) => {
  const { context, page } = await openWith(browser, 'ok');
  const done = watchConsole(page);
  await pasteBtn(page, 'token').click();
  await expect(page.locator('[name="setting_token"]')).toHaveValue('pasted-value');
  await expect(page.locator('[name="setting_account"]')).toHaveValue('acct-1');
  done();
  await context.close();
});

test('the guide opens as a popover with escaped text, QR and host, and closes', async ({ browser }) => {
  const { context, page } = await openWith(browser, null);
  const done = watchConsole(page);
  const guide = field(page, 'account').locator('.ps-guide');
  await expect(guide).toBeHidden();
  await field(page, 'account').getByRole('button', { name: en['plugins.settings.guide.open'] }).click();
  await expect(guide).toBeVisible();
  await expect(guide.locator('.ps-guide-text')).toContainText('<b>Settings</b>');
  await expect(guide.locator('b')).toHaveCount(0);
  await expect(guide.locator('img')).toBeVisible();
  await expect(guide.getByRole('link', { name: 'console.example.com' })).toHaveAttribute('target', '_blank');
  await guide.getByRole('button', { name: en['plugins.settings.guide.close'] }).click();
  await expect(guide).toBeHidden();
  done();
  await context.close();
});

test('without the Popover API the guide starts hidden and its buttons still work', async ({ browser }) => {
  const { context, page } = await openWith(browser, null, { noPopover: true });
  const done = watchConsole(page);
  const guide = field(page, 'account').locator('.ps-guide');
  await expect(guide).toBeHidden();
  await expect(guide).not.toHaveAttribute('popover', /.*/);
  const open = field(page, 'account').getByRole('button', { name: en['plugins.settings.guide.open'] });
  await open.click();
  await expect(guide).toBeVisible();
  await guide.getByRole('button', { name: en['plugins.settings.guide.close'] }).click();
  await expect(guide).toBeHidden();
  await expect(open).toBeFocused();
  await open.click();
  await expect(guide).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(guide).toBeHidden();
  await expect(open).toBeFocused();
  done();
  await context.close();
});
