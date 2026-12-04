import {
  CASE_CODE_RE,
  CaseError,
  checkFileShape,
  checkSpecShape,
  ENV_FILE_RE,
  listEnvFiles,
  MAX_CHECK_FILES,
  MAX_SPECS,
  resolveCheckFiles,
  resolveRepoDir,
  resolveSpecs,
} from './caseFs';
import { parseRunEnv } from './runEnv';
import { CaseCheckParams, CaseRunParams, CHECK_NAMES, CheckName, RUN_TYPES, RunParams, RunType } from './types';

export interface RunRequest {
  job_id: string;
  type: RunType;
  /** CaseRunParams for case_run, CaseCheckParams for case_check. */
  params: RunParams;
}

/** Where case_run / case_check params are checked against the filesystem. */
export interface CaseEnv {
  repoPool: string;
  envDir: string;
}

const CASE_KEYS = ['repo_dir', 'case_code', 'spec_paths', 'env_file', 'repair', 'repeat_each', 'env'];
const CHECK_KEYS = ['repo_dir', 'checks', 'files'];

/** Strict case_run validation: unknown keys are rejected, paths are realpath-confined. */
export function parseCaseParams(p: Record<string, unknown>, env: CaseEnv): { ok: true; value: CaseRunParams } | { ok: false; error: string } {
  const extra = Object.keys(p).filter((k) => !CASE_KEYS.includes(k));
  if (extra.length) return { ok: false, error: `unknown params: ${extra.join(', ')}` };
  try {
    if (typeof p.repo_dir !== 'string') throw new CaseError('params.repo_dir must be a string');
    if (typeof p.case_code !== 'string' || !CASE_CODE_RE.test(p.case_code)) throw new CaseError('params.case_code must match ^TC-[A-Z0-9]+-[0-9]{3,4}$');
    if (!Array.isArray(p.spec_paths) || p.spec_paths.length < 1 || p.spec_paths.length > MAX_SPECS) {
      throw new CaseError(`params.spec_paths must be an array of 1..${MAX_SPECS} paths`);
    }
    const specs = p.spec_paths.map(checkSpecShape);
    if (new Set(specs).size !== specs.length) throw new CaseError('params.spec_paths has duplicates');
    // With params.env the file is not read, so it need not exist (its name still maps the product).
    const runEnv = p.env !== undefined ? parseRunEnv(p.env) : undefined;
    if (typeof p.env_file !== 'string' || !ENV_FILE_RE.test(p.env_file) || (!runEnv && !listEnvFiles(env.envDir).includes(p.env_file))) {
      throw new CaseError('params.env_file must be the name of an env file in EXECUTOR_ENV_DIR');
    }
    let repair: number | undefined;
    if (p.repair !== undefined) {
      if (typeof p.repair !== 'number' || !Number.isInteger(p.repair) || p.repair < 0 || p.repair > 99) {
        throw new CaseError('params.repair must be an integer in [0, 99]');
      }
      repair = p.repair;
    }
    let repeatEach: number | undefined;
    if (p.repeat_each !== undefined) {
      if (typeof p.repeat_each !== 'number' || !Number.isInteger(p.repeat_each) || p.repeat_each < 1 || p.repeat_each > 3) {
        throw new CaseError('params.repeat_each must be an integer in [1, 3]');
      }
      repeatEach = p.repeat_each;
    }
    const repo = resolveRepoDir(p.repo_dir, env.repoPool);
    resolveSpecs(repo, specs);
    return {
      ok: true,
      value: { repo_dir: p.repo_dir, case_code: p.case_code, spec_paths: specs, env_file: p.env_file, ...(repair !== undefined ? { repair } : {}), ...(repeatEach !== undefined ? { repeat_each: repeatEach } : {}), ...(runEnv ? { env: runEnv } : {}) },
    };
  } catch (e) {
    if (e instanceof CaseError) return { ok: false, error: e.message };
    throw e;
  }
}

/** Whole-project checks: the only ones that may run with an empty `files`. */
const NO_FILE_CHECKS: readonly CheckName[] = ['typecheck', 'catalog'];

/** Strict case_check validation: unknown keys are rejected, files are realpath-confined to repo_dir. */
export function parseCheckParams(p: Record<string, unknown>, env: CaseEnv): { ok: true; value: CaseCheckParams } | { ok: false; error: string } {
  const extra = Object.keys(p).filter((k) => !CHECK_KEYS.includes(k));
  if (extra.length) return { ok: false, error: `unknown params: ${extra.join(', ')}` };
  try {
    if (typeof p.repo_dir !== 'string') throw new CaseError('params.repo_dir must be a string');
    if (!Array.isArray(p.checks) || p.checks.length < 1) throw new CaseError(`params.checks must be a non-empty array of ${CHECK_NAMES.join(', ')}`);
    for (const c of p.checks) {
      if (typeof c !== 'string' || !(CHECK_NAMES as readonly string[]).includes(c)) throw new CaseError(`params.checks entries must be one of ${CHECK_NAMES.join(', ')}`);
    }
    if (new Set(p.checks).size !== p.checks.length) throw new CaseError('params.checks has duplicates');
    // Stored (and run) in the fixed order, whatever order the request used.
    const checks = CHECK_NAMES.filter((c) => (p.checks as string[]).includes(c));
    if (!Array.isArray(p.files) || p.files.length > MAX_CHECK_FILES) throw new CaseError(`params.files must be an array of 0..${MAX_CHECK_FILES} paths`);
    const files = p.files.map(checkFileShape);
    if (new Set(files).size !== files.length) throw new CaseError('params.files has duplicates');
    if (files.length === 0 && !(checks.length === 1 && NO_FILE_CHECKS.includes(checks[0]))) {
      throw new CaseError('params.files may be empty only when checks is exactly ["typecheck"] or ["catalog"]');
    }
    const repo = resolveRepoDir(p.repo_dir, env.repoPool);
    resolveCheckFiles(repo, files);
    return { ok: true, value: { repo_dir: p.repo_dir, checks, files } };
  } catch (e) {
    if (e instanceof CaseError) return { ok: false, error: e.message };
    throw e;
  }
}

export type Parsed = { ok: true; value: RunRequest } | { ok: false; error: string };

/** Validates a POST /v1/runs body (`case_run` or `case_check`); params are strict and path-confined. */
export function parseRunRequest(body: unknown, caseEnv?: CaseEnv): Parsed {
  if (!body || typeof body !== 'object' || Array.isArray(body)) {
    return { ok: false, error: 'body must be a JSON object' };
  }
  const b = body as Record<string, unknown>;

  const type = b.type;
  if (typeof type !== 'string' || !RUN_TYPES.includes(type as RunType)) {
    return { ok: false, error: `type must be one of ${RUN_TYPES.join(', ')}` };
  }

  const jobId = b.job_id ?? '';
  if (typeof jobId !== 'string' || jobId.length > 128) {
    return { ok: false, error: 'job_id must be a string of at most 128 chars' };
  }

  if (!caseEnv) return { ok: false, error: `${type} is not configured` };
  if (!b.params || typeof b.params !== 'object' || Array.isArray(b.params)) return { ok: false, error: 'params must be an object' };
  const p = b.params as Record<string, unknown>;
  const c = type === 'case_check' ? parseCheckParams(p, caseEnv) : parseCaseParams(p, caseEnv);
  return c.ok ? { ok: true, value: { job_id: jobId, type: type as RunType, params: c.value } } : c;
}
