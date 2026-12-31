import { test, expect } from './fixtures';

// The "Each night between ..." sentence is there only on an Android till, so the
// answer is the one the server gives there (its own Go test checks it).
test('saving another nightly time puts the new sentence on the page at once', async ({ page }) => {
  await page.route('**/api/settings/update-schedule', (r) => r.fulfill({
    contentType: 'text/html',
    body: '<div id="update-window-slot" hx-swap-oob="true"><p id="update-android-window" data-testid="update-android-window">04:07 04:37</p></div>',
  }));
  await page.goto('/settings');
  await expect(page.locator('#update-window-slot')).toHaveCount(1);
  await page.evaluate(() => (document.querySelector('form[hx-post="/api/settings/update-schedule"]') as HTMLFormElement).requestSubmit());
  await expect(page.getByTestId('update-android-window')).toHaveText('04:07 04:37');
  await expect(page.locator('#update-window-slot')).toHaveCount(1);
  await expect(page.locator('form[hx-post="/api/settings/update-schedule"] input[name=time]')).toHaveCount(1); // the form stays
});
