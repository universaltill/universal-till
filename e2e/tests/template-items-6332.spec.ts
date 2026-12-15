import { test, expect, type Page, type APIRequestContext } from './fixtures';

// ut-docs#7429 (ADR-0190 amendment 6): Items row demotion, driven in a real
// browser against a real till (project `templates-items`,
// run-till-templates.sh with UT_E2E_ITEMS_DEMOTION=1, so shop.items_demotion
// is ON; the product never writes that key).
//
// The till starts as a RETAIL shop in legacy mode (no template ledger). The Go
// tests pin the rendered HTML (goldens, switch-off byte identity, cashier
// 403); what only a browser proves is the native <details> fold-out: toggle,
// htmx swap into #items-panel with the rail OOB swap, focus order, touch-size
// geometry at 360 px / 1024x600, RTL and dark theme. Emulated viewports, not
// a real tablet or phone.
//
// One till, one file, tests in order (workers: 1): later tests rely on the
// template accepted in the second one. Every test that changes the type or
// the catalogue puts it back.

const KIOSK = { width: 1024, height: 600 };
const PHONE = { width: 360, height: 640 };
const MIN = 44;

const MAIN3 = ['/catalog', '/categories', '/inventory'];
const ALL5 = ['/catalog', '/categories', '/inventory', '/modifiers', '/catalog/option-sets'];
const TUCKED = ['/modifiers', '/catalog/option-sets'];
const HINT = 'Rarely used in a shop like yours. Everything here works as normal.';

async function setType(request: APIRequestContext, to: string) {
  const res = await request.post('/api/settings/shop-type', { form: { to } });
  expect(res.ok(), `set shop type ${to}: ${res.status()}`).toBe(true);
}

// Row hrefs in the main list and inside the fold-out, as the DOM has them.
async function rail(page: Page): Promise<{ main: string[]; more: string[] }> {
  return page.locator('#items-rail').evaluate((nav) => {
    const href = (a: Element) => a.getAttribute('href') || '';
    return {
      main: Array.from(nav.querySelectorAll(':scope > a.items-row')).map(href),
      more: Array.from(nav.querySelectorAll(':scope > details.items-more a.items-row')).map(href),
    };
  });
}

const isOpen = (page: Page) => page.locator('details.items-more').evaluate((d) => (d as HTMLDetailsElement).open);

const overflow = (page: Page) =>
  page.evaluate(() => document.scrollingElement!.scrollWidth - document.scrollingElement!.clientWidth);

async function useDark(page: Page) {
  await page.evaluate(async () => {
    const link = document.getElementById('theme-css') as HTMLLinkElement;
    await new Promise((res) => { link.onload = res; link.setAttribute('href', '/themes/dark.css'); });
  });
}

test.afterAll(async ({ browser }, info) => {
  const ctx = await browser.newContext({ baseURL: info.project.use.baseURL });
  await (await ctx.newPage()).goto('/menu?lang=en'); // reset the locale cookie
  await ctx.close();
});

test('legacy retail shop (no template accepted): five rows, no fold-out', async ({ page }) => {
  await page.setViewportSize(KIOSK);
  await page.goto('/items?lang=en');
  expect((await rail(page)).main).toEqual(ALL5);
  await expect(page.locator('.items-more')).toHaveCount(0);
});

test('retail accepted: three rows, closed "More item tools (2)", toggles open and closed', async ({ page, request }, info) => {
  await setType(request, 'retail');
  await page.setViewportSize(KIOSK);
  await page.goto('/items');
  const r = await rail(page);
  expect(r.main).toEqual(MAIN3);
  expect(r.more).toEqual(TUCKED);
  const summary = page.locator('summary.items-more-summary');
  await expect(summary).toHaveText('More item tools (2)');
  expect(await isOpen(page)).toBe(false);
  await expect(page.locator('a.items-row[href="/modifiers"]')).toBeHidden();
  await page.screenshot({ path: info.outputPath('s3-closed-1024.png') });

  await summary.click();
  expect(await isOpen(page)).toBe(true);
  await expect(page.locator('.items-more-hint')).toHaveText(HINT);
  await expect(page.locator('a.items-row[href="/modifiers"]')).toBeVisible();
  await expect(page.locator('a.items-row[href="/catalog/option-sets"]')).toBeVisible();
  await expect(summary).toHaveText('More item tools (2)'); // same words open and closed
  await expect(page.locator('details.items-more .tag')).toHaveCount(0);
  await expect(page.locator('details.items-more')).not.toHaveAttribute('aria-expanded', /.*/);
  // Geometry: 44 px targets, the last tucked row reachable (sticky rail not cut off).
  for (const sel of ['summary.items-more-summary', 'details.items-more a.items-row']) {
    for (const h of await page.locator(sel).evaluateAll((els) => els.map((e) => e.getBoundingClientRect().height))) {
      expect(h, `${sel} height`).toBeGreaterThanOrEqual(MIN);
    }
  }
  await page.locator('a.items-row[href="/catalog/option-sets"]').scrollIntoViewIfNeeded();
  await expect(page.locator('a.items-row[href="/catalog/option-sets"]')).toBeInViewport({ ratio: 1 });
  await page.screenshot({ path: info.outputPath('s3-open-1024.png') });
  // Nothing animates (UX 16).
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await summary.click();
  await summary.click();
  const anims = await page.evaluate(() =>
    document.getAnimations().filter((a) => {
      const t = (a.effect as KeyframeEffect | null)?.target as Element | null;
      return !!t && !!t.closest('.items-more');
    }).length);
  expect(anims, 'animations on the fold-out').toBe(0);
  await summary.click();
  expect(await isOpen(page)).toBe(false);
});

