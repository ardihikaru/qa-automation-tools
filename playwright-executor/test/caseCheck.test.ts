import assert from 'node:assert/strict';
import { ChildProcess } from 'node:child_process';
import { createHash } from 'node:crypto';
import { EventEmitter } from 'node:events';
import * as fs from 'node:fs';
import * as os from 'node:os';
import * as path from 'node:path';
import { PassThrough } from 'node:stream';
import { test } from 'node:test';
import { ExecutorConfig } from '../src/config';
import { RunQueue } from '../src/queue';
import { caseCheck, checkCommand, CheckResult, parseEslintJson, parsePrettier, parseTsc } from '../src/runs/caseCheck';
import { caseRun, CaseRunDeps } from '../src/runs/caseRun';
import { CaseCheckParams, CaseRunParams, RunRecord } from '../src/types';
import { parseRunRequest } from '../src/validate';

interface Fx {
  root: string;
  pool: string;
  repo: string;
  envDir: string;
  cfg: ExecutorConfig;
}

function fixture(): Fx {
  const root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'case-check-')));
  const pool = path.join(root, 'pool');
  const repo = path.join(pool, 'automation');
  const envDir = path.join(root, 'env');
  fs.mkdirSync(path.join(repo, 'tests/web'), { recursive: true });
  fs.mkdirSync(path.join(repo, 'src/web'), { recursive: true });
  fs.mkdirSync(envDir);
  fs.writeFileSync(path.join(repo, 'playwright.config.ts'), '');
  fs.writeFileSync(path.join(repo, 'tsconfig.json'), '{}');
  fs.writeFileSync(path.join(repo, 'package-lock.json'), '{"lock":1}');
  fs.writeFileSync(path.join(repo, 'tests/web/a.spec.ts'), '');
  fs.writeFileSync(path.join(repo, 'src/web/a.page.ts'), '');
  fs.writeFileSync(path.join(envDir, 'automation-1.env'), 'BASE_URL=https://staging.example.test\n', { mode: 0o600 });
  fs.chmodSync(path.join(envDir, 'automation-1.env'), 0o600);
  // Dependencies already installed for this lockfile: no npm ci / browser install in these tests.
  fs.mkdirSync(path.join(repo, 'node_modules'));
  const hash = createHash('sha256').update(fs.readFileSync(path.join(repo, 'package-lock.json'))).digest('hex');
  fs.writeFileSync(path.join(repo, 'node_modules/.qa-lock'), hash);
  fs.writeFileSync(path.join(repo, 'node_modules/.qa-browsers'), hash);
  const cfg = { repoPool: pool, envDir, allowedHosts: ['staging.example.test'] } as ExecutorConfig;
  return { root, pool, repo, envDir, cfg };
}

const good = (fx: Fx): Record<string, unknown> => ({ repo_dir: fx.repo, checks: ['typecheck', 'lint', 'format'], files: ['tests/web/a.spec.ts', 'src/web/a.page.ts'] });
const parse = (fx: Fx, params: unknown) => parseRunRequest({ type: 'case_check', job_id: 'j', params }, { repoPool: fx.pool, envDir: fx.envDir });

// ---- validation ----

test('case_check validation accepts a good request and stores checks in the fixed order', () => {
  const fx = fixture();
  const r = parse(fx, { ...good(fx), checks: ['catalog', 'format', 'typecheck', 'lint'] });
  assert.ok(r.ok, !r.ok ? r.error : '');
  assert.equal(r.value.type, 'case_check');
  assert.deepEqual(r.value.params, { repo_dir: fx.repo, checks: ['typecheck', 'lint', 'format', 'catalog'], files: ['tests/web/a.spec.ts', 'src/web/a.page.ts'] });
  // Whole-project checks alone may run without files.
  assert.equal(parse(fx, { repo_dir: fx.repo, checks: ['typecheck'], files: [] }).ok, true);
  assert.equal(parse(fx, { repo_dir: fx.repo, checks: ['catalog'], files: [] }).ok, true);
});

