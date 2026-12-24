import assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { test } from 'node:test';
import * as vm from 'node:vm';
import { chromium } from 'playwright';
import { loadConfig } from '../src/config';
import { caseRun, CaseRunDeps, defaultDeps } from '../src/runs/caseRun';
import { ExecutorConfig } from '../src/config';
import { CaseRunParams } from '../src/types';
import { resolveVideoCursor, VIDEO_CURSOR_PATH } from '../src/videoCursor';

interface CursorModule {
  install(repo: string): boolean;
  patch(playwright: unknown): void;
  pageScript: () => void;
}
// eslint-disable-next-line @typescript-eslint/no-require-imports
const cursor = require(VIDEO_CURSOR_PATH) as CursorModule;

test('resolveVideoCursor: on by default, off with 0, off when missing or not loadable', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'pw-cur-'));
  try {
    assert.equal(resolveVideoCursor({}), VIDEO_CURSOR_PATH);
    assert.equal(loadConfig({ EXECUTOR_TOKEN: 'x'.repeat(32) }).videoCursor, VIDEO_CURSOR_PATH);
    assert.equal(resolveVideoCursor({ EXECUTOR_VIDEO_CURSOR: '0' }), '');
    assert.equal(resolveVideoCursor({}, path.join(tmp, 'none.cjs')), '');
    fs.writeFileSync(path.join(tmp, 'bad.cjs'), 'syntax error(');
    assert.equal(resolveVideoCursor({}, path.join(tmp, 'bad.cjs')), '');
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

/** Runs caseRun with a fake child and returns the evidence config text Playwright would have read. */
async function evidenceConfig(record: boolean, videoCursor?: string): Promise<{ config: string; env: Record<string, string>; repo: string }> {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'pw-cur-')));
  try {
    const repo = path.join(root, 'pool', 'automation');
    fs.mkdirSync(path.join(repo, 'tests/web'), { recursive: true });
    fs.writeFileSync(path.join(repo, 'playwright.config.ts'), '');
    fs.writeFileSync(path.join(repo, 'tests/web/a.spec.ts'), '');
    fs.writeFileSync(path.join(root, 'automation-1.env'), 'BASE_URL=https://staging.example.test\n', { mode: 0o600 });
    let config = '';
    let env: Record<string, string> = {};
    const deps: CaseRunDeps = {
      ...defaultDeps,
      spawn: (_cmd, args, opts) => {
        const arg = args.find((a) => a.startsWith('--config='));
        if (arg) config = fs.readFileSync(path.join(repo, arg.slice('--config='.length)), 'utf8');
        env = opts.env as Record<string, string>;
        return defaultDeps.spawn(process.execPath, ['-e', ''], { ...opts, env: {} });
      },
    };
    const cfg = { repoPool: path.join(root, 'pool'), envDir: root, allowedHosts: ['staging.example.test'], videoCursor } as ExecutorConfig;
    const params = { repo_dir: repo, case_code: 'TC-A-001', spec_paths: ['tests/web/a.spec.ts'], env_file: 'automation-1.env', ...(record ? { record_video: true } : {}) } as CaseRunParams;
    await caseRun({ cfg, signal: new AbortController().signal, runId: 'run-1', emit: () => undefined }, params, deps);
    return { config, env, repo };
  } finally {
    fs.rmSync(root, { recursive: true, force: true });
  }
}

test('caseRun installs the cursor only through the evidence config of a record_video run', async () => {
  const on = await evidenceConfig(true, VIDEO_CURSOR_PATH);
  assert.ok(on.config.includes(`(${JSON.stringify(VIDEO_CURSOR_PATH)}).install(${JSON.stringify(on.repo)});`));
  assert.match(on.config, /createRequire/, 'loadable from CommonJS and ESM repos');
  assert.ok(on.config.includes("video: 'on'"));
  assert.equal(on.env.NODE_OPTIONS, undefined);

  const off = await evidenceConfig(true, '');
  assert.ok(off.config.includes("video: 'on'") && !off.config.includes('createRequire'));

  assert.equal((await evidenceConfig(false, VIDEO_CURSOR_PATH)).config, '', 'an ordinary run has no generated config');
});

