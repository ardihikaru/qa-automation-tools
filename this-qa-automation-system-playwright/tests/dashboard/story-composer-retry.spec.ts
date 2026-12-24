/**
 * A submit whose answer is lost is sent again with the same key, so the server can return the first
 * story instead of making a second one. Every /api call is mocked: no login and no backend.
 */
import { expect, test } from '@playwright/test';
import { config } from '../../config';

const summary = {
  format: 'test-catalog-v1', formats: ['test-catalog-v1'], configured: true,
  enums: { status: ['planned'], level: ['E2E'], priority: ['P1'], polarity: ['+', '-'], reason_category: [], release: [] },
  repo: { id: 1, name: 'demo', url: 'https://example.com/demo', branch: 'main' }, latest_sync: null, last_success: null,
  counts: { features: 0, stories: 0, test_cases: 0 }, coverage: { test_cases: 0, automated: 0, pct: 0 }, local: { stories: 0, test_cases: 0 },
};
const epic = { type: 'epic', id: 1, code: 'DEMO', title: 'Demo epic', origin: 'sync', removed_at: null, service: '', area: '' };

test('submitting again after a dropped connection reuses the submit key', async ({ page }) => {
  const keys: string[] = [];
  await page.route(/\/api\//, (route) => {
    const path = new URL(route.request().url()).pathname;
    const json = (body: unknown, status = 200) => route.fulfill({ json: body, status });
    if (path === '/api/auth/me') return json({ user: { id: 'u1', username: 'qa', name: 'QA', role: 'QA', language: 'en' }, mustChangePassword: false });
    if (path === '/api/settings/ai') return json({ enabled: true });
    if (path === '/api/products') return json({ products: [], pool_enabled: true });
    if (path === '/api/products/1') return json({ id: 1, name: 'Demo' });
    if (path.endsWith('/knowledge/summary')) return json(summary);
    if (path.endsWith('/knowledge/tree')) return json({ parts: [] });
    if (path.endsWith('/knowledge/epics')) return json({ epics: [epic] });
    if (path.endsWith('/stories/compose')) {
      return json({ story_text: 'As a clerk I search', description: '', flow_mermaid: '', linked_cases: [], new_cases: [], candidates: 0, notes: [] });
    }
    if (path.endsWith('/stories/compose/submit')) {
      keys.push(route.request().postDataJSON().submit_key);
      return keys.length === 1 ? route.abort('connectionreset') : json({ error: 'stop here' }, 409);
    }
    return json({ items: [], total: 0, page: 1, page_size: 10 });
  });
  await page.goto(`${config.dashboardUrl}/products/1/knowledge`);
  await page.getByRole('button', { name: 'New story', exact: true }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('button', { name: 'Epic' }).click();
  await page.getByRole('option', { name: /Demo epic/ }).click();
  await dialog.getByLabel('Describe the story in detail').fill('A clerk searches');
  await dialog.getByRole('button', { name: 'Ask AI' }).click();
  const submit = dialog.getByRole('button', { name: 'Submit as drafts' });
  await submit.click();
  await expect(dialog.getByRole('alert')).toBeVisible();
  await submit.click();
  await expect(dialog.getByRole('alert')).toHaveText(/stop here/);
  expect(keys).toHaveLength(2);
  expect(keys[0]).toMatch(/^[0-9a-f]{32}$/);
  expect(keys[1]).toBe(keys[0]);
});