test('case_check validation rejects every bad param', () => {
  const fx = fixture();
  const g = good(fx);
  fs.writeFileSync(path.join(fx.repo, '-rf.ts'), '');
  const many = Array.from({ length: 21 }, (_, i) => {
    fs.writeFileSync(path.join(fx.repo, `f${i}.ts`), '');
    return `f${i}.ts`;
  });
  const bad: Array<[string, Record<string, unknown>]> = [
    ['unknown key', { ...g, extra: 1 }],
    ['case_run key', { ...g, env_file: 'automation-1.env' }],
    ['repo not string', { ...g, repo_dir: 1 }],
    ['relative repo', { ...g, repo_dir: 'automation' }],
    ['repo outside pool', { ...g, repo_dir: fx.root }],
    ['pool itself', { ...g, repo_dir: fx.pool }],
    ['checks missing', { repo_dir: fx.repo, files: [] }],
    ['checks empty', { ...g, checks: [] }],
    ['checks not array', { ...g, checks: 'typecheck' }],
    ['checks unknown', { ...g, checks: ['typecheck', 'mobile'] }],
    ['checks shell', { ...g, checks: ['typecheck; rm -rf /'] }],
    ['checks non-string', { ...g, checks: [1] }],
    ['checks duplicate', { ...g, checks: ['lint', 'lint'] }],
    ['files missing', { repo_dir: fx.repo, checks: ['typecheck'] }],
    ['files not array', { ...g, files: 'a.ts' }],
    ['files empty for lint', { ...g, checks: ['lint'], files: [] }],
    ['files empty for format', { ...g, checks: ['format'], files: [] }],
    ['files empty for typecheck+catalog', { ...g, checks: ['typecheck', 'catalog'], files: [] }],
    ['21 files', { ...g, files: many }],
    ['file duplicate', { ...g, files: ['tests/web/a.spec.ts', 'tests/web/a.spec.ts'] }],
    ['file dotdot', { ...g, files: ['tests/web/../../automation/tests/web/a.spec.ts'] }],
    ['file dotdot out', { ...g, files: ['../outside.ts'] }],
    ['file dot segment', { ...g, files: ['./tests/web/a.spec.ts'] }],
    ['file absolute', { ...g, files: [path.join(fx.repo, 'tests/web/a.spec.ts')] }],
    ['file backslash', { ...g, files: ['tests\\web\\a.spec.ts'] }],
    ['file option-like', { ...g, files: ['-rf.ts'] }],
    ['file empty string', { ...g, files: [''] }],
    ['file non-string', { ...g, files: [1] }],
    ['file control char', { ...g, files: ['tests/web/a\n.spec.ts'] }],
    ['file missing', { ...g, files: ['tests/web/none.spec.ts'] }],
    ['file is a directory', { ...g, files: ['tests/web'] }],
  ];
  for (const [name, p] of bad) assert.equal(parse(fx, p).ok, false, name);
  assert.equal(parseRunRequest({ type: 'case_check', params: good(fx) }).ok, false, 'no case env configured');
  assert.equal(parseRunRequest({ type: 'case_check', job_id: 'j' }, { repoPool: fx.pool, envDir: fx.envDir }).ok, false, 'no params');
  // Exactly 20 files is fine.
  assert.equal(parse(fx, { ...g, files: many.slice(0, 20) }).ok, true);
});

test('case_check confinement: symlinks may not lead out of repo_dir', () => {
  const fx = fixture();
  const outside = path.join(fx.root, 'outside');
  fs.mkdirSync(outside);
  fs.writeFileSync(path.join(outside, 'x.ts'), '');
  // A file symlink and a directory symlink escaping the repo.
  fs.symlinkSync(path.join(outside, 'x.ts'), path.join(fx.repo, 'tests/web/link.ts'));
  fs.symlinkSync(outside, path.join(fx.repo, 'tests/web/dir'));
  const r1 = parse(fx, { ...good(fx), files: ['tests/web/link.ts'] });
  assert.ok(!r1.ok && /escapes the repo/.test(r1.error));
  const r2 = parse(fx, { ...good(fx), files: ['tests/web/dir/x.ts'] });
  assert.ok(!r2.ok && /escapes the repo/.test(r2.error));
  // A symlink to another pool clone also escapes this repo.
  const sibling = path.join(fx.pool, 'other');
  fs.mkdirSync(sibling);
  fs.writeFileSync(path.join(sibling, 'y.ts'), '');
  fs.symlinkSync(path.join(sibling, 'y.ts'), path.join(fx.repo, 'tests/web/sib.ts'));
  assert.equal(parse(fx, { ...good(fx), files: ['tests/web/sib.ts'] }).ok, false);
  // A repo_dir symlink out of the pool.
  fs.writeFileSync(path.join(outside, 'playwright.config.ts'), '');
  fs.symlinkSync(outside, path.join(fx.pool, 'evil'));
  const r3 = parse(fx, { repo_dir: path.join(fx.pool, 'evil'), checks: ['typecheck'], files: [] });
  assert.ok(!r3.ok && /outside the repo pool/.test(r3.error));
  // A symlink that stays inside the repo is fine.
  fs.symlinkSync(path.join(fx.repo, 'tests/web/a.spec.ts'), path.join(fx.repo, 'tests/web/ok.ts'));
  assert.equal(parse(fx, { ...good(fx), files: ['tests/web/ok.ts'] }).ok, true);
});

