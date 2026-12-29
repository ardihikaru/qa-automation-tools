import { useState } from 'react';
import { CheckCheck, Loader2 } from 'lucide-react';
import Modal from '../components/Modal';
import SubmitButton from '../components/SubmitButton';
import { useToast } from '../components/Toast';
import { completeJob, errorText, JobStatus, ManualComplete } from './knowledge/api';
import { formatInZone, useSystemTimezone } from '../lib/time';

interface ManualCompleteCardProps {
  /** The case_create job. */
  jobId: string;
  /** The job's status from the events poll. */
  status?: JobStatus;
  /** Set Complete preconditions and the last state (CASE_MANUAL_COMPLETE.md §3). */
  mc: ManualComplete;
  /** The base branch the job's branch is rebased onto, when known. */
  base?: string;
  /** Called after the backend accepted Set Complete, to restart the job polling. */
  onStarted: () => void;
}

/**
 * Set Complete card of a failed case-creation build (CASE_MANUAL_COMPLETE.md §6): a button with a
 * confirm dialog, its progress while it runs, and the outcome of the last one.
 */
export default function ManualCompleteCard({ jobId, status, mc, base, onStarted }: ManualCompleteCardProps) {
  // Toasts report the accepted or refused request.
  const toast = useToast();
  // Times are shown in the system timezone, like the rest of the job page.
  const tz = useSystemTimezone();
  // The confirm dialog is mounted only while open.
  const [confirming, setConfirming] = useState(false);
  // True while the POST is in flight.
  const [sending, setSending] = useState(false);

  // A running Set Complete (the job itself is running again).
  const running = mc.state === 'running' && status === 'running';
  // The button is offered on a failed build only.
  const failed = status === 'failed';
  // Nothing to show for a build that was never failed-and-eligible and never completed by hand.
  if (!failed && !running && mc.state !== 'done') return null;

  // Start Set Complete: the backend runs it in the background and the page polls its events.
  const start = async () => {
    setSending(true);
    try {
      await completeJob(jobId);
      toast.success('Set Complete started: rebasing the branch and marking the pull request ready');
      setConfirming(false);
      onStarted();
    } catch (e) {
      // A 409 carries the precondition that failed on the git host (pull request state, write gate).
      toast.error(errorText(e, 'Set Complete was refused'));
    } finally {
      setSending(false);
    }
  };

  return (
    <section className="card" aria-label="Set Complete" data-testid="manual-complete-card">
      <div className="card-body flex flex-wrap items-center gap-3 text-sm">
        {/* Completed by hand: a badge with who and when. */}
        {mc.state === 'done' && (
          <span className="inline-flex items-center gap-1.5 text-green-800">
            <CheckCheck className="w-4 h-4" aria-hidden="true" />
            <span className="badge bg-green-100 text-green-800">complete manual</span>
            {mc.by && <span>oleh {mc.by}</span>}
            {mc.at && (
              <time dateTime={mc.at} className="tabular-nums text-gray-600">
                {formatInZone(mc.at, tz)}
              </time>
            )}
          </span>
        )}
        {/* In progress: the timeline below shows each step. */}
        {running && (
          <span className="inline-flex items-center gap-2 text-gray-800" role="status">
            <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />
            Set Complete sedang berjalan oleh {mc.by ?? 'seseorang'}: rebase, lalu PR dijadikan ready. Lihat timeline di bawah.
          </span>
        )}
        {/* A failed build: the button, enabled only when every precondition holds. */}
        {failed && (
          <>
            <SubmitButton
              className="btn btn-primary h-9 px-3 text-sm gap-1.5"
              disabled={!mc.allowed}
              title={mc.allowed ? 'Tandai build ini complete secara manual' : mc.message}
              onClick={() => setConfirming(true)}
            >
              <CheckCheck className="w-4 h-4" aria-hidden="true" /> Set Complete
            </SubmitButton>
            {/* Why the button is disabled, visible without hovering. */}
            {!mc.allowed && mc.message && <span className="text-gray-600">Tidak tersedia: {mc.message}</span>}
            {/* The outcome of the previous attempt. */}
            {mc.state === 'failed' && mc.reason && (
              <span className="text-amber-800 min-w-0 break-words" role="alert">
                Set Complete terakhir gagal: {mc.reason}
              </span>
            )}
            {mc.state === 'interrupted' && <span className="text-amber-800">Set Complete terakhir terhenti sebelum selesai.</span>}
          </>
        )}
      </div>
      {/* Confirm: what will happen, before anything is pushed. */}
      {confirming && (
        <Modal title="Set Complete" onClose={() => !sending && setConfirming(false)}>
          <div className="space-y-3 text-sm text-gray-800">
            <p>Build ini gagal, tetapi spec-nya sudah dibuat dan sudah pernah dijalankan. Set Complete akan:</p>
            <ol className="list-decimal pl-5 space-y-1">
              <li>
                fetch origin, rebase branch job ke <span className="font-mono">origin/{base || '<base>'}</span>, lalu force-push (dengan lease);
              </li>
              <li>kalau ada conflict, LLM yang menyelesaikannya; hasil merge tidak dijalankan ulang di staging;</li>
              <li>menjadikan draft pull request ready (judul [READY], label, komentar &quot;complete manual&quot;);</li>
              <li>mengubah status job menjadi completed.</li>
            </ol>
            <p className="text-amber-800">Run terakhir tidak lulus. Pull request tetap perlu di-review sebelum merge.</p>
            <div className="flex justify-end gap-2 pt-2">
              <button type="button" className="btn btn-secondary h-9 px-3 text-sm" disabled={sending} onClick={() => setConfirming(false)}>
                Batal
              </button>
              <SubmitButton className="btn btn-primary h-9 px-3 text-sm gap-1.5" loading={sending} loadingLabel="Memulai…" onClick={start}>
                <CheckCheck className="w-4 h-4" aria-hidden="true" /> Ya, Set Complete
              </SubmitButton>
            </div>
          </div>
        </Modal>
      )}
    </section>
  );
}
