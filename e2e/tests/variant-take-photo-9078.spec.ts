import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { closeItemForm, openNewItemForm } from './helpers';

// ut-docs#9078: a variant's picture can be taken with the camera, like the
// item's (catalog-camera-android-5190.spec.ts). Each variant row has Take a
// Photo and Choose File. The camera input, the viewfinder and the shrinking are
// the item's own. The system camera itself is not opened here: the test hands
// the page the file it would return.

type Shell = 'android' | 'iphone' | 'desktop';
// camera: true = answers at once; 'held' = answers when the test calls __answer().
type Opts = { reader?: boolean; camera?: boolean | 'held' };

async function prepare(page: Page, shell: Shell, opts: Opts = {}) {
  await page.addInitScript(({ shell, reader, camera }) => {
    const w = window as any;
    if (shell === 'android') w.AndroidKiosk = {};
    if (shell === 'iphone') Object.defineProperty(navigator, 'userAgent', { get: () => 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)' });
    w.__gumCalls = 0; w.__clicks = []; w.__uploads = []; w.__live = 0; w.__blobs = null;
    Object.defineProperty(navigator, 'mediaDevices', {
      configurable: true,
      value: { getUserMedia: () => {
        w.__gumCalls++;
        if (!camera) return new Promise(() => {});
        const start = () => {
          const c = document.createElement('canvas'); c.width = 1600; c.height = 1200;
          c.getContext('2d')!.fillRect(0, 0, 1600, 1200);
          const stream = (c as any).captureStream(20) as MediaStream;
          stream.getTracks().forEach((t) => {
            w.__live++;
            const stop = t.stop.bind(t); let on = true;
            t.stop = () => { if (on) { on = false; w.__live--; } stop(); };
          });
          return stream;
        };
        if (camera === true) return Promise.resolve(start());
        return new Promise((res) => { (w.__waiting ||= []).push(() => res(start())); });
      } },
    });
    w.__answer = () => (w.__waiting || []).splice(0).forEach((f: () => void) => f());
    if (camera) { // headless Chromium on CI never decodes a fake camera's frames
      Object.defineProperty(HTMLVideoElement.prototype, 'videoWidth', { configurable: true, get: () => 1600 });
      Object.defineProperty(HTMLVideoElement.prototype, 'videoHeight', { configurable: true, get: () => 1200 });
    }
    // __blobs = []: encoding a picture waits until the test lets it go.
    const toBlob = HTMLCanvasElement.prototype.toBlob;
    HTMLCanvasElement.prototype.toBlob = function (cb: BlobCallback, ...rest: any) {
      toBlob.call(this, (b) => { if (w.__blobs) w.__blobs.push(() => cb(b)); else cb(b); }, ...rest);
    };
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
  }, { shell, reader: !!opts.reader, camera: opts.camera || false });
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
async function hand(page: Page, selector: string, holdNext = false) {
  await page.evaluate(async ({ sel, holdNext }) => {
    const c = document.createElement('canvas');
    c.width = 3264; c.height = 2448;
    c.getContext('2d')!.fillRect(0, 0, c.width, c.height);
    const blob: Blob = await new Promise((res) => c.toBlob((b) => res(b!), 'image/jpeg', 0.9));
    const dt = new DataTransfer();
    dt.items.add(new File([blob], 'IMG_0001.jpg', { type: 'image/jpeg' }));
    if (holdNext) (window as any).__blobs = [];
    const input = document.querySelector(sel) as HTMLInputElement;
    input.files = dt.files;
    input.dispatchEvent(new Event('change', { bubbles: true }));
  }, { sel: selector, holdNext });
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

// --- Review findings -------------------------------------------------------
const row = (page: Page, name: string) => page.locator('.vg-row:not(.vg-new)').filter({ has: page.locator(`input[name="name"][value="${name}"]`) });
const idOf = (page: Page, name: string) => row(page, name).locator('input[name="variant_id"]').inputValue();
const live = (page: Page) => page.evaluate(() => (window as any).__live as number);
const answer = (page: Page) => page.evaluate(() => (window as any).__answer());
const letGo = (page: Page) => page.evaluate(() => { const b = (window as any).__blobs; (window as any).__blobs = null; b.forEach((f: () => void) => f()); });
const held = (page: Page) => expect.poll(() => page.evaluate(() => (window as any).__blobs.length)).toBe(1);
const finder = '#image-viewfinder';
const capture = '#image-viewfinder-capture-btn';
const LOST = 'The photo was not saved';
async function openOther(page: Page, tab = 'image') {
  await closeItemForm(page);
  await page.locator('.catalog-row', { hasText: 'Butter 250g' }).click();
  await page.locator(`#item-form-tab-${tab}`).click();
}

test('1: with the preview open for Large, a press on Small makes it the one; the preview says whose', async ({ page }) => {
  await withoutCutout(page);
  await prepare(page, 'desktop', { camera: true });
  await openVariants(page, ['Large', 'Small']);
  const small = await idOf(page, 'Small');
  await take(page, 'Large').click();
  await expect(page.locator(finder)).toContainText('Large');
  await take(page, 'Small').click();
  await expect(page.locator(finder)).toContainText('Small');
  await expect(page.locator(finder)).not.toContainText('Large');
  await expect.poll(() => live(page)).toBe(1); // the first camera was stopped
  await Promise.all([saved(page), page.locator(capture).click()]);
  expect((await uploads(page)).map((u) => u.variant)).toEqual([small]);
});

test('1: a second press before a slow camera answers wins too', async ({ page }) => {
  await withoutCutout(page);
  await prepare(page, 'desktop', { camera: 'held' });
  await openVariants(page, ['Large', 'Small']);
  const small = await idOf(page, 'Small');
  await take(page, 'Large').click();
  await take(page, 'Small').click();
  await answer(page);
  await expect(page.locator(finder)).toContainText('Small');
  await expect.poll(() => live(page)).toBe(1);
  await Promise.all([saved(page), page.locator(capture).click()]);
  expect((await uploads(page)).map((u) => u.variant)).toEqual([small]);
});

test('2: Retake stays with the variant in the offer', async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page, ['Large', 'Small']);
  const large = await idOf(page, 'Large');
  await take(page, 'Large').click();
  await hand(page, CAMERA);
  await expect(page.locator(`${OFFER} [data-cutout-target]`)).toHaveText('Large');
  await choose(page, 'Small').click(); // and cancelled
  await page.locator(`${OFFER} [data-cutout-action="retake"]`).evaluate((b: HTMLElement) => b.click());
  expect(await clicks(page)).toEqual(['camera', 'file', 'camera']);
  await hand(page, CAMERA);
  await expect(page.locator(`${OFFER} [data-cutout-target]`)).toHaveText('Large');
  await Promise.all([saved(page), page.locator(`${OFFER} [data-cutout-action="original"]`).click()]);
  expect((await uploads(page)).map((u) => u.variant)).toEqual([large]);
});

test('3: another press while the picture is being made does not take it away', async ({ page }) => {
  await withoutCutout(page);
  await prepare(page, 'desktop', { camera: true });
  await openVariants(page, ['Large', 'Small']);
  const large = await idOf(page, 'Large');
  await take(page, 'Large').click();
  await expect(page.locator(finder)).toBeVisible();
  await page.evaluate(() => { (window as any).__blobs = []; });
  await page.locator(capture).click();
  await held(page);
  await take(page, 'Small').click();
  await Promise.all([saved(page), letGo(page)]);
  expect((await uploads(page)).map((u) => u.variant)).toEqual([large]);
  // Small's preview is still there, for Small.
  await expect(page.locator(finder)).toContainText('Small');
});

for (const leave of ['tab', 'editor', 'item'] as const) {
  for (const whose of ['variant', 'item'] as const) {
    test(`4: a camera that answers after the ${leave} was left is stopped (${whose})`, async ({ page }) => {
      await prepare(page, 'desktop', { camera: 'held' });
      await openVariants(page);
      if (whose === 'variant') await take(page).click();
      else {
        await page.locator('#item-form-tab-image').click();
        await page.locator('#image-camera-btn').click();
      }
      expect(await gum(page)).toBe(1);
      if (leave === 'tab') await page.locator('#item-form-tab-details').click();
      if (leave === 'editor') await closeItemForm(page);
      if (leave === 'item') await openOther(page, whose === 'variant' ? 'variants' : 'image');
      await answer(page);
      await expect.poll(() => live(page)).toBe(0);
      await expect(page.locator(finder)).toBeHidden();
      expect(await page.locator(finder).evaluate((f: HTMLElement) => f.hidden)).toBe(true);
    });
  }
}

test('4: a photo that arrives when another item is open says so, and lands nowhere', async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page);
  await take(page).click();
  await hand(page, CAMERA, true);
  await held(page);
  await openOther(page, 'variants');
  await expect(page.locator('#catalog-variants input[name="panelItem"]').first()).toHaveValue('itm009');
  await letGo(page);
  await expect(page.locator('#item-form-msg')).toContainText(LOST);
  expect(await uploads(page)).toHaveLength(0);
  await expect(page.locator(OFFER)).toBeHidden();
});

