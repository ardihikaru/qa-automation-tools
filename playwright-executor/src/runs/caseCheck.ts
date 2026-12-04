/**
 * case_check: static checks of an automation repo clone (type check, lint, format, catalog) on the
 * files a case automation job wrote, as child processes.
 *
 * Same process rules as case_run (argument arrays, no shell, own process group, minimal env), but no
 * env file is loaded and no browser is involved. The mobile project, `eslint .` and `prettier --check .`
 * are never run: lint and format only ever get the validated file list.
 */
import * as path from 'path';
import { CaseError, resolveCheckFiles, resolveRepoDir } from '../caseFs';
import { ExecutorConfig } from '../config';
import { EmitEvent } from '../queue';
import { redact, redactLine } from '../redact';
import { CaseCheckParams, CHECK_NAMES, CheckName } from '../types';
import { CaseRunDeps, defaultDeps, ensureDeps, minimalEnv, runProc, TAIL_BYTES } from './caseRun';

export const MAX_CHECK_ERRORS = 100;
/** Raw output kept per stream for parsing (eslint's JSON report included). */
export const CHECK_CAPTURE = 4 * 1024 * 1024;
/** Output lines reported as errors when a failing check printed nothing parsable. */
const FALLBACK_LINES = 20;

export interface CheckResult {
  name: CheckName;
  ok: boolean;
  /** `<file>(<line>): <code> <message>`, redacted, at most MAX_CHECK_ERRORS. */
  errors: string[];
  /** Last 4 KiB of the check's redacted output. */
  tail: string;
}

export interface CaseCheckContext {
  cfg: ExecutorConfig;
  signal: AbortSignal;
  runId: string;
  emit: EmitEvent;
}

/** The argv of one check: always `cmd` + argument array, never a shell string. */
export function checkCommand(name: CheckName, files: string[]): { cmd: string; args: string[] } {
  switch (name) {
    case 'typecheck':
      return { cmd: 'npx', args: ['tsc', '--noEmit', '-p', 'tsconfig.json'] };
    case 'lint':
      // JSON is the one formatter every ESLint version ships (v9 dropped unix/compact).
      return { cmd: 'npx', args: ['eslint', '--format', 'json', ...files] };
    case 'format':
      return { cmd: 'npx', args: ['prettier', '--check', ...files] };
    case 'catalog':
      return { cmd: 'npm', args: ['run', 'catalog'] };
  }
}

const oneLine = (s: string) => s.replace(/\s+/g, ' ').trim();

/** Repo-relative `/` path for a file name a tool printed (absolute or relative). */
function relFile(repo: string, f: string): string {
  const abs = path.isAbsolute(f) ? f : path.join(repo, f);
  const rel = path.relative(repo, abs);
  return (rel.startsWith('..') || path.isAbsolute(rel) ? f : rel).split(path.sep).join('/');
}

/** `src/a.ts(12,5): error TS2322: msg` -> `src/a.ts(12): TS2322 msg`; global `error TS5083: msg` -> `tsconfig.json(0): …`. */
export function parseTsc(output: string, repo: string): string[] {
  const out: string[] = [];
  for (const raw of output.split(/\r?\n/)) {
    const line = raw.trimEnd();
    const m = /^(.+?)\((\d+),(\d+)\): error (TS\d+): (.*)$/.exec(line);
    if (m) {
      out.push(`${relFile(repo, m[1])}(${m[2]}): ${m[4]} ${oneLine(m[5])}`);
      continue;
    }
    const g = /^error (TS\d+): (.*)$/.exec(line);
    if (g) out.push(`tsconfig.json(0): ${g[1]} ${oneLine(g[2])}`);
  }
  return out;
}

interface EslintMessage {
  ruleId?: string | null;
  severity?: number;
  message?: string;
  line?: number;
  fatal?: boolean;
}

/** ESLint `--format json` report -> one string per error (severity 2); warnings are not errors. null if not a report. */
export function parseEslintJson(output: string, repo: string): string[] | null {
  let report: unknown;
  try {
    report = JSON.parse(output);
  } catch {
    return null;
  }
  if (!Array.isArray(report)) return null;
  const out: string[] = [];
  for (const file of report as Array<{ filePath?: unknown; messages?: unknown }>) {
    if (!file || typeof file.filePath !== 'string' || !Array.isArray(file.messages)) continue;
    const rel = relFile(repo, file.filePath);
    for (const m of file.messages as EslintMessage[]) {
      if (!m || (m.severity !== 2 && !m.fatal)) continue;
      const line = typeof m.line === 'number' && Number.isInteger(m.line) ? m.line : 0;
      const code = typeof m.ruleId === 'string' && m.ruleId ? m.ruleId : m.fatal ? 'parse-error' : 'eslint';
      out.push(`${rel}(${line}): ${code} ${oneLine(String(m.message ?? ''))}`);
    }
  }
  return out;
}