// ---- commands ----

test('checkCommand: exact argv per check, never whole-project lint/format', () => {
  const files = ['tests/web/a.spec.ts', 'src/web/a.page.ts'];
  assert.deepEqual(checkCommand('typecheck', files), { cmd: 'npx', args: ['tsc', '--noEmit', '-p', 'tsconfig.json'] });
  assert.deepEqual(checkCommand('lint', files), { cmd: 'npx', args: ['eslint', '--format', 'json', ...files] });
  assert.deepEqual(checkCommand('format', files), { cmd: 'npx', args: ['prettier', '--check', ...files] });
  assert.deepEqual(checkCommand('catalog', files), { cmd: 'npm', args: ['run', 'catalog'] });
  for (const c of ['typecheck', 'lint', 'format', 'catalog'] as const) {
    const { args } = checkCommand(c, files);
    assert.ok(!args.includes('.'), `${c} never targets "."`);
    assert.ok(!args.some((a) => /mobile/.test(a)), `${c} never names the mobile project`);
  }
});

// ---- parsers ----

test('parseTsc normalises file(line,col) errors and global errors', () => {
  const repo = '/r/repo';
  const out = [
    "tests/web/a.spec.ts(12,5): error TS2322: Type 'string' is not assignable to type 'number'.",
    '  Some continuation line',
    '/r/repo/src/web/a.page.ts(3,1): error TS2304: Cannot find name   \'x\'.',
    'error TS5083: Cannot read file \'/r/repo/tsconfig.base.json\'.',
    'Found 3 errors.',
  ].join('\n');
  assert.deepEqual(parseTsc(out, repo), [
    "tests/web/a.spec.ts(12): TS2322 Type 'string' is not assignable to type 'number'.",
    "src/web/a.page.ts(3): TS2304 Cannot find name 'x'.",
    "tsconfig.json(0): TS5083 Cannot read file '/r/repo/tsconfig.base.json'.",
  ]);
  assert.deepEqual(parseTsc('', repo), []);
});

test('parseEslintJson keeps errors (not warnings), relativises paths, handles fatal parse errors', () => {
  const repo = '/r/repo';
  const report = [
    {
      filePath: '/r/repo/tests/web/a.spec.ts',
      messages: [
        { ruleId: 'no-unused-vars', severity: 2, message: "'x' is assigned a value\nbut never used.", line: 4 },
        { ruleId: 'no-console', severity: 1, message: 'Unexpected console statement.', line: 9 },
      ],
      source: 'const x = 1;',
    },
    { filePath: '/r/repo/src/web/a.page.ts', messages: [{ ruleId: null, fatal: true, severity: 2, message: 'Parsing error: Unexpected token', line: 7 }] },
    { filePath: '/r/repo/src/web/clean.ts', messages: [] },
  ];
  assert.deepEqual(parseEslintJson(JSON.stringify(report), repo), [
    "tests/web/a.spec.ts(4): no-unused-vars 'x' is assigned a value but never used.",
    'src/web/a.page.ts(7): parse-error Parsing error: Unexpected token',
  ]);
  assert.equal(parseEslintJson('Oops! Something went wrong!', repo), null);
  assert.equal(parseEslintJson('{"a":1}', repo), null);
});

test('parsePrettier maps [warn] files and [error] syntax errors, skips the summary lines', () => {
  const out = [
    'Checking formatting...',
    '[warn] tests/web/a.spec.ts',
    '[warn] src/web/a.page.ts',
    '[warn] Code style issues found in 2 files. Run Prettier with --write to fix.',
    '[error] src/web/b.ts: SyntaxError: Unexpected token (3:5)',
    'Code style issues found in the above file. Run Prettier with --write to fix.',
  ].join('\n');
  assert.deepEqual(parsePrettier(out, '/r/repo'), [
    'tests/web/a.spec.ts(0): prettier not formatted',
    'src/web/a.page.ts(0): prettier not formatted',
    'src/web/b.ts(3): prettier SyntaxError: Unexpected token',
  ]);
});

