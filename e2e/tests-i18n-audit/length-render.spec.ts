import { test, expect, Page } from '@playwright/test';
import * as fs from 'fs';
import * as path from 'path';

// Length check at 1024x600 (ut-docs#4475). en.meta.json gives some keys a
// max_length. Two checks per locale, both at the smallest till screen:
//   1. static: no string of the locale's bundle is over its max_length
//      (lib/max-length.js, unit-tested by lib/max-length_test.js);
//   2. render: with translate mode on (every string tagged with its key as
//      data-i18n-key), no tagged string whose key has a max_length overflows
//      its box or leaves the viewport on any help-topic page (routes[0] of
//      tests-docs/lib.js's routedTopics(), same source as the German audit).
// Locales: UT_LENGTH_AUDIT_LOCALES (comma list, default `de`); their JSON
// comes from the overlay dir (UT_TEST_I18N_OVERLAY_DIR), written by
// scripts/ci/audit-locale-length.sh.
//
// FIXTURE (always runs): the test-only locale `qps` (ISO 639 private-use
// range, never shipped; fixtures/qps.json) carries over-limit values for
// common.cancel (max 24, 34 chars: static finding) and common.save (max 24,
// 324 chars, no spaces: a visible Save button on /my-display). They assert the
// detectors FIND the problem, so a broken detector turns the suite red.
//
// Scope: only keys with max_length; only the auth-off till (8091) and
// routes[0] of each topic; LTR (RTL is #4375); translate mode is off on a
// self-order kiosk by design, so those pages are not covered.
// Known gap (review D2, follow-up on epic #4354): the render check measures
// the tagged element itself and skips one with clientWidth <= 1, which
// includes every display:inline element (clientWidth 0). A key tagged on a
// <span> inside a <button> is therefore NOT measured; only block,
// inline-block and flex holders are. The fixture's Save button is such a
// holder. Do not read "0 render findings" as covering inline spans.
const { routedTopics } = require('../tests-docs/lib');
const { overLimit } = require('./lib/max-length');

test.use({ viewport: { width: 1024, height: 600 } });

const TAG_RE = /^[a-z]{2,3}(-[a-z0-9]{2,8})?$/;
const LOCALES = (process.env.UT_LENGTH_AUDIT_LOCALES || 'de')
  .split(',')
  .map((s) => s.trim())
  .filter(Boolean);
for (const tag of LOCALES) {
  if (!TAG_RE.test(tag)) throw new Error(`UT_LENGTH_AUDIT_LOCALES: bad locale tag '${tag}'`);
}

const REPO = path.join(__dirname, '..', '..');
const META = JSON.parse(fs.readFileSync(path.join(REPO, 'web', 'i18n-meta', 'en.meta.json'), 'utf8')) as Record<
  string,
  { max_length?: number }
>;
const LIMITED_KEYS = Object.keys(META).filter((k) => (META[k].max_length || 0) > 0);

const FIXTURE_LOCALE = 'qps';
const FIXTURE_ROUTE = '/my-display';
const FIXTURE_RENDER_KEY = 'common.save';
const FIXTURE_STATIC_KEY = 'common.cancel';

type Finding = { locale: string; page: string; key: string };

function readLocaleFile(file: string): Record<string, string> {
  return JSON.parse(fs.readFileSync(file, 'utf8')) as Record<string, string>;
}

function overlayFile(tag: string): string {
  const dir = process.env.UT_TEST_I18N_OVERLAY_DIR;
  if (!dir) throw new Error('UT_TEST_I18N_OVERLAY_DIR is not set (run scripts/ci/audit-locale-length.sh)');
  return path.join(dir, `${tag}.json`);
}

// Loads route in `locale` with translate mode on and returns the limited keys
// whose tagged element overflows its box or the 1024px viewport.
async function renderFindings(page: Page, locale: string, route: string): Promise<Finding[]> {
  await page.route('**/api/orders/stream', (r) => r.fulfill({ status: 204 }));
  await page.route('**/api/pairings/stream', (r) => r.fulfill({ status: 204 }));
  const sep = route.includes('?') ? '&' : '?';
  await page.goto(`${route}${sep}lang=${locale}`, { waitUntil: 'networkidle' });
  await page
    .waitForFunction(() => !document.querySelector('.htmx-request, .htmx-swapping, .htmx-settling'), null, {
      timeout: 10_000,
    })
    .catch(() => {});
  const keys = await page.evaluate((limited: string[]) => {
    const want = new Set(limited);
    const hit = new Set<string>();
    for (const el of Array.from(document.querySelectorAll<HTMLElement>('[data-i18n-key]'))) {
      const own = (el.getAttribute('data-i18n-key') || '').split(/\s+/).filter((k) => want.has(k));
      if (own.length === 0 || el === document.body || el === document.documentElement) continue; // <body> carries attribute-string keys, not a visible string
      // Hidden, inline (0) or deliberately collapsed to 1px (the nav rail's
      // icon-only labels): nothing to measure.
      if (el.clientWidth <= 1) continue;
      const rect = el.getBoundingClientRect();
      const over =
        el.scrollWidth > el.clientWidth + 1 || rect.right > window.innerWidth + 1 || rect.left < -1;
      if (over) for (const k of own) hit.add(k);
    }
    return Array.from(hit).sort();
  }, LIMITED_KEYS);
  return keys.map((key) => ({ locale, page: route, key }));
}

