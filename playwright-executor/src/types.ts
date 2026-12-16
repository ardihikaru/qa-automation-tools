import type { ReportHtml, VideoEvidence } from './reports';

export type RunType = 'case_run' | 'case_check';
export type RunStatus = 'queued' | 'running' | 'completed' | 'failed';

/** case_run params (validated in validate.ts, nothing else is accepted). */
export interface CaseRunParams {
  /** Local repo path (required for local worker; omitted when repo_url is used on a remote worker). */
  repo_dir?: string;
  /** Remote worker mode: git clone URL to sync into EXECUTOR_REPO_POOL/_remote/. */
  repo_url?: string;
  /** Remote worker mode: git commit SHA or branch/tag ref to check out. */
  repo_ref?: string;
  /** Optional subdirectory inside the cloned repo holding playwright.config.ts. */
  sub_dir?: string;
  /** Optional short-lived git read token for private repos (never logged or returned by GET /v1/runs). */
  git_token?: string;
  case_code: string;
  spec_paths: string[];
  env_file: string;
  repair?: number;
  /** Optional 1..3: `--repeat-each=<n>` (absent means Playwright's default of 1). */
  repeat_each?: number;
  /** When true, overrides Playwright video mode to 'on' and publishes evidence.webm for backend pickup. */
  record_video?: boolean;
  /** The product's runner env sent by the backend; when present the env file is not read. Never returned by GET /v1/runs. */
  env?: Record<string, string>;
}

/** case_check checks, in the fixed order they run in. */
export const CHECK_NAMES = ['typecheck', 'lint', 'format', 'catalog'] as const;
export type CheckName = (typeof CHECK_NAMES)[number];

/** case_check params (validated in validate.ts, nothing else is accepted). */
export interface CaseCheckParams {
  repo_dir: string;
  /** Non-empty, no duplicates, stored in CHECK_NAMES order. */
  checks: CheckName[];
  /** 0..MAX_CHECK_FILES repo-relative existing files (lint/format run on these only). */
  files: string[];
}

export type RunParams = CaseRunParams | CaseCheckParams;

export type RunEventLevel = 'info' | 'warn' | 'error';

/** One progress line. `n` is monotonic per run, starting at 1. */
export interface RunEvent {
  n: number;
  at: string;
  level: RunEventLevel;
  step: string;
  message: string;
}

export const EVENT_RING = 500;

export interface RunRecord {
  id: string;
  job_id: string;
  type: RunType;
  params: RunParams;
  /** Name of the qa-tool instance whose token submitted the run ('' = default). Never the token. */
  instance?: string;
  status: RunStatus;
  /** Ring of the last {@link EVENT_RING} events. GET ?since=n returns only n > since. */
  events: RunEvent[];
  result?: Record<string, unknown>;
  error?: string;
  /** case_run: the HTML report of the run, set when the run ended (also for a failed or aborted run). */
  report_html?: ReportHtml;
  /** case_run (record_video=true): recorded .webm video status, set when the run ended. */
  video?: VideoEvidence;
  created_at: string;
  started_at?: string;
  completed_at?: string;
  duration_ms?: number;
}

export const RUN_TYPES: readonly RunType[] = ['case_run', 'case_check'];