// Right after the switch the first item's rows can still be there: the new
// rows come only when the server answers.
for (const from of ['camera', 'preview', 'file'] as const) {
  test(`4: the message also comes before the other item's rows are there (${from})`, async ({ page }) => {
    await prepare(page, from === 'preview' ? 'desktop' : 'android', { camera: from === 'preview' });
    await openVariants(page);
    let release = () => {};
    const gate = new Promise<void>((r) => { release = r; });
    await page.route(/item-variants\?item_id=itm009/, async (route) => { await gate; await route.continue(); });
    if (from !== 'file') await take(page).click();
    if (from === 'preview') {
      await expect(page.locator(finder)).toBeVisible();
      await page.evaluate(() => { (window as any).__blobs = []; });
      await page.locator(capture).click();
    } else await hand(page, from === 'camera' ? CAMERA : FILE, true);
    await held(page);
    await openOther(page, 'variants');
    await letGo(page);
    await expect(page.locator('#item-form-msg')).toContainText(LOST);
    await expect(page.locator(OFFER)).toBeHidden();
    expect(await uploads(page)).toHaveLength(0);
    release();
    await expect(page.locator('#catalog-variants')).toHaveAttribute('data-item-id', 'itm009');
  });
}

for (const from of ['#image-file', CAMERA]) {
  test(`5: the item's photo from ${from} is not given to an item opened meanwhile`, async ({ page }) => {
    await prepare(page, 'android');
    await openVariants(page);
    await page.locator('#item-form-tab-image').click();
    if (from === CAMERA) await page.locator('#image-camera-btn').click();
    await hand(page, from, true);
    await held(page);
    await openOther(page);
    await letGo(page);
    await expect(page.locator('#item-form-msg')).toContainText(LOST);
    expect(await page.locator('#image-file').evaluate((i: HTMLInputElement) => i.files!.length)).toBe(0);
    await expect(page.locator('#image-cutout')).toBeHidden();
    await expect(page.locator('#image-upload-btn')).toBeDisabled();
  });
}

