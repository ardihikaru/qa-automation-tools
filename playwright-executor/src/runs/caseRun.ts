/**
 * case_run: runs one test case of a product's automation repo (a clone inside
 * the repo pool) with `npx playwright test`, as a child process.
 *
 * Child processes get argument arrays (never a shell), a minimal environment
 * plus only the chosen env file's keys, and their own process group so an
 * abort/timeout kills the whole tree. stdout/stderr become redacted, clipped
 * events. No browser is launched by the executor itself.
 */
import { ChildProcess, spawn as nodeSpawn, SpawnOptions } from 'child_process';
import { createHash } from 'crypto';
import * as fs from 'fs';
import * as path from 'path';
import { productFor } from '../brainTownReporter';
import { CaseError, checkEnvHosts, loadEnvFile, resolveRepoDir, resolveSpecs, within } from '../caseFs';
import { runEnvSecretSources } from '../runEnv';
import { ExecutorConfig } from '../config';
import { EmitEvent } from '../queue';
import { redact, redactLine, secretValues } from '../redact';
import { CaseRunParams, RunEventLevel } from '../types';
import { publishReport, publishVideo, ReportHtml, reportSecretValues, stashRunVideo, VideoEvidence } from '../reports';

export const MAX_REPORT_BYTES = 2 * 1024 * 1024;
export const MAX_NAV_BYTES = 256 * 1024;
export const TAIL_BYTES = 4096;

export type SpawnFn = (cmd: string, args: string[], opts: SpawnOptions) => ChildProcess;

export interface CaseRunDeps {
  spawn: SpawnFn;
  /** Signals the whole process group of `pid`. */
  killGroup: (pid: number, sig: NodeJS.Signals) => void;
  /** Environment the minimal child env is taken from. */
  baseEnv: NodeJS.ProcessEnv;
  /** Time between SIGTERM and SIGKILL, and the cap on waiting for a dead child. */
  graceMs: number;
}

export const defaultDeps: CaseRunDeps = {
  spawn: nodeSpawn as unknown as SpawnFn,
  killGroup: (pid, sig) => {
    try {
      process.kill(-pid, sig);
    } catch {
      /* already gone */
    }
  },
  baseEnv: process.env,
  graceMs: 3000,
};

const PASSTHROUGH = ['PATH', 'HOME', 'USER', 'LANG', 'LC_ALL', 'TZ', 'TMPDIR', 'PLAYWRIGHT_BROWSERS_PATH', 'XDG_RUNTIME_DIR'];

export function minimalEnv(base: NodeJS.ProcessEnv): Record<string, string> {
  const out: Record<string, string> = { CI: '1', NO_COLOR: '1' };
  for (const k of PASSTHROUGH) if (base[k] !== undefined) out[k] = base[k] as string;
  return out;
}

export interface CaseRunContext {
  cfg: ExecutorConfig;
  signal: AbortSignal;
  runId: string;
  emit: EmitEvent;
  /** qa-tool instance that submitted the run ('' = default); picks the Brain Town config. */
  instance?: string;
  /** Called once the run's HTML report was published or dropped (also when the run fails). */
  onReport?: (r: ReportHtml) => void;
  /** Called once the run's evidence video was published or dropped (only when record_video=true). */
  onVideo?: (v: VideoEvidence) => void;
}

export interface ProcResult {
  code: number | null;
  /** Raw (unredacted) tail of stdout. */
  tail: string;
  /** With `capture`: raw stdout / stderr, each cut after `capture` chars. */
  out?: string;
  err?: string;
}

export interface ProcOptions {
  cwd: string;
  env: Record<string, string>;
  secrets: string[];
  /** Keep up to this many chars of raw stdout and of stderr in the result (for parsing). */
  capture?: number;
  /** false: stdout lines are not emitted as events (machine output such as JSON). Default true. */
  emitStdout?: boolean;
}