test('only retail and market_stall tuck rows; every other type keeps five', async ({ page, request }) => {
  await page.setViewportSize(KIOSK);
  for (const t of ['cafe', 'hospitality', 'service', 'other']) {
    await setType(request, t);
    await page.goto('/items');
    expect((await rail(page)).main, `${t} main rows`).toEqual(ALL5);
    await expect(page.locator('.items-more'), `${t}: no fold-out`).toHaveCount(0);
  }
  await setType(request, 'market_stall');
  await page.goto('/items');
  expect(await rail(page)).toEqual({ main: MAIN3, more: TUCKED });
  await setType(request, 'retail');
});

test('deep link: a tucked row opens in the panel with the fold-out open and the row current', async ({ page }) => {
  await page.setViewportSize(KIOSK);
  await page.goto('/items');
  await page.locator('summary.items-more-summary').click();
  await page.locator('details.items-more a.items-row[href="/modifiers"]').click();
  await expect(page).toHaveURL(/\/modifiers$/);
  await expect(page.locator('details.items-more a.items-row[href="/modifiers"]')).toHaveAttribute('aria-current', 'page');
  expect(await isOpen(page)).toBe(true);
  await expect(page.locator('#items-panel')).not.toBeEmpty();
  // Back to a main row: the OOB rail swap closes it (accepted, no state kept).
  await page.locator('#items-rail > a.items-row[href="/catalog"]').click();
  await expect(page).toHaveURL(/\/catalog$/);
  await expect(page.locator('#items-rail > a.items-row[href="/catalog"]')).toHaveAttribute('aria-current', 'page');
  expect(await isOpen(page)).toBe(false);

  // Direct GET of a demoted page: a normal page, never disabled.
  for (const p of TUCKED) {
    const res = await page.goto(p);
    expect(res?.status(), `GET ${p}`).toBe(200);
    await expect(page.locator('main, body').first()).toBeVisible();
  }
  // The standalone page's way back is /items, where the fold-out is closed.
  await page.goto('/items');
  expect(await isOpen(page)).toBe(false);
});

