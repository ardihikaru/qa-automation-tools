/**
 * Searchable pickers on the Knowledge page (dashboard `components/SearchSelect.tsx`). Read-only.
 *
 * Logs in as the service account and impersonates E2E_TARGET_USERNAME. The product is
 * QA_PRODUCT_NAME (default "SUT"). Opens the Stories tab, opens the Epic filter, checks that every
 * option shows the epic code and its title, types to narrow the list, picks one, and checks that
 * the stories list is requested with that epic. Skips when the product has no epics.
 */

import { test, expect, Page } from '@playwright/test';
import { config } from '../../config';

const { impersonator, impersonatorPassword, impersonationTarget } = config;
const productName = process.env.QA_PRODUCT_NAME || 'SUT';

interface Epic {
  code: string;
  title: string;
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

test.describe('Knowledge pickers', () => {
  test.skip(!impersonator || !impersonatorPassword || !impersonationTarget, 'E2E_IMPERSONATOR_* / E2E_TARGET_USERNAME not set');

  test('Stories tab epic filter: code and title, type to filter, pick applies the filter', async ({ page }) => {
    try {
      const pid = await login(page);
      const r = await page.request.get(`${config.dashboardUrl}/api/products/${pid}/knowledge/epics`);
      test.skip(r.status() !== 200, `epics endpoint answered ${r.status()} (knowledge base not configured?)`);
      const epics: Epic[] = ((await r.json()).epics ?? []).filter((e: Epic) => !e.removed_at);
      test.skip(epics.length === 0, 'the product has no epics');

      await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge?tab=stories`);
      const trigger = page.getByRole('button', { name: /^Epic:/ });
      await expect(trigger).toBeVisible({ timeout: 20000 });
      await expect(trigger).toHaveAccessibleName('Epic: All epics');

      await trigger.click();
      const list = page.getByRole('listbox', { name: 'Epic' });
      await expect(list).toBeVisible();
      const options = list.getByRole('option');
      await expect(options.first()).toBeVisible();

      // Every shown option carries its code and its title (or "Untitled epic"), never the bare code.
      const n = Math.min(await options.count(), 20);
      for (let i = 0; i < n; i++) {
        const text = (await options.nth(i).innerText()).replace(/\s+/g, ' ').trim();
        const e = epics.find((x) => text.startsWith(`${x.code} `));
        expect(e, `option "${text}" starts with an epic code`).toBeTruthy();
        const title = e!.title.trim() || 'Untitled epic';
        // Long titles clamp to two lines in the row, so compare the start of the title.
        expect(text).toContain(title.replace(/\s+/g, ' ').slice(0, 20));
      }

      // Type to narrow: pick the last epic so the list must actually filter.
      const target = epics[epics.length - 1];
      await page.getByRole('combobox').fill(target.code);
      await expect(options.first()).toContainText(target.code);
      const narrowed = await options.count();
      expect(narrowed).toBeLessThanOrEqual(epics.length);

      const filtered = page.waitForResponse(
        (res) => res.url().includes(`/api/products/${pid}/knowledge/stories`) && new URL(res.url()).searchParams.get('epic') === target.code,
        { timeout: 20000 },
      );
      await list.getByRole('option', { name: new RegExp(`^${escapeRe(target.code)}\\b`) }).first().click();
      expect((await filtered).status()).toBe(200);

      await expect(list).toBeHidden();
      await expect(trigger).toHaveAccessibleName(new RegExp(`^Epic: ${escapeRe(target.code)}\\b`));
      await expect(page.getByRole('button', { name: 'Clear epic' })).toBeVisible();
    } finally {
      await cleanup(page);
    }
  });
});