/** Spawns `cmd args` (argument array, no shell, own process group); lines become redacted events. */
export function runProc(
  deps: Pick<CaseRunDeps, 'spawn' | 'killGroup' | 'graceMs'>,
  ctx: Pick<CaseRunContext, 'signal' | 'emit'>,
  step: string,
  cmd: string,
  args: string[],
  opts: ProcOptions,
): Promise<ProcResult> {
  return new Promise((resolve, reject) => {
    const { signal } = ctx;
    if (signal.aborted) return reject(signal.reason);
    const child = deps.spawn(cmd, args, { cwd: opts.cwd, env: opts.env, detached: true, shell: false, stdio: ['ignore', 'pipe', 'pipe'] });
    let tail = '';
    let capOut = '';
    let capErr = '';
    const cap = opts.capture ?? 0;
    let done = false;
    let killTimer: NodeJS.Timeout | undefined;
    let hardTimer: NodeJS.Timeout | undefined;

    const lineReader = (level: RunEventLevel, isOut: boolean) => {
      let buf = '';
      const quiet = isOut && opts.emitStdout === false;
      const push = (line: string) => {
        if (quiet || line.trim() === '') return;
        ctx.emit(level, step, redactLine(line, opts.secrets));
      };
      return {
        data: (chunk: Buffer | string) => {
          const s = chunk.toString();
          if (isOut) tail = (tail + s).slice(-2 * TAIL_BYTES);
          if (cap > 0) {
            if (isOut && capOut.length < cap) capOut = (capOut + s).slice(0, cap);
            if (!isOut && capErr.length < cap) capErr = (capErr + s).slice(0, cap);
          }
          buf += s;
          const parts = buf.split(/\r?\n/);
          buf = parts.pop() ?? '';
          // A pathological line without newline must not grow without bound.
          if (buf.length > 64 * 1024) {
            push(buf);
            buf = '';
          }
          parts.forEach(push);
        },
        flush: () => {
          if (buf) push(buf);
          buf = '';
        },
      };
    };
    const out = lineReader('info', true);
    const err = lineReader('warn', false);
    child.stdout?.on('data', out.data);
    child.stderr?.on('data', err.data);

    const finish = (fn: () => void) => {
      if (done) return;
      done = true;
      clearTimeout(killTimer);
      clearTimeout(hardTimer);
      signal.removeEventListener('abort', onAbort);
      out.flush();
      err.flush();
      fn();
    };
    const onAbort = () => {
      if (child.pid) deps.killGroup(child.pid, 'SIGTERM');
      killTimer = setTimeout(() => child.pid && deps.killGroup(child.pid, 'SIGKILL'), deps.graceMs);
      // Do not wait forever for a child that ignores SIGKILL's aftermath.
      hardTimer = setTimeout(() => finish(() => reject(signal.reason)), deps.graceMs * 2);
    };
    signal.addEventListener('abort', onAbort, { once: true });

    child.on('error', (e) => finish(() => reject(new Error(`failed to start ${cmd}: ${e.message}`))));
    child.on('close', (code) =>
      finish(() => (signal.aborted ? reject(signal.reason) : resolve({ code, tail, ...(cap > 0 ? { out: capOut, err: capErr } : {}) }))),
    );
  });
}

function lockHash(file: string): string {
  return createHash('sha256').update(fs.readFileSync(file)).digest('hex');
}

/**
 * `npm ci` only when sha256(package-lock.json) differs from node_modules/.qa-lock. Returns the lock hash,
 * or undefined when the repo has no lockfile. Shared by case_run and case_check.
 */
export async function ensureDeps(
  deps: CaseRunDeps,
  ctx: Pick<CaseRunContext, 'signal' | 'emit'>,
  repo: string,
  secrets: string[],
): Promise<string | undefined> {
  const { emit } = ctx;
  const lock = path.join(repo, 'package-lock.json');
  const stamp = path.join(repo, 'node_modules', '.qa-lock');
  if (!fs.existsSync(lock)) return undefined;
  const want = lockHash(lock);
  let have = '';
  try {
    have = fs.readFileSync(stamp, 'utf8').trim();
  } catch {
    /* none yet */
  }
  if (have !== want) {
    emit('info', 'install', 'package-lock.json changed: npm ci');
    const r = await runProc(deps, ctx, 'install', 'npm', ['ci'], { cwd: repo, env: minimalEnv(deps.baseEnv), secrets });
    if (r.code !== 0) {
      emit('error', 'install', `npm ci failed (exit ${r.code})`);
      throw new Error(`npm ci failed (exit ${r.code})`);
    }
    fs.mkdirSync(path.dirname(stamp), { recursive: true });
    fs.writeFileSync(stamp, want);
  } else {
    emit('info', 'install', 'dependencies up to date');
  }
  return want;
}

