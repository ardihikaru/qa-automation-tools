// Run history (docs/designs/RUN_HISTORY.md, ai-backend/internal/api/history.go). Read-only.
import { useEffect, useState } from 'react';
import { api } from '../products/api';
import { errorText, isAbort } from '../knowledge/api';

export interface StepMs {
  step: string;
  ms: number;
}

export interface Build {
  id: string;
  type: 'case_create' | 'case_run' | string;
  status: string;
  error: string;
  product_id: number;
  product_name: string;
  case_code: string;
  epic_code: string;
  batch_id: string;
  pr_url: string;
  outcome: string;
  triggered_by?: string;
  triggered_by_name?: string;
  worker_id?: string;
  worker_name?: string;
  created_at: string;
  started_at: string | null;
  completed_at: string | null;
  queue_ms: number | null;
  active_ms: number | null;
  waiting_ms: number;
  machine_ms: number | null;
  approvals: number;
  runs: number;
  steps: StepMs[];
  /** The job's AI conversation (AI_CONVERSATIONS.md), null when none or archived. */
  conversation_id: number | null;
  /** The latest approval round (HISTORY_ANSWER.md), null when the job never asked. */
  approval: BuildApproval | null;
  /** Immediately preceding job of the same (product_id, case_code, type), else null. */
  linked_from?: string | null;
  /** Immediately following job of the same (product_id, case_code, type), else null. */
  linked_to?: string | null;
  is_blocked?: boolean;
  gaos_fix_sent?: boolean;
  /** CASE_MANUAL_COMPLETE.md §6: the last Set Complete (running, done, failed, interrupted) and who pressed it. */
  manual_complete_state?: string;
  manual_complete_by?: string;
  /** A failed case_create build with a spec and a recorded run: the job page decides whether Set Complete is allowed. */
  manual_complete_candidate?: boolean;
  /** Read-only tokenized GAOS URL recorded when sent to GAOS. */
  gaos_url?: string;
}

export interface BuildApproval {
  external_id: string;
  status: string;
  source: string;
  actor: string;
  answered_by: string;
  answered_at: string | null;
  gaos_created: boolean;
}

export interface BuildSummary {
  count: number;
  completed: number;
  failed: number;
  running: number;
  avg_active_ms: number | null;
  avg_waiting_ms: number | null;
  avg_machine_ms: number | null;
}

export interface Run {
  id: number;
  product_id: number;
  product_name: string;
  source: 'ci' | 'upload' | 'case-run' | 'case-create' | string;
  run_ref: string;
  job_id: string;
  /** PLAYWRIGHT_HTML_REPORT.md section 14: the executor run of a case-run / case-create report ('' otherwise). */
  executor_run_id?: string;
  case_code: string;
  run_index: number | null;
  started_at: string;
  duration_ms: number | null;
  tests: number;
  passed: number;
  failed: number;
  flaky: number;
  skipped: number;
  cases: number;
  outcome: 'pass' | 'fail' | 'skipped' | string;
  case_result?: string | null;
  case_duration_ms?: number | null;
}

export interface RunCase {
  case_code: string;
  epic_code: string;
  known: boolean;
  result: 'pass' | 'fail' | 'skipped' | string;
  duration_ms: number;
  tests: number;
  attempts: number;
}

export type RunDetail = Run & { case_rows: RunCase[] };

export interface RunSummary {
  count: number;
  pass: number;
  fail: number;
  skipped: number;
  avg_duration_ms: number | null;
}

export interface SyncItem {
  id: number;
  product_id: number;
  product_name: string;
  status: 'running' | 'succeeded' | 'failed' | 'skipped';
  trigger: string;
  repo_name: string;
  branch: string;
  commit_sha: string;
  started_at: string;
  finished_at: string | null;
  duration_ms: number | null;
  error: string;
  conversation_id: number | null;
}

export interface HistoryPage<T> {
  items: T[];
  total: number;
  page: number;
  page_size: number;
}

export type Filters = Record<string, string>;

function qs(f: Filters): string {
  const u = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) if (v) u.set(k, v);
  const s = u.toString();
  return s ? `?${s}` : '';
}

export const listBuilds = (f: Filters, signal?: AbortSignal) =>
  api<HistoryPage<Build> & { summary: BuildSummary }>(`/api/history/builds${qs(f)}`, { signal });

export const listRuns = (f: Filters, signal?: AbortSignal) =>
  api<HistoryPage<Run> & { summary: RunSummary; since: string | null }>(`/api/history/runs${qs(f)}`, { signal });

export const getRun = (id: number, signal?: AbortSignal) => api<RunDetail>(`/api/history/runs/${id}`, { signal });

