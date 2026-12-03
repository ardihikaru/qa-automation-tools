/**
 * Configuration > Integrations & secrets (docs/designs/CONFIGURATION_AND_SECRETS.md).
 *
 * Needs a real Admin login (QA_USERNAME / QA_PASSWORD, not an impersonated session) on an instance
 * with QATOOL_CONFIG_KEY set; skips otherwise. It only touches settings that are not saved in the
 * app when it starts, and clears what it saved, so nothing is left pending. It never restarts the
 * server: the restart dialog is opened and cancelled. The restart itself stays a manual check.
 */

import { test, expect, Page, Response } from '@playwright/test';
import { config } from '../../config';

interface Key {
  key: string;
  label: string;
  secret: boolean;
  source: 'app' | 'env' | 'unset';
  value: string | null;
}
interface ConfigResponse {
  storage_enabled: boolean;
  can_edit: boolean;
  groups: { id: string; keys: Key[] }[];
}

// Obviously fake values, built from parts.
const FAKE_WEB_URL = ['https://gaos-web', 'e2e', 'example.test/app/'].join('.');
const FAKE_SECRET = ['e2e', 'fake', 'ingest', 'token', 'x'.repeat(20)].join('-');

async function login(page: Page) {
  await page.goto(`${config.dashboardUrl}/login`);
  const inputs = page.locator('input');
  await inputs.nth(0).fill(process.env.QA_USERNAME!);
  await inputs.nth(1).fill(process.env.QA_PASSWORD!);
  const res = page.waitForResponse((r) => r.url().includes('/api/auth/login'));
  await page.click('button[type=submit]');
  const body = await (await res).json();
  await page.waitForURL((u) => !u.pathname.startsWith('/login'));
  return { role: body.user?.role ?? '', impersonating: !!body.user?.impersonator };
}

async function openIntegrations(page: Page): Promise<ConfigResponse> {
  const cfg = page.waitForResponse((r) => r.url().endsWith('/api/config') && r.request().method() === 'GET');
  await page.goto(`${config.dashboardUrl}/settings?tab=integrations`);
  const res = await cfg;
  expect(res.status()).toBe(200);
  await expect(page.getByRole('tab', { name: 'Integrations & secrets' })).toHaveAttribute('aria-selected', 'true');
  return (await res.json()) as ConfigResponse;
}

const find = (c: ConfigResponse, key: string) => c.groups.flatMap((g) => g.keys).find((k) => k.key === key)!;

test.describe('Configuration: Integrations & secrets', () => {
  test.skip(!process.env.QA_USERNAME || !process.env.QA_PASSWORD, 'set QA_USERNAME and QA_PASSWORD (a real Admin)');

  test.beforeEach(async ({ page }) => {
    const who = await login(page);
    test.skip(who.role !== 'Admin' || who.impersonating, 'needs a real Admin session');
  });

  test('a non-secret is saved, listed as pending in the restart dialog, then cleared', async ({ page }) => {
    const cfg = await openIntegrations(page);
    test.skip(!cfg.storage_enabled || !cfg.can_edit, 'configuration storage is off on this instance');
    const before = find(cfg, 'GAOS_WEB_URL');
    test.skip(before.source === 'app', 'GAOS_WEB_URL is already saved in the app; not touching it');

    const row = page.locator('[data-config-key="GAOS_WEB_URL"]');
    await row.locator('#cfg-GAOS_WEB_URL').fill(FAKE_WEB_URL);
    const saved = page.waitForResponse((r) => r.url().endsWith('/api/config/GAOS_WEB_URL') && r.request().method() === 'PUT');
    await row.getByRole('button', { name: 'Save' }).click();
    expect((await saved).status()).toBe(200);
    await expect(row.getByText('Set in app')).toBeVisible();
    await expect(row.getByText('Pending restart')).toBeVisible();

    try {
      // The sticky bar offers the restart; the dialog lists the pending change and is cancelled.
      await expect(page.getByText(/saved but not applied yet/)).toBeVisible();
      await page.getByRole('button', { name: 'Restart to apply' }).click();
      const dialog = page.getByRole('dialog');
      await expect(dialog.getByText('GAOS web URL')).toBeVisible();
      await expect(dialog.getByRole('button', { name: /Restart now/ })).toBeDisabled();
      await dialog.getByRole('button', { name: 'Cancel' }).click();
      await expect(dialog).toBeHidden();
    } finally {
      await row.getByRole('button', { name: 'Use deploy value' }).click();
      const cleared = page.waitForResponse((r) => r.url().endsWith('/api/config/GAOS_WEB_URL') && r.request().method() === 'DELETE');
      await page.getByRole('dialog').getByRole('button', { name: 'Clear value' }).click();
      expect((await cleared).status()).toBe(200);
    }
    await expect(row.getByText('Pending restart')).toBeHidden();
  });

  test('a secret is masked after saving and never comes back from the server', async ({ page }) => {
    const bodies: string[] = [];
    page.on('response', async (r: Response) => {
      if (r.url().includes('/api/')) bodies.push(await r.text().catch(() => ''));
    });
    const cfg = await openIntegrations(page);
    test.skip(!cfg.storage_enabled || !cfg.can_edit, 'configuration storage is off on this instance');
    for (const k of cfg.groups.flatMap((g) => g.keys)) {
      if (k.secret) expect(k.value, `${k.key} must never carry a value`).toBeNull();
    }
    const before = find(cfg, 'RESULTS_INGEST_TOKEN');
    test.skip(before.source !== 'unset', 'RESULTS_INGEST_TOKEN is in use on this instance; not touching it');

    await page.getByRole('button', { name: 'Set Results ingest token' }).click();
    const field = page.getByRole('textbox', { name: 'New value for Results ingest token' });
    await expect(field).toHaveAttribute('type', 'password');
    await field.fill(FAKE_SECRET);
    const saved = page.waitForResponse((r) => r.url().endsWith('/api/config/RESULTS_INGEST_TOKEN') && r.request().method() === 'PUT');
    await field.press('Enter');
    expect((await saved).status()).toBe(200);
    try {
      await expect(page.getByRole('textbox', { name: 'New value for Results ingest token' })).toBeHidden();
      await page.reload();
      await expect(page.getByRole('button', { name: 'Replace Results ingest token' })).toBeVisible();
      expect(await page.content()).not.toContain(FAKE_SECRET);
      expect(bodies.some((b) => b.includes(FAKE_SECRET)), 'no response may carry the secret').toBe(false);
    } finally {
      await page.getByRole('button', { name: 'Clear Results ingest token' }).click();
      const cleared = page.waitForResponse((r) => r.url().endsWith('/api/config/RESULTS_INGEST_TOKEN') && r.request().method() === 'DELETE');
      await page.getByRole('dialog').getByRole('button', { name: 'Clear value' }).click();
      expect((await cleared).status()).toBe(200);
    }
  });

  test('the history tab lists configuration changes without values', async ({ page }) => {
    const audit = page.waitForResponse((r) => r.url().includes('/api/config/audit'));
    await page.goto(`${config.dashboardUrl}/settings?tab=history`);
    const res = await audit;
    expect(res.status()).toBe(200);
    const body = await res.text();
    expect(body).not.toContain(FAKE_SECRET);
    expect(body).not.toContain(FAKE_WEB_URL);
    await expect(page.getByRole('heading', { name: 'Configuration history' })).toBeVisible();
  });
});
