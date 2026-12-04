/**
 * Catalog editing and draft publishing on the Knowledge page (docs/designs/CATALOG_EDITING.md,
 * KNOWLEDGE_TRANSLATION.md), driven through the real dashboard and backend.
 *
 * Logs in as the service account and impersonates E2E_TARGET_USERNAME (a writer). The product is
 * QA_PRODUCT_NAME (default "SUT").
 *
 * - Read-only: the local drafts panel shows a publish preview, and a feature's history opens.
 * - E2E_CATALOG_WRITE=1 only: REAL repo writes, each one a pull request on the product's automation
 *   repo that the tool merges. The feature E2E_CATALOG_FEATURE (default A01.18) is changed and then
 *   changed back, so the catalogue file ends where it started:
 *     1. its status changes, then reverts;
 *     2. its notes are typed in Indonesian (converted to English for the repo), then restored.
 *   Never set this in CI.
 * - E2E_PUBLISH_EPIC=<epic> only: REAL "Publish drafts" of that epic. It opens a pull request with the
 *   epic's local drafts on the automation repo and leaves it open for review (story-less cases go
 *   under a new unmapped story). Not reverted: merge or close the PR. Never set this in CI.
 */

import { test, expect, Page } from '@playwright/test';
import { config } from '../../config';

const { impersonator, impersonatorPassword, impersonationTarget } = config;
const productName = process.env.QA_PRODUCT_NAME || 'SUT';
const featureCode = process.env.E2E_CATALOG_FEATURE || 'A01.18';
// The write tests touch a real automation repo: never in CI, whatever the flags say.
const inCI = !!process.env.CI;
const write = process.env.E2E_CATALOG_WRITE === '1' && !inCI;
const shots = process.env.E2E_SCREENSHOT_DIR;
const publishEpic = inCI ? '' : process.env.E2E_PUBLISH_EPIC || '';

const EDIT_TIMEOUT = 6 * 60_000;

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

const kb = (pid: number) => `${config.dashboardUrl}/api/products/${pid}/knowledge`;

async function feature(page: Page, pid: number) {
  const r = await page.request.get(`${kb(pid)}/features/${featureCode}?lang=en`);
  expect(r.status()).toBe(200);
  return r.json();
}

/** Waits for the newest edit of the feature to leave queued/running, then for the sync to show `check`. */
async function waitEdit(page: Page, pid: number, afterId: number, check: (f: any) => boolean) {
  let edit: any;
  await expect
    .poll(
      async () => {
        const r = await page.request.get(`${kb(pid)}/catalog/edits?entity_type=feature&code=${featureCode}&limit=1`);
        edit = (await r.json()).edits?.[0];
        return edit && edit.id > afterId ? edit.state : 'none';
      },
      { timeout: EDIT_TIMEOUT, intervals: [3000] },
    )
    .toMatch(/merged|failed/);
  expect(edit.state, `edit ${edit.id}: ${edit.error}`).toBe('merged');
  expect(edit.pr_url).toMatch(/\/pull\/\d+$/);
  expect(edit.merge_sha).toMatch(/^[0-9a-f]{40}$/);
  await expect.poll(async () => check(await feature(page, pid)), { timeout: EDIT_TIMEOUT, intervals: [3000] }).toBe(true);
  console.log(`edit ${edit.id} (${edit.kind}) merged: ${edit.pr_url} @ ${edit.merge_sha.slice(0, 7)}`);
  return edit;
}

async function lastEditId(page: Page, pid: number): Promise<number> {
  const r = await page.request.get(`${kb(pid)}/catalog/edits?limit=1`);
  return (await r.json()).edits?.[0]?.id ?? 0;
}

const FIELDS = ['name', 'submodule_code', 'repo_entry', 'release_status', 'status_as_of', 'prod_since', 'dev_period', 'evidence', 'notes'];
const sameFeature = (a: any, b: any) => FIELDS.every((k) => (a[k] ?? '') === (b[k] ?? ''));