// ---- runner ----

interface Call {
  cmd: string;
  args: string[];
  opts: Record<string, any>;
}

type Script = (call: Call, c: { out: PassThrough; err: PassThrough }) => number | 'hang';

function fakeDeps(script: Script, calls: Call[], kills: Array<[number, string]> = []): CaseRunDeps {
  let pid = 2000;
  return {
    spawn: ((cmd: string, args: string[], opts: Record<string, any>) => {
      const call = { cmd, args, opts };
      calls.push(call);
      const child = new EventEmitter() as EventEmitter & { stdout: PassThrough; stderr: PassThrough; pid: number };
      child.stdout = new PassThrough();
      child.stderr = new PassThrough();
      child.pid = ++pid;
      setImmediate(() => {
        const code = script(call, { out: child.stdout, err: child.stderr });
        if (code === 'hang') return;
        setImmediate(() => child.emit('close', code));
      });
      return child as unknown as ChildProcess;
    }) as unknown as CaseRunDeps['spawn'],
    killGroup: (p, s) => kills.push([p, s]),
    baseEnv: { PATH: '/bin', HOME: '/home/x', EXECUTOR_TOKEN: 'leak-me', API_TOKEN: 'nope' },
    graceMs: 20,
  };
}

const ctx = (fx: Fx, events: Array<[string, string, string]> = [], signal = new AbortController().signal) => ({
  cfg: fx.cfg,
  signal,
  runId: 'run-c',
  emit: (l: string, s: string, m: string) => void events.push([l, s, m]),
});

test('caseCheck: runs the checks in fixed order with exact argv, minimal env and no env file', async () => {
  const fx = fixture();
  const calls: Call[] = [];
  const events: Array<[string, string, string]> = [];
  const deps = fakeDeps(() => 0, calls);
  const p: CaseCheckParams = { repo_dir: fx.repo, checks: ['catalog', 'format', 'lint', 'typecheck'], files: ['tests/web/a.spec.ts'] };
  const res = await caseCheck(ctx(fx, events), p, deps);
  assert.deepEqual(
    calls.map((c) => [c.cmd, ...c.args]),
    [
      ['npx', 'tsc', '--noEmit', '-p', 'tsconfig.json'],
      ['npx', 'eslint', '--format', 'json', 'tests/web/a.spec.ts'],
      ['npx', 'prettier', '--check', 'tests/web/a.spec.ts'],
      ['npm', 'run', 'catalog'],
    ],
  );
  for (const c of calls) {
    assert.equal(c.opts.shell, false);
    assert.equal(c.opts.detached, true);
    assert.equal(c.opts.cwd, fx.repo);
    assert.equal(c.opts.env.PATH, '/bin');
    assert.equal(c.opts.env.EXECUTOR_TOKEN, undefined);
    assert.equal(c.opts.env.API_TOKEN, undefined);
    assert.equal(c.opts.env.BASE_URL, undefined, 'no env file is loaded');
    assert.equal(c.opts.env.TEST_ENV, undefined);
  }
  assert.equal(res.exit_code, 0);
  const checks = res.checks as CheckResult[];
  assert.deepEqual(checks.map((c) => [c.name, c.ok, c.errors.length]), [
    ['typecheck', true, 0],
    ['lint', true, 0],
    ['format', true, 0],
    ['catalog', true, 0],
  ]);
  assert.ok(events.some((e) => e[1] === 'done' && e[2] === 'exit 0'));
});

test('caseCheck: only the requested checks run; npm ci when the lockfile changed', async () => {
  const fx = fixture();
  fs.writeFileSync(path.join(fx.repo, 'package-lock.json'), '{"lock":2}');
  const calls: Call[] = [];
  const res = await caseCheck(ctx(fx), { repo_dir: fx.repo, checks: ['typecheck'], files: [] }, fakeDeps(() => 0, calls));
  assert.deepEqual(calls.map((c) => [c.cmd, ...c.args]), [['npm', 'ci'], ['npx', 'tsc', '--noEmit', '-p', 'tsconfig.json']]);
  assert.ok(!calls.some((c) => c.args.includes('playwright')), 'no browser install');
  assert.equal((res.checks as CheckResult[]).length, 1);
});