export const listSyncs = (f: Filters, signal?: AbortSignal) => api<HistoryPage<SyncItem>>(`/api/history/syncs${qs(f)}`, { signal });

/** Steps that are a human's time, not the machine's. */
export const WAITING_STEPS = new Set(['approval']);

export const STEP_COLOR: Record<string, string> = {
  prepare: 'bg-slate-400',
  validate: 'bg-slate-400',
  install: 'bg-slate-500',
  generate: 'bg-indigo-500',
  write: 'bg-indigo-300',
  run: 'bg-sky-500',
  repair: 'bg-violet-500',
  report: 'bg-sky-300',
  approval: 'bg-amber-400',
  push: 'bg-emerald-500',
  pr: 'bg-emerald-400',
  done: 'bg-gray-300',
};

export const OUTCOME_CLASS: Record<string, string> = {
  pass: 'badge-success',
  fail: 'badge-error',
  skipped: 'bg-amber-100 text-amber-800',
};

export const SOURCE_LABEL: Record<string, string> = {
  ci: 'CI upload',
  upload: 'Dashboard upload',
  'case-run': 'Run case',
  'case-create': 'Build run',
};

export const DEFAULT_PAGE_SIZE = 10;

// ---- answering a waiting approval (docs/designs/HISTORY_ANSWER.md) ----

/** One open approval of GET /api/history/approvals. */
export interface WaitingApproval {
  external_id: string;
  round: number;
  job_id: string;
  job_type: string;
  job_status: string;
  product_id: number;
  product_name: string;
  case_code: string;
  title: string;
  spec_path: string;
  report: { passed: number; failed: number; skipped: number } | null;
  gaos_created: boolean;
  /** The answer will also be sent to GAOS. */
  relay: boolean;
  created_at: string;
  waiting_ms: number;
}

export const listWaitingApprovals = (product: string | undefined, signal?: AbortSignal) =>
  api<{ items: WaitingApproval[]; can_answer: boolean }>(`/api/history/approvals${product ? `?product=${encodeURIComponent(product)}` : ''}`, { signal });

export type Decision = 'approve' | 'reject' | 'changes';

export interface AnswerResult {
  status: string;
  delivered: 'gaos' | 'local';
  note?: string;
}

/** Answers from the run history: relayed to GAOS when the item exists there. */
export const answerFromHistory = (jobId: string, externalId: string, decision: Decision, text: string) =>
  api<AnswerResult>(`/api/jobs/${encodeURIComponent(jobId)}/approval`, {
    method: 'POST',
    body: JSON.stringify({ decision, via: 'history', external_id: externalId, ...(text ? { text } : {}) }),
  });

/** Where an answer came from (case_approvals.answer_source); old rows fall back to answered_by. */
export const ANSWER_SOURCE_LABEL: Record<string, string> = {
  gaos: 'GAOS',
  'qa-tool:history': 'the QA tools (run history)',
  'qa-tool:job-page': 'the QA tools (job page)',
  'qa-tool:learning': 'the QA tools (learning page)',
  system: 'expiry',
};

export function answerSourceLabel(source: string | undefined, answeredBy?: string) {
  if (source && ANSWER_SOURCE_LABEL[source]) return ANSWER_SOURCE_LABEL[source];
  if (answeredBy === 'dashboard') return 'the QA tools';
  if (answeredBy === 'gaos') return 'GAOS';
  if (answeredBy === 'system') return 'expiry';
  return '';
}

/** A row's product for the Product column: its name, else "Product 7", else a dash. */
export const productLabel = (name: string, id: number | null | undefined) => name || (id ? `Product ${id}` : '–');

/** "1 run", "3 runs". */
export const plural = (n: number, noun: string) => `${n.toLocaleString()} ${noun}${n === 1 ? '' : 's'}`;

export interface TabProps {
  filters: Filters;
  setFilter: (key: string, value: string) => void;
  refreshKey: number;
}

/** Loads one list for the current filters; aborts on change. */
export function useHistoryList<T>(load: (f: Filters, s: AbortSignal) => Promise<T>, filters: Filters, refreshKey: number) {
  const [data, setData] = useState<T | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [retry, setRetry] = useState(0);
  const key = JSON.stringify(filters);
  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setError(null);
    load(JSON.parse(key) as Filters, ac.signal)
      .then((d) => setData(d))
      .catch((e) => {
        if (!isAbort(e) && !ac.signal.aborted) setError(errorText(e, 'Could not load the history'));
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [load, key, refreshKey, retry]);
  return { data, error, loading, retry: () => setRetry((n) => n + 1) };
}