/** Waits until no catalog edit of the product is queued or running. */
async function idle(page: Page, pid: number) {
  await expect
    .poll(
      async () => {
        const r = await page.request.get(`${kb(pid)}/catalog/edits?limit=5`);
        return ((await r.json()).edits ?? []).some((e: any) => e.state === 'queued' || e.state === 'running');
      },
      { timeout: EDIT_TIMEOUT, intervals: [3000] },
    )
    .toBe(false);
}

/**
 * Puts the feature back to `orig` with one feature_update (English, as stored) when a run stopped
 * half-way. The status dates follow the server's rule, so this is exact only for a status without a
 * date (the test refuses a dated one).
 */
async function restore(page: Page, pid: number, orig: any) {
  await idle(page, pid);
  if (sameFeature(await feature(page, pid), orig)) return;
  console.log(`restoring ${featureCode} to its original values`);
  const after = await lastEditId(page, pid);
  const res = await page.request.post(`${kb(pid)}/catalog/edits`, {
    headers: { 'Content-Type': 'application/json' },
    data: {
      kind: 'feature_update',
      code: featureCode,
      lang: 'en',
      feature: {
        submodule: orig.submodule?.[0]?.name ?? '',
        name: orig.name,
        repo_entry: orig.repo_entry ?? '',
        status: orig.release_status,
        status_as_of: orig.status_as_of ?? '',
        prod_since: orig.prod_since ?? '',
        dev_period: orig.dev_period ?? '',
        evidence: orig.evidence ?? '',
        notes: orig.notes ?? '',
      },
    },
  });
  expect(res.status(), `restore: ${await res.text()}`).toBe(202);
  await waitEdit(page, pid, after, (f) => sameFeature(f, orig));
}

function todayWIB(): string {
  return new Date(Date.now() + 7 * 3600_000).toISOString().slice(0, 10);
}