/** Maps spec paths to Playwright project globs: web -> web-*, api/graphql -> api-graphql, api/rest -> api-rest. */
export function projectsFor(specs: string[]): string[] {
  const p = new Set<string>();
  for (const s of specs) p.add(s.startsWith('tests/web/') ? 'web-*' : s.startsWith('tests/api/graphql/') ? 'api-graphql' : 'api-rest');
  return [...p];
}

/**
 * The automation repo validates VENDOR_E2E_RUN as 3-24 letters/digits and builds its report path
 * from it (.runs/<VENDOR_E2E_RUN>/results.json), so a run id like "run-<uuid>" cannot be used as is.
 * Deterministic, filesystem- and regex-safe key derived from the run id.
 */
export function runKey(runId: string): string {
  const alnum = runId.replace(/[^A-Za-z0-9]/g, '');
  return ('qa' + alnum.slice(-18)).slice(0, 24);
}

/** Reads .runs/<key>/<name> of the repo as JSON, refusing a file outside the repo or over max bytes. */
function readRunJson(repo: string, runId: string, name: string, max: number): { report: unknown; error?: string } {
  const runsDir = path.join(repo, '.runs');
  const file = path.join(runsDir, runId, name);
  let real: string;
  try {
    real = fs.realpathSync(file);
  } catch {
    return { report: null, error: `${name} not found` };
  }
  if (!within(fs.realpathSync(repo), real)) return { report: null, error: `${name} escapes the repo` };
  const st = fs.statSync(real);
  if (!st.isFile()) return { report: null, error: `${name} is not a file` };
  if (st.size > max) return { report: null, error: `${name} exceeds ${max} bytes` };
  try {
    return { report: JSON.parse(fs.readFileSync(real, 'utf8')) };
  } catch {
    return { report: null, error: `${name} is not valid JSON` };
  }
}

function readReport(repo: string, runId: string): { report: unknown; error?: string } {
  return readRunJson(repo, runId, 'results.json', MAX_REPORT_BYTES);
}

function counts(report: unknown, exit: number | null): { passed: number; failed: number; skipped: number } {
  const st = (report as { stats?: Record<string, unknown> } | null)?.stats;
  const num = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : 0);
  if (st && typeof st === 'object') {
    return { passed: num(st.expected) + num(st.flaky), failed: num(st.unexpected), skipped: num(st.skipped) };
  }
  return { passed: 0, failed: exit === 0 ? 0 : 1, skipped: 0 };
}

