import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { ChevronDown, FilePlus2, Film, Play } from 'lucide-react';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { CaseJob, createAutomation, errorText, getJobEvents, isTerminalJob, listCaseJobs, runCase } from './api';
import { AI_OFF_HINT, useAiEnabled } from '../../lib/ai';

export const JOB_CHIP_CLASS: Record<string, string> = {
  queued: 'bg-gray-100 text-gray-700',
  pending: 'bg-gray-100 text-gray-700',
  running: 'bg-blue-100 text-blue-800',
  completed: 'badge-success',
  failed: 'badge-error',
  skipped: 'bg-amber-100 text-amber-800',
};

/** A skipped case_run is a completed job: show it as its own chip. */
export const jobChipStatus = (status: string, outcome?: string) => (status === 'completed' && outcome === 'skipped' ? 'skipped' : status);

export const jobHref = (id: number | string) => `/jobs/${encodeURIComponent(String(id))}`;

export function JobChip({ job: j, pid, code }: { job: Pick<CaseJob, 'id' | 'status' | 'phase' | 'outcome'>; pid: number; code: string }) {
  const job = { ...j, status: jobChipStatus(j.status, j.outcome) };
  const active = !isTerminalJob(j.status);
  return (
    <Link
      to={jobHref(job.id)}
      state={{ pid, code }}
      title={`Job #${job.id}${job.phase ? `, phase ${job.phase}` : ''}`}
      aria-label={`Last job #${job.id}: ${job.status}${job.phase ? `, ${job.phase}` : ''}. Open`}
      className={`badge whitespace-nowrap hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 ${JOB_CHIP_CLASS[job.status] ?? 'bg-gray-100 text-gray-700'}`}
    >
      {active && <span className="inline-block w-1.5 h-1.5 rounded-full bg-current mr-1 motion-safe:animate-pulse" aria-hidden="true" />}
      {job.status}
      {active && job.phase ? ` · ${job.phase}` : ''}
    </Link>
  );
}

interface Props {
  pid: number;
  code: string;
  specPaths: string[] | null | undefined;
  /** The product has an automation repo (Create automation needs one). */
  hasRepo: boolean;
  /** The user may verify (same rule as the backend's canVerify). */
  canWrite: boolean;
  /** Table row: icon buttons, and the job history is not preloaded (one request per row). */
  compact?: boolean;
  removed?: boolean;
  /** The case's level: MOB (mobile) cases are listed only, never run or automated here. */
  level?: string;
}

/** Levels the executor cannot run (no device): no Run / Create automation buttons. */
export const LIST_ONLY_LEVELS = ['MOB'];

/** The case code shape the backend and executor accept (caseauto.CaseCodeRe). A local draft
 *  (L-…, e.g. a GAOS proposal) has no such code until it is published: no Run / Create automation. */
export const RUNNABLE_CASE_CODE = /^TC-[A-Z0-9]+-[0-9]{3,4}$/;