// The cookie goes to the project's baseURL (playwright.locale-audit.config.ts),
// so the till port is named in one place only.
async function enableTranslateMode(page: Page, baseURL: string | undefined) {
  if (!baseURL) throw new Error('no baseURL: run with playwright.locale-audit.config.ts');
  await page.context().addCookies([{ name: 'ut_translate_mode', value: '1', url: baseURL }]);
}

function reportToSummary(lines: string[]) {
  const f = process.env.GITHUB_STEP_SUMMARY;
  if (f && lines.length) fs.appendFileSync(f, lines.join('\n') + '\n');
}

const fmt = (f: Finding) => `${f.locale} ${f.page} ${f.key}`;

test.beforeEach(async ({ page }) => {
  expect(page.viewportSize()).toEqual({ width: 1024, height: 600 });
});

test.describe('detector fixture (qps): the checks must find a known problem', () => {
  test('static check names the over-limit keys', () => {
    const strings = readLocaleFile(path.join(__dirname, 'fixtures', `${FIXTURE_LOCALE}.json`));
    const keys = overLimit(FIXTURE_LOCALE, strings, META).map((f) => f.key);
    expect(keys).toContain(FIXTURE_STATIC_KEY);
    expect(keys).toContain(FIXTURE_RENDER_KEY);
  });

  test('render check flags the overflowing button', async ({ page, baseURL }) => {
    await enableTranslateMode(page, baseURL);
    const found = await renderFindings(page, FIXTURE_LOCALE, FIXTURE_ROUTE);
    expect(found.map((f) => f.key)).toContain(FIXTURE_RENDER_KEY);
  });

  test('render check stays quiet for a string within its limit', async ({ page, baseURL }) => {
    await enableTranslateMode(page, baseURL);
    const found = await renderFindings(page, 'en', FIXTURE_ROUTE);
    expect(found).toEqual([]);
  });
});

for (const tag of LOCALES) {
  test.describe(`length check ${tag} at 1024x600`, () => {
    test('static: no string over its max_length', () => {
      const findings = overLimit(tag, readLocaleFile(overlayFile(tag)), META);
      reportToSummary(findings.map((f) => `- ${f.locale} ${f.key}: ${f.length} > ${f.limit}`));
      expect(findings.map((f) => `${f.locale} ${f.key} ${f.length}>${f.limit}`)).toEqual([]);
    });

    test('render: no limited string overflows on any help-topic page', async ({ page, baseURL }) => {
      test.setTimeout(10 * 60_000);
      await enableTranslateMode(page, baseURL);
      const routes = Array.from(new Set<string>(routedTopics().map((t: { route: string }) => t.route)));
      const findings: Finding[] = [];
      for (const route of routes) findings.push(...(await renderFindings(page, tag, route)));
      reportToSummary(findings.map((f) => `- overflow: ${fmt(f)}`));
      expect(findings.map(fmt)).toEqual([]);
    });

    // ut-docs#7605 (ADR-0160 section 8): the longest locale must fit the
    // 1024x600 kiosk. In de the wider edit/source columns plus a long,
    // unbreakable key pushed the htmx-loaded table 73px past 1024. Measures
    // the first page of rows only (later pages load on scroll).
    test('render: /translations has no horizontal scroll', async ({ page }) => {
      await page.route('**/api/orders/stream', (r) => r.fulfill({ status: 204 }));
      await page.route('**/api/pairings/stream', (r) => r.fulfill({ status: 204 }));
      await page.goto(`/translations?lang=${tag}`, { waitUntil: 'networkidle' });
      await page.waitForSelector('.translations-grid tbody tr[id^="translations-row-"]');
      const w = await page.evaluate(() => ({
        doc: document.documentElement.scrollWidth,
        body: document.body.scrollWidth,
        inner: window.innerWidth,
      }));
      expect(w.doc, `documentElement.scrollWidth (${JSON.stringify(w)})`).toBeLessThanOrEqual(1024);
      expect(w.body, `body.scrollWidth (${JSON.stringify(w)})`).toBeLessThanOrEqual(1024);
    });
  });
}
