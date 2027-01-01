import { test, expect, Page, Locator } from '@playwright/test';
import { ADMIN_PIN, watchConsole, fieldGeometry, expectStacked, setOskMode, markTourDone } from './helpers';

// ut-docs#2223: this spec is exempt from tests/fixtures.ts (see
// scripts/ci/guard-e2e-fixtures-import.sh), so it does not inherit the
// shared `page` fixture's reduced-motion emulation — apply it here for the
// same reason: headless Chromium never reveals a document that is the
// destination of a cross-document View Transition, and every hit-tested
// action on it then hangs.
test.beforeEach(async ({ page }) => {
  await page.emulateMedia({ reducedMotion: 'reduce' });
});

// Drives the AUTH project's server (playwright.config.ts) — a genuinely
// fresh install with auth ON, separate from every other spec's
// already-logged-in-by-default till. Covers the real day-one flow: a
// brand-new till redirects into the guided setup wizard, the wizard
// creates the admin PIN, PIN login works after that, a protected page
// is unreachable without a session, and logging out actually locks it
// back down.
//
// One shared page across the whole file (test.describe.serial + a single
// browser context): the session cookie set by logging in must carry
// forward from one test to the next, same as a real operator's browser
// tab. Playwright gives every `test()` a fresh, cookie-less context by
// default, which would make each step look logged-out again.
test.describe.serial('first-boot setup and PIN login', () => {
  let page: Page;
  let assertClean: () => void;

  test.beforeAll(async ({ browser }) => {
    page = await browser.newPage();
    // ut-docs#2223: the shared page bypasses the beforeEach above (that one
    // sees the per-test fixture page, not this one) — same reduced-motion
    // emulation, same reason.
    await page.emulateMedia({ reducedMotion: 'reduce' });
    assertClean = watchConsole(page);
  });
  test.afterAll(async () => {
    await page.close();
  });

  test('a brand-new till redirects straight into the setup wizard', async () => {
    await page.goto('/');
    await expect(page).toHaveURL(/\/setup/);
    await expect(page.locator('body')).toContainText('Choose your language');

    // ut-docs#298: setup.html shares .login-logo with login.html — the
    // CANONICAL dark mark with no backing plate (--surface is white in
    // every shipped theme, so it reads cleanly with none). Independent
    // review found the light-glyph-on-a-var(--brand)-plate first draft
    // just relocated the reported defect from white-on-dark to
    // navy-on-white here, on a surface that had no defect to begin with —
    // only .nav (always dark) gets the light variant.
    const logo = page.locator('.login-logo');
    await expect(logo).toHaveAttribute('src', /unitill-logo\.svg/);
    await expect(logo).not.toHaveAttribute('src', /unitill-logo-light\.svg/);
    const bg = await logo.evaluate((el) => getComputedStyle(el).backgroundColor);
    expect(bg, 'setup logo must have no backing plate').toBe('rgba(0, 0, 0, 0)');
  });

  // ut-docs#344. Two defects, one screen, and only a real browser catches
  // either: the page never loaded htmx.min.js, so the hx-post was inert
  // markup and the Join button did nothing at all; and htmx 1.9 DISCARDS the
  // response body on a non-2xx status, while every failure of
  // POST /api/setup/join answers 502. So even once htmx loaded, the entire
  // error path still rendered nothing — an unreachable primary, an expired or
  // reused code, or a mistyped paste all looked identical to a dead button.
  //
  // A Go render test cannot see either bug: the first needs a browser to
  // execute the attribute, the second needs one to perform the swap. This
  // drives the real form with a deliberately bad code and asserts the operator
  // is actually told what went wrong. Runs before the wizard is completed,
  // because /api/setup/join is first-boot-only.
  // Deliberately drives a FAILING request, so it runs in its own page rather
  // than the shared one: the 502 below emits a console error, and the shared
  // watchConsole assertion is checked by every later test in this serial
  // describe. Isolating it here keeps that guard strict for everyone else
  // instead of exempting "502" globally. No session is needed — the join step
  // is first-boot-only, before any login exists.
  test('a bad pairing code reports the error instead of silently doing nothing', async ({ browser }) => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    try {
      await p.goto('/setup');
      await p.locator('button:visible', { hasText: 'Join an existing shop' }).click();

      const msg = p.locator('#setup-join-msg');
      await expect(msg).toBeEmpty();

      // ut-docs#1548: the paste-a-code form now lives in its own tab
      // (discover is the default) — switch to it before the code input
      // is even visible. The till-name field is shared with the discover
      // tab and is now required there too (previously this form's own
      // name field was the one till-name input in the wizard that was
      // NOT required) — reportValidity() blocks the request client-side
      // without it, which would leave #setup-join-msg empty for a reason
      // unrelated to what this test is actually proving.
      await p.locator('button:visible', { hasText: 'Enter a pairing code' }).click();
      await p.locator('#setup-pairing-till-name:visible').fill('Till 2');
      await p.locator('input[name="code"]:visible').fill('not-a-real-pairing-code');
      await p.locator('button:visible', { hasText: 'Join' }).click();

      // The operator must SEE a failure. Without the htmx script tag no
      // request is made at all; without the htmx:beforeSwap handler the 502
      // body is dropped. Either way this stays empty and the test fails.
      await expect(msg).not.toBeEmpty({ timeout: 15_000 });
      await expect(msg).toContainText('✗');
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1096: setup.html is a standalone document that was shipping
  // without web/public/osk.js at all — a shop owner on a keyboard-less
  // touchscreen (the exact hardware this ships on) could not even reach
  // the store-name field, let alone complete setup. Static presence
  // (scripts/ci/guard-osk-loaded.sh) and a Go handler test
  // (TestLoginAndSetupLoadOnScreenKeyboard) already prove the script tag
  // ships; only a real browser can prove the keyboard actually opens on
  // a tap, which is the entire point of the fix. Own touch-capable
  // context (like the pairing-code test above), not the shared
  // non-touch `page`, and runs before the shared wizard flow completes
  // first-boot so /setup still renders the fresh-install form.
  test('the on-screen keyboard actually appears when a touch device taps a setup field', async ({ browser }) => {
    const ctx = await browser.newContext({ hasTouch: true });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    try {
      await p.goto('/setup');
      await p.locator('[data-step="1"] .setup-nav button', { hasText: 'Next' }).click();
      // ut-docs#1095: country is a tile picker now, not a <select> — the
      // detected tile may already be showing, or "Show all countries" may
      // need a tap first (nothing detected on this headless run's host).
      // Review finding (Blocker 1): wait for step 2 to actually be showing
      // BEFORE the isVisible() check below — isVisible() does not
      // auto-wait, so checking it in the same tick as the click above
      // raced Alpine's x-show and always read false, silently skipping
      // "Show all countries" on any host where a country WAS detected
      // (verified against a DE-detecting till: reproduced 5/5, fixed by
      // this wait 9/9).
      const countryHeading = p.locator('[data-step="2"] h1');
      await countryHeading.waitFor();
      const showAllBtn = p.locator('[data-step="2"] button', { hasText: 'Show all countries' });
      if (await showAllBtn.isVisible()) await showAllBtn.tap();
      await p.locator('[data-step="2"] button.picker-tile[value="GB"]').tap();
      await p.locator('[data-step="2"] input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
      await p.locator('[data-step="2"] .setup-nav button', { hasText: 'Next' }).click();

      const storeName = p.locator('input[name=store_name]');
      await expect(storeName).toBeVisible();
      await storeName.tap();
      await expect(p.locator('#osk')).toBeVisible();
      await expect(p.locator('#osk .osk-key').first()).toBeVisible();
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1095: the country and shop-type steps were native <select>
  // elements — "so hard" to use on the real touchscreen this ships on
  // (product owner, Pi 5, verbatim). Now a grid of large tappable tiles.
  // Own isolated context, same convention as the two tests above — this
  // must run before the shared wizard flow below completes first-boot,
  // and must not disturb the shared `page`'s own progress through the
  // wizard.
  test('country and shop-type steps are touch tile pickers, not native selects', async ({ browser }) => {
    // 1024x600 is this product's documented kiosk floor (universal-till/
    // CLAUDE.md's offline-first/kiosk ergonomics; reused across e2e specs
    // e.g. basket-no-horizontal-scroll-391.spec.ts).
    const ctx = await browser.newContext({ hasTouch: true, viewport: { width: 1024, height: 600 } });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    try {
      await p.goto('/setup');

      // No native <select> anywhere in the wizard — the whole point of
      // ut-docs#1095. Checked page-wide, not just within the two touched
      // steps, so a regression anywhere in the document is caught.
      // ut-docs#4731: the one deliberate exception is step 1's language
      // drop-down (owner decision); country and shop type stay tiles.
      await expect(p.locator('select:not(#setup-language)')).toHaveCount(0);

      await p.locator('[data-step="1"] .setup-nav button', { hasText: 'Next' }).click();

      const countryStep = p.locator('[data-step="2"]');
      // isVisible() does not auto-wait — wait for the step's own heading
      // first, or this races Alpine's x-show and always reads false (see
      // the on-screen-keyboard test above for the full incident note).
      await countryStep.locator('h1').waitFor();
      const showAllBtn = countryStep.locator('button', { hasText: 'Show all countries' });
      // Whatever this host's locale detection did, "Show all countries"
      // reveals every seeded country once tapped — the built-in list
      // (setup_page.go's builtinSetupCountries) always includes GB.
      if (await showAllBtn.isVisible()) await showAllBtn.tap();
      const gbTile = countryStep.locator('button.picker-tile[value="GB"]');
      await expect(gbTile).toBeVisible();
      // A real touch target, not a collapsed control — same bar
      // helpers.ts's expectStacked applies to labelled form fields.
      const box = await gbTile.boundingBox();
      expect(box?.height ?? 0, 'country tile must be a real, tappable height').toBeGreaterThan(20);

      await gbTile.tap();
      await expect(gbTile).toHaveAttribute('aria-checked', 'true');
      // Tapping the tile did the old <select>'s @change job: prefilled the
      // hidden currency/tax fields client-side, no server round trip.
      // Alpine's :value binding sets the live DOM property, not the HTML
      // attribute — toHaveValue (not toHaveAttribute) is what actually
      // reads that property, same distinction fieldGeometry-style specs
      // elsewhere in this suite rely on for real form controls.
      await expect(countryStep.locator('input[name=currency]')).toHaveValue('GBP');
      await expect(countryStep.locator('input[name=currency_touched]')).toHaveValue('1');

      // Keyboard operability is not a regression from the native <select>:
      // tiles are a roving-tabindex radiogroup (ut-docs#1103), so FR has
      // tabindex=-1 here, but programmatic .focus() still works and Enter
      // still activates the button, as the France tile below proves.
      const frTile = countryStep.locator('button.picker-tile[value="FR"]');
      await frTile.focus();
      await p.keyboard.press('Enter');
      await expect(frTile).toHaveAttribute('aria-checked', 'true');
      await expect(gbTile).toHaveAttribute('aria-checked', 'false');
      await expect(countryStep.locator('input[name=currency]')).toHaveValue('EUR');

      // The currency is a tile picker too, with every ISO currency behind a
      // search: the chosen currency's tile is the only one shown until the
      // operator searches, by name, code or country.
      const curGrid = countryStep.locator('[data-testid=setup-currency-grid]');
      const curSearch = countryStep.locator('[data-testid=setup-currency-search]');
      const eurTile = curGrid.locator('button.picker-tile[value="EUR"]');
      await expect(eurTile).toBeVisible();
      await expect(eurTile).toHaveAttribute('aria-checked', 'true');
      await expect(curGrid.locator('button.picker-tile:visible')).toHaveCount(1);
      await curSearch.fill('rwanda');
      const rwfTile = curGrid.locator('button.picker-tile[value="RWF"]');
      await expect(rwfTile).toBeVisible();
      const rwfBox = await rwfTile.boundingBox();
      expect(rwfBox?.height ?? 0, 'currency tile must be a real, tappable height').toBeGreaterThanOrEqual(44);
      await rwfTile.tap();
      await expect(rwfTile).toHaveAttribute('aria-checked', 'true');
      await expect(countryStep.locator('input[name=currency]')).toHaveValue('RWF');
      await expect(countryStep.locator('input[name=currency_touched]')).toHaveValue('1');
      // The country stays as chosen: only the currency moved.
      await expect(frTile).toHaveAttribute('aria-checked', 'true');
      // Arrow keys walk the matches (a radio group chooses as it moves).
      await curSearch.fill('franc');
      await expect(curGrid.locator('button.picker-tile[value="XAF"]')).toBeVisible();
      await expect(curGrid.locator('[tabindex="0"]')).toHaveCount(1);
      await rwfTile.focus();
      await p.keyboard.press('ArrowRight');
      await expect(rwfTile).toHaveAttribute('aria-checked', 'false');
      await expect(curGrid.locator('[aria-checked="true"]:visible')).toHaveCount(1);
      await expect(countryStep.locator('input[name=currency]')).not.toHaveValue('RWF');
      await rwfTile.tap();
      await expect(countryStep.locator('input[name=currency]')).toHaveValue('RWF');
      await curSearch.fill('zzzz');
      await expect(countryStep.locator('[data-testid=setup-currency-none]')).toBeVisible();
      await expect(curGrid.locator('button.picker-tile:visible')).toHaveCount(1); // the chosen one stays
      await curSearch.fill('');
      await expect(countryStep.locator('[data-testid=setup-currency-none]')).toBeHidden();
      // A country tile sets the currency again.
      await frTile.tap();
      await expect(countryStep.locator('input[name=currency]')).toHaveValue('EUR');

      await countryStep.locator('[data-testid=setup-city]').fill('Lyon'); // ut-docs#7717: required on step 2
      await countryStep.locator('.setup-nav button', { hasText: 'Next' }).click();
      await p.locator('input[name=store_name]').fill('Tile Picker Test Shop');
      await p.locator('input[name=till_name]').fill('Front till'); // required, no default (ut-docs#4146)
      await p.locator('[data-step="4"] .setup-nav button', { hasText: 'Next' }).click();

      // Shop-type step: all six ADR-0026 tiles shown directly, no "show
      // all" toggle needed for a list this short.
      const shopTypeStep = p.locator('[data-step="5"]');
      await expect(shopTypeStep.locator('button.picker-tile')).toHaveCount(6);
      const cafeTile = shopTypeStep.locator('button.picker-tile[data-value="cafe"]');
      await cafeTile.tap();
      await expect(cafeTile).toHaveAttribute('aria-checked', 'true');
      await expect(shopTypeStep.locator('input[name=shop_type]')).toHaveValue('cafe');
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1095 review finding (Blocker 1): the test above only ever
  // exercises the "nothing detected, every tile already showing" branch —
  // this CI host's OS locale never matches a seeded country, so
  // showAllCountries starts true and "Show all countries" is never even
  // rendered. That left the card's actual headline behaviour (a detected
  // country shown ALONE at first, with an explicit toggle to see the rest)
  // with no real coverage at all. Real OS locale detection can't be forced
  // from here either (the till reads it from the process environment at
  // Go-detectCountry time, not from anything Playwright controls) — but the
  // PIN-error re-render path already re-renders with detectedCountry set to
  // whatever country the operator just submitted (setup_page.go's
  // renderWizard, POST branch — the same mechanism
  // TestSetupWizardPINErrorRerenderKeepsOperatorCountryNotDetected covers
  // server-side), which deterministically reproduces the exact same
  // showAllCountries=false initial state a real detection would.
  test('a detected country shows alone at first, with an explicit toggle to see the rest', async ({ browser }) => {
    const ctx = await browser.newContext({ hasTouch: true, viewport: { width: 1024, height: 600 } });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    try {
      const step = (n: number) => p.locator(`[data-step="${n}"]`);
      await p.goto('/setup');
      await step(1).locator('.setup-nav button', { hasText: 'Next' }).click();
      await step(2).locator('h1').waitFor();
      // Nothing detected yet on this host, so every tile already shows —
      // pick GB deliberately, same as any operator would.
      await step(2).locator('button.picker-tile[value="GB"]').tap();
      await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
      await step(2).locator('.setup-nav button', { hasText: 'Next' }).click();
      await p.locator('input[name=store_name]').fill('Rerender Test Shop');
      await p.locator('input[name=till_name]').fill('Front till'); // required, no default (ut-docs#4146)
      await step(4).locator('.setup-nav button', { hasText: 'Next' }).click();
      await step(5).locator('.setup-nav button', { hasText: 'Skip for now' }).click();
      // A deliberately mismatched PIN forces a server re-render with
      // detectedCountry='GB' (the operator's own prior pick, per the
      // renderWizard POST branch) — never a real detection, but the exact
      // same initial x-data shape a real one would produce.
      await step(6).locator('input[name=pin]').fill('1234');
      await step(6).locator('input[name=pin_confirm]').fill('9999');
      // ut-docs#6929: the client now refuses a mismatched PIN at step 6, so
      // the server round-trip is driven with a programmatic submit() (which
      // skips every handler) — the server stays the authority.
      await Promise.all([
        p.waitForResponse((r) => r.url().includes('/api/setup') && r.request().method() === 'POST'),
        p.evaluate(() => (document.querySelector('form[action="/api/setup"]') as HTMLFormElement).submit()),
      ]);
      await p.waitForLoadState('networkidle');
      await expect(p.locator('.login-error[role="alert"]:visible')).toContainText(/PIN/i);

      // The re-rendered page opens on the PIN step (errStep=6); walk back
      // to the country step through the real Back buttons — Alpine state,
      // not a URL — so this exercises the actual navigation path, not a
      // shortcut into internal state.
      await step(6).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> shop type (5)
      await step(5).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> shop name (4)
      await step(4).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> country (2), GB isn't DE

      await step(2).locator('h1').waitFor();
      const gbTile = step(2).locator('button.picker-tile[value="GB"]');
      const showAllBtn = step(2).locator('button', { hasText: 'Show all countries' });

      // The headline behaviour: ONLY the previously-picked country tile is
      // visible, pre-selected, plus the toggle — not the whole list. x-show
      // hides everything else via display:none but the elements stay IN
      // the DOM, so a plain toHaveCount() on button.picker-tile would still
      // count all 14 regardless of visibility — :visible scopes it to what
      // is actually shown, same as everywhere else this test checks state.
      await expect(gbTile).toBeVisible();
      await expect(gbTile).toHaveAttribute('aria-checked', 'true');
      await expect(showAllBtn).toBeVisible();
      await expect(step(2).locator('button.picker-tile[value="FR"]')).toBeHidden();
      // Country tiles only: the currency picker below them shows its own
      // chosen tile.
      await expect(step(2).locator('.setup-country-grid button.picker-tile:visible')).toHaveCount(1);

      // ut-docs#1103 R5: arrows/Home/End on the lone visible (checked) tile
      // are a no-op - no hidden country selected, no auto-expand.
      const countryBefore = await step(2).locator('input[name=country]').inputValue();
      const currencyBefore = await step(2).locator('input[name=currency]').inputValue();
      const touchedBefore = await step(2).locator('input[name=currency_touched]').inputValue();
      await gbTile.focus();
      for (const k of ['ArrowRight', 'ArrowLeft', 'ArrowDown', 'Home', 'End']) await p.keyboard.press(k);
      await expect(gbTile).toBeFocused();
      await expect(gbTile).toHaveAttribute('aria-checked', 'true');
      await expect(step(2).locator('input[name=country]')).toHaveValue(countryBefore);
      await expect(step(2).locator('input[name=currency]')).toHaveValue(currencyBefore);
      await expect(step(2).locator('input[name=currency_touched]')).toHaveValue(touchedBefore);
      await expect(showAllBtn).toBeVisible();
      await p.keyboard.press('Tab');
      await expect(showAllBtn).toBeFocused();

      // Tapping the toggle reveals the rest, GB retains its selection at
      // its normal (alphabetical) position — not duplicated, not lost. Not
      // a hardcoded count: assert "more than the single pinned tile", not a
      // magic number that would drift with the seeded country list.
      await showAllBtn.tap();
      // expect.poll, not a one-shot .count() — Alpine's re-render after the
      // tap is not guaranteed to have landed in the same tick the tap
      // resolves, and .count() (unlike expect(locator).toHaveCount()) does
      // not auto-retry.
      await expect
        .poll(() => step(2).locator('.setup-country-grid button.picker-tile:visible').count(), {
          message: 'expanding must reveal more than just the pinned tile',
        })
        .toBeGreaterThan(1);
      await expect(gbTile).toBeVisible();
      await expect(gbTile).toHaveAttribute('aria-checked', 'true');
      await expect(showAllBtn).toBeHidden();
      // #1103 R6: expanding focuses the checked tile, the group's single tab stop.
      await expect(gbTile).toBeFocused();
      await expect(step(2).locator('.setup-country-grid [tabindex="0"]')).toHaveCount(1);
      // The currency tiles under it are a radio group of their own, with
      // their own single tab stop: the chosen currency.
      await expect(step(2).locator('.setup-currency-grid [tabindex="0"]')).toHaveCount(1);
      await expect(step(2).locator('.setup-currency-grid [tabindex="0"]')).toHaveAttribute('value', 'GBP');
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1126: setup.html was a "standalone document" (own <head>, never
  // extends base.html — see that file's own comment), so it never got
  // ut-docs#161's viewport-fluid root font-size — it hardcoded the OLD,
  // pre-#161 mechanism instead (a FIXED px value, `uiscalepx`, unaffected by
  // viewport size at all). app.css's `--fluid-fs` clamp resolves to ~17px at
  // the 1024x600 kiosk floor and ~20px at 1920x1200 (this panel's exact
  // reported hardware, ut-docs#1126's own measurement).
  //
  // A single test driving BOTH viewports (not two independent ones) is
  // deliberate: independently asserting "!= 16" at each size would still
  // pass for a broken fix that hardcodes any OTHER constant (e.g.
  // `--ui-scale` wired to a literal instead of the template value) —
  // that's not viewport-responsive either, just wrong in a different way.
  // Asserting the two readings actually DIFFER from each other is the part
  // a fixed value, whatever its constant, can never satisfy.
  test("the setup wizard's root scales with the viewport, not a fixed size", async ({ browser }) => {
    const measure = async (viewport: { width: number; height: number }) => {
      const ctx = await browser.newContext({ hasTouch: true, viewport });
      const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
      try {
        await p.goto('/setup');
        const rootFontSize = parseFloat(await p.evaluate(() => getComputedStyle(document.documentElement).fontSize));

        await p.locator('[data-step="1"] .setup-nav button', { hasText: 'Next' }).click();
        const countryStep = p.locator('[data-step="2"]');
        await countryStep.locator('h1').waitFor();
        const showAllBtn = countryStep.locator('button', { hasText: 'Show all countries' });
        if (await showAllBtn.isVisible()) await showAllBtn.tap();
        // :visible, not just .first() — setup.html keeps every country tile
        // in the DOM under x-show (display:none when hidden), so a plain
        // DOM-order .first() can resolve to a permanently hidden tile on a
        // host where OS-locale detection picks a non-alphabetically-first
        // country (showAllCountries starts false there — see the "detected
        // country" test above). toBeVisible() also auto-retries past the
        // tap-to-Alpine-re-render race the same test's own comment warns
        // about, unlike a one-shot boundingBox() on an unsettled element.
        const tile = countryStep.locator('.setup-country-grid button.picker-tile:visible').first();
        await expect(tile).toBeVisible();
        const box = await tile.boundingBox();
        return { rootFontSize, tileHeight: box?.height ?? 0 };
      } finally {
        await ctx.close();
      }
    };

    const kiosk = await measure({ width: 1024, height: 600 });
    const waveshare = await measure({ width: 1920, height: 1200 });

    expect(kiosk.rootFontSize, 'root font-size at 1024x600 must not be the old fixed 16px').not.toBe(16);
    expect(waveshare.rootFontSize, 'root font-size at 1920x1200 must not be the old fixed 16px').not.toBe(16);
    expect(waveshare.rootFontSize, 'root font-size must actually respond to viewport size, not be a fixed value at both').toBeGreaterThan(kiosk.rootFontSize);

    // 44px is the same touch-target minimum the sale screen holds to after
    // ut-docs#161. Note: .picker-tile's own 3.2rem min-block-size already
    // clears 44px even at the old fixed 16px root, so this doesn't by
    // itself regression-guard the scaling fix — the font-size assertions
    // above are what do that; this just documents the minimum still holds.
    expect(kiosk.tileHeight, 'country tile at 1024x600 must meet the 44px touch-target minimum').toBeGreaterThanOrEqual(44);
    expect(waveshare.tileHeight, 'country tile at 1920x1200 must meet the 44px touch-target minimum').toBeGreaterThanOrEqual(44);
  });

  // ut-docs#1103: WAI-ARIA radiogroup (roving tabindex, arrow keys) via
  // web/public/radiogroup.js.
  test('setup country tiles are a radiogroup with one tab stop and arrow-key selection (ut-docs#1103)', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1024, height: 600 } });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' });
    try {
      await p.goto('/setup');
      await p.locator('[data-step="1"] .setup-nav button', { hasText: 'Next' }).click();
      const st = p.locator('[data-step="2"]');
      await st.locator('h1').waitFor();
      const grid = st.locator('.picker-grid');
      await expect(grid).toHaveAttribute('role', 'radiogroup');
      expect(await grid.getAttribute('aria-label')).toBeTruthy();
      const showAll = st.locator('button', { hasText: 'Show all countries' });
      if (await showAll.isVisible()) await showAll.click();
      const tiles = grid.locator('.picker-tile');
      const n = await tiles.count();
      expect(n).toBeGreaterThan(2);
      for (let i = 0; i < n; i++) {
        await expect(tiles.nth(i)).toHaveAttribute('role', 'radio');
        await expect(tiles.nth(i)).toHaveAttribute('aria-checked', /^(true|false)$/);
      }
      await expect(grid.locator('.picker-tile[aria-pressed]')).toHaveCount(0);

      const gb = grid.locator('.picker-tile[value="GB"]');
      await gb.click();
      await expect(grid.locator('[tabindex="0"]')).toHaveCount(1);
      await expect(gb).toHaveAttribute('tabindex', '0');

      const vis = grid.locator('.picker-tile:visible');
      const values = await vis.evaluateAll((els) => els.map((e) => (e as HTMLButtonElement).value));
      const idx = values.indexOf('GB');
      const expectAt = async (i: number) => {
        const t = vis.nth(i);
        await expect(t).toBeFocused();
        await expect(t).toHaveAttribute('aria-checked', 'true');
        await expect(t).toHaveAttribute('tabindex', '0');
        await expect(st.locator('input[name=country]')).toHaveValue(values[i]);
        // A tile with no data-currency keeps the previous currency (@click: d.currency || currency).
        const cur = await t.getAttribute('data-currency');
        if (cur) await expect(st.locator('input[name=currency]')).toHaveValue(cur);
        await expect(st.locator('input[name=currency_touched]')).toHaveValue('1');
        await expect(grid.locator('[aria-checked="true"]')).toHaveCount(1);
        await expect(grid.locator('[tabindex="0"]')).toHaveCount(1);
      };
      await gb.focus();
      await p.keyboard.press('ArrowRight');
      await expectAt((idx + 1) % n);
      await expect(gb).toHaveAttribute('aria-checked', 'false');
      await expect(gb).toHaveAttribute('tabindex', '-1');
      await p.keyboard.press('ArrowLeft');
      await expectAt(idx);
      await p.keyboard.press('ArrowDown');
      await expectAt((idx + 1) % n);
      await p.keyboard.press('ArrowUp');
      await expectAt(idx);
      await p.keyboard.press('End');
      await expectAt(n - 1);
      await p.keyboard.press('ArrowDown');
      await expectAt(0);
      await p.keyboard.press('ArrowUp');
      await expectAt(n - 1);
      await p.keyboard.press('Home');
      await expectAt(0);

      await p.keyboard.press('Tab');
      expect(await p.evaluate(() => !!document.activeElement?.closest('.picker-grid'))).toBe(false);
      await p.keyboard.press('Shift+Tab');
      await expectAt(0);
    } finally {
      await ctx.close();
    }
  });

  test('setup country arrows mirror Left/Right under RTL (ut-docs#1103)', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1024, height: 600 } });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' });
    try {
      await p.goto('/setup');
      await p.locator('[data-step="1"] .setup-nav button', { hasText: 'Next' }).click();
      const st = p.locator('[data-step="2"]');
      await st.locator('h1').waitFor();
      const showAll = st.locator('button', { hasText: 'Show all countries' });
      if (await showAll.isVisible()) await showAll.click();
      const grid = st.locator('.picker-grid');
      const vis = grid.locator('.picker-tile:visible');
      const values = await vis.evaluateAll((els) => els.map((e) => (e as HTMLButtonElement).value));
      const idx = values.indexOf('GB');
      expect(idx).toBeGreaterThan(0);
      expect(idx).toBeLessThan(values.length - 1); // ArrowLeft below needs a tile after GB
      await p.evaluate(() => { document.documentElement.dir = 'rtl'; });
      const at = async (i: number) => {
        await expect(vis.nth(i)).toBeFocused();
        await expect(vis.nth(i)).toHaveAttribute('aria-checked', 'true');
      };
      await grid.locator('.picker-tile[value="GB"]').click();
      await grid.locator('.picker-tile[value="GB"]').focus();
      await p.keyboard.press('ArrowLeft');
      await at(idx + 1);
      await p.keyboard.press('ArrowRight');
      await at(idx);
      await p.keyboard.press('ArrowRight');
      await at(idx - 1);
      await p.keyboard.press('ArrowDown');
      await at(idx);
    } finally {
      await ctx.close();
    }
  });

  test('setup shop-type tiles: first tile is the tab stop, focusing it does not select (ut-docs#1103)', async ({ browser }) => {
    const ctx = await browser.newContext({ viewport: { width: 1024, height: 600 } });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' });
    try {
      const step = (n: number) => p.locator(`[data-step="${n}"]`);
      await p.goto('/setup');
      await step(1).locator('.setup-nav button', { hasText: 'Next' }).click();
      await step(2).locator('h1').waitFor();
      await step(2).locator('button.picker-tile[value="GB"]').click();
      await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
      await step(2).locator('.setup-nav button', { hasText: 'Next' }).click();
      await p.locator('input[name=store_name]').fill('Radio Test Shop');
      await p.locator('input[name=till_name]').fill('Front till');
      await step(4).locator('.setup-nav button', { hasText: 'Next' }).click();

      const st = step(5);
      await st.locator('h1').waitFor();
      const grid = st.locator('.picker-grid');
      await expect(grid).toHaveAttribute('role', 'radiogroup');
      const tiles = grid.locator('.picker-tile');
      const n = await tiles.count();
      expect(n).toBe(6);
      await expect(grid.locator('[aria-checked="true"]')).toHaveCount(0);
      await expect(grid.locator('[tabindex="0"]')).toHaveCount(1);
      await expect(tiles.first()).toHaveAttribute('tabindex', '0');

      await tiles.first().focus();
      await expect(st.locator('input[name=shop_type]')).toHaveValue('');
      await p.keyboard.press('Space');
      await expect(tiles.first()).toHaveAttribute('aria-checked', 'true');
      await expect(st.locator('input[name=shop_type]')).toHaveValue((await tiles.first().getAttribute('data-value')) || '');
      await p.keyboard.press('ArrowDown');
      await expect(tiles.nth(1)).toBeFocused();
      await expect(tiles.nth(1)).toHaveAttribute('aria-checked', 'true');
      await p.keyboard.press('End');
      await expect(tiles.nth(n - 1)).toHaveAttribute('aria-checked', 'true');
      await p.keyboard.press('ArrowDown');
      await expect(tiles.first()).toBeFocused();
      await expect(tiles.first()).toHaveAttribute('aria-checked', 'true');
      await p.keyboard.press('End');
      await p.keyboard.press('Home');
      await expect(tiles.first()).toBeFocused();
      await expect(grid.locator('[aria-checked="true"]')).toHaveCount(1);
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#5602: on a short till screen (1024x600 kiosk Pi) the wizard
  // card's dead top margin pushed Back/Next below the fold when the "PINs do
  // not match" error re-rendered the PIN step. Needs the first-boot till, so
  // it lives in this serial block before the wizard is completed; a failed
  // POST /api/setup (mismatched PINs) consumes nothing.
  test("PIN mismatch keeps the wizard's Back/Next above the fold at 1024x600, phone and desktop (ut-docs#5602)", async ({ browser }) => {
    const viewports = [
      { name: 'kiosk 1024x600', width: 1024, height: 600 },
      { name: 'phone 360x740', width: 360, height: 740 },
      { name: 'desktop 1280x800', width: 1280, height: 800 },
    ];
    for (const vp of viewports) {
      const ctx = await browser.newContext({ viewport: { width: vp.width, height: vp.height } });
      const p = await ctx.newPage();
      await p.emulateMedia({ reducedMotion: 'reduce' });
      try {
        await p.goto('/setup');
        await expect(p, `${vp.name}: needs the first-boot till (/setup must not redirect)`).toHaveURL(/\/setup/);
        // Jump to the admin PIN step (Alpine) instead of clicking through six steps.
        await p.evaluate(() => {
          (document.querySelector('main.setup-card') as any)._x_dataStack[0].step = 6;
        });
        await p.fill('input[name=pin]', '1234');
        await p.fill('input[name=pin_confirm]', '5678');
        await Promise.all([
          p.waitForResponse((r) => r.url().includes('/api/setup') && r.request().method() === 'POST'),
          p.evaluate(() => (document.querySelector('form[action="/api/setup"]') as HTMLFormElement).submit()),
        ]);

        await expect(p.locator('.login-error[role="alert"]'), vp.name).toContainText(/PINs do not match/i);
        await p.evaluate(() => document.fonts.ready);

        const m = await p.evaluate(() => {
          const btns = Array.from(document.querySelectorAll('section[data-step="6"] .setup-nav .btn'));
          return {
            innerHeight: window.innerHeight,
            scrollWidth: document.documentElement.scrollWidth,
            innerWidth: window.innerWidth,
            btns: btns.map((e) => {
              const r = e.getBoundingClientRect();
              return { top: r.top, bottom: r.bottom, height: r.height };
            }),
          };
        });
        expect(m.btns.length, vp.name).toBe(2);
        for (const b of m.btns) {
          expect(b.top, `${vp.name}: button top`).toBeGreaterThanOrEqual(0);
          expect(b.bottom, `${vp.name}: button bottom within ${m.innerHeight}`).toBeLessThanOrEqual(m.innerHeight);
          expect(b.height, `${vp.name}: button height`).toBeGreaterThanOrEqual(44);
        }
        expect(m.scrollWidth, `${vp.name}: horizontal overflow`).toBeLessThanOrEqual(m.innerWidth);
      } finally {
        await ctx.close();
      }
    }
  });

  // ut-docs#6929 (Microsoft Store certification 10.1.2.10): "Start selling" did
  // nothing. Step 6's PIN inputs carried native pattern/minlength inside a
  // hidden step, so Chromium blocked the submit and could not show a bubble.
  // Validation is now JS + server; each case below must give VISIBLE feedback.
  // Own contexts, none completes setup (the server refuses every POST or the
  // POST is stubbed), so the shared flow below still sees a first-boot till.
  const openWizard = async (browser: import('@playwright/test').Browser, at: number, vp = { width: 1280, height: 720 }, touch = false) => {
    const ctx = await browser.newContext({ viewport: vp, hasTouch: touch });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' });
    const posts: string[] = [];
    p.on('request', (r) => { if (r.method() === 'POST' && r.url().includes('/api/setup') && !r.url().includes('/api/setup/')) posts.push(r.url()); });
    await p.goto('/setup');
    await expect(p).toHaveURL(/\/setup/);
    // Jump through Alpine (same technique as the 5602 test) and give the
    // hidden step-4 fields real values, as a walk through the wizard would.
    await p.evaluate(({ at }) => {
      const f = document.querySelector('form[action="/api/setup"]') as HTMLFormElement;
      (f.elements.namedItem('store_name') as HTMLInputElement).value = 'E2E Test Shop';
      (f.elements.namedItem('till_name') as HTMLInputElement).value = 'Till 1';
      (f.elements.namedItem('city') as HTMLInputElement).value = 'Leeds'; // ut-docs#7717: step 2's required town or city
      (document.querySelector('main.setup-card') as any)._x_dataStack[0].step = at;
    }, { at });
    return { ctx, p, posts };
  };
  const pinAlert = (p: Page, text: string) => p.locator('[data-step="6"] [role=alert]:visible', { hasText: text });

  test('PIN step 6 states the rule "Use 4 to 8 digits, numbers only." and flags both fields required', async ({ browser }) => {
    const { ctx, p } = await openWizard(browser, 6);
    try {
      await expect(p.locator('[data-step="6"] #pin-rule')).toHaveText('Use 4 to 8 digits, numbers only.');
      await expect(p.locator('input[name=pin]')).toHaveAttribute('aria-required', 'true');
      await expect(p.locator('input[name=pin_confirm]')).toHaveAttribute('aria-required', 'true');
      await expect(p.locator('input[name=pin]')).not.toHaveAttribute('pattern', /.*/);
    } finally { await ctx.close(); }
  });

  for (const c of [
    { label: "PIN '123'", pin: '123', confirm: '123', msg: 'PIN must be 4–8 digits', field: 'pin' },
    { label: "PIN 'abcd'", pin: 'abcd', confirm: 'abcd', msg: 'PIN must be 4–8 digits', field: 'pin' },
    { label: 'empty PIN', pin: '', confirm: '', msg: 'PIN must be 4–8 digits', field: 'pin' },
    { label: "PINs '1234' vs '9999'", pin: '1234', confirm: '9999', msg: 'PINs do not match', field: 'pin_confirm' },
  ]) {
    test(`${c.label} at step 6: Next refuses, shows "${c.msg}", stays on step 6, sends 0 POSTs`, async ({ browser }) => {
      const { ctx, p, posts } = await openWizard(browser, 6);
      try {
        await p.fill('input[name=pin]', c.pin);
        await p.fill('input[name=pin_confirm]', c.confirm);
        await p.locator('[data-step="6"] .setup-nav button', { hasText: 'Next' }).click();
        await expect(p.locator('[data-step="6"]')).toBeVisible();
        await expect(pinAlert(p, c.msg)).toBeVisible();
        await expect(pinAlert(p, c.msg)).toBeInViewport({ ratio: 1 }); // ut-docs#6929: at 1280x720
        await expect(p.locator(`input[name=${c.field}]`)).toHaveAttribute('aria-invalid', 'true');
        await expect(p.locator('[data-step="7"]')).toBeHidden();
        expect(posts).toHaveLength(0);
        // The error is retired as soon as the operator edits the field.
        await p.locator('input[name=pin]').fill('482913');
        await expect(p.locator('[data-step="6"] [role=alert]:visible')).toHaveCount(0);
      } finally { await ctx.close(); }
    });
  }

  test('valid PIN 482913 twice: Next moves to step 7 and no alert is visible anywhere', async ({ browser }) => {
    const { ctx, p } = await openWizard(browser, 6);
    try {
      await p.fill('input[name=pin]', '123'); // trigger an error first, then fix it
      await p.locator('[data-step="6"] .setup-nav button', { hasText: 'Next' }).click();
      await expect(pinAlert(p, 'PIN must be 4–8 digits')).toBeVisible();
      await p.fill('input[name=pin]', '482913');
      await p.fill('input[name=pin_confirm]', '482913');
      await p.locator('[data-step="6"] .setup-nav button', { hasText: 'Next' }).click();
      await p.locator('[data-step="9"] .setup-nav button', { hasText: 'Skip for now' }).click(); // ut-docs#7720: optional shop details
      await p.locator('[data-step="11"]').getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud
      await expect(p.locator('[data-step="7"]')).toBeVisible();
      await expect(p.locator('[role=alert]:visible')).toHaveCount(0);
    } finally { await ctx.close(); }
  });

  // Tester, ut-docs#7720: a website typed without a scheme ("example.com") is
  // valid for the till (stored as https://example.com), but a native
  // type=url check on hidden step 9 blocked Finish silently ("An invalid
  // form control is not focusable"). The POST is fulfilled here so this
  // shared wizard till is never set up.
  test('a website without a scheme on step 9 does not block Finish', async ({ browser }) => {
    const { ctx, p, posts } = await openWizard(browser, 7);
    try {
      await p.route('**/api/setup', (route) => route.fulfill({ status: 200, contentType: 'text/html', body: '<p>ok</p>' }));
      await p.evaluate(() => {
        const f = document.querySelector('form[action="/api/setup"]') as HTMLFormElement;
        (f.elements.namedItem('details_website') as HTMLInputElement).value = 'example.com';
        (f.elements.namedItem('details_email') as HTMLInputElement).value = 'test-7720@example.com';
        (f.elements.namedItem('pin') as HTMLInputElement).value = '482913';
        (f.elements.namedItem('pin_confirm') as HTMLInputElement).value = '482913';
      });
      await p.locator('[data-step="7"] button[type=submit]').click();
      await expect.poll(() => posts.length).toBe(1);
    } finally { await ctx.close(); }
  });

  test("final submit with PIN '123' jumps to step 6 with \"PIN must be 4–8 digits\" and sends 0 POSTs", async ({ browser }) => {
    const { ctx, p, posts } = await openWizard(browser, 7);
    try {
      await p.evaluate(() => { (document.querySelector('input[name=pin]') as HTMLInputElement).value = '123'; });
      await p.locator('[data-step="7"] button[type=submit]').click();
      await expect(p.locator('[data-step="6"]')).toBeVisible();
      await expect(pinAlert(p, 'PIN must be 4–8 digits')).toBeVisible();
      await expect(pinAlert(p, 'PIN must be 4–8 digits')).toBeInViewport({ ratio: 1 }); // ut-docs#6929: at 1280x720
      expect(posts).toHaveLength(0);
    } finally { await ctx.close(); }
  });

  test('final submit with a blank shop name jumps to step 4 with its message', async ({ browser }) => {
    const { ctx, p, posts } = await openWizard(browser, 7);
    try {
      await p.evaluate(() => {
        const f = document.querySelector('form[action="/api/setup"]') as HTMLFormElement;
        (f.elements.namedItem('store_name') as HTMLInputElement).value = '   ';
        (f.elements.namedItem('pin') as HTMLInputElement).value = '482913';
        (f.elements.namedItem('pin_confirm') as HTMLInputElement).value = '482913';
      });
      await p.locator('[data-step="7"] button[type=submit]').click();
      await expect(p.locator('[data-step="4"] [role=alert]:visible')).toContainText('Enter your shop');
      await expect(p.locator('[data-step="4"] [role=alert]:visible')).toBeInViewport({ ratio: 1 }); // ut-docs#6929: at 1280x720
      expect(posts).toHaveLength(0);
    } finally { await ctx.close(); }
  });

  test('server banner on step 6 is retired when the operator moves on', async ({ browser }) => {
    const { ctx, p } = await openWizard(browser, 6);
    try {
      // submit() skips handlers, so an empty PIN reaches the server, which re-renders step 6.
      await Promise.all([
        p.waitForResponse((r) => r.url().endsWith('/api/setup') && r.request().method() === 'POST'),
        p.evaluate(() => (document.querySelector('form[action="/api/setup"]') as HTMLFormElement).submit()),
      ]);
      await p.waitForLoadState('networkidle');
      await expect(pinAlert(p, 'PIN must be 4–8 digits')).toBeVisible();
      await p.fill('input[name=pin]', '482913');
      await p.fill('input[name=pin_confirm]', '482913');
      await p.locator('[data-step="6"] .setup-nav button', { hasText: 'Next' }).click();
      await p.locator('[data-step="9"] .setup-nav button', { hasText: 'Skip for now' }).click(); // ut-docs#7720: optional shop details
      await p.locator('[data-step="11"]').getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud
      await expect(p.locator('[data-step="7"]')).toBeVisible();
      await expect(p.locator('.login-error:visible')).toHaveCount(0);
    } finally { await ctx.close(); }
  });

  // ut-docs#6929: a failed save must put the banner where the operator is
  // looking (inside the 1280x720 viewport, focused), not 600px below the fold.
  test('a failed save shows its banner inside the viewport, focused, and says to re-enter the PIN', async ({ browser }) => {
    const root = require('path').resolve(__dirname, '..');
    const fs = require('fs'); const cp = require('child_process');
    const dirFile = require('path').join(root, '.auth-data-dir');
    test.skip(!fs.existsSync(dirFile) || !fs.existsSync(fs.readFileSync(dirFile, 'utf8').trim()), 'needs run-till-auth.sh (data dir hand-off)');
    const dir = fs.readFileSync(dirFile, 'utf8').trim();
    const dbs = cp.execFileSync('find', [dir, '-name', '*.db']).toString().trim().split('\n').filter(Boolean);
    const sql = (q: string) => { for (const d of dbs) { try { cp.execFileSync('sqlite3', [d, q], { stdio: 'ignore' }); } catch { /* not the settings db */ } } };
    sql("CREATE TRIGGER e2e_6929 BEFORE INSERT ON settings WHEN NEW.key = 'store.name' BEGIN SELECT RAISE(ABORT, 'boom'); END");
    const { ctx, p } = await openWizard(browser, 7);
    try {
      await p.evaluate(() => {
        const f = document.querySelector('form[action="/api/setup"]') as HTMLFormElement;
        (f.elements.namedItem('pin') as HTMLInputElement).value = '482913';
        (f.elements.namedItem('pin_confirm') as HTMLInputElement).value = '482913';
      });
      await Promise.all([
        p.waitForResponse((r) => r.url().endsWith('/api/setup') && r.request().method() === 'POST'),
        p.locator('[data-step="7"] button[type=submit]').click(),
      ]);
      await p.waitForLoadState('networkidle');
      const banner = p.locator('#setup-srv-err-7');
      await expect(banner).toBeVisible();
      await expect(banner).toContainText('re-enter your PIN');
      await expect(banner).toBeInViewport({ ratio: 1 });
      await expect(banner).toBeFocused();
      expect(await p.evaluate(() => innerHeight)).toBe(720);
    } finally { sql('DROP TRIGGER IF EXISTS e2e_6929'); await ctx.close(); }
  });

  test('Enter in the PIN fields is Next, never a submit: 0 POSTs, step 7 shows the registration notice', async ({ browser }) => {
    const { ctx, p, posts } = await openWizard(browser, 6);
    try {
      await p.fill('input[name=pin]', '482913');
      await p.press('input[name=pin]', 'Enter'); // confirm still empty: moves focus, no bogus mismatch
      await expect(p.locator('input[name=pin_confirm]')).toBeFocused();
      await expect(p.locator('[data-step="6"] [role=alert]:visible')).toHaveCount(0);
      await p.fill('input[name=pin_confirm]', '482913');
      await p.press('input[name=pin_confirm]', 'Enter');
      // ut-docs#7720: the optional shop-details step comes before "All set!".
      await expect(p.locator('[data-step="9"]')).toBeVisible();
      await p.locator('[data-step="9"] .setup-nav button', { hasText: 'Skip for now' }).click();
      await p.locator('[data-step="11"]').getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud
      await expect(p.locator('[data-step="7"]')).toBeVisible();
      await expect(p.locator('[data-testid="registration-notice"]')).toBeVisible();
      expect(posts).toHaveLength(0);
    } finally { await ctx.close(); }
  });

  test('Enter with a bad PIN explains instead of doing nothing', async ({ browser }) => {
    const { ctx, p, posts } = await openWizard(browser, 6);
    try {
      await p.fill('input[name=pin]', '123');
      await p.fill('input[name=pin_confirm]', '123');
      await p.press('input[name=pin_confirm]', 'Enter');
      await expect(pinAlert(p, 'PIN must be 4–8 digits')).toBeVisible();
      expect(posts).toHaveLength(0);
    } finally { await ctx.close(); }
  });

  test('busy state: Start selling shows "Setting up…" and a second click and Enter send exactly 1 request', async ({ browser }) => {
    const { ctx, p } = await openWizard(browser, 7);
    try {
      await p.evaluate(() => {
        const f = document.querySelector('form[action="/api/setup"]') as HTMLFormElement;
        (f.elements.namedItem('pin') as HTMLInputElement).value = '482913';
        (f.elements.namedItem('pin_confirm') as HTMLInputElement).value = '482913';
      });
      let seen = 0;
      let letGo = () => {};
      const held = new Promise<void>((r) => { letGo = r; });
      // Stubbed, so the real server never sees it and the till stays first-boot.
      await p.route('**/api/setup', async (route) => {
        seen++;
        await held; // the navigation waits until the busy state was read
        await route.fulfill({ status: 200, contentType: 'text/html', body: '<p>stub</p>' });
      });
      await expect(p.locator('[data-step="7"] button[type=submit]')).toBeEnabled();
      // First press and reading in ONE evaluate: a Playwright click can sit
      // waiting for the navigation it started, and then the page is gone.
      const busy = await p.evaluate(async () => {
        const b = document.querySelector('[data-step="7"] button[type=submit]') as HTMLElement;
        b.click();
        await new Promise((r) => setTimeout(r, 150)); // let Alpine flush
        const st = document.querySelector('[data-step="7"] [role=status]') as HTMLElement;
        // a second press and an Enter-style implicit submit while busy
        b.click();
        (document.querySelector('form[action="/api/setup"]') as HTMLFormElement).requestSubmit();
        return { aria: b.getAttribute('aria-disabled'), label: b.innerText, hint: st.innerText };
      });
      letGo();
      expect(busy.aria).toBe('true');
      expect(busy.label).toContain('Setting up…');
      expect(busy.hint).toContain('keep this window open');
      await expect(p.locator('body')).toContainText('stub', { timeout: 10_000 });
      expect(seen).toBe(1);
    } finally { await ctx.close(); }
  });

  for (const vp of [
    { name: 'laptop 1280x720 (1920x1080 at 150%)', width: 1280, height: 720 },
    { name: 'kiosk 1024x600', width: 1024, height: 600 },
    { name: 'phone 360x740', width: 360, height: 740 },
  ]) {
    test(`Next / Start selling stay in the viewport without scrolling on steps 2, 4, 6, 7 at ${vp.name}`, async ({ browser }) => {
      for (const at of [2, 4, 6, 7]) {
        const { ctx, p } = await openWizard(browser, at, { width: vp.width, height: vp.height });
        try {
          const btn = p.locator(`[data-step="${at}"] .setup-nav .btn.primary`);
          await expect(btn, `step ${at}`).toBeVisible();
          await expect(btn, `step ${at}`).toBeInViewport({ ratio: 1 });
        } finally { await ctx.close(); }
      }
    });
  }

  test('completing the wizard creates the admin PIN and logs in', async () => {
    // Scoped to each numbered section (data-step, set on every <section>
    // in setup.html) rather than a flat sequence of `.setup-nav button`
    // presses kept in sync by count. Seven steps since ut-docs#3709: 1
    // language, 2 country, 3 business identity (DE only), 4 shop name, 5
    // shop type, 6 admin PIN, 7 done — no sample-data control, no restore
    // step.
    const step = (n: number) => page.locator(`[data-step="${n}"]`);

    // Step 1 · language — just advance.
    await step(1).locator('.setup-nav button', { hasText: 'Next' }).click();

    // Step 2 · country (prefills currency/tax client-side). Tile picker,
    // not a <select> (ut-docs#1095) — reveal the full list if the detected
    // tile alone is showing, then tap GB.
    await step(2).locator('h1').waitFor();
    const showAllCountriesBtn = step(2).locator('button', { hasText: 'Show all countries' });
    if (await showAllCountriesBtn.isVisible()) await showAllCountriesBtn.click();
    await step(2).locator('button.picker-tile[value="GB"]').click();
    await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
    await step(2).locator('.setup-nav button', { hasText: 'Next' }).click();

    // Step 4 · shop name (step 3, business identity, is Germany-only —
    // ADR-0053/ut-docs#802 — and this flow picks GB, so the wizard jumps
    // from 2 straight to 4). setup.html is a standalone document that bypasses
    // web/ui/layouts/base.html (ut-docs#400 review: a first version of the
    // autofill-suppression fix loaded only via that layout and silently
    // missed this page, along with login.html — the exact class of gap
    // ut-docs#344 hit with htmx on this same template). Confirms the real
    // fix (its own <script> tag, per-document) actually runs here.
    const storeName = page.locator('input[name=store_name]');
    await expect(storeName).toHaveAttribute('autocomplete', /^off-/);
    // ut-docs#3096: the shop name is required — Next stays disabled while
    // the field is blank (or only spaces), and enables once a name is typed.
    const storeNext = step(4).locator('.setup-nav button', { hasText: 'Next' });
    await expect(storeNext).toBeDisabled();
    await storeName.fill('   ');
    await expect(storeNext).toBeDisabled();
    await storeName.fill('E2E Test Shop');
    // ut-docs#4146: the till name is required too, with no "Till 1"
    // prefill — Next stays disabled until this till is named as well.
    const tillName = page.locator('input[name=till_name]');
    await expect(tillName).toHaveValue('');
    await expect(storeNext).toBeDisabled();
    await tillName.fill('   ');
    await expect(storeNext).toBeDisabled();
    await tillName.fill('Front till');
    await expect(storeNext).toBeEnabled();
    await storeNext.click();

    // Step 5 · shop type (ut-docs#539; tile picker — ut-docs#1095). The
    // sample-data checkbox that used to sit here is gone (ut-docs#3709):
    // a fresh install ends up with an empty catalogue, and sample data is
    // offered on the import page instead (asserted below).
    await step(5).locator('button.picker-tile[data-value="cafe"]').click();
    await expect(page.locator('input[name=demo_data]')).toHaveCount(0);
    await step(5).locator('.setup-nav button', { hasText: 'Next' }).click();

    // Step 6 · admin PIN — a deliberately mismatched one first: the server
    // re-renders the wizard on the PIN step (errStep=6) with the
    // operator's own country/currency kept, not re-detected.
    await step(6).locator('input[name=pin]').fill('1234');
    await step(6).locator('input[name=pin_confirm]').fill('9999');
    // ut-docs#6929: the client guard refuses the mismatch at step 6 (covered
    // by its own tests below); this drives the SERVER re-render with a
    // programmatic submit(), which skips handlers, so the server's own
    // validation and re-render stay covered.
    await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/setup') && r.request().method() === 'POST'),
      page.evaluate(() => (document.querySelector('form[action="/api/setup"]') as HTMLFormElement).submit()),
    ]);
    await page.waitForLoadState('networkidle');
    await expect(page.locator('.login-error[role="alert"]:visible')).toContainText(/PIN/i);
    await expect(step(6).locator('input[name=pin]')).toBeVisible();
    await expect(page.locator('input[name=currency]')).toHaveValue('GBP');

    // The re-render starts currencyTouched false again (root x-data, reset
    // on any page load), so finishing from here would leave the till's
    // currency unconfirmed (ut-docs#970) and every later spec's catalogue
    // import on this shared AUTH till would stop at the currency prompt.
    // Walk back to the country step through the real Back buttons and tap
    // GB again — the explicit choice that confirms the currency.
    await step(6).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> shop type (5)
    await step(5).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> shop name (4)
    await step(4).locator('.setup-nav button', { hasText: 'Back' }).click(); // -> country (2), GB isn't DE
    await step(2).locator('h1').waitFor();
    if (await showAllCountriesBtn.isVisible()) await showAllCountriesBtn.click();
    await step(2).locator('button.picker-tile[value="GB"]').click();
    await expect(page.locator('input[name=currency_touched]')).toHaveValue('1');
    await step(2).locator('input[name=city]').fill('Leeds'); // ut-docs#7717: required town or city
    await step(2).locator('.setup-nav button', { hasText: 'Next' }).click();
    await expect(storeName).toHaveValue('E2E Test Shop'); // kept across the re-render (ut-docs#3096)
    await step(4).locator('.setup-nav button', { hasText: 'Next' }).click();
    await step(5).locator('.setup-nav button', { hasText: 'Skip for now' }).click();

    // A matching PIN this time.
    await expect(page.locator('input[name=pin]')).toHaveAttribute('autocomplete', /^off-/);
    await step(6).locator('input[name=pin]').fill('482913');
    await step(6).locator('input[name=pin_confirm]').fill('482913');
    await step(6).locator('.setup-nav button', { hasText: 'Next' }).click();
    await step(9).locator('.setup-nav button', { hasText: 'Skip for now' }).click(); // ut-docs#7720: optional shop details
    await step(11).getByTestId('setup-terms-without').click(); // ADR-0289: the terms step, answered without the cloud

    // Step 7 · finish — real form submit. ut-docs#3709: the wizard lands on
    // the import page's welcome mode, which explains the three ways to
    // start (import a file / load sample data / skip).
    await Promise.all([
      page.waitForURL((u) => u.pathname === '/import' && u.searchParams.get('welcome') === '1'),
      page.locator('button[type=submit]', { hasText: 'Start selling' }).click(),
    ]);
    const welcome = page.locator('[data-testid="import-welcome"]');
    await expect(welcome).toBeVisible();
    for (const option of ['file', 'sample', 'skip']) {
      await expect(welcome.locator(`[data-welcome-option="${option}"]`)).toBeVisible();
    }
    // Nothing on the welcome page grabs focus (no keyboard pops up on a
    // touch till).
    expect(await page.evaluate(() => document.activeElement?.tagName)).toBe('BODY');

    // The fresh catalogue really is empty: no SAMPLE item anywhere yet.
    await page.goto('/catalog');
    await expect(page.locator('.sample-badge')).toHaveCount(0);
    // ut-docs#3710: the admin the wizard just created would get the sale
    // screen's guided tour on "/" — its own spec covers it; the serial tests
    // below drive the sale screen and Lock with no balloon in the way.
    await markTourDone(page);

    // Leave the session on the till's home screen, where the next serial
    // test expects it (same convention as the change-PIN test below).
    await page.goto('/');
    await expect(page.locator('#basket')).toBeVisible();
  });

  // ut-docs#3709: the import page's Sample data card loads the sample
  // catalogue (it used to be a wizard checkbox), once — and its result links
  // on to the catalog, which then shows the SAMPLE-marked items. Removes
  // the sample data again at the end (Settings → Data's own endpoint) so
  // the rest of the AUTH project's specs keep their empty catalogue.
  test('the import page loads sample data once, and the catalog shows it marked SAMPLE', async () => {
    await page.goto('/import?welcome=1');
    await page.locator('[data-welcome-option="sample"] a', { hasText: 'Go to sample data' }).click();
    const card = page.locator('[data-testid="sample-data-card"]');
    await expect(card).toBeInViewport();
    await Promise.all([
      page.waitForResponse((r) => r.url().endsWith('/api/import/sample-data') && r.status() === 200),
      card.locator('[data-testid="sample-data-load"]').click(),
    ]);
    const loaded = card.locator('[data-sample-loaded="1"]');
    await expect(loaded).toBeVisible();
    await expect(loaded.locator('a[href="/"]', { hasText: 'Start selling' })).toBeVisible();

    try {
      await Promise.all([
        page.waitForURL((u) => u.pathname === '/items'),
        loaded.locator('a[href="/items"]', { hasText: 'Go to catalog' }).click(),
      ]);
      await expect(page.locator('.sample-badge', { hasText: 'SAMPLE' }).first()).toBeVisible();

      // Coming back: the card now says it is loaded and points to Settings
      // → Data — no second Load button, and a direct second POST adds
      // nothing (the server answers "already loaded").
      await page.goto('/import');
      await expect(card.locator('[data-sample-present="1"]')).toBeVisible();
      await expect(card.locator('a[href="/settings#settings-data"]')).toBeVisible();
      await expect(card.locator('[data-testid="sample-data-load"]')).toHaveCount(0);
      const again = await page.request.post('/api/import/sample-data');
      expect(again.status()).toBe(200);
      expect(await again.text()).toContain('data-sample-already="1"');
    } finally {
      const removed = await page.request.post('/api/settings/remove-demo-catalogue');
      expect(removed.ok(), `remove sample data (status ${removed.status()})`).toBe(true);
    }
    await page.goto('/catalog');
    await expect(page.locator('.sample-badge')).toHaveCount(0);
    await page.goto('/');
    await expect(page.locator('#basket')).toBeVisible();
  });

  // ut-docs#429. The wizard just provisioned an admin + PIN as real usable
  // state; a genuinely fresh till must be able to open its first shift the
  // same way, on the exact register the wizard's completion step set up —
  // not the shifts.html template's hardcoded fallback option, which used to
  // point at a register row that was never actually inserted (a real
  // browser submitting the real dropdown value is the only thing that
  // catches this — a Go handler test with a hand-picked register_id would
  // never see the template pick the wrong id in the first place).
  test('a fresh till can open its first shift right after the wizard', async () => {
    await page.goto('/shifts');
    await expect(page.locator('#open-shift-form')).toBeVisible();

    const [resp] = await Promise.all([
      page.waitForResponse((r) => r.url().includes('/api/shifts/open')),
      page.locator('#open-shift-form button[type=submit]').click(),
    ]);
    // Check the status, not the text: the success message used to carry
    // the shift's UUID, which could contain "500" (ut-docs#3155 CI); it no
    // longer does (ut-docs#5810), but the status stays the robust check.
    expect(resp.status()).toBeLessThan(500);

    const result = page.locator('#shift-result');
    await expect(result).not.toContainText(/\b500\b/);
    await expect(result).not.toContainText('FOREIGN KEY');

    // A genuine reload (the form's hx-on::after-request triggers one on
    // success) shows the shift as open — not the still-showing Open Shift
    // form, which is what a failed/ignored submit would leave behind.
    await expect(page.locator('body')).toContainText('Shift open since', { timeout: 15_000 });
  });

  // ut-docs#300, checked here because this is the only spec with a real
  // authenticated operator: GET /pin bounces to /login without one, so the
  // default (auth-off) project can never reach this surface. The change-PIN
  // form had the same inline-label defect as the payout dialog -- three
  // password fields in a plain .card that no scoped stylesheet rule covered.
  test('the change-PIN form stacks each label above its own input', async () => {
    await page.goto('/pin');
    await page.waitForSelector('form[action="/api/pin/change"]');

    const fields = await fieldGeometry(page, 'form[action="/api/pin/change"]');
    expect(fields).toHaveLength(3);
    expectStacked(fields, '/pin');

    // Leave the session where the next serial test expects it.
    await page.goto('/');
    await expect(page.locator('#basket')).toBeVisible();
  });

  // ut-docs#1048: this form's current_pin field is autofocused, and after
  // ut-docs#1022 suppressed the native keyboard everywhere the custom OSK
  // is active, that autofocus left no visible way to open a keyboard (per
  // ut-docs#155, the OSK never auto-opens on programmatic focus). Product
  // owner's answer: add a data-osk-toggle button matching the scan-row
  // pattern. Checked here (not settings-osk.spec.ts) for the same reason
  // as the stacking test above -- /pin needs a real authenticated session.
  test('the change-PIN form has an OSK toggle for the autofocused current-PIN field', async () => {
    const assertClean = watchConsole(page);
    await setOskMode(page, 'on');

    await page.goto('/pin');
    await page.waitForSelector('form[action="/api/pin/change"]');

    const toggle = page.locator('form[action="/api/pin/change"] [data-osk-toggle]');
    await expect(toggle).toBeVisible();
    await toggle.click();
    await expect(page.locator('#osk')).toBeVisible();
    await expect(page.locator('input[name=current_pin]')).toBeFocused();

    await setOskMode(page, 'auto');
    // Leave the session where the next serial test expects it.
    await page.goto('/');
    await expect(page.locator('#basket')).toBeVisible();
    assertClean();
  });

  test('a protected page is unreachable while locked, then the PIN logs back in', async () => {
    await expect(page.locator('#basket')).toBeVisible();

    // Lock the till.
    await page.locator('.session-lock button').click();
    await expect(page).toHaveURL(/\/login/);
    await expect(page.locator('.pin-pad')).toBeVisible();

    // ut-docs#298: same canonical-mark, no-plate check as the setup wizard
    // above, this time on the real /login page.
    const logo = page.locator('.login-logo');
    await expect(logo).toHaveAttribute('src', /unitill-logo\.svg/);
    await expect(logo).not.toHaveAttribute('src', /unitill-logo-light\.svg/);
    const bg = await logo.evaluate((el) => getComputedStyle(el).backgroundColor);
    expect(bg, 'login logo must have no backing plate').toBe('rgba(0, 0, 0, 0)');

    // A protected page must bounce back to /login while locked.
    await page.goto('/inventory');
    await expect(page).toHaveURL(/\/login/);

    // Log back in with the PIN set during the wizard.
    for (const d of ['4', '8', '2', '9', '1', '3']) {
      await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
    }
    await page.locator('button[type=submit].pin-key').click();
    await expect(page).toHaveURL('/');
    await expect(page.locator('#basket')).toBeVisible();
  });

  test('a wrong PIN is rejected', async () => {
    // Lock again so the PIN pad is reachable (GET /login redirects
    // straight back to / while a session cookie is still valid).
    await page.locator('.session-lock button').click();
    await expect(page).toHaveURL(/\/login/);

    for (const d of ['0', '0', '0', '0']) {
      await page.locator('.pin-pad button').getByText(d, { exact: true }).click();
    }
    await page.locator('button[type=submit].pin-key').click();
    await expect(page.locator('.login-error')).toBeVisible();
    assertClean();
  });

  // ut-docs#1126: login.html has the exact same stale-viewport-scaling gap
  // as setup.html (same standalone-document class, same old fixed
  // `uiscalepx` mechanism) — reporter's "login especially" note when the
  // wizard bug was filed. Own cookie-less context per viewport: the shared
  // serial `page` is mid-session (locked, not logged out), and this only
  // needs the PIN pad to render, not a real session. Requires the wizard to
  // have already run (needs a configured PIN so /login renders the PIN pad
  // rather than the first-boot form) — placed after that point in the file.
  //
  // One test driving both viewports, not two independent ones — same
  // reasoning as the setup-wizard version above: asserting the two
  // readings actually DIFFER is what a fixed value (whatever constant it
  // hardcodes) can never satisfy, where two separate "!= 16" checks could
  // both still pass against a differently-broken fix.
  test("the login screen's root scales with the viewport, not a fixed size", async ({ browser }) => {
    const measure = async (viewport: { width: number; height: number }) => {
      const ctx = await browser.newContext({ hasTouch: true, viewport });
      const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
      try {
        await p.goto('/login');
        await expect(p.locator('.pin-pad')).toBeVisible();
        const rootFontSize = parseFloat(await p.evaluate(() => getComputedStyle(document.documentElement).fontSize));
        const box = await p.locator('.pin-key').first().boundingBox();
        return { rootFontSize, keyHeight: box?.height ?? 0 };
      } finally {
        await ctx.close();
      }
    };

    const kiosk = await measure({ width: 1024, height: 600 });
    const waveshare = await measure({ width: 1920, height: 1200 });

    expect(kiosk.rootFontSize, 'root font-size at 1024x600 must not be the old fixed 16px').not.toBe(16);
    expect(waveshare.rootFontSize, 'root font-size at 1920x1200 must not be the old fixed 16px').not.toBe(16);
    expect(waveshare.rootFontSize, 'root font-size must actually respond to viewport size, not be a fixed value at both').toBeGreaterThan(kiosk.rootFontSize);

    expect(kiosk.keyHeight, 'PIN key at 1024x600 must meet the 44px touch-target minimum').toBeGreaterThanOrEqual(44);
    expect(waveshare.keyHeight, 'PIN key at 1920x1200 must meet the 44px touch-target minimum').toBeGreaterThanOrEqual(44);
  });

  // ut-docs#1099: exit-to-OS used to live only on /settings — BEHIND the
  // sign-in gate — so a kiosk till sitting at the login screen had no escape
  // at all. The escape hatch now lives on /login itself, session-free (the
  // endpoint's own live manager-PIN check is the gate; the auth middleware
  // exempts it — TestExitToOSReachableWithoutSessionCookie pins the server
  // side). Only a real browser proves the full path: the collapsed
  // disclosure opens, the fetch actually fires without a session cookie,
  // and the operator SEES the outcome. Own cookie-less context (the "no
  // session" property is the point), so the shared serial page's login
  // state is neither used nor disturbed; own watchConsole with the
  // non-2xx exemption, since both submissions below deliberately drive
  // real 4xx/5xx responses Chromium logs as console errors regardless of
  // how the page handles them (see helpers.ts's extraExempt note).
  test('the login screen itself offers a PIN-gated exit to OS, without a session', async ({ browser }) => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    const assertOwnClean = watchConsole(p, /^Failed to load resource: .*(403|429|503)/);
    try {
      await p.goto('/login');
      // Genuinely session-less: the PIN pad (not a redirect to /) shows.
      await expect(p.locator('.pin-pad')).toBeVisible();

      // Collapsed by default — a normal login stays uncluttered.
      const details = p.locator('details.login-exit-os');
      const form = p.locator('#login-exit-os-form');
      await expect(details.locator('summary')).toBeVisible();
      await expect(form).toBeHidden();
      await details.locator('summary').click();
      await expect(form).toBeVisible();

      const msg = p.locator('#login-exit-os-msg');
      const pinField = form.locator('[name="manager_pin"]');

      // A wrong PIN must be visibly rejected (403 — or 429 if earlier
      // specs already burned lockout budget; both render the same
      // rejection). One attempt only: the failure count is shared
      // device-wide with keypad login (5 failures = 30s lockout).
      await pinField.fill('999999');
      await form.locator('button[type=submit]').click();
      await expect(msg).toContainText('Incorrect PIN');

      // The real admin PIN passes BOTH gates (middleware exemption + the
      // handler's own AuthorizeManager). This e2e server has no desktop
      // shell attached, so the honest outcome is the 503 no_shell class —
      // "window can't be reached", explicitly NOT the PIN rejection above.
      // (Same no-shell expectation the Go-side
      // TestExitToOSEndpoint_NoShellAttached503NoAudit codifies.)
      await pinField.fill(ADMIN_PIN);
      await form.locator('button[type=submit]').click();
      await expect(msg).toContainText("can't be reached");
      await expect(msg).not.toContainText('Incorrect PIN');
      assertOwnClean();
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#1105: #1099's "operable by touch alone" criterion had no
  // standing browser assertion — the test above runs in a non-touch
  // context and fill()s the PIN. A kiosk at the login screen has no
  // physical keyboard, so the escape hatch is only real if tapping its
  // PIN field opens the on-screen keyboard in numeric mode and the keys
  // actually type into it. Own touch-capable, cookie-less context (same
  // pattern as the setup-field OSK test above); no submit, so no lockout
  // budget is spent.
  test('the login-screen exit-to-OS PIN field opens the numeric on-screen keyboard on a touch device', async ({ browser }) => {
    const ctx = await browser.newContext({ hasTouch: true });
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    const assertOwnClean = watchConsole(p);
    try {
      await p.goto('/login');
      await expect(p.locator('.pin-pad')).toBeVisible();

      const details = p.locator('details.login-exit-os');
      await details.locator('summary').tap();
      const pinField = p.locator('#login-exit-os-form [name="manager_pin"]');
      await expect(pinField).toBeVisible();

      await pinField.tap();
      const osk = p.locator('#osk');
      await expect(osk).toBeVisible();
      // Numeric layout: a digit pad, not qwerty (same check as
      // osk-central-guard.spec.ts's numeric-inputmode case).
      await expect(osk.locator('button[data-k="1"]')).toBeVisible();
      // The native keyboard stays suppressed, so the OSK is the only input.
      await expect(pinField).toHaveAttribute('inputmode', 'none');
      await expect(osk.locator('button[data-k="q"]')).toHaveCount(0);
      expect(await osk.locator('.osk-key').count(), 'the numeric layout has far fewer keys than a full qwerty layout').toBeLessThan(20);

      // Typing through the OSK alone fills the field.
      for (const k of ['4', '7', '1', '9']) await osk.locator(`button[data-k="${k}"]`).tap();
      await expect(pinField).toHaveValue('4719');
      await expect(pinField).toBeFocused();
      assertOwnClean();
    } finally {
      await ctx.close();
    }
  });

  // ut-docs#9039: a number pad is not text. Phones, card terminals and
  // calculators keep 1 on the left in Arabic and Persian too, so a mirrored
  // pad makes staff type a wrong PIN by habit. Only the pad stays
  // left-to-right; the page around it stays right-to-left.
  for (const lang of ['ar', 'fa']) {
    test(`the number pads read 1 2 3 from the left on a right-to-left page (${lang})`, async ({ browser }) => {
      const ctx = await browser.newContext({ hasTouch: true });
      const p = await ctx.newPage();
      await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
      const assertOwnClean = watchConsole(p);
      const box = async (l: Locator) => (await l.boundingBox())!;
      // Keys of one pad, given left to right: same row, strictly increasing x.
      const expectLeftToRight = async (keys: Locator[]) => {
        const boxes = [];
        for (const k of keys) boxes.push(await box(k));
        for (let i = 1; i < boxes.length; i++) {
          expect(boxes[i].y).toBeCloseTo(boxes[0].y, 0);
          expect(boxes[i].x).toBeGreaterThan(boxes[i - 1].x);
        }
      };
      try {
        await p.goto(`/login?lang=${lang}`);
        await expect(p.locator('html')).toHaveAttribute('dir', 'rtl');

        // Sign-in pad (also the self-order kiosk's way back in).
        const pad = p.locator('.pin-pad');
        await expect(pad).toBeVisible();
        const digit = (d: string) => pad.getByRole('button', { name: d, exact: true });
        for (const row of [['1', '2', '3'], ['4', '5', '6'], ['7', '8', '9']]) {
          await expectLeftToRight(row.map(digit));
        }
        // Bottom row as on a phone: clear, 0, confirm.
        await expectLeftToRight([pad.locator('.pin-clear'), digit('0'), pad.locator('button[type=submit]')]);
        await expect(p.locator('.login-card h1')).toHaveCSS('direction', 'rtl');

        // On-screen keyboard's number layout (manager PIN, quantities, money).
        await p.locator('details.login-exit-os summary').tap();
        await p.locator('#login-exit-os-form [name="manager_pin"]').tap();
        const osk = p.locator('#osk');
        await expect(osk).toBeVisible();
        const key = (k: string) => osk.locator(`button[data-k="${k}"]`);
        await expectLeftToRight(['1', '2', '3'].map(key));
        await expectLeftToRight([key('.'), key('0'), key('⌫')]);
        assertOwnClean();
      } finally {
        await ctx.close();
      }
    });
  }

  // ut-docs#1254 (review should-fix 4): the Android native shell's kiosk
  // lock-task only ever releases via window.AndroidKiosk.exitLockdown() —
  // added to the WebView by MainActivity.kt's addJavascriptInterface,
  // invisible to a Go handler test, which can prove exit-to-os's status
  // code but never that this page's own JS actually calls the native
  // bridge for it. This is genuinely the ONLY place that bridge call is
  // reachable at all: unlike settings.html (android-kiosk-bridge-1254
  // .spec.ts covers that one against the plain auth-off till),
  // login.html's exit-to-os is the self-order kiosk's session-less escape
  // hatch — the whole reason it exists is to work on a till with no admin
  // logged in, which needs THIS file's already-completed-wizard state (a
  // real admin PIN) to reach at all; a fresh/default till redirects /login
  // straight to /setup instead of showing it. Route-mocked (not the real
  // 503 no_shell response the test just above this one gets from this e2e
  // server) so both the success and failure paths are exercised
  // deterministically, same technique exit-to-os-lockout-1104.spec.ts
  // already uses for settings.html's identical branching.
  test('the login-screen exit-to-os form calls window.AndroidKiosk.exitLockdown only on a real (2xx) exit', async ({ browser }) => {
    const ctx = await browser.newContext();
    const p = await ctx.newPage();
    await p.emulateMedia({ reducedMotion: 'reduce' }); // ut-docs#2223, see beforeAll
    await p.addInitScript(`
      window.__androidKioskCalls = [];
      window.AndroidKiosk = { exitLockdown: function () { window.__androidKioskCalls.push('exitLockdown'); } };
    `);
    const callCount = () => p.evaluate(() => (window as any).__androidKioskCalls?.length ?? 0);
    try {
      // 503 (no window control) — the honest, undoctored response this
      // e2e server actually gives (no desktop shell attached) — must NOT
      // fire the bridge. Uses the SAME real (non-mocked) request the test
      // above this one already exercises, so this also double-checks that
      // test's own premise rather than assuming it.
      const assertClean503 = watchConsole(p, /^Failed to load resource: .*503/);
      await p.goto('/login');
      await p.locator('details.login-exit-os summary').click();
      const form503 = p.locator('#login-exit-os-form');
      await form503.locator('[name="manager_pin"]').fill(ADMIN_PIN);
      await form503.locator('button[type=submit]').click();
      await expect(p.locator('#login-exit-os-msg')).toContainText("can't be reached");
      expect(await callCount()).toBe(0);
      assertClean503();

      // Now mock a genuine 2xx and confirm the bridge DOES fire.
      await p.route('**/api/settings/exit-to-os', async (route) => {
        await route.fulfill({ status: 204 });
      });
      await form503.locator('[name="manager_pin"]').fill(ADMIN_PIN);
      await form503.locator('button[type=submit]').click();
      // A POSITIVE wait, not `.not.toContainText("can't be reached")` — the
      // page's own JS clears #login-exit-os-msg synchronously on click,
      // before the async fetch/.then() (which is what calls
      // window.AndroidKiosk.exitLockdown()) resolves, so a negative
      // assertion is trivially satisfied by that transient cleared state
      // and doesn't actually wait for the response. Caught by CI (not the
      // local run that wrote this test), which reliably runs slower
      // relative to Playwright's own polling interval — a real race, not
      // flakiness in the feature itself.
      await expect(p.locator('#login-exit-os-msg')).toHaveText('Exited to OS.');
      expect(await callCount()).toBe(1);
      await p.unroute('**/api/settings/exit-to-os');
    } finally {
      await ctx.close();
    }
  });
});
