import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useLocation, useParams } from 'react-router-dom';
import { ArrowDown, ArrowLeft, ArrowRight, Ban, Check, Copy, Download, ExternalLink, GitBranch, GitPullRequest, Hourglass, MessageSquareWarning, Send, X } from 'lucide-react';
import SubmitButton from '../components/SubmitButton';
import { useToast } from '../components/Toast';
import { usePageHeader } from '../components/pageHeader';
import {
  ApiError,
  ApprovalDecision,
  CaseJobRow,
  JobApproval,
  JobEvent,
  JobEvents,
  JobReport,
  JobReportHtml,
  jobReportUrl,
  answerApproval,
  entityHref,
  errorText,
  getJob,
  getJobEvents,
  getJobGaosFix,
  getProductGaosStatus,
  JobGaosFixState,
  listCaseJobHistory,
  triggerJobGaosFix,
  JobInfo,
  JobAgent,
  isAbort,
  isTerminalJob,
} from './knowledge/api';
import { JOB_CHIP_CLASS, jobChipStatus, jobHref } from './knowledge/CaseAutomation';
import JobConversationCard from './conversations/JobConversationCard';
import ManualCompleteCard from './ManualCompleteCard';
import { AgentApprovalDetails, AgentCard } from './CaseAgentPanels';
import { answerSourceLabel } from './history/api';
import JobHistory from './knowledge/JobHistory';
import { formatElapsed, formatInZone, useSystemTimezone } from '../lib/time';
import { AI_OFF_HINT, useAiEnabled } from '../lib/ai';
import { analyzeBlocker, buildBlockedPromptMarkdown } from './blockedAdvice';

const POLL_MS = 2000;
const AFTER_TERMINAL_MS = 30_000;
const MAX_EVENTS = 2000;

const LEVEL_CLASS: Record<string, string> = {
  error: 'text-red-700 bg-red-50',
  warn: 'text-amber-800 bg-amber-50',
  warning: 'text-amber-800 bg-amber-50',
  info: 'text-gray-800',
  debug: 'text-gray-500',
};
const STEP_CLASS = 'bg-gray-100 text-gray-700';
/** v2 steps (CASE_AUTOMATION_AGENT.md section 7.2); v1 steps keep STEP_CLASS. */
const V2_STEP_CLASS: Record<string, string> = {
  context: 'bg-slate-200 text-slate-800',
  slice: 'bg-blue-100 text-blue-800',
  review: 'bg-violet-100 text-violet-800',
  check: 'bg-teal-100 text-teal-800',
  catalog: 'bg-indigo-100 text-indigo-800',
  blocked: 'bg-red-600 text-white font-semibold',
};
const BLOCKED_STEP = 'blocked';

/** "waiting for job <id> of this product" / "waited too long for job <id>" (decision 10): the id, else null. */
const WAIT_RE = /^(waiting for job |waited too long for job )(\S+?)( of this product)?$/;

/** The last BLOCKED reason (an error event at step blocked), or null. */
function blockedReason(events: JobEvent[]): string | null {
  for (let i = events.length - 1; i >= 0; i--) if (events[i].step === BLOCKED_STEP && (events[i].level ?? '').toLowerCase() === 'error') return events[i].message ?? '';
  return null;
}

/** The job this one queues behind, while its last event is the waiting event. */
function waitingFor(events: JobEvent[]): string | null {
  const last = events[events.length - 1];
  if (!last || last.step !== 'prepare' || !last.message?.startsWith('waiting for job ')) return null;
  return WAIT_RE.exec(last.message)?.[2] ?? null;
}

const fmtTime = (at?: string) => {
  if (!at) return '';
  const d = new Date(at);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleTimeString([], { hour12: false });
};

