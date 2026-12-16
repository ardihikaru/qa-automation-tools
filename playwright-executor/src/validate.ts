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

const CASE_KEYS = ['repo_dir', 'repo_url', 'repo_ref', 'sub_dir', 'git_token', 'case_code', 'spec_paths', 'env_file', 'repair', 'repeat_each', 'record_video', 'env'];
const CHECK_KEYS = ['repo_dir', 'checks', 'files'];
const REPO_REF_RE = /^[A-Za-z0-9._/-]{1,120}$/;

function checkRepoUrl(v: unknown): string {
  if (typeof v !== 'string' || v.length < 10 || v.length > 512) {
    throw new CaseError('params.repo_url must be an http(s) URL');
  }
  let u: URL;
  try {
    u = new URL(v);
  } catch {
    throw new CaseError('params.repo_url must be a valid http(s) URL');
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') {
    throw new CaseError('params.repo_url must use http or https');
  }
  if (u.username || u.password) {
    throw new CaseError('params.repo_url must not contain credentials');
  }
  return v;
}

function checkSubDir(v: unknown): string {
  if (typeof v !== 'string' || v.length > 200 || v.includes('\\') || v.includes('\0') || v.startsWith('/')) {
    throw new CaseError('params.sub_dir must be a repo-relative path');
  }
  if (v === '') return '';
  const parts = v.split('/');
  if (parts.some((seg) => seg === '' || seg === '.' || seg === '..')) {
    throw new CaseError('params.sub_dir must not contain empty, . or .. segments');
  }
  return v;
}

/** Strict case_run validation: unknown keys are rejected, paths are realpath-confined. */
export function parseCaseParams(p: Record<string, unknown>, env: CaseEnv): { ok: true; value: CaseRunParams } | { ok: false; error: string } {
  const extra = Object.keys(p).filter((k) => !CASE_KEYS.includes(k));
  if (extra.length) return { ok: false, error: `unknown params: ${extra.join(', ')}` };
  try {
    const hasDir = p.repo_dir !== undefined && p.repo_dir !== '';
    const hasUrl = p.repo_url !== undefined && p.repo_url !== '';
    if (!hasDir && !hasUrl) throw new CaseError('params.repo_dir or params.repo_url is required');
    if (hasDir && typeof p.repo_dir !== 'string') throw new CaseError('params.repo_dir must be a string');
    let repoUrl: string | undefined;
    let repoRef: string | undefined;
    let subDir: string | undefined;
    let gitToken: string | undefined;
    if (hasUrl) {
      repoUrl = checkRepoUrl(p.repo_url);
      if (typeof p.repo_ref !== 'string' || !REPO_REF_RE.test(p.repo_ref) || p.repo_ref.includes('..') || p.repo_ref.startsWith('-')) {
        throw new CaseError('params.repo_ref must be a valid git ref or commit SHA');
      }
      repoRef = p.repo_ref;
      if (p.sub_dir !== undefined) subDir = checkSubDir(p.sub_dir);
      if (p.git_token !== undefined) {
        if (typeof p.git_token !== 'string' || p.git_token.length > 512 || /[\r\n\0]/.test(p.git_token)) {
          throw new CaseError('params.git_token must be a single-line string <= 512 chars');
        }
        if (p.git_token !== '') gitToken = p.git_token;
      }
    }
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
    let recordVideo: boolean | undefined;
    if (p.record_video !== undefined) {
      if (typeof p.record_video !== 'boolean') {
        throw new CaseError('params.record_video must be a boolean');
      }
      if (p.record_video) recordVideo = true;
    }
    if (hasDir) {
      const repo = resolveRepoDir(p.repo_dir as string, env.repoPool);
      resolveSpecs(repo, specs);
    }
    return {
      ok: true,
      value: {
        ...(hasDir ? { repo_dir: p.repo_dir as string } : {}),
        ...(repoUrl ? { repo_url: repoUrl, repo_ref: repoRef } : {}),
        ...(subDir ? { sub_dir: subDir } : {}),
        ...(gitToken ? { git_token: gitToken } : {}),
        case_code: p.case_code,
        spec_paths: specs,
        env_file: p.env_file,
        ...(repair !== undefined ? { repair } : {}),
        ...(repeatEach !== undefined ? { repeat_each: repeatEach } : {}),
        ...(recordVideo ? { record_video: true } : {}),
        ...(runEnv ? { env: runEnv } : {}),
      },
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