/** Run / Create automation buttons plus the status chip of the case's last job. */
export default function CaseAutomation({ pid, code, specPaths, hasRepo, canWrite, compact, removed, level }: Props) {
  const toast = useToast();
  const aiOn = useAiEnabled();
  const [last, setLast] = useState<CaseJob | null>(null);
  const [busy, setBusy] = useState<'run' | 'create' | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const [watchingEvidenceJob, setWatchingEvidenceJob] = useState<string | number | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const hasSpec = !!specPaths?.length;
  const hasWebSpec = !!specPaths?.some((p) => p.startsWith('tests/web/'));
  const draft = !RUNNABLE_CASE_CODE.test(code);

  useEffect(() => {
    if (!menuOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (menuRef.current && !menuRef.current.contains(e.target as Node)) setMenuOpen(false);
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [menuOpen]);

  useEffect(() => {
    setLast(null);
    if (compact || draft) return; // a draft has no jobs (the backend refuses its code)
    const ac = new AbortController();
    listCaseJobs(pid, code, ac.signal)
      .then((jobs) => !ac.signal.aborted && setLast(jobs[0] ?? null))
      
      .catch(() => undefined); // history is a nicety; the buttons still work
    return () => ac.abort();
  }, [pid, code, compact, draft]);

  // Follow an active job so the chip and the disabled state clear without a reload.
  const activeId = last && !isTerminalJob(last.status) ? last.id : null;
  useEffect(() => {
    if (activeId === null) return;
    const ac = new AbortController();
    const h = window.setInterval(() => {
      getJobEvents(activeId, Number.MAX_SAFE_INTEGER, ac.signal)
        .then((r) => {
          if (ac.signal.aborted || !r.status) return;
          setLast((cur) => (cur && cur.id === activeId ? { ...cur, status: r.status as string, phase: r.phase ?? cur.phase } : cur));
          if (isTerminalJob(r.status) && watchingEvidenceJob !== null && String(watchingEvidenceJob) === String(activeId)) {
            setWatchingEvidenceJob(null);
            window.dispatchEvent(new CustomEvent('qa:evidence-updated', { detail: { pid, code } }));
            toast.success(`Video evidence for ${code} is ready — preview or save it in the Video Evidence panel below.`);
          }
        })
        .catch(() => undefined);
    }, 3000);
    return () => {
      ac.abort();
      window.clearInterval(h);
    };
  }, [activeId, watchingEvidenceJob, pid, code, toast]);

  const start = async (kind: 'run' | 'create', recordVideo = false) => {
    if (busy) return;
    setMenuOpen(false);
    setBusy(kind);
    try {
      const r = await (kind === 'run' ? runCase(pid, code, { record_video: recordVideo }) : createAutomation(pid, code));
      if (r?.job_id !== undefined) {
        setLast({ id: r.job_id, status: 'queued', type: kind === 'run' ? 'case_run' : 'case_create' });
        if (kind === 'run' && recordVideo) setWatchingEvidenceJob(r.job_id);
      }
      toast.success(
        kind === 'run'
          ? recordVideo
            ? `Run of ${code} queued (recording .webm video evidence).`
            : `Run of ${code} queued.`
          : `Automation of ${code} queued.`,
      );
    } catch (e) {
      toast.error(`${kind === 'run' ? 'Could not run' : 'Could not create automation for'} ${code}: ${errorText(e)}`);
    } finally {
      setBusy(null);
    }
  };

  const jobActive = activeId !== null;
  const listOnly = !!level && LIST_ONLY_LEVELS.includes(level);
  const canRun = canWrite && hasSpec && !removed && !listOnly && !draft;
  const canCreate = canWrite && !hasSpec && hasRepo && !removed && !listOnly && !draft;
  const reason = jobActive ? 'A job for this case is still active' : undefined;
  const size = compact ? 'h-7 px-2 text-xs' : 'h-8 px-3 text-sm';

  return (
    <span className={`inline-flex flex-wrap items-center gap-1.5 ${compact ? '' : 'gap-2'}`}>
      {listOnly && !compact && (
        <span className="badge bg-gray-100 text-gray-700" title="Mobile cases are listed only: the executor has no device">
          Mobile · listed only
        </span>
      )}
      {draft && !removed && !listOnly && !compact && (
        <span className="badge bg-gray-100 text-gray-700" title="A local draft has no TC- code yet: publish it to run or automate it">
          Draft · publish first
        </span>
      )}
      {canRun && (
        <div ref={menuRef} className="relative inline-flex">
          <SubmitButton
            loading={busy === 'run'}
            loadingLabel={compact ? <span className="sr-only">Starting run</span> : 'Starting…'}
            disabled={jobActive || busy !== null}
            title={reason ?? `Run ${code} on staging (default: without forced video evidence)`}
            aria-label={`Run ${code}`}
            onClick={() => start('run', false)}
            className={`btn btn-secondary gap-1.5 ${size} ${compact ? '' : 'rounded-r-none border-r-0'}`}
          >
            <Play className="w-3.5 h-3.5" aria-hidden="true" />
            Run
          </SubmitButton>
          {!compact && (
            <>
              <button
                type="button"
                disabled={jobActive || busy !== null}
                aria-haspopup="menu"
                aria-expanded={menuOpen}
                aria-label="Run options"
                onClick={() => setMenuOpen((o) => !o)}
                className="btn btn-secondary h-8 px-1.5 rounded-l-none border-l border-gray-300"
              >
                <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
              </button>
              {menuOpen && (
                <div
                  role="menu"
                  className="absolute right-0 top-full mt-1 z-30 w-64 rounded-lg border border-gray-200 bg-white shadow-lg py-1 text-sm"
                >
                  <button
                    type="button"
                    role="menuitem"
                    onClick={() => start('run', false)}
                    className="w-full px-3 py-2 text-left hover:bg-gray-50 flex items-start gap-2"
                  >
                    <Play className="w-4 h-4 text-gray-600 mt-0.5 shrink-0" aria-hidden="true" />
                    <span>
                      <span className="block font-medium text-gray-900">Run without evidence</span>
                      <span className="block text-xs text-gray-500">Default · retains video only on failure</span>
                    </span>
                  </button>
                  <button
                    type="button"
                    role="menuitem"
                    disabled={!hasWebSpec}
                    title={!hasWebSpec ? 'Video evidence is only available for web (tests/web/) specs' : undefined}
                    onClick={() => start('run', true)}
                    className="w-full px-3 py-2 text-left hover:bg-gray-50 disabled:opacity-50 disabled:cursor-not-allowed flex items-start gap-2 border-t border-gray-100"
                  >
                    <Film className="w-4 h-4 text-primary-600 mt-0.5 shrink-0" aria-hidden="true" />
                    <span>
                      <span className="block font-medium text-gray-900">Run with evidence</span>
                      <span className="block text-xs text-gray-500">Records .webm video (keeps last 3 · 7d TTL)</span>
                    </span>
                  </button>
                </div>
              )}
            </>
          )}
        </div>
      )}
      {canCreate && (
        <SubmitButton
          loading={busy === 'create'}
          loadingLabel={compact ? <span className="sr-only">Starting</span> : 'Starting…'}
          disabled={!aiOn || jobActive || busy !== null}
          title={!aiOn ? AI_OFF_HINT : (reason ?? `Generate a spec for ${code} and open a PR`)}
          aria-label={`Create automation for ${code}`}
          onClick={() => start('create')}
          className={`btn btn-primary gap-1.5 ${size}`}
        >
          <FilePlus2 className="w-3.5 h-3.5" aria-hidden="true" />
          {compact ? 'Automate' : 'Create automation'}
        </SubmitButton>
      )}
      {last && <JobChip job={last} pid={pid} code={code} />}
    </span>
  );
}