test('caseCheck: failing checks yield parsed, redacted errors, capped at 100, tail <= 4 KiB, exit 1', async () => {
  const fx = fixture();
  const calls: Call[] = [];
  const events: Array<[string, string, string]> = [];
  const tscLines = Array.from({ length: 150 }, (_, i) => `tests/web/a.spec.ts(${i + 1},1): error TS2304: Cannot find name 'ghp_abcdefghijklmnopqrst${i}'.`);
  const eslint = [{ filePath: path.join(fx.repo, 'tests/web/a.spec.ts'), messages: [{ ruleId: 'no-undef', severity: 2, message: "'y' is not defined.", line: 2 }] }];
  const deps = fakeDeps((call, c) => {
    if (call.args[0] === 'tsc') {
      c.out.write(tscLines.join('\n') + '\n');
      return 2;
    }
    if (call.args[0] === 'eslint') {
      c.out.write(JSON.stringify(eslint));
      return 1;
    }
    if (call.args[0] === 'prettier') {
      c.out.write('Checking formatting...\n');
      c.err.write('[warn] tests/web/a.spec.ts\n[warn] Code style issues found in the above file. Run Prettier with --write to fix.\n');
      return 1;
    }
    c.out.write('> catalog\nError: case TC-A-001 has no row\nAuthorization: Bearer abc.def\n');
    return 1;
  }, calls);
  const res = await caseCheck(ctx(fx, events), { repo_dir: fx.repo, checks: ['typecheck', 'lint', 'format', 'catalog'], files: ['tests/web/a.spec.ts'] }, deps);
  assert.equal(res.exit_code, 1);
  const [tc, lint, fmt, cat] = res.checks as CheckResult[];
  assert.equal(tc.ok, false);
  assert.equal(tc.errors.length, 100);
  assert.equal(tc.errors[0], "tests/web/a.spec.ts(1): TS2304 Cannot find name '***'.");
  assert.ok(tc.tail.length <= 4096);
  assert.ok(!tc.tail.includes('ghp_') && !JSON.stringify(res).includes('ghp_'), 'tokens are redacted everywhere');
  assert.deepEqual(lint.errors, ["tests/web/a.spec.ts(2): no-undef 'y' is not defined."]);
  assert.ok(!lint.tail.includes('"filePath"'), 'the lint tail is the normalised list, not the JSON');
  assert.ok(!events.some((e) => e[1] === 'lint' && e[2].includes('"filePath"')), 'eslint JSON is not emitted as events');
  assert.deepEqual(fmt.errors, ['tests/web/a.spec.ts(0): prettier not formatted']);
  assert.ok(fmt.tail.includes('[warn] tests/web/a.spec.ts'), 'stderr is part of the tail');
  assert.equal(cat.ok, false);
  assert.deepEqual(cat.errors, ['catalog(0): catalog > catalog', 'catalog(0): catalog Error: case TC-A-001 has no row', 'catalog(0): catalog Authorization: Bearer ***']);
  assert.ok(events.some((e) => e[1] === 'done' && e[2] === 'exit 1'));
});

test('caseCheck: a failing check with unparsable output reports its last lines', async () => {
  const fx = fixture();
  const deps = fakeDeps((call, c) => {
    c.err.write('Oops! Something went wrong!\nESLint couldn\'t find a configuration file.\n');
    return 2;
  }, []);
  const res = await caseCheck(ctx(fx), { repo_dir: fx.repo, checks: ['lint'], files: ['tests/web/a.spec.ts'] }, deps);
  const [lint] = res.checks as CheckResult[];
  assert.equal(lint.ok, false);
  assert.deepEqual(lint.errors, ['lint(0): lint Oops! Something went wrong!', "lint(0): lint ESLint couldn't find a configuration file."]);
});

test('caseCheck re-confines files at run time and never spawns on refusal', async () => {
  const fx = fixture();
  const calls: Call[] = [];
  fs.rmSync(path.join(fx.repo, 'tests/web/a.spec.ts'));
  await assert.rejects(caseCheck(ctx(fx), { repo_dir: fx.repo, checks: ['lint'], files: ['tests/web/a.spec.ts'] }, fakeDeps(() => 0, calls)), /does not exist/);
  assert.equal(calls.length, 0);
});