const safeUrl = (u?: string) => (u && (/^https?:\/\//i.test(u) || u.startsWith('/app/ro/')) ? u : null);

/** Extract the latest GAOS read-only link recorded on a gaos_fix timeline event, if any. */
function gaosFixUrlFromEvents(events: JobEvent[]): string | null {
  for (let i = events.length - 1; i >= 0; i--) {
    if (events[i].step !== 'gaos_fix') continue;
    const msg = events[i].message ?? '';
    for (const part of msg.split(/\s+/)) {
      const cleaned = part.replace(/[.,;)]+$/, '');
      if (safeUrl(cleaned)) return cleaned;
    }
  }
  return null;
}

/** Report counts from the structured field, else from "N passed / N failed / N skipped" in the run events. */
function reportFrom(r: JobReport | null | undefined, events: JobEvent[]): JobReport | null {
  if (r && (r.passed !== undefined || r.failed !== undefined || r.skipped !== undefined)) return r;
  for (let i = events.length - 1; i >= 0; i--) {
    const m = events[i].message ?? '';
    if (!/\b(passed|failed|skipped)\b/i.test(m) || !/\d/.test(m)) continue;
    const num = (w: string) => {
      const x = new RegExp(`(\\d+)\\s+${w}`, 'i').exec(m);
      return x ? Number(x[1]) : undefined;
    };
    const out = { passed: num('passed'), failed: num('failed'), skipped: num('skipped') };
    if (out.passed !== undefined || out.failed !== undefined || out.skipped !== undefined) return out;
  }
  return null;
}

const SPEC_PATH_RE = /[\w./-]+\.spec\.ts/;

export default function JobView() {
  const { id = '' } = useParams();
  const loc = useLocation();
  const hint = (loc.state ?? {}) as { pid?: number; code?: string };
  const toast = useToast();

  const [events, setEvents] = useState<JobEvent[]>([]);
  const [meta, setMeta] = useState<Omit<JobEvents, 'events'>>({});
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [fatal, setFatal] = useState(false);
  const [settledAt, setSettledAt] = useState<number | null>(null);
  const [poll, setPoll] = useState(0); // bump to restart polling (after an answer)

  const seqRef = useRef(0);
  const terminalSince = useRef<number | null>(null);

  // Reset when the job changes.
  useEffect(() => {
    seqRef.current = 0;
    terminalSince.current = null;
    setEvents([]);
    setMeta({});
    setLoaded(false);
    setError(null);
    setFatal(false);
    setSettledAt(null);
  }, [id]);

  useEffect(() => {
    if (!id) return;
    const ac = new AbortController();
    let timer: number | undefined;
    terminalSince.current = null;
    setSettledAt(null);

    const tick = async () => {
      try {
        const r = await getJobEvents(id, seqRef.current, ac.signal);
        if (ac.signal.aborted) return;
        const fresh = r.events.filter((e) => typeof e?.seq === 'number' && e.seq > seqRef.current);
        if (fresh.length) {
          seqRef.current = Math.max(seqRef.current, ...fresh.map((e) => e.seq));
          setEvents((cur) => [...cur, ...fresh].slice(-MAX_EVENTS));
        }
        const { events: _drop, ...rest } = r;
        void _drop;
        setMeta((cur) => ({ ...cur, ...rest }));
        setError(null);
        setLoaded(true);
        if (isTerminalJob(r.status)) {
          if (terminalSince.current === null) terminalSince.current = Date.now();
          if (Date.now() - terminalSince.current >= AFTER_TERMINAL_MS) {
            setSettledAt(Date.now());
            return; // stop polling
          }
        } else {
          terminalSince.current = null;
        }
      } catch (e) {
        if (ac.signal.aborted || isAbort(e)) return;
        if (e instanceof ApiError && (e.status === 404 || e.status === 403)) {
          setError(e.status === 404 ? 'This job does not exist.' : 'You are not allowed to see this job.');
          setFatal(true);
          setLoaded(true);
          return;
        }
        setError(errorText(e, 'Could not load the job'));
      }
      timer = window.setTimeout(tick, POLL_MS);
    };
    tick();
    return () => {
      ac.abort();
      window.clearTimeout(timer);
    };
  }, [id, poll]);

  const tz = useSystemTimezone();
  const [info, setInfo] = useState<JobInfo | null>(null);
  const [now, setNow] = useState(() => Date.now());

  // Timing and case link from GET /api/jobs/{id}; reloaded when the status changes.
  useEffect(() => {
    if (!id) return;
    const ac = new AbortController();
    getJob(id, ac.signal)
      .then((j) => !ac.signal.aborted && setInfo(j))
      .catch(() => undefined);
    return () => ac.abort();
  }, [id, meta.status]);
  useEffect(() => setInfo(null), [id]);

  const code = info?.case_code ?? meta.case_code ?? hint.code;
  const pid = info?.product_id ?? meta.product_id ?? hint.pid;
  const startedAt = info?.started_at ?? null;
  const endedAt = info?.completed_at ?? null;
  const running = !isTerminalJob(meta.status ?? info?.status) && !!(info?.started_at ?? info?.created_at);
  useEffect(() => {
    if (!running) return;
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [running]);
  const startMs = Date.parse(info?.started_at ?? info?.created_at ?? '');
  const elapsedMs = running && !Number.isNaN(startMs) ? Math.max(0, now - startMs) : (info?.elapsed_ms ?? info?.duration_ms ?? null);
  const status = jobChipStatus(meta.status ?? (loaded ? 'unknown' : 'loading'), meta.outcome);
  const terminal = isTerminalJob(meta.status);
  const caseHref = pid !== undefined && code ? entityHref(pid, 'test_case', code) : null;

  usePageHeader({
    title: `Job #${id}`,
    crumbs: [{ label: 'Products', to: '/products' }, ...(caseHref && code ? [{ label: code, to: caseHref }] : [])],
  });

  const spec = useMemo(() => {
    if (meta.spec?.content || meta.spec?.path) return meta.spec;
    const w = [...events].reverse().find((e) => e.step === 'write');
    const path = w?.message ? SPEC_PATH_RE.exec(w.message)?.[0] : undefined;
    return path ? { path, content: undefined } : null;
  }, [meta.spec, events]);
  const report = useMemo(() => reportFrom(meta.report, events), [meta.report, events]);
  const prUrl = safeUrl(meta.pr_url ?? meta.draft_pr_url);
  const agent: JobAgent | null = meta.agent && meta.agent.version >= 2 ? meta.agent : null;
  const blocked = useMemo(() => (agent || meta.phase === BLOCKED_STEP ? blockedReason(events) : null), [agent, meta.phase, events]);
  const blockedCtx = useMemo(
    () =>
      blocked === null
        ? null
        : {
            jobId: id,
            jobUrl: typeof window !== 'undefined' ? window.location.href : undefined,
            caseCode: meta.case_code ?? hint.code,
            productId: meta.product_id ?? hint.pid,
            branch: meta.branch,
            prUrl: prUrl ?? undefined,
            blockedReason: blocked,
            events,
            agent,
          },
    [blocked, id, meta.case_code, hint.code, meta.product_id, hint.pid, meta.branch, prUrl, events, agent],
  );
  const blockedAdvice = useMemo(() => (blockedCtx ? analyzeBlocker(blockedCtx) : null), [blockedCtx]);
  const blockedPrompt = useMemo(() => (blockedCtx ? buildBlockedPromptMarkdown(blockedCtx) : null), [blockedCtx]);
  const [copiedPrompt, setCopiedPrompt] = useState(false);
  const downloadBlockedPrompt = useCallback(() => {
    if (!blockedPrompt) return;
    const blob = new Blob([blockedPrompt.markdown], { type: 'text/markdown;charset=utf-8' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = blockedPrompt.filename;
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(url);
  }, [blockedPrompt]);
  const copyBlockedPrompt = useCallback(async () => {
    if (!blockedPrompt) return;
    try {
      await navigator.clipboard.writeText(blockedPrompt.markdown);
      setCopiedPrompt(true);
      toast.success('AI prompt copied to clipboard');
      window.setTimeout(() => setCopiedPrompt(false), 2000);
    } catch {
      toast.error('Could not copy prompt — use Download AI Prompt (.md) instead');
    }
  }, [blockedPrompt, toast]);

  // GAOS fix handoff state (for Blocked jobs on GAOS-linked products).
  const jobPid = meta.product_id ?? hint.pid;
  const jobCase = meta.case_code ?? hint.code;
  const [gaosLinked, setGaosLinked] = useState(false);
  const [gaosMode, setGaosMode] = useState<'inbox' | 'defect'>('inbox');
  const [gaosBusy, setGaosBusy] = useState(false);
  const [gaosFix, setGaosFix] = useState<JobGaosFixState>({ status: 'idle' });
  const eventGaosUrl = useMemo(() => gaosFixUrlFromEvents(events), [events]);
  const effectiveGaosUrl = safeUrl(gaosFix.readonly_url) ?? safeUrl(gaosFix.web_url) ?? eventGaosUrl;

  useEffect(() => {
    if (!jobPid || blocked === null) return;
    const ac = new AbortController();
    getProductGaosStatus(jobPid, ac.signal)
      .then((s) => setGaosLinked(Boolean(s.configured && s.integrated)))
      .catch(() => setGaosLinked(false));
    return () => ac.abort();
  }, [jobPid, blocked]);

  // Load persisted GAOS fix status and poll every 10s while running.
  useEffect(() => {
    if (!id || blocked === null) return;
    let cancelled = false;
    const load = () => {
      getJobGaosFix(id)
        .then((st) => {
          if (cancelled || !st) return;
          setGaosFix(st);
          if (st.mode === 'defect' || st.mode === 'inbox') setGaosMode(st.mode);
        })
        .catch(() => undefined);
    };
    load();
    if (gaosFix.status !== 'running') return () => { cancelled = true; };
    const t = window.setInterval(load, 10_000);
    return () => {
      cancelled = true;
      window.clearInterval(t);
    };
  }, [id, blocked, gaosFix.status]);

  const sendToGaos = useCallback(async () => {
    if (!id || gaosBusy || gaosFix.status === 'running' || gaosFix.status === 'resolved') return;
    setGaosBusy(true);
    try {
      const res = await triggerJobGaosFix(id, {
        mode: gaosMode,
        prompt: blockedPrompt?.markdown,
        job_url: typeof window !== 'undefined' ? window.location.href : undefined,
      });
      if (res.gaos_fix) {
        setGaosFix(res.gaos_fix);
      } else {
        setGaosFix({
          status: res.status ?? (res.ok ? 'running' : 'failed'),
          mode: res.mode,
          readonly_url: res.readonly_url,
          web_url: res.web_url,
          error: res.error || res.rejected_reason,
        });
      }
      setPoll((n) => n + 1);
      if (res.rejected_reason || !res.ok) {
        toast.error(res.error || `GAOS rejected: ${res.rejected_reason}`);
      } else {
        toast.success(`Triggered ${res.mode === 'defect' ? 'Autofix' : 'Inbox handoff'} in GAOS`);
      }
    } catch (e) {
      const msg = errorText(e, 'Could not trigger fix in GAOS');
      setGaosFix((prev) => ({ ...prev, status: 'failed', mode: gaosMode, error: msg }));
      toast.error(msg);
    } finally {
      setGaosBusy(false);
    }
  }, [id, gaosBusy, gaosFix.status, gaosMode, blockedPrompt, toast]);

  // Bidirectional follow-up job links for the same (product_id, case_code, type).
  const [caseJobs, setCaseJobs] = useState<CaseJobRow[]>([]);
  useEffect(() => {
    if (!jobPid || !jobCase) return;
    const ac = new AbortController();
    listCaseJobHistory(jobPid, jobCase, 25, ac.signal)
      .then((r) => setCaseJobs(r.jobs ?? []))
      .catch(() => undefined);
    return () => ac.abort();
  }, [jobPid, jobCase, meta.status]);

  const { newerJob, prevJob } = useMemo(() => {
    const jobType = meta.job_type ?? meta.type;
    const sameType = caseJobs.filter((j) => !jobType || !j.type || j.type === jobType);
    const idx = sameType.findIndex((j) => String(j.id) === String(id));
    if (idx < 0) return { newerJob: null as CaseJobRow | null, prevJob: null as CaseJobRow | null };
    return {
      // listCaseJobHistory returns newest first: idx-1 is the immediately newer follow-up, idx+1 is previous.
      newerJob: idx > 0 ? sameType[idx - 1] : null,
      prevJob: idx + 1 < sameType.length ? sameType[idx + 1] : null,
    };
  }, [caseJobs, id, meta.job_type, meta.type]);

  const waiting = useMemo(() => (terminal ? null : waitingFor(events)), [terminal, events]);

  if (fatal) {
    return (
      <div className="space-y-3">
        <p role="alert" className="rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-800">
          {error}
        </p>
        <Link to="/products" className="inline-flex items-center gap-1.5 text-sm text-primary-700 hover:underline">
          <ArrowLeft className="w-4 h-4" aria-hidden="true" /> Back to products
        </Link>
      </div>
    );
  }

  return (
    <div className="space-y-4">
      <header className="card">
        <div className="card-body flex flex-wrap items-center gap-x-4 gap-y-2 min-w-0">
          {caseHref && (
            <Link to={caseHref} aria-label="Back to the test case" className="inline-flex items-center gap-1 text-sm text-gray-600 hover:text-gray-900 min-h-8">
              <ArrowLeft className="w-4 h-4" aria-hidden="true" />
            </Link>
          )}
          <h1 className="text-lg font-semibold text-gray-900">Job #{id}</h1>
          <span className={`badge whitespace-nowrap ${JOB_CHIP_CLASS[status] ?? 'bg-gray-100 text-gray-700'}`} role="status">
            {status}
          </span>
          {meta.outcome === 'skipped' && (
            <span className="text-sm text-amber-800 min-w-0 break-words">
              Skipped{meta.skip_reason ? `: ${meta.skip_reason}` : ' (no reason in the report)'}. No result was stored.
            </span>
          )}
          {meta.phase && (
            <span className="text-sm text-gray-600">
              Phase{' '}
              {meta.phase === BLOCKED_STEP ? (
                <span className="badge bg-red-600 text-white font-semibold">blocked</span>
              ) : (
                <span className="font-mono text-gray-900">{meta.phase}</span>
              )}
            </span>
          )}
          {code && (
            <span className="text-sm text-gray-600 min-w-0">
              Case{' '}
              {caseHref ? (
                <Link to={caseHref} className="font-mono text-primary-700 hover:underline break-all">
                  {code}
                </Link>
              ) : (
                <span className="font-mono text-gray-900 break-all">{code}</span>
              )}
            </span>
          )}
          {startedAt && (
            <span className="text-sm text-gray-600">
              Started <time dateTime={startedAt} className="text-gray-900 tabular-nums">{formatInZone(startedAt, tz)}</time>
            </span>
          )}
          {endedAt && (
            <span className="text-sm text-gray-600">
              Ended <time dateTime={endedAt} className="text-gray-900 tabular-nums">{formatInZone(endedAt, tz)}</time>
            </span>
          )}
          {elapsedMs !== null && formatElapsed(elapsedMs) && (
            <span className="text-sm text-gray-600">
              Elapsed <span className="text-gray-900 tabular-nums">{formatElapsed(elapsedMs)}</span>
            </span>
          )}
          {meta.branch && (
            <span className="inline-flex items-center gap-1 text-sm text-gray-600 min-w-0">
              <GitBranch className="w-4 h-4 shrink-0" aria-hidden="true" />
              <span className="font-mono text-gray-900 break-all">{meta.branch}</span>
            </span>
          )}
          {meta.codes && Object.keys(meta.codes).length > 0 && (
            <span className="text-sm text-gray-600 min-w-0 break-words">
              {Object.entries(meta.codes).map(([from, to], i) => (
                <span key={from} className="font-mono text-gray-900">
                  {i > 0 && ', '}
                  {to} <span className="font-sans text-gray-500">(was {from})</span>
                </span>
              ))}
            </span>
          )}
          {prUrl && (
            <a href={prUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1.5 text-sm font-medium text-primary-700 hover:underline min-h-8 min-w-0">
              <GitPullRequest className="w-4 h-4 shrink-0" aria-hidden="true" />
              <span className="truncate">Pull request</span>
              <ExternalLink className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              <span className="sr-only">(opens in a new tab)</span>
            </a>
          )}
          {prUrl && meta.pr_state && (
            <span
              className={`badge whitespace-nowrap ${meta.pr_state === 'ready' ? 'bg-green-100 text-green-800' : 'bg-gray-100 text-gray-700'}`}
              title={meta.pr_state === 'ready' ? 'The test case is automated and the pull request is ready for review' : 'The pull request is still a draft'}
            >
              {meta.pr_state === 'ready' ? 'PR ready' : 'PR draft'}
            </span>
          )}
        </div>
      </header>

      {error && (
        <p role="alert" className="rounded-lg border border-amber-200 bg-amber-50 px-4 py-2.5 text-sm text-amber-900">
          {error} Retrying every {POLL_MS / 1000} s.
        </p>
      )}

      {/* CASE_MANUAL_COMPLETE.md: Set Complete of a failed case_create build. */}
      {id && meta.manual_complete && (
        <ManualCompleteCard jobId={id} status={meta.status} mc={meta.manual_complete} onStarted={() => setPoll((n) => n + 1)} />
      )}

      {(newerJob || prevJob) && (
        <div className="flex flex-wrap items-center gap-2 rounded-lg border border-blue-200 bg-blue-50/70 px-4 py-2 text-xs text-blue-950" data-testid="job-chain-links">
          {prevJob && (
            <span className="inline-flex items-center gap-1.5">
              <span className="text-blue-700 font-medium">FROM previous attempt:</span>
              <Link to={jobHref(prevJob.id)} state={{ pid: jobPid, code: jobCase }} className="font-mono text-primary-700 hover:underline">
                {prevJob.id}
              </Link>
              <span className={`badge ${JOB_CHIP_CLASS[jobChipStatus(prevJob.status, prevJob.outcome ?? undefined)] ?? 'bg-gray-100 text-gray-700'}`}>
                {jobChipStatus(prevJob.status, prevJob.outcome ?? undefined)}
              </span>
            </span>
          )}
          {prevJob && newerJob && <span className="text-blue-300" aria-hidden="true">·</span>}
          {newerJob && (
            <span className="inline-flex items-center gap-1.5">
              <span className="text-blue-800 font-semibold">TO follow-up job triggered:</span>
              <Link to={jobHref(newerJob.id)} state={{ pid: jobPid, code: jobCase }} className="inline-flex items-center gap-1 font-mono font-medium text-primary-700 hover:underline">
                {newerJob.id} <ArrowRight className="h-3.5 w-3.5" aria-hidden="true" />
              </Link>
              <span className={`badge ${JOB_CHIP_CLASS[jobChipStatus(newerJob.status, newerJob.outcome ?? undefined)] ?? 'bg-gray-100 text-gray-700'}`}>
                {jobChipStatus(newerJob.status, newerJob.outcome ?? undefined)}
              </span>
            </span>
          )}
        </div>
      )}

      {blocked !== null && (
        <section role="alert" aria-labelledby="job-blocked" className="rounded-lg border-2 border-red-300 bg-red-50 px-4 py-3 space-y-2.5" data-testid="job-blocked">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h2 id="job-blocked" className="inline-flex items-center gap-2 font-semibold text-red-800">
              <Ban className="h-4 w-4" aria-hidden="true" /> Blocked
            </h2>
            <div className="flex flex-wrap items-center gap-2">
              {gaosLinked && (
                <div className="inline-flex items-center gap-1.5">
                  <select
                    aria-label="GAOS handoff mode"
                    value={gaosMode}
                    disabled={gaosBusy || gaosFix.status === 'running' || gaosFix.status === 'resolved'}
                    onChange={(e) => setGaosMode(e.target.value as 'inbox' | 'defect')}
                    className="rounded-md border border-indigo-300 bg-white px-2 py-1 text-xs text-indigo-950 disabled:opacity-50"
                  >
                    <option value="inbox">GAOS Inbox</option>
                    <option value="defect">GAOS Autofix (Defect)</option>
                  </select>
                  <button
                    type="button"
                    onClick={sendToGaos}
                    disabled={gaosBusy || gaosFix.status === 'running' || gaosFix.status === 'resolved'}
                    className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-xs font-medium text-white disabled:opacity-60 transition-colors ${
                      gaosFix.status === 'resolved'
                        ? 'bg-green-700'
                        : gaosFix.status === 'running'
                          ? 'bg-indigo-500'
                          : 'bg-indigo-600 hover:bg-indigo-700'
                    }`}
                    data-testid="trigger-gaos-fix"
                  >
                    {gaosFix.status === 'resolved' ? (
                      <Check className="h-3.5 w-3.5" aria-hidden="true" />
                    ) : (
                      <Send className="h-3.5 w-3.5" aria-hidden="true" />
                    )}
                    {gaosBusy
                      ? 'Sending…'
                      : gaosFix.status === 'running'
                        ? 'Fix running in GAOS…'
                        : gaosFix.status === 'resolved'
                          ? 'Resolved in GAOS'
                          : gaosFix.status === 'failed'
                            ? 'Re-trigger Fix in GAOS'
                            : 'Trigger Fix in GAOS'}
                  </button>
                </div>
              )}
              {effectiveGaosUrl && (
                <a
                  href={effectiveGaosUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 rounded-md border border-indigo-300 bg-indigo-50 px-2.5 py-1 text-xs font-medium text-indigo-900 hover:bg-indigo-100"
                  data-testid="open-in-gaos-readonly"
                >
                  View in GAOS (Read-only) <ExternalLink className="h-3.5 w-3.5" aria-hidden="true" />
                </a>
              )}
              {blockedPrompt && (
                <>
                  <button
                    type="button"
                    onClick={downloadBlockedPrompt}
                    className="inline-flex items-center gap-1.5 rounded-md border border-red-300 bg-white px-2.5 py-1 text-xs font-medium text-red-900 hover:bg-red-100 transition-colors"
                    data-testid="download-blocked-prompt"
                  >
                    <Download className="h-3.5 w-3.5" aria-hidden="true" /> Download AI Prompt (.md)
                  </button>
                  <button
                    type="button"
                    onClick={copyBlockedPrompt}
                    className="inline-flex items-center gap-1.5 rounded-md border border-red-300 bg-white px-2.5 py-1 text-xs font-medium text-red-900 hover:bg-red-100 transition-colors"
                    data-testid="copy-blocked-prompt"
                  >
                    {copiedPrompt ? <Check className="h-3.5 w-3.5 text-green-700" aria-hidden="true" /> : <Copy className="h-3.5 w-3.5" aria-hidden="true" />}
                    {copiedPrompt ? 'Copied' : 'Copy Prompt'}
                  </button>
                </>
              )}
            </div>
          </div>
          <p className="text-sm text-red-900 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{blocked || 'A role answered BLOCKED (no reason recorded).'}</p>
          {gaosFix.status === 'resolved' && (
            <p className="rounded-md border border-green-200 bg-green-50 px-3 py-1.5 text-xs text-green-900" data-testid="gaos-fix-resolved">
              <strong>Resolved in GAOS</strong>
              {gaosFix.answer ? ` — ${gaosFix.answer}` : '.'}
              {gaosFix.retry_job_id && (
                <>
                  {' '}A new job was started:{' '}
                  <Link to={`/jobs/${encodeURIComponent(gaosFix.retry_job_id)}`} className="font-mono underline hover:no-underline" data-testid="gaos-fix-retry-job">
                    {gaosFix.retry_job_id}
                  </Link>
                </>
              )}
            </p>
          )}
          {gaosFix.status === 'resolved' && gaosFix.retry_error && (
            <p className="rounded-md border border-amber-300 bg-amber-50 px-3 py-1.5 text-xs text-amber-950" data-testid="gaos-fix-retry-error">
              <strong>No new job was started:</strong> {gaosFix.retry_error}. Start the automation again from the test case.
            </p>
          )}
          {gaosFix.status === 'failed' && gaosFix.error && (
            <p className="rounded-md border border-amber-300 bg-amber-50 px-3 py-1.5 text-xs text-amber-950" data-testid="gaos-fix-failed">
              <strong>Last GAOS fix attempt failed:</strong> {gaosFix.error}. You can re-trigger above.
            </p>
          )}
          {blockedAdvice && (
            <div className="rounded-md border border-red-200 bg-white/80 px-3 py-2.5 text-xs text-red-950 space-y-1.5" data-testid="job-blocked-recommendations">
              <p className="font-semibold text-red-900">Recommended next steps — {blockedAdvice.headline}</p>
              <ul className="list-disc pl-4 space-y-1">
                {blockedAdvice.recommendations.map((rec) => (
                  <li key={rec.title} className="leading-relaxed">
                    <span className="font-medium text-red-900">{rec.title}:</span> {rec.detail}
                  </li>
                ))}
              </ul>
            </div>
          )}
          <p className="text-xs text-red-800">A role cannot go on without a person: fix the cause (case, manifest, page objects or prompts), then start a new job.</p>
        </section>
      )}

      {waiting && (
        <p role="status" className="inline-flex items-center gap-2 rounded-lg border border-blue-200 bg-blue-50 px-4 py-2.5 text-sm text-blue-900" data-testid="job-waiting">
          <Hourglass className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span>
            Waiting for job{' '}
            <Link to={`/jobs/${encodeURIComponent(waiting)}`} className="font-mono text-primary-700 hover:underline">
              {waiting}
            </Link>{' '}
            of this product to end (one active case agent job per product). Re-checked every 30 s.
          </span>
        </p>
      )}

      {meta.approval && (
        <ApprovalCard
          jobId={id}
          approval={meta.approval}
          terminal={terminal}
          onAnswered={() => setPoll((n) => n + 1)}
          toast={toast}
          agent={agent}
        />
      )}

      <div className="grid gap-4 xl:grid-cols-3 items-start">
        <section aria-labelledby="job-timeline" className="card xl:col-span-2 min-w-0">
          <div className="card-header flex items-center justify-between gap-2">
            <h2 id="job-timeline" className="font-medium text-gray-900">
              Timeline
            </h2>
            <span className="text-xs text-gray-500" aria-live="polite">
              {!terminal ? 'Live, refreshing every 2 s' : settledAt ? 'Finished' : 'Finished, checking for late events'}
            </span>
          </div>
          <Timeline events={events} loaded={loaded} terminal={terminal} />
        </section>

        <div className="space-y-4 min-w-0">
          {agent && <AgentCard agent={agent} />}

          <section aria-labelledby="job-report" className="card">
            <div className="card-header">
              <h2 id="job-report" className="font-medium text-gray-900">
                Report
              </h2>
            </div>
            <div className="card-body">
              {report ? (
                <dl className="grid grid-cols-3 gap-2 text-center">
                  <Stat label="Passed" value={report.passed} cls="text-green-700" />
                  <Stat label="Failed" value={report.failed} cls="text-red-700" />
                  <Stat label="Skipped" value={report.skipped} cls="text-gray-600" />
                </dl>
              ) : (
                <p className="text-sm text-gray-500">{terminal ? 'No test report for this job.' : 'The report appears after the test run.'}</p>
              )}
              {meta.report_html && <HtmlReportLink jobId={id} rh={meta.report_html} caseCreate={meta.job_type === 'case_create'} />}
            </div>
          </section>

          {pid !== undefined && code && (
            <section aria-labelledby="job-others" className="card">
              <div className="card-header">
                <h2 id="job-others" className="font-medium text-gray-900">
                  Other runs of this TC
                </h2>
              </div>
              <div className="card-body">
                <JobHistory pid={pid} code={code} excludeId={id} showSummary={false} emptyText="No other runs." reloadKey={terminal ? 1 : 0} />
              </div>
            </section>
          )}

          <section aria-labelledby="job-spec" className="card">
            <div className="card-header">
              <h2 id="job-spec" className="font-medium text-gray-900">
                Generated spec
              </h2>
            </div>
            <div className="card-body space-y-2 min-w-0">
              {spec?.path && <p className="font-mono text-xs text-gray-700 break-all">{spec.path}</p>}
              {spec?.content ? (
                <pre tabIndex={0} aria-label="Generated spec source" className="max-h-96 overflow-auto rounded bg-gray-900 text-gray-100 text-xs p-3 whitespace-pre">
                  {spec.content}
                </pre>
              ) : (
                <p className="text-sm text-gray-500">{spec ? 'The file was written; its source is not available here.' : 'No spec generated yet.'}</p>
              )}
            </div>
          </section>
        </div>
      </div>

      {meta.job_type === 'case_create' && <JobConversationCard jobId={id} terminal={terminal} />}
    </div>
  );
}

/** Why a run has no HTML report, in words. */
function htmlReportReason(reason?: string): string {
  if (!reason) return 'No HTML report for this run.';
  if (reason === 'disabled') return 'HTML reports are turned off on the executor.';
  if (reason === 'no report written') return 'Playwright wrote no HTML report for this run.';
  if (reason === 'too large') return 'The HTML report was over the size limit and was not kept.';
  if (reason.startsWith('withheld')) return 'The HTML report was not kept: the test output contained a credential.';
  return 'The HTML report could not be saved.';
}

/** PLAYWRIGHT_HTML_REPORT.md: opens the Playwright HTML report in a new tab, or says why there is none. */
function HtmlReportLink({ jobId, rh, caseCreate }: { jobId: string; rh: JobReportHtml; caseCreate: boolean }) {
  if (!rh.available) return <p className="mt-3 text-xs text-gray-500">{htmlReportReason(rh.reason)}</p>;
  return (
    <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-1">
      <a
        href={jobReportUrl(jobId)}
        target="_blank"
        rel="noopener noreferrer"
        className="inline-flex items-center gap-1.5 text-sm font-medium text-primary-700 hover:underline min-h-8"
      >
        Open Playwright report
        <ExternalLink className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
        <span className="sr-only">(opens in a new tab)</span>
      </a>
      <span className="text-xs text-gray-500">
        {caseCreate && rh.repair !== undefined ? `Latest run (attempt ${rh.repair + 1}). ` : ''}Kept for a limited time.
      </span>
    </div>
  );
}

function Stat({ label, value, cls }: { label: string; value?: number; cls: string }) {
  return (
    <div className="rounded-lg bg-gray-50 px-2 py-2">
      <dt className="text-xs text-gray-500">{label}</dt>
      <dd className={`text-xl font-semibold tabular-nums ${cls}`}>{value ?? '–'}</dd>
    </div>
  );
}

function Timeline({ events, loaded, terminal }: { events: JobEvent[]; loaded: boolean; terminal: boolean }) {
  const box = useRef<HTMLDivElement>(null);
  const [pinned, setPinned] = useState(true);
  const pinnedRef = useRef(true);

  const onScroll = () => {
    const el = box.current;
    if (!el) return;
    const atEnd = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    pinnedRef.current = atEnd;
    setPinned(atEnd);
  };
  const jump = useCallback(() => {
    const el = box.current;
    if (el) el.scrollTop = el.scrollHeight;
    pinnedRef.current = true;
    setPinned(true);
  }, []);

  // Follow new events only while the reader is at the bottom (scrolling up pauses it).
  useEffect(() => {
    const el = box.current;
    if (el && pinnedRef.current) el.scrollTop = el.scrollHeight;
  }, [events.length]);

  return (
    <div className="relative">
      <div ref={box} onScroll={onScroll} tabIndex={0} role="log" aria-label="Job events" className="max-h-[32rem] min-h-40 overflow-auto font-mono text-xs divide-y divide-gray-100">
        {!loaded && <p className="px-4 py-6 text-sm text-gray-500 font-sans">Loading events…</p>}
        {loaded && events.length === 0 && <p className="px-4 py-6 text-sm text-gray-500 font-sans">{terminal ? 'No events were recorded.' : 'Waiting for the first event…'}</p>}
        {events.map((e) => {
          const isBlocked = e.step === BLOCKED_STEP;
          return (
            <div
              key={e.seq}
              data-step={e.step}
              className={`flex items-start gap-2 px-3 py-1.5 ${LEVEL_CLASS[(e.level ?? 'info').toLowerCase()] ?? ''} ${isBlocked ? 'border-l-4 border-l-red-600 bg-red-100 font-semibold text-red-900' : ''}`}
            >
              <time className="shrink-0 text-gray-400 tabular-nums" dateTime={e.at}>
                {fmtTime(e.at)}
              </time>
              {!isBlocked && e.level && ['error', 'warn', 'warning'].includes(e.level.toLowerCase()) && <span className="shrink-0 font-semibold uppercase">{e.level}</span>}
              {e.step && <span className={`shrink-0 rounded px-1.5 py-px ${V2_STEP_CLASS[e.step] ?? STEP_CLASS}`}>{e.step}</span>}
              <EventMessage e={e} />
            </div>
          );
        })}
      </div>
      {!pinned && (
        <button
          type="button"
          onClick={jump}
          className="absolute bottom-3 right-4 btn btn-secondary inline-flex items-center gap-1.5 h-8 px-3 text-xs shadow-md focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
        >
          <ArrowDown className="w-3.5 h-3.5" aria-hidden="true" />
          Auto-scroll paused. Jump to latest
        </button>
      )}
    </div>
  );
}

/** An event's text; the job id of a waiting event is a link to that job. */
function EventMessage({ e }: { e: JobEvent }) {
  const m = e.step === 'prepare' && e.message ? WAIT_RE.exec(e.message) : null;
  if (!m) return <span className="min-w-0 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">{e.message}</span>;
  return (
    <span className="min-w-0 whitespace-pre-wrap break-words [overflow-wrap:anywhere]">
      {m[1]}
      <Link to={`/jobs/${encodeURIComponent(m[2])}`} className="text-primary-700 underline hover:no-underline">
        {m[2]}
      </Link>
      {m[3] ?? ''}
    </span>
  );
}

const OPEN_APPROVAL = ['open', 'pending', 'waiting'];

function ApprovalCard({
  jobId,
  approval,
  terminal,
  onAnswered,
  toast,
  agent,
}: {
  jobId: string;
  approval: JobApproval;
  terminal: boolean;
  onAnswered: () => void;
  toast: ReturnType<typeof useToast>;
  /** v2 jobs: the card's additions (payload.approval_card); null for v1. */
  agent?: JobAgent | null;
}) {
  const [text, setText] = useState('');
  const [busy, setBusy] = useState<ApprovalDecision | null>(null);
  const [err, setErr] = useState<string | null>(null);
  const [sent, setSent] = useState<ApprovalDecision | null>(null);
  const open = OPEN_APPROVAL.includes((approval.status ?? 'open').toLowerCase()) && !terminal && !sent;
  const needsText = text.trim() === '';
  const aiOn = useAiEnabled();

  const submit = async (decision: ApprovalDecision) => {
    if (busy) return;
    if (decision === 'changes' && needsText) {
      setErr('Describe the changes you want.');
      return;
    }
    setBusy(decision);
    setErr(null);
    try {
      await answerApproval(jobId, decision, text.trim() || undefined);
      setSent(decision);
      toast.success(decision === 'approve' ? 'Approved. The branch will be pushed.' : decision === 'reject' ? 'Rejected.' : 'Changes requested.');
      onAnswered();
    } catch (e) {
      const m = errorText(e);
      setErr(m);
      toast.error(`Could not send your answer: ${m}`);
    } finally {
      setBusy(null);
    }
  };

  return (
    <section aria-labelledby="job-approval" className="card border-l-4 border-l-amber-400">
      <div className="card-header flex flex-wrap items-center gap-2">
        <h2 id="job-approval" className="font-medium text-gray-900">
          Approval
        </h2>
        <span className="badge bg-gray-100 text-gray-700">{sent ? `answered: ${sent}` : (approval.status ?? 'open')}</span>
      </div>
      <div className="card-body space-y-3">
        {agent?.approval_card && <AgentApprovalDetails card={agent.approval_card} autoMerge={agent.auto_merge} />}
        {approval.gaos_created && <p className="text-sm text-gray-600">Also asked in GAOS Inbox. Whichever answer arrives first is used.</p>}
        {!open && !sent && approval.status && !OPEN_APPROVAL.includes(approval.status.toLowerCase()) && (approval.source || approval.answered_by) && (
          <p className="text-sm text-gray-700" data-testid="answered-via">
            Answered via {answerSourceLabel(approval.source, approval.answered_by) || approval.source}
            {approval.actor && (
              <>
                {' '}
                by <span className="break-words">{approval.actor}</span>
              </>
            )}
            .
          </p>
        )}
        {approval.answer_text && <p className="text-sm text-gray-700 whitespace-pre-wrap break-words">Answer: {approval.answer_text}</p>}
        {open ? (
          <>
            <div>
              <label htmlFor="approval-text" className="block text-sm font-medium text-gray-700 mb-1">
                Comment <span className="font-normal text-gray-500">(required for Needs changes)</span>
              </label>
              <textarea
                id="approval-text"
                value={text}
                onChange={(e) => {
                  setText(e.target.value);
                  setErr(null);
                }}
                rows={3}
                maxLength={1000}
                aria-invalid={!!err && needsText}
                aria-describedby={err ? 'approval-err' : undefined}
                className="w-full rounded-lg border border-gray-300 px-3 py-2 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
              />
            </div>
            {err && (
              <p id="approval-err" role="alert" className="text-sm text-red-700 break-words">
                {err}
              </p>
            )}
            <div className="flex flex-wrap gap-2">
              <SubmitButton loading={busy === 'approve'} loadingLabel="Approving…" disabled={busy !== null} onClick={() => submit('approve')} className="btn btn-primary h-9 px-3 text-sm gap-1.5">
                <Check className="w-4 h-4" aria-hidden="true" /> Approve
              </SubmitButton>
              <SubmitButton loading={busy === 'changes'} loadingLabel="Sending…" disabled={!aiOn || busy !== null} title={aiOn ? undefined : AI_OFF_HINT} onClick={() => submit('changes')} className="btn btn-secondary h-9 px-3 text-sm gap-1.5">
                <MessageSquareWarning className="w-4 h-4" aria-hidden="true" /> Needs changes
              </SubmitButton>
              <SubmitButton loading={busy === 'reject'} loadingLabel="Rejecting…" disabled={busy !== null} onClick={() => submit('reject')} className="btn btn-danger h-9 px-3 text-sm gap-1.5">
                <X className="w-4 h-4" aria-hidden="true" /> Reject
              </SubmitButton>
            </div>
          </>
        ) : (
          !approval.answer_text && <p className="text-sm text-gray-600">{sent ? 'Your answer was sent.' : 'This approval is closed.'}</p>
        )}
      </div>
    </section>
  );
}
