import assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as http from 'node:http';
import { AddressInfo } from 'node:net';
import * as os from 'node:os';
import * as path from 'node:path';
import { test } from 'node:test';
import { strToU8, zipSync } from 'fflate';
import { ExecutorConfig } from '../src/config';
import { RunQueue } from '../src/queue';
import {
  isSecretEnvName,
  leaksSecret,
  publishReport,
  ReportConfig,
  reportSecretValues,
  resolveReportFile,
  sweepReports,
} from '../src/reports';
import { createServer } from '../src/server';

const TOKEN = 'x'.repeat(40);
const OTHER = 'y'.repeat(40);

function tmp(): string {
  return fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'reports-')));
}
function cfgIn(root: string, over: Partial<ReportConfig> = {}): ReportConfig {
  return { enabled: true, dir: path.join(root, 'store'), retentionDays: 7, maxBytes: 1048576, totalBytes: 10 * 1048576, ...over };
}
/** A run dir with report/index.html, report/data and results.json. */
function runDir(root: string, results: unknown = { suites: [] }, extra: Record<string, string> = {}): string {
  const d = path.join(root, 'run');
  fs.mkdirSync(path.join(d, 'report', 'data'), { recursive: true });
  fs.writeFileSync(path.join(d, 'report', 'index.html'), '<html></html>');
  for (const [k, v] of Object.entries(extra)) fs.writeFileSync(path.join(d, 'report', 'data', k), v);
  fs.writeFileSync(path.join(d, 'results.json'), JSON.stringify(results));
  return d;
}
const noop = () => undefined;

test('isSecretEnvName / reportSecretValues pick credentials only', () => {
  for (const n of ['SUT_AUTH_PASSWORD', 'API_TOKEN', 'SUT_VENDOR_KIOSK_TOKEN', 'AWS_SECRET_ACCESS_KEY', 'STRIPE_API_KEY', 'DB_PASS', 'SESSION_COOKIE', 'PRIVATE_KEY'])
    assert.ok(isSecretEnvName(n), n);
  for (const n of ['SUT_FRONTEND_URL', 'SUT_AUTH_USERNAME', 'SUT_AUTH_PUBLIC_KEY', 'BROWSERS', 'API_TIMEOUT_MS', 'PROTECTED_HOSTS', 'PASSPORT_NO'])
    assert.ok(!isSecretEnvName(n), n);
  assert.deepEqual(reportSecretValues({ SUT_FRONTEND_URL: 'https://s.example.test', API_TOKEN: 'tok-123456', X_PASSWORD: 'ab' }), ['tok-123456']);
});

test('leaksSecret: secret values and long token shapes, not words like "Bearer token required"', () => {
  assert.equal(leaksSecret('Bearer token required', []), false);
  assert.equal(leaksSecret('ssh://git@github.com/org/repo', []), false);
  assert.equal(leaksSecret('Authorization: Bearer abcdefghijklmnopqrstuvwxyz012345', []), true);
  assert.equal(leaksSecret('https://user:pw@host/x', []), true);
  assert.equal(leaksSecret('x ghp_abcdefghijklmnopqrstuvwxyz y', []), true);
  assert.equal(leaksSecret('value=supersecret', ['supersecret']), true);
});

test('publishReport moves a clean report, writes meta.json and returns its size', () => {
  const root = tmp();
  const d = runDir(root, { suites: [] }, { 'a.png': 'png' });
  const r = publishReport(cfgIn(root), d, 'run-1', 'personal', ['secretvalue'], noop);
  assert.equal(r.available, true);
  assert.ok((r.bytes ?? 0) > 0);
  assert.ok(fs.existsSync(path.join(root, 'store', 'run-1', 'data', 'a.png')));
  assert.equal(JSON.parse(fs.readFileSync(path.join(root, 'store', 'run-1', 'meta.json'), 'utf8')).instance, 'personal');
  assert.ok(!fs.existsSync(path.join(d, 'report')));
});