/** Syncs a remote git repo URL at `ref` into `<repoPool>/_remote/<hash>` for remote workers. */
async function syncRemoteRepo(
  deps: CaseRunDeps,
  ctx: CaseRunContext,
  repoUrl: string,
  repoRef: string,
  subDir: string | undefined,
  gitToken: string | undefined,
  secrets: string[],
): Promise<string> {
  const hash = createHash('sha256').update(repoUrl).digest('hex').slice(0, 16);
  const remoteBase = path.join(ctx.cfg.repoPool, '_remote');
  fs.mkdirSync(remoteBase, { recursive: true });
  const cloneDir = path.join(remoteBase, hash);
  const gitEnv: Record<string, string> = { ...minimalEnv(deps.baseEnv), GIT_TERMINAL_PROMPT: '0' };
  const authArgs = gitToken
    ? ['-c', `http.extraHeader=Authorization: Basic ${Buffer.from(`x-access-token:${gitToken}`).toString('base64')}`]
    : [];
  const gitSecrets = gitToken ? [...secrets, gitToken, Buffer.from(`x-access-token:${gitToken}`).toString('base64')] : secrets;

  if (!fs.existsSync(path.join(cloneDir, '.git'))) {
    ctx.emit('info', 'sync', `cloning remote repo into ${hash}`);
    const c = await runProc(deps, ctx, 'sync', 'git', [...authArgs, 'clone', '--no-checkout', repoUrl, cloneDir], {
      cwd: remoteBase,
      env: gitEnv,
      secrets: gitSecrets,
    });
    if (c.code !== 0) throw new Error(`git clone failed (exit ${c.code})`);
  } else {
    ctx.emit('info', 'sync', `fetching remote repo ${hash}`);
    const f = await runProc(deps, ctx, 'sync', 'git', [...authArgs, 'fetch', '--prune', 'origin'], {
      cwd: cloneDir,
      env: gitEnv,
      secrets: gitSecrets,
    });
    if (f.code !== 0) throw new Error(`git fetch failed (exit ${f.code})`);
  }
  const co = await runProc(deps, ctx, 'sync', 'git', ['checkout', '--force', repoRef], {
    cwd: cloneDir,
    env: gitEnv,
    secrets: gitSecrets,
  });
  if (co.code !== 0) {
    // Try origin/<ref> in case repoRef is a branch name.
    const co2 = await runProc(deps, ctx, 'sync', 'git', ['checkout', '--force', `origin/${repoRef}`], {
      cwd: cloneDir,
      env: gitEnv,
      secrets: gitSecrets,
    });
    if (co2.code !== 0) throw new Error(`git checkout ${repoRef} failed (exit ${co2.code})`);
  }
  const target = subDir ? path.join(cloneDir, subDir) : cloneDir;
  return resolveRepoDir(target, ctx.cfg.repoPool);
}

/**
 * Writes a temporary Playwright config next to playwright.config.ts that forces video: 'on' and,
 * with `videoCursor`, draws a mouse cursor in the recorded pages. Playwright loads the config in
 * every worker process too, which is where the cursor has to be installed.
 */
function writeEvidenceConfig(repo: string, key: string, testResultsDir: string, videoCursor?: string): string {
  const file = path.join(repo, `.qa-evidence-${key}.config.ts`);
  const src = [
    `import base from './playwright.config';`,
    ...(videoCursor
      ? [
          // createRequire works in CommonJS and ESM repos alike, and a failure stays catchable. A
          // static import of the file hangs the ESM loader of older Playwright versions.
          `import { createRequire } from 'node:module';`,
          `try {`,
          `  createRequire(${JSON.stringify(path.join(repo, 'package.json'))})(${JSON.stringify(videoCursor)}).install(${JSON.stringify(repo)});`,
          `} catch {`,
          `  /* recorded without a cursor */`,
          `}`,
        ]
      : []),
    `const cfg: any = (base as any)?.default ?? base;`,
    `const outDir = ${JSON.stringify(testResultsDir)};`,
    `export default {`,
    `  ...cfg,`,
    `  outputDir: outDir,`,
    `  use: { ...(cfg?.use ?? {}), video: 'on' as const },`,
    `  ...(Array.isArray(cfg?.projects) ? { projects: cfg.projects.map((p: any) => ({ ...p, use: { ...(p?.use ?? {}), video: 'on' as const } })) } : {}),`,
    `};`,
    ``,
  ].join('\n');
  fs.writeFileSync(file, src, 'utf8');
  return file;
}

