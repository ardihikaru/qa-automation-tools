/**
 * Menus must never open under the sidebar, and rarely needed pages stay folded under "More".
 * Every /api call is mocked: this spec needs only the dashboard, no login and no backend.
 */
import { expect, Page, test } from '@playwright/test';
import { config } from '../../config';

const testCase = {
  type: 'test_case', id: 1, code: 'TC-DEMO-001', origin: 'sync', removed_at: null, epic_code: 'EPIC-DEMO', story_code: null,
  scenario: 'Given a user, when they sign in, then the home page opens', polarity: '+', level: 'E2E', priority: 'P1', status: 'Automated',
  automated: true, spec_paths: ['tests/web/demo/login.spec.ts'], reason_category: '', reason_detail: '', verification: null,
  features: [], epic: [], story: [], linked_from_stories: [], annotation: null,
};
const summary = {
  format: 'test-catalog-v1', formats: ['test-catalog-v1'], configured: true,
  enums: { status: ['Automated'], level: ['E2E'], priority: ['P1', 'P2'], polarity: ['+', '-'], reason_category: [], release: [] },
  repo: { id: 1, name: 'demo', url: 'https://example.com/demo', branch: 'main' }, latest_sync: null, last_success: null,
  counts: { features: 0, stories: 0, test_cases: 1 }, coverage: { test_cases: 1, automated: 1, pct: 100 }, local: { stories: 0, test_cases: 0 },
};

async function mockApi(page: Page, ai = true) {
  await page.route(/\/api\//, (route) => {
    const path = new URL(route.request().url()).pathname;
    const json = (body: unknown) => route.fulfill({ json: body });
    if (path === '/api/auth/me') return json({ user: { id: 'u1', username: 'qa', name: 'QA', role: 'QA', language: 'en' }, mustChangePassword: false });
    if (path === '/api/settings/ai') return json({ enabled: ai });
    if (path === '/api/products') return json({ products: [], pool_enabled: true });
    if (path === '/api/products/1') return json({ id: 1, name: 'Demo' });
    if (path.endsWith('/knowledge/summary')) return json(summary);
    if (path.endsWith('/knowledge/tree')) return json({ parts: [] });
    if (/\/test-cases\/TC-DEMO-001$/.test(path)) return json(testCase);
    if (/\/jobs$/.test(path)) return json({ items: [], jobs: [] });
    return json({ items: [], total: 0, page: 1, page_size: 10 });
  });
}

/** The menu is inside the viewport and is what a click at each of its corners would hit. */
async function expectUncovered(page: Page) {
  const menu = page.getByRole('menu');
  await expect(menu).toBeVisible();
  await menu.evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
  const r = await menu.evaluate((el) => {
    const b = el.getBoundingClientRect();
    const pts = [[b.left + 8, b.top + 8], [b.right - 8, b.top + 8], [b.left + 8, b.bottom - 8], [b.right - 8, b.bottom - 8]];
    return {
      inside: b.left >= 0 && b.top >= 0 && b.right <= innerWidth && b.bottom <= innerHeight,
      hit: pts.map(([x, y]) => el.contains(document.elementFromPoint(x, y))),
    };
  });
  expect(r).toEqual({ inside: true, hit: [true, true, true, true] });
}

for (const size of [{ width: 1280, height: 800 }, { width: 1024, height: 700 }, { width: 390, height: 800 }]) {
  test(`run options menu is not covered at ${size.width}px`, async ({ page }) => {
    await page.setViewportSize(size);
    await mockApi(page);
    await page.goto(`${config.dashboardUrl}/products/1/knowledge/test-cases/TC-DEMO-001`);
    await page.getByRole('button', { name: 'Run options' }).click();
    if (process.env.QA_SCREENSHOT_DIR) await page.screenshot({ path: `${process.env.QA_SCREENSHOT_DIR}/run-menu-${size.width}.png` });
    await expectUncovered(page);
    await page.keyboard.press('ArrowDown');
    await expect(page.getByRole('menuitem', { name: /Run with evidence/ })).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(page.getByRole('menu')).toHaveCount(0);
    await expect(page.getByRole('button', { name: 'Run options' })).toBeFocused();
  });
}

test('one "New story" button: AI first, by hand in its menu', async ({ page }) => {
  await mockApi(page);
  await page.goto(`${config.dashboardUrl}/products/1/knowledge`);
  await page.getByRole('button', { name: 'New story options' }).click();
  await expectUncovered(page);
  if (process.env.QA_SCREENSHOT_DIR) await page.screenshot({ path: `${process.env.QA_SCREENSHOT_DIR}/new-story.png` });
  await page.getByRole('menuitem', { name: /By hand/ }).click();
  await expect(page.getByRole('dialog', { name: 'New local story' })).toBeVisible();
});

test('"New story" falls back to the manual form when AI is off', async ({ page }) => {
  await mockApi(page, false);
  await page.goto(`${config.dashboardUrl}/products/1/knowledge`);
  await page.getByRole('button', { name: 'New story', exact: true }).click();
  await expect(page.getByRole('dialog', { name: 'New local story' })).toBeVisible();
});

test('rarely needed pages are folded under More and still reachable', async ({ page }) => {
  await mockApi(page);
  await page.goto(`${config.dashboardUrl}/products`);
  const nav = page.locator('aside nav');
  await expect(nav.getByRole('link')).toHaveText(['Products', 'Run history', 'Navigation map', 'Configuration']);
  await nav.getByRole('button', { name: 'More' }).click();
  await nav.getByRole('link', { name: 'Archive' }).click();
  await expect(page).toHaveURL(/\/archive/);
  // A bookmark to a folded page opens the group.
  await page.goto(`${config.dashboardUrl}/skills`);
  await expect(nav.getByRole('link', { name: 'Skills' })).toBeVisible();
});