async function openFeature(page: Page, pid: number) {
  await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge/features/${encodeURIComponent(featureCode)}`);
  await expect(page.getByRole('button', { name: new RegExp(`^Release status of ${featureCode.replace('.', '\\.')}:`) })).toBeVisible({ timeout: 20000 });
}

async function changeStatus(page: Page, pid: number, to: string) {
  const btn = page.getByRole('button', { name: new RegExp(`^Release status of ${featureCode.replace('.', '\\.')}:`) });
  await btn.click();
  await page.getByRole('menuitemradio').filter({ hasText: to }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText(`Change ${featureCode} from`);
  await expect(dialog).toContainText('Dates are set automatically (WIB).');
  const before = await lastEditId(page, pid);
  await dialog.getByRole('button', { name: 'Change status' }).click();
  // The dialog follows the job: it shows the pull request link once the PR is open.
  await expect(dialog.getByRole('link', { name: /Pull request #\d+/ })).toBeVisible({ timeout: EDIT_TIMEOUT });
  return before;
}

test.describe('Catalog editing on the Knowledge page', () => {
  test.skip(!impersonator || !impersonatorPassword || !impersonationTarget, 'E2E_IMPERSONATOR_* / E2E_TARGET_USERNAME not set');

  test('drafts panel shows the publish preview with no blocked draft', async ({ page }) => {
    try {
      const pid = await login(page);
      await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge`);
      const panel = page.getByRole('region', { name: 'Local drafts and publishing' });
      await expect(panel).toBeVisible({ timeout: 20000 });
      await panel.getByText(/^Local drafts/).first().click();
      await expect(panel.getByText(/\d+ ready/).first()).toBeVisible({ timeout: 20000 });
      await expect(panel.getByText('the test case has no story; the catalog needs one')).toHaveCount(0);
      if (shots) await page.screenshot({ path: `${shots}/drafts-panel.png`, fullPage: true });
    } finally {
      await cleanup(page);
    }
  });

  test('feature history opens', async ({ page }) => {
    try {
      const pid = await login(page);
      await openFeature(page, pid);
      await page.getByRole('button', { name: 'History', exact: true }).click();
      const dialog = page.getByRole('dialog', { name: new RegExp(`History of feature ${featureCode.replace('.', '\\.')}`) });
      await expect(dialog).toBeVisible();
      await expect(dialog.getByText(/WIB/).first().or(dialog.getByText(/No changes/i))).toBeVisible({ timeout: 15000 });
      if (shots) await page.screenshot({ path: `${shots}/history.png` });
    } finally {
      await cleanup(page);
    }
  });

  test('status change and ID notes edit, each merged as a PR, then reverted', async ({ page }) => {
    test.skip(!write, inCI ? 'refused in CI: writes to a real automation repo' : 'set E2E_CATALOG_WRITE=1 to write to the automation repo');
    test.setTimeout(45 * 60_000);
    let pid = 0;
    let orig: any = null;
    try {
      pid = await login(page);
      await idle(page, pid);
      orig = await feature(page, pid);
      test.skip(['PROD', 'DEV-DONE'].includes(orig.release_status), `${featureCode} is ${orig.release_status}: its "Status as of" date could not be put back; pick a feature with another status`);
      const from: string = orig.release_status;
      const to = from === 'DEV-DONE' ? 'IN-PROGRESS' : 'DEV-DONE';
      console.log(`${featureCode}: ${from} (as of ${orig.status_as_of || '—'}), notes ${JSON.stringify(orig.notes)}`);

      // 1. Status: from -> to, through the status menu.
      await openFeature(page, pid);
      let after = await changeStatus(page, pid, to);
      let e = await waitEdit(page, pid, after, (f) => f.release_status === to);
      expect(e.before.status).toBe(from);
      expect(e.after.status).toBe(to);
      if (to === 'DEV-DONE') expect(e.after.status_as_of).toBe(todayWIB());
      await page.keyboard.press('Escape');
      await openFeature(page, pid);
      await expect(page.getByRole('button', { name: new RegExp(`^Release status of ${featureCode.replace('.', '\\.')}: ${to}\\.`) })).toBeVisible({ timeout: 20000 });
      if (to === 'DEV-DONE') await expect(page.getByText(todayWIB()).first()).toBeVisible();
      if (shots) await page.screenshot({ path: `${shots}/status-changed.png`, fullPage: true });

      // ...and back.
      after = await changeStatus(page, pid, from);
      await waitEdit(page, pid, after, (f) => f.release_status === from && (f.status_as_of || '') === (orig.status_as_of || ''));
      await page.keyboard.press('Escape');

      // 2. Notes typed in Indonesian: the repo gets English.
      await openFeature(page, pid);
      await page.getByRole('button', { name: 'Edit', exact: true }).click();
      let dialog = page.getByRole('dialog');
      await dialog.getByRole('group', { name: 'Language you type in' }).getByRole('button', { name: 'ID' }).click();
      const typed = 'catatan uji otomatis dari pengujian end-to-end';
      await dialog.getByLabel('Notes (optional)').fill(typed);
      after = await lastEditId(page, pid);
      await dialog.getByRole('button', { name: 'Save' }).click();
      e = await waitEdit(page, pid, after, (f) => f.notes !== orig.notes);
      const en = (await feature(page, pid)).notes as string;
      console.log(`notes typed ${JSON.stringify(typed)} -> repo ${JSON.stringify(en)}`);
      expect(en).not.toBe(typed);
      expect(en.toLowerCase()).toMatch(/test/);
      expect(e.original?.['feature.notes']).toBe(typed);
      // The ID view shows what was typed (stored by the job just after its sync).
      await expect
        .poll(async () => JSON.stringify(await (await page.request.get(`${kb(pid)}/features/${featureCode}?lang=id`)).json()), { timeout: 60_000, intervals: [2000] })
        .toContain(typed);
      await page.keyboard.press('Escape');

      // ...and back, in English as stored before.
      await openFeature(page, pid);
      await page.getByRole('button', { name: 'Edit', exact: true }).click();
      dialog = page.getByRole('dialog');
      await dialog.getByRole('group', { name: 'Language you type in' }).getByRole('button', { name: 'EN' }).click();
      await dialog.getByLabel('Notes (optional)').fill(orig.notes || '');
      after = await lastEditId(page, pid);
      await dialog.getByRole('button', { name: 'Save' }).click();
      await waitEdit(page, pid, after, (f) => (f.notes || '') === (orig.notes || ''));
      await page.keyboard.press('Escape');

      // 3. The history lists the four edits with their pull requests.
      await openFeature(page, pid);
      await page.getByRole('button', { name: 'History', exact: true }).click();
      const hist = page.getByRole('dialog', { name: new RegExp(`History of feature ${featureCode.replace('.', '\\.')}`) });
      await expect(hist.getByRole('link', { name: /#\d+/ }).first()).toBeVisible({ timeout: 15000 });
      expect(await hist.getByRole('link', { name: /#\d+/ }).count()).toBeGreaterThanOrEqual(4);
      if (shots) await page.screenshot({ path: `${shots}/history-after.png` });
      const final = await feature(page, pid);
      expect(final.release_status).toBe(from);
      expect(final.status_as_of || '').toBe(orig.status_as_of || '');
      expect(final.notes || '').toBe(orig.notes || '');
      expect(sameFeature(final, orig)).toBe(true);
    } finally {
      // A run that stopped half-way leaves the feature changed in the repo: put it back.
      if (orig) {
        try {
          await restore(page, pid, orig);
        } catch (err) {
          console.error(`could not restore ${featureCode}; open it and save these values: ${JSON.stringify(orig)}: ${err}`);
          throw err;
        }
      }
      await cleanup(page);
    }
  });

  test('publish drafts of one epic opens a pull request', async ({ page }) => {
    test.skip(!publishEpic, inCI ? 'refused in CI: opens a pull request on a real automation repo' : 'set E2E_PUBLISH_EPIC to publish that epic\'s drafts to the automation repo');
    test.setTimeout(15 * 60_000);
    try {
      const pid = await login(page);
      const preview = await (await page.request.get(`${kb(pid)}/publish/preview?epic=${publishEpic}`)).json();
      expect(preview.publishable, 'publishable drafts').toBeGreaterThan(0);
      const drafts: { type: string; code: string }[] = preview.drafts.filter((d: any) => d.publishable);
      const seen = new Set(((await (await page.request.get(`${kb(pid)}/publications`)).json()).publications ?? []).map((p: any) => p.id));
      console.log(`${publishEpic}: ${drafts.length} drafts, ${preview.auto_stories.length} new stories`);

      await page.goto(`${config.dashboardUrl}/products/${pid}/knowledge`);
      const panel = page.getByRole('region', { name: 'Local drafts and publishing' });
      await expect(panel).toBeVisible({ timeout: 20000 });
      await panel.getByText(/^Local drafts/).first().click();
      const row = panel.locator('div').filter({ has: page.getByRole('heading', { name: new RegExp(`^Epic ${publishEpic}\\b`) }) }).last();
      await expect(row.getByText(/ready/).first()).toBeVisible({ timeout: 20000 });
      await row.getByRole('button', { name: 'Publish drafts' }).click();

      let pub: any;
      await expect
        .poll(
          async () => {
            const list = (await (await page.request.get(`${kb(pid)}/publications`)).json()).publications ?? [];
            pub = list.find((p: any) => p.epic_code === publishEpic && !seen.has(p.id)); // the new one, not an earlier closed PR
            return pub?.state ?? 'none';
          },
          { timeout: 10 * 60_000, intervals: [3000] },
        )
        .toMatch(/pr_open|merged|failed/);
      expect(pub.state, `publication: ${pub.error ?? ''}`).toBe('pr_open');
      expect(pub.pr_url).toMatch(/\/pull\/\d+$/);
      for (const d of drafts) {
        const want = d.type === 'story' ? `^US-${publishEpic}-\\d{2}$` : `^TC-${publishEpic}-\\d{3}$`;
        expect(pub.codes?.[d.code], `repo code of ${d.code}`).toMatch(new RegExp(want));
      }
      console.log(`published ${publishEpic}: ${pub.pr_url} codes ${JSON.stringify(pub.codes)}`);
      // The panel shows the open PR.
      await page.reload();
      await panel.getByText(/^Local drafts/).first().click();
      await expect(panel.getByRole('link', { name: /PR open/ }).first()).toBeVisible({ timeout: 20000 });
      if (shots) await page.screenshot({ path: `${shots}/published.png`, fullPage: true });
    } finally {
      await cleanup(page);
    }
  });
});
