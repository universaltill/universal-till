import { test, expect } from './fixtures';

// The user manual (/help): the layer Go tests can't see — the htmx swap when
// you pick a topic, the debounced search, the RTL mirror, and the contextual
// "?" actually resolving from a real page.

// ut-docs#389: `.manual-nav`/`.manual-panel` both being present and
// individually toBeVisible() (checked throughout this file already) does
// NOT prove the two-pane layout actually rendered — an unstyled, stacked
// div is still "visible" to Playwright. Pin a desktop-wide viewport
// explicitly rather than inherit Playwright's default: app.css:934
// intentionally collapses `.manual` to one column below 52rem/832px (a
// narrow kiosk in portrait, a phone) — that collapse is correct behaviour,
// not this regression, and this test must not depend on which width
// happens to be the runner's unstated default. Assert two things a
// CSS-load failure would break that a narrower-viewport collapse would
// NOT: the grid itself applied (`.manual`'s computed `display`, true at
// every width), and the two panes actually sit side by side at this
// pinned width rather than stacked (LTR only — RTL's mirrored order is
// covered separately below by "reads right-to-left in Persian").
test('manual renders as a real two-pane grid, not stacked divs', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/help');
  await expect(page.locator('.manual-panel')).toBeVisible();
  await expect(page.locator('#manual'), 'ut-docs#389: .manual grid failed to apply').toHaveCSS(
    'display',
    'grid',
  );
  await expect
    .poll(async () => {
      const nav = await page.locator('.manual-nav').boundingBox();
      const panel = await page.locator('.manual-panel').boundingBox();
      return nav && panel ? nav.x + nav.width : null;
    }, 'ut-docs#389: .manual-nav must sit beside .manual-panel, not stacked above it')
    .toBeLessThanOrEqual((await page.locator('.manual-panel').boundingBox())!.x);
});

test('manual lists topics and opens one without a full page load', async ({ page }) => {
  await page.goto('/help');
  await expect(page.locator('.manual-nav')).toBeVisible();
  await expect(page.locator('.manual-link').first()).toBeVisible();

  // htmx swaps only the panel, and pushes the URL so the topic is linkable.
  await page.getByRole('link', { name: 'Catalog, variants & barcodes' }).click();
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'catalog');
  await expect(page).toHaveURL(/\/help\/catalog$/);
  await expect(page.locator('.manual-nav')).toBeVisible(); // shell survived the swap
});

// ut-docs#351: every htmx topic swap replaces only #manual-panel, so the
// tree keeps showing whatever was correct at the last FULL page load —
// which means even the very first click after loading the bare /help index
// (nothing highlighted, correctly) already fails to move the highlight onto
// the clicked topic. Driving a SECOND, different topic click on top of that
// additionally rules out a narrow fix that only handles one hardcoded
// topic, and covers browser back/forward staying in sync.
test('topic clicks move the active highlight, including a second click to a different topic (ut-docs#351)', async ({
  page,
}) => {
  await page.goto('/help');
  await page.getByRole('link', { name: 'Catalog, variants & barcodes' }).click();
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'catalog');
  await expect(page.locator('a[href="/help/catalog"]')).toHaveClass(/is-current/);
  await expect(page.locator('a[href="/help/catalog"]')).toHaveAttribute('aria-current', 'page');

  await page.getByRole('link', { name: 'Backups' }).click();
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'backups');
  await expect(page.locator('a[href="/help/backups"]')).toHaveClass(/is-current/);
  await expect(page.locator('a[href="/help/backups"]')).toHaveAttribute('aria-current', 'page');
  // The stale highlight from the first click must be gone, not just a second
  // one added alongside it.
  await expect(page.locator('a[href="/help/catalog"]')).not.toHaveClass(/is-current/);
  await expect(page.locator('a[href="/help/catalog"]')).not.toHaveAttribute('aria-current', 'page');
  await expect(page.locator('.manual-link.is-current')).toHaveCount(1);

  // Browser back/forward keeps the highlight in sync with the content
  // (hx-push-url is on, so this is a real navigation, not just history state).
  await page.goBack();
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'catalog');
  await expect(page.locator('a[href="/help/catalog"]')).toHaveAttribute('aria-current', 'page');
  await expect(page.locator('a[href="/help/backups"]')).not.toHaveAttribute('aria-current', 'page');
});

test('search narrows to matching topics', async ({ page }) => {
  await page.goto('/help');
  await page.fill('#manual-q', 'barcode');
  await expect(page.locator('.manual-result-list li')).not.toHaveCount(0);
  await expect(page.locator('.manual-result-list')).toContainText('Catalog');

  await page.fill('#manual-q', 'zzzznotathing');
  await expect(page.locator('.manual-noresults')).toBeVisible();
});

