import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { closeItemForm, openNewItemForm } from './helpers';

// ut-docs#9078: a variant's picture can be taken with the camera, like the
// item's (catalog-camera-android-5190.spec.ts). Each variant row has Take a
// Photo and Choose File. The camera input, the viewfinder and the shrinking are
// the item's own. The system camera itself is not opened here: the test hands
// the page the file it would return.

type Shell = 'android' | 'iphone' | 'desktop';

async function prepare(page: Page, shell: Shell, opts: { reader?: boolean; camera?: boolean } = {}) {
  await page.addInitScript(({ shell, reader, camera }) => {
    const w = window as any;
    if (shell === 'android') w.AndroidKiosk = {};
    if (shell === 'iphone') Object.defineProperty(navigator, 'userAgent', { get: () => 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)' });
    w.__gumCalls = 0; w.__clicks = []; w.__uploads = [];
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: { getUserMedia: () => {
        w.__gumCalls++;
        if (!camera) return new Promise(() => {});
        const c = document.createElement('canvas'); c.width = 1600; c.height = 1200;
        const g = c.getContext('2d')!;
        setInterval(() => { g.fillStyle = '#' + Math.floor(Math.random() * 4095).toString(16).padStart(3, '0'); g.fillRect(0, 0, 1600, 1200); }, 50);
        return Promise.resolve((c as any).captureStream(20));
      } },
    });
    // Count, never open: a real chooser would block the headless page.
    HTMLInputElement.prototype.click = function () {
      if (this.type === 'file') w.__clicks.push(this.hasAttribute('capture') ? 'camera' : 'file');
      else HTMLElement.prototype.click.call(this);
    };
    const send = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.send = function (body?: any) {
      if (body instanceof FormData && body.get('image') instanceof File) {
        w.__uploads.push({ file: body.get('image'), variant: body.get('variant_id') });
      }
      return send.call(this, body);
    };
    if (reader) document.addEventListener('DOMContentLoaded', () => document.body.classList.add('on-reader'));
  }, { shell, reader: !!opts.reader, camera: !!opts.camera });
}

// A user without the Remove background offer gets the panel without it.
async function withoutCutout(page: Page) {
  await page.route((u) => u.pathname.startsWith('/api/catalog/'), async (route) => {
    const res = await route.fetch();
    const type = res.headers()['content-type'] || '';
    if (!type.includes('text/html')) return route.fulfill({ response: res });
    const body = (await res.text())
      .replace(/data-cutout-label="[^"]*"/g, '')
      .replace(/data-cutout-inputs="[^"]*"/g, '');
    return route.fulfill({ response: res, body });
  });
}

let n = 0;
async function openVariants(page: Page, names = ['Large']) {
  const item = `Photo Mug ${Date.now().toString(36)}${n++}`;
  await page.goto('/catalog');
  await openNewItemForm(page);
  await page.locator('#item-name').fill(item);
  await page.locator('#item-price').fill('4.00');
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/catalog/item') && r.request().method() === 'POST'),
    page.locator('#item-form-submit').click(),
  ]);
  await closeItemForm(page);
  await page.locator('.catalog-row', { hasText: item }).click();
  await page.locator('#item-form-tab-variants').click();
  for (const [i, name] of names.entries()) {
    await page.locator('input[form="vf-new"][name="name"]').fill(name);
    await page.locator('input[form="vf-new"].variant-price-major').fill('2.00');
    await page.locator('button[form="vf-new"][type=submit]').click();
    await expect(page.locator('.vg-row:not(.vg-new)')).toHaveCount(i + 1);
  }
}
const take = (page: Page, name = 'Large') => page.getByRole('button', { name: `Take a Photo — ${name}` });
const choose = (page: Page, name = 'Large') => page.getByRole('button', { name: `Choose File — ${name}` });
const clicks = (page: Page) => page.evaluate(() => (window as any).__clicks as string[]);
const gum = (page: Page) => page.evaluate(() => (window as any).__gumCalls as number);
const OFFER = '#variant-image-cutout';

