/**
 * Edit shortcuts on the Knowledge pages (dashboard `views/knowledge/EditByCode.tsx`,
 * `DraftEditAction.tsx`, `editShortcut.ts`). Read-only: every dialog is closed without saving.
 *
 * Logs in as the service account and impersonates E2E_TARGET_USERNAME (a knowledge writer). The
 * product is QA_PRODUCT_NAME (default "SUT"). Picks a local test case draft (L-…), or any test
 * case when there is none, then checks:
 * - "Edit by code": typing the code and Enter lands on its page with the edit dialog open, and
 *   the `?edit=1` flag is dropped from the URL;
 * - the `e` key on the page opens the dialog again;
 * - a draft row in the Test cases table has an Edit button that opens the draft dialog in place;
 * - an unknown code shows an inline error and stays on the knowledge page.
 */

import { test, expect, Page } from '@playwright/test';
import { config } from '../../config';

const { impersonator, impersonatorPassword, impersonationTarget } = config;
const productName = process.env.QA_PRODUCT_NAME || 'SUT';

interface Case {
  code: string;
  origin: string;
  removed_at: string | null;
}

async function login(page: Page): Promise<number> {
  await page.goto(`${config.dashboardUrl}/login`);
  await page.fill('#login-username', impersonator);
  await page.fill('#login-password', impersonatorPassword);
  await page.click('button[type=submit]');
  await page.waitForURL((u) => !u.pathname.startsWith('/login'));
  await page.getByRole('button', { name: 'Log in as another user' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByPlaceholder('Filter by username or name').fill(impersonationTarget);
  await dialog.getByRole('button', { name: new RegExp(`^${impersonationTarget}\\b`, 'i') }).first().click();
  await expect(page.getByRole('status').filter({ hasText: 'Viewing as' })).toBeVisible({ timeout: 15000 });
  const res = await page.request.get(`${config.dashboardUrl}/api/products`);
  expect(res.status()).toBe(200);
  const body = await res.json();
  const list: { id: number; name: string }[] = Array.isArray(body) ? body : body.products ?? [];
  const p = list.find((x) => x.name === productName);
  expect(p, `product ${productName}`).toBeTruthy();
  return p!.id;
}

async function cleanup(page: Page) {
  const h = { 'Content-Type': 'application/json' };
  await page.request.post(`${config.dashboardUrl}/api/auth/impersonate/stop`, { headers: h, data: {} });
  await page.request.post(`${config.dashboardUrl}/api/auth/logout`, { headers: h, data: {} });
}

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

async function pickCase(page: Page, pid: number): Promise<Case | null> {
  for (const origin of ['local', '']) {
    const r = await page.request.get(`${config.dashboardUrl}/api/products/${pid}/knowledge/test-cases?page_size=5${origin ? `&origin=${origin}` : ''}`);
    if (r.status() !== 200) return null;
    const items: Case[] = ((await r.json()).items ?? []).filter((c: Case) => !c.removed_at);
    if (items.length) return items[0];
  }
  return null;
}

test.describe('Knowledge edit shortcuts', () => {
  test.skip(!impersonator || !impersonatorPassword || !impersonationTarget, 'E2E_IMPERSONATOR_* / E2E_TARGET_USERNAME not set');

  test('Edit by code opens the edit dialog; E reopens it; draft rows edit in place', async ({ page }) => {
    try {
      const pid = await login(page);
      const c = await pickCase(page, pid);
      test.skip(!c, 'the product has no test cases');
      const code = c!.code;
      const local = c!.origin === 'local';

      await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge?tab=test-cases`);
      const box = page.getByRole('textbox', { name: 'Test case or story code' });
      test.skip(!(await box.isVisible({ timeout: 20000 }).catch(() => false)), 'the impersonated user cannot write the knowledge base');

      // Unknown code: inline error, no navigation.
      await box.fill('NO-SUCH-CODE-E2E');
      await box.press('Enter');
      await expect(page.getByRole('alert').filter({ hasText: 'No test case or story has the code' })).toBeVisible({ timeout: 15000 });
      await expect(page).toHaveURL(/\/knowledge\?/);

      // Known code: its page, with the dialog open and ?edit=1 gone.
      await box.press('Escape'); // clears and leaves the box
      await page.keyboard.press('e');
      await expect(box).toBeFocused();
      await box.fill(code);
      await box.press('Enter');
      await page.waitForURL(new RegExp(`/knowledge/test-cases/${escapeRe(encodeURIComponent(code))}$`), { timeout: 20000 });
      const dialog = page.getByRole('dialog');
      await expect(dialog).toBeVisible({ timeout: 20000 });
      await expect(dialog).toContainText(code);
      expect(new URL(page.url()).searchParams.has('edit')).toBe(false);
      await page.keyboard.press('Escape');
      await expect(dialog).toBeHidden();

      // The E key on the page opens it again.
      await page.keyboard.press('e');
      await expect(page.getByRole('dialog')).toBeVisible({ timeout: 20000 });
      await page.keyboard.press('Escape');
      await expect(page.getByRole('dialog')).toBeHidden();

      // A draft row has its own Edit button in the table.
      if (local) {
        await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge?tab=test-cases`);
        await page.getByRole('combobox', { name: 'Origin' }).selectOption('local');
        const btn = page.getByRole('button', { name: `Edit draft ${code}`, exact: true });
        await expect(btn).toBeVisible({ timeout: 20000 });
        await btn.click();
        const d = page.getByRole('dialog');
        await expect(d).toContainText(`Edit local test case: ${code}`, { timeout: 20000 });
        await page.keyboard.press('Escape');
        await expect(d).toBeHidden();
      }
    } finally {
      await cleanup(page);
    }
  });
});
