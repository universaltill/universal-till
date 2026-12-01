import { defineConfig } from '@playwright/test';
import base, { EXCLUSIVE_SPECS, type WorkerOptions } from './playwright.config';

// WebKit phone lane (ut-docs#3734). The iOS app (WKWebView) and the Pi shell
// (WebKitGTK) render in WebKit, which Chromium-only specs never exercise.
// This config runs the specs whose PURPOSE is phone width under Playwright
// WebKit, against per-worker tills exactly like the `default` project.
//
// A separate config, not a project in playwright.config.ts: `webServer` is
// top level, so a project there would still boot all the static tills, and a
// plain `npx playwright test` would need WebKit installed. Run it with
//   npx playwright install webkit && npx playwright test -c playwright.webkit.config.ts
// CI: the `webkit-phone` job in .github/workflows/e2e.yml.

// "phone" in the file NAME (not the path) is the rule for joining the lane.
export const WEBKIT_PHONE_SPECS = /[^/\\]*phone[^/\\]*\.spec\.ts$/;
// The ADR-0122 zoom contract also runs on WebKit (ut-docs#7451): iOS WKWebView
// and WebKitGTK are where the Web Animations zoom must hold. "-zoom-<n>" in the
// file NAME joins the lane (page-zoom-2942, tree-pane-zoom-2943, popup-zoom-2944,
// self-order-popup-zoom-2972, settings-zoom-7449, overlay-zoom-7449).
export const WEBKIT_ZOOM_SPECS = /[^/\\]*-zoom-\d+\.spec\.ts$/;

export default defineConfig<{}, WorkerOptions>({
  ...base, // timeout, expect, retries, workers, globalSetup, testDir
  webServer: [], // per-worker tills only; no static servers
  outputDir: 'test-results-webkit',
  reporter: process.env.CI
    ? [['list'], ['html', { open: 'never', outputFolder: 'playwright-report-webkit' }]]
    : 'list',
  projects: [
    {
      name: 'webkit-phone',
      testMatch: [WEBKIT_PHONE_SPECS, WEBKIT_ZOOM_SPECS],
      // Drops the auth-project phone-drawer-* specs (they need the static auth till).
      testIgnore: EXCLUSIVE_SPECS,
      use: {
        browserName: 'webkit',
        e2eWorkerServer: true,
        trace: 'retain-on-failure',
        screenshot: 'only-on-failure',
        // No launchOptions: the preinstalled Chromium executablePath must
        // never reach WebKit.
      },
    },
  ],
});