// An 8 MP photo, over the server's 6 MP limit, lands in an input.
async function hand(page: Page, selector: string) {
  await page.evaluate(async (sel) => {
    const c = document.createElement('canvas');
    c.width = 3264; c.height = 2448;
    c.getContext('2d')!.fillRect(0, 0, c.width, c.height);
    const blob: Blob = await new Promise((res) => c.toBlob((b) => res(b!), 'image/jpeg', 0.9));
    const dt = new DataTransfer();
    dt.items.add(new File([blob], 'IMG_0001.jpg', { type: 'image/jpeg' }));
    const input = document.querySelector(sel) as HTMLInputElement;
    input.files = dt.files;
    input.dispatchEvent(new Event('change', { bubbles: true }));
  }, selector);
}
const CAMERA = '#image-file-camera';
const FILE = '.vg-row:not(.vg-new) .vg-img-upload input[type=file]';

const saved = (page: Page) => page.waitForResponse((r) => r.url().includes('/api/catalog/variant/image') && r.request().method() === 'POST');
async function uploads(page: Page) {
  return page.evaluate(async () => Promise.all(((window as any).__uploads as any[]).map(async (u) => {
    const b = await createImageBitmap(u.file);
    return { edge: Math.max(b.width, b.height), type: u.file.type, variant: u.variant };
  })));
}

for (const shell of ['android', 'iphone'] as const) {
  test(`${shell}: Take a Photo opens the system camera; the photo is shrunk, offered, saved`, async ({ page }) => {
    await prepare(page, shell);
    await openVariants(page);
    await take(page).click();
    expect(await clicks(page)).toEqual(['camera']);
    expect(await gum(page)).toBe(0);
    await hand(page, CAMERA);
    await expect(page.locator(OFFER)).toBeVisible(); // the offer comes first
    expect(await uploads(page)).toHaveLength(0);
    const [res] = await Promise.all([saved(page), page.locator(`${OFFER} [data-cutout-action="original"]`).click()]);
    expect(res.status()).toBe(200);
    const sent = await uploads(page);
    expect(sent).toHaveLength(1);
    expect(sent[0]).toMatchObject({ edge: 1024, type: 'image/jpeg' });
    await expect(page.locator('.vg-row:not(.vg-new) .vg-img img')).toHaveAttribute('src', /\/variants\/[^/]+\/thumb\.png/);
  });
}

test('without the offer a taken photo saves at once, on the row it was taken for', async ({ page }) => {
  await withoutCutout(page);
  await prepare(page, 'android');
  await openVariants(page, ['Large', 'Small']);
  const row = page.locator('.vg-row:not(.vg-new)').filter({ has: page.locator('input[value="Small"]') });
  const id = await row.locator('input[name="variant_id"]').inputValue();
  await take(page, 'Small').click();
  const [res] = await Promise.all([saved(page), hand(page, CAMERA)]);
  expect(res.status()).toBe(200);
  expect(await uploads(page)).toEqual([{ edge: 1024, type: 'image/jpeg', variant: id }]);
  // The item's own picture was not touched.
  expect(await page.locator('#image-file').evaluate((i: HTMLInputElement) => i.files!.length)).toBe(0);
});

for (const offer of [true, false]) {
  test(`Choose File still works and shrinks a big photo (${offer ? 'with' : 'without'} the offer)`, async ({ page }) => {
    if (!offer) await withoutCutout(page);
    await prepare(page, 'android');
    await openVariants(page);
    await choose(page).click();
    expect(await clicks(page)).toEqual(['file']);
    const done = saved(page);
    await hand(page, FILE);
    if (offer) await page.locator(`${OFFER} [data-cutout-action="original"]`).click();
    expect((await done).status()).toBe(200);
    const sent = await uploads(page);
    expect(sent).toHaveLength(1);
    expect(sent[0].edge).toBe(1024);
  });
}