test('a topic URL loads standalone', async ({ page }) => {
  await page.goto('/help/quickstart');
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'quickstart');
  await expect(page.locator('.manual-nav')).toBeVisible();
});

// The manual must not claim English is an untranslated fallback — the till's
// default locale is a regional tag (en-US) while the topic directories are
// bare language codes, and matching those naively stamped "not translated
// yet" across the whole English manual.
test('English topics are not flagged as untranslated', async ({ page }) => {
  await page.goto('/help/sell');
  await expect(page.locator('.manual-untranslated')).toHaveCount(0);
});

test('reads right-to-left in Persian', async ({ page }) => {
  await page.goto('/help/sell?lang=fa');
  await expect(page.locator('html')).toHaveAttribute('dir', 'rtl');
  // Persian content, not the English fallback.
  await expect(page.locator('#manual-topic')).toContainText('فروش');
  await expect(page.locator('.manual-untranslated')).toHaveCount(0);
  // The nav column mirrors to the right-hand side under RTL.
  const nav = await page.locator('.manual-nav').boundingBox();
  const panel = await page.locator('.manual-panel').boundingBox();
  expect(nav!.x).toBeGreaterThan(panel!.x);
});

// Every page carries a "?" that lands on the topic documenting THAT page.
// /backoffice and /menu are the ut-docs#326 coverage additions: pages the
// route-coverage guard found undocumented.
for (const [route, topic] of [
  ['/', 'sell'],
  ['/catalog', 'catalog'],
  ['/inventory', 'inventory'],
  ['/reports', 'reports'],
  ['/backoffice', 'alerts'],
  ['/menu', 'menu'],
] as const) {
  test(`the ? on ${route} opens the ${topic} topic`, async ({ page }) => {
    await page.goto(route);
    // .first(): a page may carry extra section-level helpLink hints besides
    // the nav's automatic one; the nav "?" always renders first.
    const hint = page.getByTestId('help-hint').first();
    await expect(hint).toHaveAttribute('href', `/help/${topic}`);
    await hint.click();
    await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', topic);
  });
}

// A parameterized route: reports.md declares /journal/{receipt}, and the "?"
// on a REAL receipt detail page (whose concrete path never equals that
// pattern string) must resolve through the segment-wise matcher — the
// end-to-end proof the Go unit tests can't give. The receipt comes from
// completing a real cash sale, the same flow sale.spec.ts drives; the e2e
// till has no pre-seeded sales.
test('the ? on a receipt detail page opens the reports topic', async ({ page }) => {
  await page.goto('/');
  await page.getByRole('textbox').first().fill('5000000000012');
  await page.locator('.scan-row button[type=submit]').click();
  await expect(page.locator('#basket')).toContainText('Coca-Cola');
  // ut-docs#1252: Cash/Card now live inside the #payment-overlay dialog.
  await page.getByTestId('payment-open').click();
  await page.locator('.pay-btn', { hasText: 'Cash' }).first().click();
  await expect(page.locator('#basket.receipt-view')).toBeVisible();

  await page.goto('/journal');
  const receiptLink = page.locator('a[href^="/journal/"]').first();
  await expect(receiptLink).toBeVisible();
  await receiptLink.click();
  await expect(page).toHaveURL(/\/journal\/.+/);

  const hint = page.getByTestId('help-hint').first();
  await expect(hint).toHaveAttribute('href', '/help/reports');
  await hint.click();
  await expect(page.locator('#manual-topic')).toHaveAttribute('data-topic', 'reports');
});

// The settings page's route is claimed by the display topic, but five topics
// document SECTIONS of it — those carry explicit helpLink "?" hints next to
// their headings (backups, claim, payments, printing, updates). Asserting
// each renders and points at its topic; no bounding-box placement check —
// settings isn't a tap-critical kiosk surface like the tender panel, so
// existence + target is the right strength here.
test('settings sections carry their own ? hints', async ({ page }) => {
  // ut-docs#1960: Settings is two-pane now and shows ONE section at a
  // time, so open each section by its deep link before asserting its own
  // "?" is visible (every card is still in the DOM; only one is shown).
  const sections: [string, string][] = [
    ['claim', 'settings-tills-shop'], // ut-docs#7173: Shop and sync section
    ['updates', 'settings-update'],
    ['payments', 'settings-payments'],
    ['backups', 'settings-backup'],
    ['printing', 'settings-printer'],
  ];
  for (const [topic, section] of sections) {
    await page.goto(`/settings#${section}`);
    // Either the "?" is the link itself, or it opens a short text that ends with it.
    const link = page.locator(`#${section} h2 a[href="/help/${topic}"]`);
    if (!(await link.isVisible())) await page.locator(`#${section} h2 [data-hint]`).click();
    await expect(link, `settings section ? for ${topic}`).toBeVisible();
  }
});