/** Prettier `--check`: `[warn] <file>` -> `<file>(0): prettier not formatted`; `[error] <file>: <msg> (l:c)` -> a syntax error. */
export function parsePrettier(output: string, repo: string): string[] {
  const out: string[] = [];
  for (const raw of output.split(/\r?\n/)) {
    const line = raw.trim();
    const w = /^\[warn\] (.+)$/.exec(line);
    if (w) {
      const f = w[1].trim();
      if (/^Code style issues/i.test(f) || /Run Prettier with --write/i.test(f)) continue;
      out.push(`${relFile(repo, f)}(0): prettier not formatted`);
      continue;
    }
    const e = /^\[error\] ([^:\s][^:]*): (.*?)(?: \((\d+):\d+\))?$/.exec(line);
    if (e) out.push(`${relFile(repo, e[1])}(${e[3] ?? 0}): prettier ${oneLine(e[2])}`);
  }
  return out;
}

/** Last non-empty output lines, for a failing check without a parsable error. */
function fallbackErrors(name: CheckName, output: string): string[] {
  return output
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean)
    .slice(-FALLBACK_LINES)
    .map((l) => `${name}(0): ${name} ${l}`);
}

async function runCheck(
  name: CheckName,
  files: string[],
  repo: string,
  ctx: CaseCheckContext,
  deps: CaseRunDeps,
): Promise<CheckResult> {
  const { cmd, args } = checkCommand(name, files);
  ctx.emit('info', name, `${cmd} ${args.join(' ')}`);
  const r = await runProc(deps, ctx, name, cmd, args, {
    cwd: repo,
    env: minimalEnv(deps.baseEnv),
    secrets: [],
    capture: CHECK_CAPTURE,
    // ESLint's stdout is one JSON report, not lines worth an event each.
    emitStdout: name !== 'lint',
  });
  const out = r.out ?? '';
  const err = r.err ?? '';
  let errors: string[];
  let tailSrc = `${out}${out && err ? '\n' : ''}${err}`;
  if (name === 'typecheck') errors = parseTsc(out + '\n' + err, repo);
  else if (name === 'format') errors = parsePrettier(out + '\n' + err, repo);
  else if (name === 'lint') {
    const parsed = parseEslintJson(out, repo);
    errors = parsed ?? [];
    // The tail shows the normalised errors, not the raw JSON (which also embeds file sources).
    if (parsed) tailSrc = [...parsed, err].filter(Boolean).join('\n');
  } else errors = [];
  const ok = r.code === 0;
  if (!ok && errors.length === 0) errors = fallbackErrors(name, tailSrc);
  const result: CheckResult = {
    name,
    ok,
    errors: errors.slice(0, MAX_CHECK_ERRORS).map((e) => redactLine(e, [])),
    tail: redact(tailSrc.slice(-2 * TAIL_BYTES), []).slice(-TAIL_BYTES),
  };
  ctx.emit(ok ? 'info' : 'warn', name, ok ? `${name}: ok` : `${name}: failed (exit ${r.code}, ${errors.length} error(s))`);
  return result;
}

export async function caseCheck(ctx: CaseCheckContext, params: CaseCheckParams, deps: CaseRunDeps = defaultDeps): Promise<Record<string, unknown>> {
  const { cfg, emit } = ctx;
  let repo: string;
  try {
    // Re-check at run time: the tree may have changed since POST.
    repo = resolveRepoDir(params.repo_dir, cfg.repoPool);
    resolveCheckFiles(repo, params.files);
  } catch (e) {
    if (e instanceof CaseError) emit('error', 'validate', e.message);
    throw e;
  }
  const checks = CHECK_NAMES.filter((c) => params.checks.includes(c));
  emit('info', 'validate', `checks ${checks.join(', ')} on ${params.files.length} file(s)`);
  await ensureDeps(deps, ctx, repo, []);

  const results: CheckResult[] = [];
  for (const name of checks) results.push(await runCheck(name, params.files, repo, ctx, deps));
  const exit = results.every((c) => c.ok) ? 0 : 1;
  emit(exit === 0 ? 'info' : 'warn', 'done', `exit ${exit}`);
  return { exit_code: exit, checks: results };
}