test('a row in use stays in the main list; removing the last one tucks it again', async ({ page, request }) => {
  await page.setViewportSize(KIOSK);
  const created = await request.post('/api/catalog/option-set', { form: { name: 'test-7429-size' } });
  expect(created.ok(), `create option set: ${created.status()}`).toBe(true);
  const html = await created.text();
  const m = html.match(/optionSetId(?:&#34;|&quot;|")\s*:\s*(?:&#34;|&quot;|")([^&"]+)/);
  expect(m, 'option set id in the response').not.toBeNull();
  await page.goto('/items');
  expect(await rail(page)).toEqual({ main: [...MAIN3, '/catalog/option-sets'], more: ['/modifiers'] });
  await expect(page.locator('summary.items-more-summary')).toHaveText('More item tools (1)');
  const del = await request.post('/api/catalog/option-set/delete', { form: { optionSetId: m![1] } });
  expect(del.ok(), `delete option set: ${del.status()}`).toBe(true);
  await page.goto('/items');
  expect(await rail(page)).toEqual({ main: MAIN3, more: TUCKED });
  await expect(page.locator('summary.items-more-summary')).toHaveText('More item tools (2)');
});

test('preview of a type change lists the Items rows that move', async ({ page, request }) => {
  await page.setViewportSize(KIOSK);
  const toCafe = await (await request.get('/api/settings/shop-type/preview?to=cafe')).text();
  expect(toCafe).toContain('Will move back to the main list on the Items page');
  expect(toCafe).not.toContain('Will move under More item tools');
  await setType(request, 'cafe');
  try {
    const toRetail = await (await request.get('/api/settings/shop-type/preview?to=retail')).text();
    expect(toRetail).toContain('Will move under More item tools on the Items page (still there, one tap away)');
    // Core order, as the rail lists them (UX notes 5).
    expect(toRetail).toContain('<li>Modifiers</li><li>Option sets</li>');
    const toMarket = await (await request.get('/api/settings/shop-type/preview?to=market_stall')).text();
    expect(toMarket).toContain('Will move under More item tools');
  } finally {
    await setType(request, 'retail'); // later tests need the retail template
  }
  const sideways = await (await request.get('/api/settings/shop-type/preview?to=market_stall')).text();
  expect(sideways).not.toContain('on the Items page');
  // In the real Settings panel: pick cafe, the review shows the Items block,
  // the buttons stay reachable; Cancel writes nothing.
  await page.goto('/settings#settings-shop-type');
  await page.locator('#shop-type-change').click();
  await page.locator('.shop-type-tiles button[data-value="cafe"]').click();
  await page.locator('.shop-type-pick').getByRole('button', { name: 'Next' }).click();
  const preview = page.locator('[data-testid="shop-type-preview"]');
  await expect(preview).toContainText('Will move back to the main list on the Items page');
  await expect(preview).not.toContainText('Will move under More item tools');
  await page.screenshot({ path: test.info().outputPath('preview-retail-to-cafe-1024.png') });
  const confirm = preview.getByRole('button', { name: 'Change shop type' });
  await confirm.scrollIntoViewIfNeeded();
  await expect(confirm).toBeInViewport();
  await preview.getByRole('button', { name: 'Cancel' }).click();
  await expect(preview).toHaveCount(0);
  await expect(page.locator('#shop-type-panel')).toContainText('Retail shop');
});

for (const theme of ['light', 'dark'] as const) {
  test(`360 px phone, ${theme}: no horizontal scroll, 44 px summary, tap navigates`, async ({ page }, info) => {
    await page.setViewportSize(PHONE);
    await page.goto('/items');
    if (theme === 'dark') await useDark(page);
    expect(await overflow(page), 'horizontal overflow closed').toBeLessThanOrEqual(0);
    const summary = page.locator('summary.items-more-summary');
    expect((await summary.boundingBox())!.height).toBeGreaterThanOrEqual(MIN);
    await summary.click();
    expect(await isOpen(page)).toBe(true);
    expect(await overflow(page), 'horizontal overflow open').toBeLessThanOrEqual(0);
    await page.screenshot({ path: info.outputPath(`phone-360-${theme}-open.png`), fullPage: true });
    // Below 52rem a row tap is a full navigation.
    await page.locator('details.items-more a.items-row[href="/modifiers"]').click();
    await expect(page).toHaveURL(/\/modifiers$/);
    await expect(page.locator('#items-rail')).toHaveCount(0);
  });

  test(`1024x600, ${theme}: open fold-out screenshot`, async ({ page }, info) => {
    await page.setViewportSize(KIOSK);
    await page.goto('/items');
    if (theme === 'dark') await useDark(page);
    await page.locator('summary.items-more-summary').focus();
    await page.keyboard.press('Enter');
    expect(await isOpen(page)).toBe(true);
    await page.screenshot({ path: info.outputPath(`windowed-1024-${theme}-open-focus.png`) });
    // Kiosk mode (body.kiosk, what UT_KIOSK=1 sets) must not shrink the targets.
    await page.evaluate(() => document.body.classList.add('kiosk'));
    for (const sel of ['summary.items-more-summary', 'details.items-more a.items-row']) {
      for (const h of await page.locator(sel).evaluateAll((els) => els.map((e) => e.getBoundingClientRect().height))) {
        expect(h, `kiosk ${sel} height`).toBeGreaterThanOrEqual(MIN);
      }
    }
    await page.locator('details.items-more a.items-row[href="/catalog/option-sets"]').scrollIntoViewIfNeeded();
    await expect(page.locator('details.items-more a.items-row[href="/catalog/option-sets"]')).toBeInViewport({ ratio: 1 });
  });
}

for (const vp of [PHONE, KIOSK]) {
  test(`RTL fa at ${vp.width}px: dir=rtl, marker on the inline-start side, no overflow`, async ({ page }, info) => {
    await page.setViewportSize(vp);
    await page.goto('/items?lang=fa');
    await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
    const summary = page.locator('summary.items-more-summary');
    await expect(summary).toBeVisible();
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    const marker = await summary.evaluate((s) => getComputedStyle(s, '::before').content);
    expect(marker, 'closed marker points left in RTL').toBe('"◂"');
    // The label starts at the right edge side: its right is near the summary's right.
    const geo = await summary.evaluate((s) => {
      const lab = s.querySelector('.items-more-label')!.getBoundingClientRect();
      const box = s.getBoundingClientRect();
      return { labRight: lab.right, boxRight: box.right, labLeft: lab.left, boxLeft: box.left };
    });
    expect(geo.boxRight - geo.labRight, 'label hugs the inline-start (right) side').toBeLessThan(geo.labLeft - geo.boxLeft);
    await summary.click();
    expect(await overflow(page)).toBeLessThanOrEqual(0);
    await page.screenshot({ path: info.outputPath(`fa-${vp.width}-open.png`), fullPage: vp === PHONE });
  });
}

test('long strings (de rows, 45-char label, 120-char hint) wrap without overflow', async ({ page }, info) => {
  await page.setViewportSize(KIOSK);
  await page.goto('/items?lang=de');
  await page.evaluate(() => {
    document.querySelector('.items-more-label')!.textContent = 'Weitere Artikelwerkzeuge und Einstellungen (2)'.padEnd(45, 'x');
    document.querySelector('.items-more-hint')!.textContent =
      'In einem Geschäft wie Ihrem selten benutzt. Alles hier funktioniert wie gewohnt und bleibt jederzeit erreichbar.'.padEnd(120, 'x');
  });
  const summary = page.locator('summary.items-more-summary');
  await summary.click();
  expect(await overflow(page)).toBeLessThanOrEqual(0);
  expect((await summary.boundingBox())!.height).toBeGreaterThanOrEqual(MIN);
  const g = await page.evaluate(() => {
    const s = document.querySelector('summary.items-more-summary')!.getBoundingClientRect();
    const hint = document.querySelector('.items-more-hint')!.getBoundingClientRect();
    const row = document.querySelector('details.items-more a.items-row')!.getBoundingClientRect();
    const nav = document.querySelector('#items-rail')!.getBoundingClientRect();
    return { sBottom: s.bottom, hintTop: hint.top, hintBottom: hint.bottom, hintH: hint.height, rowTop: row.top, navR: nav.right, hintR: hint.right };
  });
  expect(g.hintTop, 'hint below the summary').toBeGreaterThanOrEqual(g.sBottom - 1);
  expect(g.rowTop, 'first tucked row below the hint').toBeGreaterThanOrEqual(g.hintBottom - 1);
  expect(g.hintR, 'hint inside the rail').toBeLessThanOrEqual(g.navR + 1);
  expect(g.hintH, 'hint wraps to several lines').toBeGreaterThan(30);
  await page.screenshot({ path: info.outputPath('de-long-1024-open.png') });
});

test('keyboard: Tab reaches the summary after the three rows; Enter and Space toggle', async ({ page }) => {
  await page.setViewportSize(KIOSK);
  await page.goto('/items?lang=en');
  await page.locator('#items-rail > a.items-row[href="/inventory"]').focus();
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement?.classList.contains('items-more-summary'))).toBe(true);
  await page.keyboard.press('Enter');
  expect(await isOpen(page)).toBe(true);
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement?.getAttribute('href'))).toBe('/modifiers');
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement?.getAttribute('href'))).toBe('/catalog/option-sets');
  await page.locator('summary.items-more-summary').focus();
  await page.keyboard.press('Space');
  expect(await isOpen(page)).toBe(false);
  await page.keyboard.press('Tab');
  expect(await page.evaluate(() => document.activeElement?.getAttribute('href')), 'closed rows are skipped').not.toBe('/modifiers');
});

test('no JavaScript: the summary toggles and a tucked row navigates', async ({ browser }, info) => {
  const ctx = await browser.newContext({ javaScriptEnabled: false, baseURL: info.project.use.baseURL, viewport: KIOSK });
  const page = await ctx.newPage();
  await page.goto('/items?lang=en');
  await page.locator('summary.items-more-summary').click();
  expect(await page.locator('details.items-more').evaluate((d) => (d as HTMLDetailsElement).open)).toBe(true);
  await page.locator('details.items-more a.items-row[href="/modifiers"]').click();
  await expect(page).toHaveURL(/\/modifiers$/);
  await ctx.close();
});
