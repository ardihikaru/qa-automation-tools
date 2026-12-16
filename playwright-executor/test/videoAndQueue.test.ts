import assert from 'node:assert/strict';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import test from 'node:test';
import { chromium } from 'playwright';
import { RunQueue } from '../src/queue';
import { publishVideo, ReportConfig, resolveVideoFile, stashRunVideo } from '../src/reports';
import { runSmokeTest } from '../src/runs/smokeTest';
import { parseCaseParams } from '../src/validate';

test('RunQueue supports maxConcurrency > 1 and reports snapshot()', async () => {
  const gates: Array<() => void> = [];
  const queue = new RunQueue(
    () =>
      new Promise<Record<string, unknown>>((resolve) => {
        gates.push(() => resolve({ ok: true }));
      }),
    { maxQueue: 5, maxConcurrency: 2, timeoutMs: 5000, ttlMs: 60_000 },
  );

  const req = (jobId: string, code: string) => ({
    job_id: jobId,
    type: 'case_run' as const,
    params: { repo_dir: '/tmp/r', case_code: code, spec_paths: ['tests/web/a.spec.ts'], env_file: 'automation-1.env' },
  });

  const r1 = queue.submit(req('j1', 'TC-AUTH-001'));
  const r2 = queue.submit(req('j2', 'TC-AUTH-002'));
  const r3 = queue.submit(req('j3', 'TC-AUTH-003'));
  assert.ok(r1 && r2 && r3);

  await new Promise((r) => setTimeout(r, 20));
  const snap = queue.snapshot();
  assert.equal(snap.max_concurrency, 2);
  assert.equal(snap.max_queue, 5);
  assert.equal(snap.active.length, 2);
  assert.equal(snap.queued.length, 1);
  assert.equal(snap.queued[0].case_code, 'TC-AUTH-003');
  assert.equal(snap.queued[0].position, 1);

  while (gates.length < 2) await new Promise((r) => setTimeout(r, 10));
  gates.shift()!();
  await new Promise((r) => setTimeout(r, 20));
  assert.equal(queue.snapshot().active.length, 2);
  assert.equal(queue.snapshot().queued.length, 0);

  while (gates.length > 0) gates.shift()!();
  await queue.stop();
});

test('parseCaseParams accepts record_video and remote repo_url/repo_ref', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'pw-val-'));
  try {
    fs.writeFileSync(path.join(tmp, 'automation-1.env'), 'BASE_URL=https://stag.example.test\n', { mode: 0o600 });
    const parsed = parseCaseParams(
      {
        repo_url: 'https://github.com/example-org/automation-test-sut.git',
        repo_ref: 'abcdef1234567890',
        case_code: 'TC-ACGBK-100',
        spec_paths: ['tests/web/foo.spec.ts'],
        env_file: 'automation-1.env',
        record_video: true,
      },
      { repoPool: tmp, envDir: tmp },
    );
    assert.equal(parsed.ok, true);
    if (parsed.ok) {
      assert.equal(parsed.value.record_video, true);
      assert.equal(parsed.value.repo_ref, 'abcdef1234567890');
    }
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('stashRunVideo + publishVideo + resolveVideoFile isolates instances', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'pw-vid-'));
  try {
    const runDir = path.join(tmp, 'run');
    const tr = path.join(runDir, 'test-results', 'spec-1');
    fs.mkdirSync(tr, { recursive: true });
    fs.writeFileSync(path.join(tr, 'video.webm'), Buffer.from('WEBM_FAKE_BYTES_12345'));

    const stashed = stashRunVideo(runDir);
    assert.ok(stashed && fs.existsSync(stashed));

    const cfg: ReportConfig = {
      enabled: true,
      dir: path.join(tmp, 'reports'),
      retentionDays: 7,
      maxBytes: 10 * 1024 * 1024,
      totalBytes: 50 * 1024 * 1024,
    };
    const res = publishVideo(cfg, runDir, 'run-1234', 'personal', () => {});
    assert.equal(res.available, true);
    assert.equal(res.content_type, 'video/webm');
    assert.ok((res.bytes ?? 0) > 0);

    assert.ok(resolveVideoFile(cfg, 'run-1234', 'personal'));
    assert.equal(resolveVideoFile(cfg, 'run-1234', ''), null);
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('runSmokeTest launches headless Chromium and passes randomized assertions', async (t) => {
  if (!fs.existsSync(chromium.executablePath())) {
    const res = await runSmokeTest(5_000);
    assert.equal(res.ok, false);
    assert.ok(res.steps.length === 1 && !res.steps[0].ok);
    assert.ok(res.error && res.error.length > 0);
    t.diagnostic('chromium not installed on this workstation; verified failure-reporting path');
    return;
  }
  const res = await runSmokeTest(20_000);
  assert.equal(res.ok, true, res.error ?? 'smoke test failed');
  assert.ok(res.browser_version && res.browser_version.length > 0);
  assert.equal(res.steps.length, 4);
  assert.ok(res.steps.every((s) => s.ok));
});
