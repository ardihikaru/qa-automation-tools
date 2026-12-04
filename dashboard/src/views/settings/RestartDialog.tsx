// "Restart to apply" (CONFIGURATION_AND_SECRETS.md 8.3): preview of what changes and what is
// running, a typed confirmation, then a progress view that polls until the new process answers.
import { useCallback, useEffect, useRef, useState } from 'react';
import { AlertTriangle, CheckCircle2, Circle, Loader2, RotateCw } from 'lucide-react';
import Modal from '../../components/Modal';
import SubmitButton from '../../components/SubmitButton';
import { errorText, isAbort } from '../knowledge/api';
import { inputCls } from '../knowledge/styles';
import { formatInZone } from '../../lib/time';
import { RestartPreview, getRestartPreview, restartServer } from './api';

type Phase = 'confirm' | 'draining' | 'restarting' | 'online' | 'timeout';

const POLL_MS = 2000;
const GIVE_UP_MS = 120_000;
// The server drains for at most 20 s (api.DrainTimeout); after that it is restarting for sure.
const DRAIN_MS = 22_000;

interface Props {
  onClose: () => void;
  /** Called once the new process answers (the page reloads its data). */
  onBackOnline: () => void;
}

// GET /api/config answers 200 only with a database (503 otherwise), so a new boot_id there means
// the new process is up with its database. /health is checked too when it answers JSON (it does
// behind the production nginx; a dev server without that proxy serves the SPA instead).
async function probe(oldBoot: string): Promise<'down' | 'same' | 'new'> {
  try {
    const h = await fetch('/health', { credentials: 'include', cache: 'no-store' });
    if (!h.ok) return 'down';
    const health = (await h.json().catch(() => null)) as { database?: string } | null;
    if (health && health.database !== undefined && health.database !== 'connected') return 'down';
    const c = await fetch('/api/config', { credentials: 'include', cache: 'no-store' });
    if (!c.ok) return 'down';
    const cfg = (await c.json().catch(() => ({}))) as { boot_id?: string };
    if (!cfg.boot_id) return 'down';
    return cfg.boot_id === oldBoot ? 'same' : 'new';
  } catch {
    return 'down';
  }
}