test('caseCheck: abort (run timeout) kills the process group and rejects', async () => {
  const fx = fixture();
  const kills: Array<[number, string]> = [];
  const ctrl = new AbortController();
  const p = caseCheck(ctx(fx, [], ctrl.signal), { repo_dir: fx.repo, checks: ['typecheck'], files: [] }, fakeDeps(() => 'hang', [], kills));
  setTimeout(() => ctrl.abort(new Error('run exceeded 1s timeout')), 30);
  await assert.rejects(p, /timeout/);
  assert.deepEqual(kills.map((k) => k[1]), ['SIGTERM', 'SIGKILL']);
});

test('case_check through the queue, one at a time with case_run', async () => {
  const fx = fixture();
  const calls: Call[] = [];
  const deps = fakeDeps(() => 0, calls);
  let running = 0;
  let maxRunning = 0;
  const q = new RunQueue(
    async (run: RunRecord, signal, emit) => {
      running++;
      maxRunning = Math.max(maxRunning, running);
      try {
        const c = { cfg: fx.cfg, signal, runId: run.id, emit };
        return run.type === 'case_check' ? await caseCheck(c, run.params as CaseCheckParams, deps) : await caseRun(c, run.params as CaseRunParams, deps);
      } finally {
        running--;
      }
    },
    { maxQueue: 5, timeoutMs: 5000, ttlMs: 60_000 },
  );
  const a = parse(fx, { repo_dir: fx.repo, checks: ['typecheck'], files: [] });
  const b = parseRunRequest(
    { type: 'case_run', job_id: 'j', params: { repo_dir: fx.repo, case_code: 'TC-REG-001', spec_paths: ['tests/web/a.spec.ts'], env_file: 'automation-1.env' } },
    { repoPool: fx.pool, envDir: fx.envDir },
  );
  assert.ok(a.ok && b.ok);
  const ra = q.submit(a.value)!;
  const rb = q.submit(b.value)!;
  const end = Date.now() + 3000;
  while (![ra, rb].every((r) => q.get(r.id)!.status === 'completed')) {
    if (Date.now() > end) throw new Error('timeout');
    await new Promise((r) => setTimeout(r, 5));
  }
  assert.equal(maxRunning, 1);
  assert.equal((q.get(ra.id)!.result as { exit_code: number }).exit_code, 0);
  assert.equal(q.get(ra.id)!.type, 'case_check');
});

// ---- case_run repeat_each ----

const runGood = (fx: Fx): Record<string, unknown> => ({ repo_dir: fx.repo, case_code: 'TC-REG-001', spec_paths: ['tests/web/a.spec.ts'], env_file: 'automation-1.env' });
const parseRun = (fx: Fx, params: unknown) => parseRunRequest({ type: 'case_run', job_id: 'j', params }, { repoPool: fx.pool, envDir: fx.envDir });

test('case_run repeat_each: integer 1..3, optional', () => {
  const fx = fixture();
  for (const n of [1, 2, 3]) {
    const r = parseRun(fx, { ...runGood(fx), repeat_each: n });
    assert.ok(r.ok);
    assert.equal((r.value.params as CaseRunParams).repeat_each, n);
  }
  const none = parseRun(fx, runGood(fx));
  assert.ok(none.ok && !('repeat_each' in none.value.params), 'absent stays absent');
  for (const bad of [0, 4, -1, 1.5, '2', null, true, [2]]) {
    assert.equal(parseRun(fx, { ...runGood(fx), repeat_each: bad }).ok, false, JSON.stringify(bad));
  }
});

test('case_run repeat_each: passes --repeat-each=<n>; absent adds nothing', async () => {
  const fx = fixture();
  const argsFor = async (extra: Record<string, unknown>) => {
    const calls: Call[] = [];
    await caseRun({ cfg: fx.cfg, signal: new AbortController().signal, runId: 'r', emit: () => undefined }, { ...runGood(fx), ...extra } as unknown as CaseRunParams, fakeDeps(() => 0, calls));
    return calls.find((c) => c.args[0] === 'playwright' && c.args[1] === 'test')!.args;
  };
  const three = await argsFor({ repeat_each: 3 });
  assert.ok(three.includes('--repeat-each=3'));
  assert.ok(three.indexOf('--repeat-each=3') > three.indexOf('--retries=0'));
  assert.ok(!(await argsFor({})).some((a) => a.startsWith('--repeat-each')));
});