test('publishReport withholds on a secret in results.json (escaped), a text attachment, or no results.json', () => {
  const root = tmp();
  const cases: Array<[string, () => string]> = [
    ['escaped in results', () => runDir(root, { errors: [{ message: 'got "se\\cret"' }] })],
    ['text attachment', () => runDir(root, { suites: [] }, { 'log.txt': 'pw=se\\cret' })],
  ];
  for (const [name, make] of cases) {
    fs.rmSync(path.join(root, 'run'), { recursive: true, force: true });
    const d = make();
    const r = publishReport(cfgIn(root), d, 'run-x', '', ['se\\cret'], noop);
    assert.equal(r.available, false, name);
    assert.match(r.reason ?? '', /^withheld/, name);
    assert.ok(!fs.existsSync(path.join(root, 'store', 'run-x')), name);
  }
  fs.rmSync(path.join(root, 'run'), { recursive: true, force: true });
  const d = runDir(root);
  fs.rmSync(path.join(d, 'results.json'));
  assert.match(publishReport(cfgIn(root), d, 'run-y', '', [], noop).reason ?? '', /no readable results.json/);
});

test('publishReport drops a report over the per-report cap and reports a missing one', () => {
  const root = tmp();
  const d = runDir(root, { suites: [] }, { 'v.webm': 'x'.repeat(2048) });
  assert.deepEqual(publishReport(cfgIn(root, { maxBytes: 1024 }), d, 'run-big', '', [], noop), { available: false, reason: 'too large' });
  assert.ok(!fs.existsSync(path.join(d, 'report')));
  assert.deepEqual(publishReport(cfgIn(root), path.join(root, 'none'), 'run-none', '', [], noop), { available: false, reason: 'no report written' });
});

test('sweepReports deletes expired reports, then the oldest over the total cap', () => {
  const root = tmp();
  const cfg = cfgIn(root, { retentionDays: 7, totalBytes: 2500 });
  const now = Date.now();
  const mk = (name: string, ageDays: number, bytes: number) => {
    const p = path.join(cfg.dir, name);
    fs.mkdirSync(p, { recursive: true });
    fs.writeFileSync(path.join(p, 'index.html'), 'x'.repeat(bytes));
    const t = (now - ageDays * 86_400_000) / 1000;
    fs.utimesSync(p, t, t);
  };
  mk('run-old', 8, 10);
  mk('run-a', 3, 1000);
  mk('run-b', 2, 1000);
  mk('run-c', 1, 1000);
  assert.equal(sweepReports(cfg, '', now), 2);
  assert.deepEqual(fs.readdirSync(cfg.dir).sort(), ['run-b', 'run-c']);
});

test('resolveReportFile confines paths to the report and to the owning instance', () => {
  const root = tmp();
  const cfg = cfgIn(root);
  publishReport(cfg, runDir(root, { suites: [] }, { 'a.png': 'png' }), 'run-1', 'personal', [], noop);
  fs.writeFileSync(path.join(root, 'outside.txt'), 'no');
  fs.symlinkSync(path.join(root, 'outside.txt'), path.join(cfg.dir, 'run-1', 'data', 'link.txt'));
  assert.ok(resolveReportFile(cfg, 'run-1', 'data/a.png', 'personal'));
  assert.ok(resolveReportFile(cfg, 'run-1', 'index.html', 'personal'));
  for (const bad of ['../outside.txt', 'data/../../outside.txt', '/etc/passwd', 'data/link.txt', 'data', 'meta.json', 'data//a.png', 'a\\b'])
    assert.equal(resolveReportFile(cfg, 'run-1', bad, 'personal'), null, bad);
  assert.equal(resolveReportFile(cfg, 'run-1', 'index.html', ''), null, 'another instance');
  assert.equal(resolveReportFile(cfg, '../x', 'index.html', 'personal'), null);
});