export default function RestartDialog({ onClose, onBackOnline }: Props) {
  const [preview, setPreview] = useState<RestartPreview | null>(null);
  const [typed, setTyped] = useState('');
  const [phase, setPhase] = useState<Phase>('confirm');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [elapsed, setElapsed] = useState(0);
  const bootRef = useRef('');
  const startRef = useRef(0);
  const deadlineRef = useRef(0);
  const sawDown = useRef(false);
  const statusRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const ac = new AbortController();
    getRestartPreview(ac.signal)
      .then(setPreview)
      .catch((e) => !isAbort(e) && setErr(errorText(e, 'Could not load what would change')));
    return () => ac.abort();
  }, []);

  const polling = phase === 'draining' || phase === 'restarting';
  useEffect(() => {
    if (!polling) return;
    let stopped = false;
    const tick = async () => {
      const r = await probe(bootRef.current);
      if (stopped) return;
      const now = Date.now();
      setElapsed(now - startRef.current);
      if (r === 'new') {
        setPhase('online');
        onBackOnline();
        return;
      }
      if (r === 'down') sawDown.current = true;
      if (sawDown.current || now - startRef.current > DRAIN_MS) setPhase((p) => (p === 'draining' ? 'restarting' : p));
      if (now > deadlineRef.current) setPhase('timeout');
    };
    const t = window.setInterval(tick, POLL_MS);
    void tick();
    return () => {
      stopped = true;
      window.clearInterval(t);
    };
  }, [polling, onBackOnline]);

  useEffect(() => {
    if (phase !== 'confirm') statusRef.current?.focus();
  }, [phase]);

  const nothingPending = !!preview && preview.pending.length === 0;
  const ready = !!preview && preview.available && typed.trim().toLowerCase() === 'restart' && !busy;

  const start = async () => {
    if (!preview) return;
    setBusy(true);
    setErr(null);
    try {
      const r = await restartServer(nothingPending);
      bootRef.current = r.boot_id;
      startRef.current = Date.now();
      deadlineRef.current = Date.now() + GIVE_UP_MS;
      sawDown.current = false;
      setPhase('draining');
    } catch (e) {
      setErr(errorText(e, 'The restart could not be started'));
    } finally {
      setBusy(false);
    }
  };

  const keepWaiting = useCallback(() => {
    deadlineRef.current = Date.now() + GIVE_UP_MS;
    setPhase('restarting');
  }, []);

  const closable = phase === 'confirm' || phase === 'online' || phase === 'timeout';
  const title = phase === 'confirm' ? 'Restart the server to apply changes?' : phase === 'online' ? 'Restart complete' : phase === 'timeout' ? 'Still restarting' : 'Restarting the server';

  return (
    <Modal title={title} onClose={() => closable && !busy && onClose()} widthClass="max-w-xl">
      {phase === 'confirm' ? (
        <div className="space-y-4 text-sm text-gray-700">
          {!preview && !err && <p className="text-gray-600">Checking what would change and what is running…</p>}
          {preview && (
            <>
              <section aria-labelledby="restart-pending">
                <h4 id="restart-pending" className="font-medium text-gray-900 mb-1">
                  Changes that will apply
                </h4>
                {preview.pending.length === 0 ? (
                  <p className="text-gray-600">No saved change is waiting. The server would restart with the same settings.</p>
                ) : (
                  <ul className="list-disc list-inside space-y-0.5">
                    {preview.pending.map((p) => (
                      <li key={p.key}>
                        {p.label} <code className="text-xs text-gray-400">{p.key}</code>
                      </li>
                    ))}
                  </ul>
                )}
              </section>
              <section aria-labelledby="restart-jobs">
                <h4 id="restart-jobs" className="font-medium text-gray-900 mb-1">
                  Running jobs ({preview.active_jobs.length})
                </h4>
                {preview.active_jobs.length === 0 ? (
                  <p className="text-gray-600">Nothing is running.</p>
                ) : (
                  <ul className="max-h-40 overflow-y-auto divide-y divide-gray-100 border border-gray-200 rounded-lg">
                    {preview.active_jobs.map((j) => (
                      <li key={j.id} className="px-3 py-1.5 flex flex-wrap gap-x-3 text-xs">
                        <span className="font-medium text-gray-900">{j.type}</span>
                        {j.case_code && <span>{j.case_code}</span>}
                        {j.product_id ? <span>product {j.product_id}</span> : null}
                        <span className="text-gray-500">{j.status}</span>
                        {j.started_at && <span className="text-gray-500 tabular-nums">since {formatInZone(j.started_at)}</span>}
                      </li>
                    ))}
                  </ul>
                )}
                <p className="mt-2 flex gap-2 items-start text-amber-900 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2">
                  <AlertTriangle className="w-4 h-4 mt-0.5 shrink-0" aria-hidden="true" />
                  <span>
                    Running case runs re-attach after the restart. A running case creation restarts from its first step. Each restart uses one of a job's two automatic retries; other running jobs are marked failed. The dashboard is unavailable for up to a minute.
                  </span>
                </p>
              </section>
              {!preview.available && <p className="text-red-700">This server process cannot restart itself. Restart it on the host.</p>}
              <label className="block">
                <span className="block mb-1 font-medium">
                  Type <span className="font-mono">restart</span> to confirm
                </span>
                <input
                  className={`${inputCls} w-full`}
                  value={typed}
                  onChange={(e) => setTyped(e.target.value)}
                  onKeyDown={(e) => e.key === 'Enter' && ready && void start()}
                  autoComplete="off"
                  spellCheck={false}
                  autoFocus
                  aria-describedby={err ? 'restart-err' : undefined}
                />
              </label>
            </>
          )}
          {err && (
            <p id="restart-err" role="alert" className="text-red-700 break-words">
              {err}
            </p>
          )}
          <div className="flex justify-end gap-2 pt-1">
            <button type="button" className="btn btn-secondary h-9 px-3 text-sm" disabled={busy} onClick={onClose}>
              Cancel
            </button>
            <SubmitButton loading={busy} loadingLabel="Starting…" disabled={!ready} onClick={start} className="btn btn-danger h-9 px-3 text-sm">
              <RotateCw className="w-4 h-4" aria-hidden="true" /> Restart now
            </SubmitButton>
          </div>
        </div>
      ) : (
        <div className="space-y-4 text-sm text-gray-700">
          <div ref={statusRef} tabIndex={-1} role="status" aria-live="polite" className="outline-none">
            <ol className="space-y-2">
              <Step label="Draining: finishing requests in flight" state={phase === 'draining' ? 'active' : 'done'} />
              <Step label="Restarting: the container starts again with the saved settings" state={phase === 'draining' ? 'todo' : phase === 'online' ? 'done' : 'active'} />
              <Step label="Back online" state={phase === 'online' ? 'done' : 'todo'} />
            </ol>
            {polling && <p className="mt-3 text-xs text-gray-500 tabular-nums">{Math.round(elapsed / 1000)} s</p>}
          </div>
          {phase === 'online' && <p className="text-green-800">The server is back with the new settings. The page has been reloaded.</p>}
          {phase === 'timeout' && (
            <p className="flex gap-2 items-start text-amber-900 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2">
              <AlertTriangle className="w-4 h-4 mt-0.5 shrink-0" aria-hidden="true" />
              <span>
                The server has not answered for two minutes. Check the backend container on the host (see <code>deploy/qa-tool/README.md</code>, "Configuration storage", for how to undo a saved value that stops it from starting).
              </span>
            </p>
          )}
          <div className="flex justify-end gap-2">
            {phase === 'timeout' && (
              <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={keepWaiting}>
                Keep waiting
              </button>
            )}
            {closable && (
              <button type="button" className="btn btn-primary h-9 px-3 text-sm" onClick={onClose} autoFocus>
                Close
              </button>
            )}
          </div>
        </div>
      )}
    </Modal>
  );
}

function Step({ label, state }: { label: string; state: 'todo' | 'active' | 'done' }) {
  return (
    <li className={`flex items-center gap-2 ${state === 'todo' ? 'text-gray-400' : 'text-gray-800'}`}>
      {state === 'done' ? (
        <CheckCircle2 className="w-5 h-5 text-green-600" aria-hidden="true" />
      ) : state === 'active' ? (
        <Loader2 className="w-5 h-5 text-primary-600 animate-spin" aria-hidden="true" />
      ) : (
        <Circle className="w-5 h-5" aria-hidden="true" />
      )}
      <span>
        {label}
        <span className="sr-only">{state === 'done' ? ' (done)' : state === 'active' ? ' (in progress)' : ' (waiting)'}</span>
      </span>
    </li>
  );
}