test('patch adds one init script per context, once, and never fails the caller', async () => {
  const added: string[] = [];
  let reject = false;
  class Browser {
    async newContext(options: unknown) {
      return {
        options,
        addInitScript: async (s: { content: string }) => {
          if (reject) throw new Error('context closed');
          added.push(s.content);
        },
      };
    }
  }
  class BrowserType {
    async launch() {
      return new Browser();
    }
    async connect() {
      throw new Error('no server');
    }
  }
  const pw = { chromium: new BrowserType(), firefox: new BrowserType() };
  cursor.patch(pw);
  cursor.patch(pw);
  await pw.chromium.launch();
  const b = await pw.firefox.launch();
  const opts = { locale: 'id-ID' };
  assert.equal((await b.newContext(opts)).options, opts);
  assert.equal(added.length, 1);
  assert.doesNotThrow(() => new vm.Script(added[0]));
  reject = true;
  assert.ok(await b.newContext({}), 'a failing init script is swallowed');
  await assert.rejects(pw.chromium.connect(), /no server/, 'Playwright errors still reach the caller');
  assert.doesNotThrow(() => cursor.patch({}));
  assert.doesNotThrow(() => cursor.install('/nonexistent'));
});

test('the page script never throws where the DOM API is missing', () => {
  assert.doesNotThrow(() => vm.runInNewContext(`(${cursor.pageScript.toString()})()`, {}));
});

test('the overlay is drawn, stays out of the way and survives a rewritten document', async (t) => {
  if (!fs.existsSync(chromium.executablePath())) return t.skip('chromium not installed');
  const browser = await chromium.launch();
  try {
    const page = await browser.newPage({ viewport: { width: 400, height: 300 } });
    await page.addInitScript({ content: `(${cursor.pageScript.toString()})();` });
    const csp = "default-src 'none'; require-trusted-types-for 'script'; trusted-types 'none'";
    await page.route('**/*', (r) =>
      r.fulfill({ contentType: 'text/html', headers: { 'content-security-policy': csp }, body: '<body><button>Go</button><br><br><br><br><input></body>' }),
    );
    const errors: string[] = [];
    page.on('console', (m) => m.type() === 'error' && errors.push(m.text()));
    page.on('pageerror', (e) => errors.push(String(e)));
    await page.goto('http://sut.example.test/');
    const hosts = page.locator('qa-video-cursor');
    /** Whether the page looks different at (x, y) with the overlay than without it. */
    const drawnAt = async (x: number, y: number): Promise<boolean> => {
      await page.waitForTimeout(900);
      const clip = { x, y, width: 14, height: 20 };
      const shown = await page.screenshot({ clip });
      await hosts.evaluate((h) => (h as HTMLElement).style.setProperty('opacity', '0', 'important'));
      const hidden = await page.screenshot({ clip });
      await hosts.evaluate((h) => (h as HTMLElement).style.removeProperty('opacity'));
      return !shown.equals(hidden);
    };
    assert.equal(await hosts.count(), 1);
    assert.ok(await drawnAt(200, 150), 'starts in the centre');
    await page.mouse.move(300, 60);
    assert.ok(await drawnAt(300, 60), 'follows the mouse');
    assert.ok(!(await drawnAt(200, 150)), 'and leaves the old place');
    assert.equal(await page.evaluate(() => document.elementFromPoint(302, 65)?.nodeName), 'BODY');
    assert.equal(await hosts.evaluate((h) => h.shadowRoot), null);
    const box = (await page.locator('input').boundingBox())!;
    await page.locator('input').fill('x');
    assert.ok(await drawnAt(Math.round(box.x + box.width * 0.75), Math.round(box.y + box.height / 2)), 'follows typing');
    await page.goto('http://sut.example.test/two');
    assert.ok(await drawnAt(Math.round(box.x + box.width * 0.75), Math.round(box.y + box.height / 2)), 'keeps its place across a navigation');
    assert.equal(await page.evaluate(() => sessionStorage.length), 0);
    assert.deepEqual(errors, []);

    await page.goto('about:blank');
    await page.setContent('<p>rewritten</p>');
    assert.equal(await hosts.count(), 1);
    await page.mouse.move(100, 200);
    assert.ok(await drawnAt(100, 200), 'still follows after document.write');
  } finally {
    await browser.close();
  }
});
