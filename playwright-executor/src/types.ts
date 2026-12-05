import type { ReportHtml } from './reports';

export type RunType = 'case_run' | 'case_check';
export type RunStatus = 'queued' | 'running' | 'completed' | 'failed';

/** case_run params (validated in validate.ts, nothing else is accepted). */
export interface CaseRunParams {
  repo_dir: string;
  case_code: string;
  spec_paths: string[];
  env_file: string;
  repair?: number;
  /** Optional 1..3: `--repeat-each=<n>` (absent means Playwright's default of 1). */
  repeat_each?: number;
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
  created_at: string;
  started_at?: string;
  completed_at?: string;
  duration_ms?: number;
}

export const RUN_TYPES: readonly RunType[] = ['case_run', 'case_check'];