test("5: the item's Choose File shrinks a photo over 6 megapixels that is under 1.5 MB", async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page);
  await page.locator('#item-form-tab-image').click();
  await hand(page, '#image-file');
  await page.locator('#image-cutout [data-cutout-action="original"]').click();
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/catalog/item/image') && r.request().method() === 'POST'),
    page.locator('#image-upload-btn').click(),
  ]);
  expect(res.status()).toBe(200);
  expect((await uploads(page))[0]).toMatchObject({ edge: 1024, type: 'image/jpeg' });
});

test('a small PNG keeps its transparency, on the item and on a variant', async ({ page }) => {
  await prepare(page, 'android');
  await openVariants(page);
  for (const [tab, input] of [['variants', FILE], ['image', '#image-file']]) {
    await page.locator(`#item-form-tab-${tab}`).click();
    await page.evaluate(async (sel) => {
      const c = document.createElement('canvas'); c.width = 300; c.height = 200; // nothing drawn: all clear
      const blob: Blob = await new Promise((res) => c.toBlob((b) => res(b!), 'image/png'));
      const dt = new DataTransfer(); dt.items.add(new File([blob], 'clear.png', { type: 'image/png' }));
      const i = document.querySelector(sel) as HTMLInputElement; i.files = dt.files;
      i.dispatchEvent(new Event('change', { bubbles: true }));
    }, input);
    await expect(page.locator(tab === 'image' ? '#image-cutout' : OFFER)).toBeVisible();
    const got = await page.locator(input).evaluate(async (i: HTMLInputElement) => {
      const f = i.files![0], b = await createImageBitmap(f);
      const c = document.createElement('canvas'); c.width = b.width; c.height = b.height;
      const g = c.getContext('2d')!; g.drawImage(b, 0, 0);
      return { type: f.type, w: b.width, alpha: g.getImageData(5, 5, 1, 1).data[3] };
    });
    expect(got).toEqual({ type: 'image/png', w: 300, alpha: 0 });
  }
});

// The picture cell must not push the row wider: the fixed Save then covers the
// barcode cell on a 1280 px tablet. Before the two buttons the row's columns
// and gaps came to 55.6rem.
for (const lang of ['en', 'fa']) {
  test(`1280x800 (${lang}): the row is at most 1.5rem wider than before`, async ({ page }) => {
    await prepare(page, 'android');
    await page.setViewportSize({ width: 1280, height: 800 });
    await openVariants(page);
    if (lang !== 'en') {
      const name = await page.locator('#item-name').inputValue();
      await page.goto(`/catalog?lang=${lang}`);
      await page.locator('.catalog-row', { hasText: name }).click();
      await page.locator('#item-form-tab-variants').click();
    }
    const r = page.locator('.vg-row:not(.vg-new)');
    await r.scrollIntoViewIfNeeded();
    const m = await r.evaluate((el) => {
      const rem = parseFloat(getComputedStyle(document.documentElement).fontSize);
      const cs = getComputedStyle(el);
      const tracks = cs.gridTemplateColumns.split(' ').map(parseFloat);
      const cell = el.querySelector('.vg-img')!.getBoundingClientRect();
      const inner = [...el.querySelectorAll('.vg-img button, .vg-img .thumb-ph')].map((b) => b.getBoundingClientRect());
      return {
        rem: (tracks.reduce((a, b) => a + b, 0) + parseFloat(cs.columnGap) * (tracks.length - 1)) / rem,
        inside: inner.every((b) => b.left >= cell.left - 1 && b.right <= cell.right + 1),
        touch: [...el.querySelectorAll('.vg-img button')].every((b) => b.getBoundingClientRect().width >= 46 && b.getBoundingClientRect().height >= 46),
      };
    });
    await page.screenshot({ path: test.info().outputPath(`variant-photo-1280-${lang}.png`) });
    await page.goto('/catalog?lang=en');
    expect(m.rem).toBeLessThanOrEqual(55.6 + 1.5);
    expect(m.inside).toBe(true);
    expect(m.touch).toBe(true);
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