test('GET /v1/runs/:id/report/<path>: bearer, instance, content type, Range and 404s', async () => {
  const root = tmp();
  const report = cfgIn(root);
  publishReport(report, runDir(root, { suites: [] }, { 'v.webm': '0123456789' }), 'run-1', '', [], noop);
  const cfg = { token: TOKEN, tokens: [TOKEN, OTHER], tokenInstances: { [OTHER]: 'personal' }, report } as unknown as ExecutorConfig;
  const q = new RunQueue(async () => ({}), { maxQueue: 1, timeoutMs: 1000, ttlMs: 1000 });
  const srv = createServer(cfg, q);
  await new Promise<void>((r) => srv.listen(0, '127.0.0.1', r));
  const port = (srv.address() as AddressInfo).port;
  const get = (p: string, headers: Record<string, string> = {}) =>
    new Promise<{ status: number; headers: http.IncomingHttpHeaders; body: string }>((resolve, reject) => {
      http
        .get({ host: '127.0.0.1', port, path: p, headers }, (res) => {
          let body = '';
          res.on('data', (c) => (body += c));
          res.on('end', () => resolve({ status: res.statusCode ?? 0, headers: res.headers, body }));
        })
        .on('error', reject);
    });
  try {
    const auth = { Authorization: `Bearer ${TOKEN}` };
    assert.equal((await get('/v1/runs/run-1/report/index.html')).status, 401);
    const ok = await get('/v1/runs/run-1/report/index.html', auth);
    assert.equal(ok.status, 200);
    assert.match(String(ok.headers['content-type']), /^text\/html/);
    assert.equal(ok.headers['x-content-type-options'], 'nosniff');
    const part = await get('/v1/runs/run-1/report/data/v.webm', { ...auth, Range: 'bytes=2-5' });
    assert.equal(part.status, 206);
    assert.equal(part.body, '2345');
    assert.equal(part.headers['content-range'], 'bytes 2-5/10');
    assert.equal(part.headers['content-type'], 'video/webm');
    assert.equal((await get('/v1/runs/run-1/report/data/v.webm', { ...auth, Range: 'bytes=20-' })).status, 416);
    assert.equal((await get('/v1/runs/run-1/report/%2e%2e/%2e%2e/run/results.json', auth)).status, 404);
    assert.equal((await get('/v1/runs/run-1/report/meta.json', auth)).status, 404);
    assert.equal((await get('/v1/runs/run-1/report/index.html', { Authorization: `Bearer ${OTHER}` })).status, 404, 'other instance');
    assert.equal((await get('/v1/runs/run-9/report/index.html', auth)).status, 404);
  } finally {
    srv.close();
  }
});


test('trace archives are inspected before publication, including compressed secrets', () => {
  for (const [contents, available] of [['safe content', true], ['password=secretvalue', false]] as const) {
    const root = tmp();
    const d = runDir(root);
    fs.writeFileSync(path.join(d, 'report/data/trace.zip'), zipSync({ 'trace.network': strToU8(contents) }));
    const result = publishReport(cfgIn(root), d, 'run-trace', '', ['secretvalue'], noop);
    assert.equal(result.available, available);
  }
});

test('malformed trace archives are withheld', () => {
  const root = tmp();
  const d = runDir(root, { suites: [] }, { 'trace.zip': 'invalid archive' });
  assert.match(publishReport(cfgIn(root), d, 'run-bad', '', [], noop).reason ?? '', /^withheld/);
});

test('trace archive with a forged uncompressed size is withheld', () => {
  const root = tmp();
  const d = runDir(root);
  const zip = Buffer.from(zipSync({ 'trace.network': strToU8('password=secretvalue') }));
  const central = zip.indexOf(Buffer.from([0x50, 0x4b, 0x01, 0x02]));
  assert.ok(central >= 0);
  zip.writeUInt32LE(0, central + 24);
  fs.writeFileSync(path.join(d, 'report/data/trace.zip'), zip);
  assert.match(publishReport(cfgIn(root), d, 'run-forged', '', ['secretvalue'], noop).reason ?? '', /^withheld/);
});