test('after Take a Photo for a variant, the item picture still gets its own photo', async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page);
  await take(page).click(); // the camera is cancelled
  await page.locator('#item-form-tab-image').click();
  await page.locator('#image-camera-btn').click();
  await hand(page, CAMERA);
  await expect(page.locator('#image-cutout')).toBeVisible();
  await expect(page.locator(OFFER)).toBeHidden();
});

test('Retake opens what the photo came from', async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page);
  await take(page).click();
  await hand(page, CAMERA);
  await expect(page.locator(OFFER)).toBeVisible();
  // Retake is offered after a result; the button is the panel's own.
  await page.locator(`${OFFER} [data-cutout-action="retake"]`).evaluate((b: HTMLElement) => b.click());
  expect(await clicks(page)).toEqual(['camera', 'camera']);
  await choose(page).click();
  await hand(page, FILE);
  await expect(page.locator(OFFER)).toBeVisible();
  await page.locator(`${OFFER} [data-cutout-action="retake"]`).evaluate((b: HTMLElement) => b.click());
  expect(await clicks(page)).toEqual(['camera', 'camera', 'file', 'file']);
});

for (const reader of [false, true]) {
  test(`${reader ? 'on-reader app' : 'desktop'}: Take a Photo uses the live viewfinder, in the Variants tab`, async ({ page }) => {
    await prepare(page, reader ? 'android' : 'desktop', { reader, camera: true });
    await openVariants(page);
    await take(page).click();
    const finder = page.locator('#item-form-panel-variants #image-viewfinder');
    await expect(finder).toBeVisible();
    expect(await clicks(page)).toEqual([]);
    await expect.poll(() => page.locator('#image-viewfinder-video').evaluate((v: HTMLVideoElement) => v.videoWidth)).toBeGreaterThan(0);
    await page.locator('#image-viewfinder-capture-btn').click();
    await expect(page.locator('#image-viewfinder')).toBeHidden();
    await expect(page.locator(OFFER)).toBeVisible();
    await Promise.all([saved(page), page.locator(`${OFFER} [data-cutout-action="original"]`).click()]);
    expect((await uploads(page))[0].edge).toBe(1024);
    // The item's tab gets the viewfinder back; leaving a tab closes it.
    await take(page).click();
    await expect(finder).toBeVisible();
    await page.locator('#item-form-tab-image').click();
    await expect(page.locator('#image-viewfinder')).toBeHidden();
    await page.locator('#image-camera-btn').click();
    await expect(page.locator('#item-form-panel-image #image-viewfinder')).toBeVisible();
  });
}

for (const lang of ['en', 'fa']) {
  test(`360 px (${lang}): both controls are touch size, apart and not covered`, async ({ page }) => {
    await prepare(page, 'android');
    await page.setViewportSize({ width: 360, height: 740 });
    await openVariants(page);
    if (lang !== 'en') {
      const name = await page.locator('#item-name').inputValue();
      await page.goto(`/catalog?lang=${lang}`);
      await page.locator('.catalog-row', { hasText: name }).click();
      await page.locator('#item-form-tab-variants').click();
    }
    const btns = page.locator('.vg-row:not(.vg-new) .vg-img-upload button');
    await expect(btns).toHaveCount(2);
    await btns.first().scrollIntoViewIfNeeded();
    const boxes = [];
    for (const i of [0, 1]) {
      const b = (await btns.nth(i).boundingBox())!;
      expect(b.width).toBeGreaterThanOrEqual(46);
      expect(b.height).toBeGreaterThanOrEqual(46);
      expect(b.x).toBeGreaterThanOrEqual(0);
      expect(b.x + b.width).toBeLessThanOrEqual(360);
      expect(await btns.nth(i).evaluate((el) => {
        const r = el.getBoundingClientRect();
        return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
      })).toBe(true);
      boxes.push(b);
    }
    const [a, b] = boxes.sort((x, y) => x.x - y.x);
    expect(a.x + a.width <= b.x || a.y + a.height <= b.y || b.y + b.height <= a.y).toBe(true);
    await page.screenshot({ path: test.info().outputPath(`variant-photo-360-${lang}.png`) });
    await page.goto('/catalog?lang=en');
  });
}