export async function caseRun(
  ctx: CaseRunContext,
  params: CaseRunParams,
  deps: CaseRunDeps = defaultDeps,
): Promise<Record<string, unknown>> {
  const { cfg, emit } = ctx;
  let repo: string;
  let envVars: Record<string, string>;
  const btCfg = cfg.brainTownFor?.(ctx.instance ?? '');
  const bt = btCfg && btCfg.reporter ? btCfg : undefined;
  try {
    // CONFIGURATION_AND_SECRETS.md 7.2: the env sent with the run replaces the file; the host
    // allow-list applies to it exactly as to a file.
    envVars = params.env ? { ...params.env } : loadEnvFile(cfg.envDir, params.env_file);
    checkEnvHosts(envVars, cfg.allowedHosts);
  } catch (e) {
    if (e instanceof CaseError) emit('error', 'validate', e.message);
    throw e;
  }
  const secrets = secretValues(params.env ? runEnvSecretSources(envVars) : envVars)
    .concat(bt && bt.token.length >= 4 ? [bt.token] : [])
    .concat(params.git_token && params.git_token.length >= 4 ? [params.git_token] : []);
  try {
    if (params.repo_dir) {
      // Re-check at run time: the tree may have changed since POST.
      repo = resolveRepoDir(params.repo_dir, cfg.repoPool);
    } else if (params.repo_url && params.repo_ref) {
      repo = await syncRemoteRepo(deps, ctx, params.repo_url, params.repo_ref, params.sub_dir, params.git_token, secrets);
    } else {
      throw new CaseError('params.repo_dir or params.repo_url is required');
    }
    resolveSpecs(repo, params.spec_paths);
  } catch (e) {
    if (e instanceof CaseError) emit('error', 'validate', e.message);
    throw e;
  }
  const envSource = params.env ? `the app's runner env (${Object.keys(envVars).length} variables)` : params.env_file;
  emit('info', 'validate', `case ${params.case_code}${params.repair !== undefined ? ` (repair attempt ${params.repair})` : ''}${params.record_video ? ' (with video evidence)' : ''}: ${params.spec_paths.length} spec(s), env ${envSource}`);

  const want = await ensureDeps(deps, ctx, repo, secrets);
  // The repo pins its own Playwright version, whose browser build may not be in the user's cache
  // (web specs would fail to launch). Run the install on every web run instead of trusting a stamp:
  // the cache can lose that build after the stamp was written (Playwright garbage-collects browser
  // builds whose recorded package path is gone, e.g. a removed worktree), and a stamp would then
  // skip the install forever. `playwright install` is idempotent and returns quickly when the
  // build is already present.
  if (want !== undefined && params.spec_paths.some((sp) => sp.startsWith('tests/web/'))) {
    emit('info', 'install', 'ensuring the Playwright chromium build this repo needs');
    const b = await runProc(deps, ctx, 'install', 'npx', ['playwright', 'install', 'chromium'], { cwd: repo, env: minimalEnv(deps.baseEnv), secrets });
    // A failed install is fatal: the web spec could not launch a browser anyway.
    if (b.code !== 0) {
      emit('error', 'install', `playwright install failed (exit ${b.code})`);
      throw new Error(`playwright install failed (exit ${b.code})`);
    }
  }

  const key = runKey(ctx.runId);
  const runDir = path.join(repo, '.runs', key);
  fs.mkdirSync(runDir, { recursive: true });
  // PLAYWRIGHT_HTML_REPORT.md: the HTML report goes to <runDir>/report, then out of the pool.
  const htmlReport = cfg.report?.enabled === true;
  if (htmlReport) fs.rmSync(path.join(runDir, 'report'), { recursive: true, force: true });
  const recordVideo = params.record_video === true;
  let evidenceConfigFile: string | undefined;
  if (recordVideo) {
    evidenceConfigFile = writeEvidenceConfig(repo, key, path.join(runDir, 'test-results'), cfg.videoCursor);
  }
  const args = [
    'playwright',
    'test',
    ...(evidenceConfigFile ? [`--config=${path.basename(evidenceConfigFile)}`] : []),
    ...params.spec_paths,
    ...projectsFor(params.spec_paths).map((p) => `--project=${p}`),
    '-g',
    params.case_code,
    '--workers=1',
    '--retries=0',
    ...(params.repeat_each !== undefined ? [`--repeat-each=${params.repeat_each}`] : []),
    `--reporter=${['json', 'list', htmlReport ? 'html' : '', cfg.navReporter, bt?.reporter].filter(Boolean).join(',')}`,
  ];
  const navFile = path.join(runDir, 'nav.json');
  fs.rmSync(navFile, { force: true });
  const env = {
    ...minimalEnv(deps.baseEnv),
    ...envVars,
    // Set last: the env file cannot redirect the run.
    PLAYWRIGHT_JSON_OUTPUT_NAME: path.join(runDir, 'results.json'),
    VENDOR_E2E_RUN: key,
    TEST_ENV: 'staging',
    ...(cfg.navReporter ? { QA_NAV_OUTPUT: navFile } : {}),
    ...(htmlReport ? { PLAYWRIGHT_HTML_OUTPUT_DIR: path.join(runDir, 'report'), PLAYWRIGHT_HTML_OPEN: 'never' } : {}),
    // Last, like the others: an env file cannot redirect or silence the reporting.
    ...(bt ? { BRAIN_TOWN_URL: bt.url, BRAIN_TOWN_TOKEN: bt.token, BRAIN_TOWN_ORG: bt.org, BRAIN_TOWN_PRODUCT: productFor(bt, params.env_file) } : {}),
  };
  emit('info', 'run', `npx playwright test ${params.spec_paths.join(' ')} -g ${params.case_code}${params.repeat_each !== undefined ? ` --repeat-each=${params.repeat_each}` : ''}${recordVideo ? ' [video=on]' : ''}`);
  let reportHtml: ReportHtml = { available: false, reason: htmlReport ? 'no report written' : 'disabled' };
  let videoEvidence: VideoEvidence | undefined;
  const publish = () => {
    if (recordVideo) {
      // Stash the .webm before publishReport cleans up <runDir>/test-results.
      stashRunVideo(runDir);
    }
    if (htmlReport && cfg.report) {
      const gate = reportSecretValues(envVars).concat(bt && bt.token.length >= 4 ? [bt.token] : []);
      reportHtml = publishReport(cfg.report, runDir, ctx.runId, ctx.instance ?? '', gate, emit);
    }
    ctx.onReport?.(reportHtml);
    if (recordVideo) {
      if (cfg.report) {
        videoEvidence = publishVideo(cfg.report, runDir, ctx.runId, ctx.instance ?? '', emit);
      } else {
        videoEvidence = { available: false, reason: 'report store disabled' };
      }
      ctx.onVideo?.(videoEvidence);
    }
  };
  let r: ProcResult;
  try {
    r = await runProc(deps, ctx, 'run', 'npx', args, { cwd: repo, env, secrets });
  } catch (e) {
    // Aborted or timed out: whatever report/video was written is still published (or dropped).
    publish();
    throw e;
  } finally {
    if (evidenceConfigFile) {
      try {
        fs.rmSync(evidenceConfigFile, { force: true });
      } catch {
        /* best effort */
      }
    }
  }

  const { report, error: reportError } = readReport(repo, key);
  emit(reportError ? 'warn' : 'info', 'report', reportError ?? 'results.json read');
  // NAVIGATION_MAP.md 3.5: what the run visited; absent or invalid means no `nav` field.
  let nav: unknown;
  if (cfg.navReporter) {
    const n = readRunJson(repo, key, 'nav.json', MAX_NAV_BYTES);
    const ok = n.report !== null && typeof n.report === 'object' && Array.isArray((n.report as { entries?: unknown }).entries);
    if (ok) nav = n.report;
    else emit('warn', 'report', `navigation not recorded: ${n.error ?? 'nav.json has no entries'}`);
  }
  publish();
  const tail = redact(r.tail, secrets).slice(-TAIL_BYTES);
  emit(r.code === 0 ? 'info' : 'warn', 'done', `exit ${r.code}`);
  return {
    exit_code: r.code,
    ...counts(report, r.code),
    report,
    ...(reportError ? { report_error: reportError } : {}),
    ...(nav !== undefined ? { nav } : {}),
    report_html: reportHtml,
    ...(videoEvidence !== undefined ? { video: videoEvidence } : {}),
    tail,
  };
}
