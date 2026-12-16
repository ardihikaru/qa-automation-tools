import { useCallback, useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { Link } from 'react-router-dom';
import { Plus, RefreshCw, Server, Trash2, Edit2, PlayCircle, Clock, CheckCircle2, AlertTriangle, XCircle, FlaskConical } from 'lucide-react';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { jobHref } from '../knowledge/CaseAutomation';

export interface QueueJobSummary {
  id: string;
  job_id: string;
  type: string;
  case_code?: string;
  created_at: string;
  started_at?: string;
  position?: number;
}

export interface SmokeTestStep {
  name: string;
  ok: boolean;
  duration_ms: number;
  detail?: string;
}

export interface SmokeTestResult {
  ok: boolean;
  duration_ms: number;
  browser_version?: string;
  seed?: string;
  steps: SmokeTestStep[];
  error?: string;
}

export interface WorkerStatus {
  id: string;
  name: string;
  ssh_host: string;
  url: string;
  has_token: boolean;
  is_local: boolean;
  max_concurrency: number;
  max_queue: number;
  enabled: boolean;
  notes: string;
  source: 'db' | 'env';
  status: 'ok' | 'degraded' | 'unreachable' | 'disabled' | string;
  chromium?: string;
  active_count: number;
  queued_count: number;
  active: QueueJobSummary[];
  queued: QueueJobSummary[];
  memory?: { current_mb?: number; max_mb?: number; peak_mb?: number };
  rss_mb?: number;
  health_error?: string;
  checked_at?: string;
}

interface WorkerForm {
  name: string;
  ssh_host: string;
  url: string;
  token: string;
  is_local: boolean;
  max_concurrency: number;
  max_queue: number;
  enabled: boolean;
  notes: string;
}

const EMPTY_FORM: WorkerForm = {
  name: '',
  ssh_host: '',
  url: 'http://10.8.0.x:8141',
  token: '',
  is_local: false,
  max_concurrency: 1,
  max_queue: 10,
  enabled: true,
  notes: '',
};

function statusBadge(st: string) {
  if (st === 'ok') return 'badge badge-success';
  if (st === 'degraded' || st === 'disabled') return 'badge badge-warning';
  return 'badge badge-error';
}

function StatusIcon({ st }: { st: string }) {
  if (st === 'ok') return <CheckCircle2 className="w-4 h-4 text-green-600 shrink-0" aria-hidden="true" />;
  if (st === 'degraded' || st === 'disabled') return <AlertTriangle className="w-4 h-4 text-amber-600 shrink-0" aria-hidden="true" />;
  return <XCircle className="w-4 h-4 text-red-600 shrink-0" aria-hidden="true" />;
}

export default function WorkersTab() {
  const toast = useToast();
  const [workers, setWorkers] = useState<WorkerStatus[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [autoRefresh, setAutoRefresh] = useState(true);
  const [testingId, setTestingId] = useState<string | null>(null);
  const [smokeRunningId, setSmokeRunningId] = useState<string | null>(null);
  const [smokeResults, setSmokeResults] = useState<Record<string, SmokeTestResult>>({});

  const [modalOpen, setModalOpen] = useState(false);
  const [editId, setEditId] = useState<string | null>(null);
  const [form, setForm] = useState<WorkerForm>(EMPTY_FORM);
  const [saving, setSaving] = useState(false);
  const [formErr, setFormErr] = useState<string | null>(null);

  const load = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    setError(null);
    try {
      const res = await fetch('/api/workers', { credentials: 'include' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data?.error || `Failed to load workers (${res.status})`);
      setWorkers(Array.isArray(data.workers) ? data.workers : []);
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Failed to load workers');
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    if (!autoRefresh) return;
    const h = window.setInterval(() => void load(true), 5000);
    return () => window.clearInterval(h);
  }, [autoRefresh, load]);

  const openAdd = () => {
    setEditId(null);
    setForm(EMPTY_FORM);
    setFormErr(null);
    setModalOpen(true);
  };

  const openEdit = (w: WorkerStatus) => {
    setEditId(w.id);
    setForm({
      name: w.name,
      ssh_host: w.ssh_host,
      url: w.url,
      token: '',
      is_local: w.is_local,
      max_concurrency: w.max_concurrency || 1,
      max_queue: w.max_queue ?? 10,
      enabled: w.enabled,
      notes: w.notes,
    });
    setFormErr(null);
    setModalOpen(true);
  };

  const saveWorker = async () => {
    setSaving(true);
    setFormErr(null);
    try {
      const url = editId ? `/api/workers/${encodeURIComponent(editId)}` : '/api/workers';
      const method = editId ? 'PUT' : 'POST';
      const res = await fetch(url, {
        method,
        credentials: 'include',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(form),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data?.error || `Failed to save worker (${res.status})`);
      toast.success(editId ? `Worker "${form.name}" updated.` : `Worker "${form.name}" added.`);
      setModalOpen(false);
      await load();
    } catch (e) {
      setFormErr(e instanceof Error ? e.message : 'Failed to save worker');
    } finally {
      setSaving(false);
    }
  };

  const deleteWorker = async (w: WorkerStatus) => {
    if (!window.confirm(`Remove worker "${w.name}" (${w.url})?`)) return;
    try {
      const res = await fetch(`/api/workers/${encodeURIComponent(w.id)}`, { method: 'DELETE', credentials: 'include' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data?.error || `Delete failed (${res.status})`);
      toast.success(`Worker "${w.name}" removed.`);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Failed to delete worker');
    }
  };

  const testWorker = async (w: WorkerStatus) => {
    setTestingId(w.id);
    try {
      const res = await fetch(`/api/workers/${encodeURIComponent(w.id)}/test`, { method: 'POST', credentials: 'include' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data?.error || `Test failed (${res.status})`);
      const updated = data.worker as WorkerStatus;
      setWorkers((cur) => cur.map((x) => (x.id === w.id ? updated : x)));
      if (updated.status === 'ok') toast.success(`${w.name}: healthy (${updated.active_count}/${updated.max_concurrency} active, ${updated.queued_count} queued)`);
      else toast.error(`${w.name}: ${updated.status}${updated.health_error ? ` — ${updated.health_error}` : ''}`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Test failed');
    } finally {
      setTestingId(null);
    }
  };

  const runWorkerSmokeTest = async (w: WorkerStatus) => {
    setSmokeRunningId(w.id);
    try {
      const res = await fetch(`/api/workers/${encodeURIComponent(w.id)}/smoke-test`, { method: 'POST', credentials: 'include' });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data?.error || `Smoke test failed (${res.status})`);
      const result = data.result as SmokeTestResult;
      setSmokeResults((cur) => ({ ...cur, [w.id]: result }));
      if (result.ok) {
        toast.success(`${w.name}: Playwright test passed in ${(result.duration_ms / 1000).toFixed(1)}s`);
      } else {
        toast.error(`${w.name}: Playwright test failed — ${result.error || 'unknown error'}`);
      }
    } catch (e) {
      const msg = e instanceof Error ? e.message : 'Smoke test failed';
      setSmokeResults((cur) => ({ ...cur, [w.id]: { ok: false, duration_ms: 0, steps: [], error: msg } }));
      toast.error(`${w.name}: ${msg}`);
    } finally {
      setSmokeRunningId(null);
    }
  };

  const onlineCount = workers.filter((w) => w.status === 'ok').length;
  const totalActive = workers.reduce((s, w) => s + (w.active_count ?? 0), 0);
  const totalCapacity = workers.filter((w) => w.enabled && w.status === 'ok').reduce((s, w) => s + (w.max_concurrency || 1), 0);
  const totalQueued = workers.reduce((s, w) => s + (w.queued_count ?? 0), 0);

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 className="text-lg font-semibold text-gray-900">Playwright Executor Workers</h2>
          <p className="text-sm text-gray-600">
            Register local or remote WireGuard VMs running <code className="font-mono text-xs">playwright-executor</code>. Standalone <code className="font-mono text-xs">case_run</code> jobs dispatch to the least-loaded healthy worker; <code className="font-mono text-xs">case_create</code> stays on a local worker.
          </p>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <label className="inline-flex items-center gap-1.5 text-xs text-gray-600 cursor-pointer select-none">
            <input type="checkbox" checked={autoRefresh} onChange={(e) => setAutoRefresh(e.target.checked)} className="rounded border-gray-300" />
            Auto-refresh (5s)
          </label>
          <button type="button" onClick={() => void load()} className="btn btn-secondary h-8 px-3 text-sm gap-1.5">
            <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} aria-hidden="true" />
            Refresh
          </button>
          <button type="button" onClick={openAdd} className="btn btn-primary h-8 px-3 text-sm gap-1.5">
            <Plus className="w-4 h-4" aria-hidden="true" />
            Add worker
          </button>
        </div>
      </div>

      {/* Fleet Summary */}
      <div className="grid grid-cols-2 sm:grid-cols-4 gap-3">
        <div className="card p-3">
          <div className="text-xs text-gray-500 uppercase tracking-wide">Workers Online</div>
          <div className="text-xl font-semibold text-gray-900 tabular-nums mt-0.5">
            {onlineCount} <span className="text-sm font-normal text-gray-500">/ {workers.length}</span>
          </div>
        </div>
        <div className="card p-3">
          <div className="text-xs text-gray-500 uppercase tracking-wide">Active Jobs</div>
          <div className="text-xl font-semibold text-blue-700 tabular-nums mt-0.5">
            {totalActive} <span className="text-sm font-normal text-gray-500">/ {totalCapacity} slots</span>
          </div>
        </div>
        <div className="card p-3">
          <div className="text-xs text-gray-500 uppercase tracking-wide">In Queue</div>
          <div className="text-xl font-semibold text-amber-700 tabular-nums mt-0.5">{totalQueued}</div>
        </div>
        <div className="card p-3">
          <div className="text-xs text-gray-500 uppercase tracking-wide">Dispatch Mode</div>
          <div className="text-sm font-medium text-gray-900 mt-1">Least-loaded healthy</div>
        </div>
      </div>

      {error && (
        <div role="alert" className="rounded-lg border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
          {error}
        </div>
      )}

      {workers.length === 0 && !loading ? (
        <div className="card p-8 text-center text-sm text-gray-500">
          No Playwright executor workers configured yet. Click <strong>Add worker</strong> to register one.
        </div>
      ) : (
        <div className="space-y-3">
          {workers.map((w) => (
            <section key={w.id} className="card">
              <div className="card-header flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2 min-w-0">
                  <StatusIcon st={w.status} />
                  <Server className="w-4 h-4 text-gray-500 shrink-0" aria-hidden="true" />
                  <span className="font-semibold text-gray-900">{w.name}</span>
                  <span className={statusBadge(w.status)}>{w.status}</span>
                  <span className={`badge ${w.is_local ? 'bg-indigo-100 text-indigo-800' : 'bg-gray-100 text-gray-700'}`}>
                    {w.is_local ? 'Local (case_run + case_create)' : 'Remote (case_run)'}
                  </span>
                  {w.source === 'env' && <span className="badge bg-gray-100 text-gray-600">env-default</span>}
                  {w.ssh_host && <span className="font-mono text-xs px-2 py-0.5 rounded bg-gray-100 text-gray-700">{w.ssh_host}</span>}
                </div>
                <div className="flex flex-wrap items-center gap-1.5">
                  <button
                    type="button"
                    disabled={smokeRunningId === w.id || !w.enabled}
                    onClick={() => void runWorkerSmokeTest(w)}
                    title="Run a randomized headless Chromium Playwright test script on this worker"
                    className="btn btn-primary h-7 px-2.5 text-xs gap-1"
                  >
                    <FlaskConical className={`w-3.5 h-3.5 ${smokeRunningId === w.id ? 'animate-pulse' : ''}`} aria-hidden="true" />
                    {smokeRunningId === w.id ? 'Running test…' : 'Run test'}
                  </button>
                  <button
                    type="button"
                    disabled={testingId === w.id}
                    onClick={() => void testWorker(w)}
                    title="Ping /health and /v1/queue"
                    className="btn btn-secondary h-7 px-2.5 text-xs"
                  >
                    {testingId === w.id ? 'Pinging…' : 'Ping'}
                  </button>
                  {w.source !== 'env' && (
                    <>
                      <button type="button" onClick={() => openEdit(w)} className="btn btn-secondary h-7 px-2 text-xs" aria-label={`Edit ${w.name}`}>
                        <Edit2 className="w-3.5 h-3.5" />
                      </button>
                      <button type="button" onClick={() => void deleteWorker(w)} className="btn btn-secondary h-7 px-2 text-xs text-red-700 hover:bg-red-50" aria-label={`Delete ${w.name}`}>
                        <Trash2 className="w-3.5 h-3.5" />
                      </button>
                    </>
                  )}
                </div>
              </div>

              <div className="card-body space-y-3">
                <div className="grid grid-cols-1 sm:grid-cols-4 gap-3 text-sm">
                  <div>
                    <div className="text-xs text-gray-500">Endpoint</div>
                    <div className="font-mono text-xs text-gray-900 break-all mt-0.5">{w.url}</div>
                  </div>
                  <div>
                    <div className="text-xs text-gray-500">Job Capacity</div>
                    <div className="text-gray-900 tabular-nums mt-0.5">
                      <strong>{w.active_count}</strong> / {w.max_concurrency} running · <strong>{w.queued_count}</strong> / {w.max_queue} queued
                    </div>
                  </div>
                  <div>
                    <div className="text-xs text-gray-500">Memory (cgroup / RSS)</div>
                    <div className="text-gray-900 tabular-nums mt-0.5">
                      {w.memory?.current_mb !== undefined
                        ? `${w.memory.current_mb} MiB${w.memory.max_mb ? ` / ${w.memory.max_mb} MiB` : ''}${w.memory.peak_mb ? ` (peak ${w.memory.peak_mb} MiB)` : ''}`
                        : w.rss_mb
                          ? `${w.rss_mb} MiB RSS`
                          : '–'}
                    </div>
                  </div>
                  <div>
                    <div className="text-xs text-gray-500">Chromium</div>
                    <div className="text-gray-900 mt-0.5">{w.chromium || '–'}</div>
                  </div>
                </div>

                {w.health_error && (
                  <p className="text-xs text-red-700 bg-red-50 border border-red-100 rounded px-2.5 py-1.5 break-words">{w.health_error}</p>
                )}

                {w.notes && <p className="text-xs text-gray-600">{w.notes}</p>}

                {/* Smoke Test Verification Result */}
                {smokeResults[w.id] && (() => {
                  const sr = smokeResults[w.id];
                  return (
                    <div
                      className={`rounded-lg border px-3 py-2.5 text-xs space-y-1.5 ${
                        sr.ok ? 'border-green-200 bg-green-50/70 text-green-900' : 'border-red-200 bg-red-50/70 text-red-900'
                      }`}
                    >
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-2 font-medium">
                          <span>{sr.ok ? 'Playwright test passed' : 'Playwright test failed'}</span>
                          <span className="tabular-nums opacity-80">{(sr.duration_ms / 1000).toFixed(2)}s</span>
                          {sr.browser_version && <span className="font-mono opacity-80">Chromium {sr.browser_version}</span>}
                          {sr.seed && <span className="font-mono opacity-75">seed: {sr.seed}</span>}
                        </div>
                        <button
                          type="button"
                          onClick={() =>
                            setSmokeResults((cur) => {
                              const next = { ...cur };
                              delete next[w.id];
                              return next;
                            })
                          }
                          className="text-xs opacity-60 hover:opacity-100"
                          aria-label="Dismiss test result"
                        >
                          ×
                        </button>
                      </div>
                      {sr.steps.length > 0 && (
                        <ul className="space-y-0.5">
                          {sr.steps.map((st, idx) => (
                            <li key={idx} className="flex flex-wrap items-center gap-1.5">
                              <span>{st.ok ? '✓' : '✗'}</span>
                              <span className="font-medium">{st.name}</span>
                              <span className="tabular-nums opacity-75">({st.duration_ms} ms)</span>
                              {st.detail && <span className="font-mono opacity-80">— {st.detail}</span>}
                            </li>
                          ))}
                        </ul>
                      )}
                      {sr.error && <p className="font-mono break-words text-red-800">{sr.error}</p>}
                    </div>
                  );
                })()}

                {/* Live Active & Queued Jobs */}
                {(w.active.length > 0 || w.queued.length > 0) && (
                  <div className="border-t border-gray-100 pt-2.5 space-y-2">
                    {w.active.length > 0 && (
                      <div className="space-y-1">
                        <div className="text-xs font-medium text-blue-800 flex items-center gap-1">
                          <PlayCircle className="w-3.5 h-3.5" /> Running now ({w.active.length})
                        </div>
                        <ul className="flex flex-wrap gap-2">
                          {w.active.map((j) => (
                            <li key={j.id} className="inline-flex items-center gap-1.5 rounded-md bg-blue-50 border border-blue-200 px-2 py-1 text-xs">
                              <span className="font-mono font-medium text-blue-900">{j.case_code || j.type}</span>
                              {j.job_id && (
                                <Link to={jobHref(j.job_id)} className="text-primary-700 hover:underline font-mono">
                                  #{j.job_id}
                                </Link>
                              )}
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}
                    {w.queued.length > 0 && (
                      <div className="space-y-1">
                        <div className="text-xs font-medium text-amber-800 flex items-center gap-1">
                          <Clock className="w-3.5 h-3.5" /> Queued ({w.queued.length})
                        </div>
                        <ul className="flex flex-wrap gap-2">
                          {w.queued.map((j) => (
                            <li key={j.id} className="inline-flex items-center gap-1.5 rounded-md bg-amber-50 border border-amber-200 px-2 py-1 text-xs">
                              <span className="text-amber-700 font-semibold">#{j.position ?? '?'}</span>
                              <span className="font-mono text-gray-900">{j.case_code || j.type}</span>
                              {j.job_id && (
                                <Link to={jobHref(j.job_id)} className="text-primary-700 hover:underline font-mono">
                                  {j.job_id}
                                </Link>
                              )}
                            </li>
                          ))}
                        </ul>
                      </div>
                    )}
                  </div>
                )}
              </div>
            </section>
          ))}
        </div>
      )}

      {/* Provisioning hint */}
      <details className="card">
        <summary className="px-4 py-2.5 text-sm font-medium text-gray-700 cursor-pointer select-none">
          How to install playwright-executor on an additional VM
        </summary>
        <div className="px-4 pb-3 text-xs text-gray-600 space-y-2 border-t border-gray-100 pt-2.5">
          <p>
            On the target VM (reachable over WireGuard), clone this repo, configure <code className="font-mono">~/.config/qa-automation/playwright-executor.env</code> (setting <code className="font-mono">EXECUTOR_BIND=&lt;wg-ip&gt;</code>, <code className="font-mono">EXECUTOR_TOKEN</code>, and optional <code className="font-mono">EXECUTOR_MAX_CONCURRENCY=1</code>), then run:
          </p>
          <pre className="bg-gray-900 text-gray-100 rounded-lg p-2.5 overflow-x-auto font-mono">
            {`cd ~/devel/projects/qa-automation-tools/deploy/playwright-executor && ./install.sh`}
          </pre>
          <p>Then click <strong>Add worker</strong> above with the VM&apos;s WireGuard URL (e.g. <code className="font-mono">http://10.x.x.x:8141</code>) and bearer token.</p>
        </div>
      </details>

      {/* Add / Edit Modal (rendered in document.body portal with flex-col so footer button is never clipped) */}
      {modalOpen &&
        createPortal(
          <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4" role="dialog" aria-modal="true" aria-label={editId ? 'Edit worker' : 'Add worker'}>
            <div className="flex flex-col max-h-[90vh] w-full max-w-lg bg-white rounded-xl shadow-xl overflow-hidden">
              <div className="shrink-0 px-5 py-3.5 border-b border-gray-200 flex items-center justify-between">
                <h3 className="text-base font-semibold text-gray-900">{editId ? 'Edit Playwright Worker' : 'Add Playwright Worker'}</h3>
                <button type="button" onClick={() => setModalOpen(false)} className="text-gray-400 hover:text-gray-600 text-lg leading-none" aria-label="Close">
                  ×
                </button>
              </div>
              <div className="min-h-0 flex-1 overflow-y-auto p-5 space-y-3 text-sm">
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div>
                  <label className="block text-xs font-medium text-gray-700 mb-1">Worker Name *</label>
                  <input
                    type="text"
                    value={form.name}
                    onChange={(e) => setForm({ ...form, name: e.target.value })}
                    placeholder="e.g. worker-vm-2"
                    className="w-full h-9 px-2.5 border border-gray-300 rounded-lg"
                  />
                </div>
                <div>
                  <label className="block text-xs font-medium text-gray-700 mb-1">SSH Host Label</label>
                  <input
                    type="text"
                    value={form.ssh_host}
                    onChange={(e) => setForm({ ...form, ssh_host: e.target.value })}
                    placeholder="e.g. ssh worker-vm-2"
                    className="w-full h-9 px-2.5 border border-gray-300 rounded-lg font-mono text-xs"
                  />
                </div>
              </div>
              <div>
                <label className="block text-xs font-medium text-gray-700 mb-1">Executor URL *</label>
                <input
                  type="url"
                  value={form.url}
                  onChange={(e) => setForm({ ...form, url: e.target.value })}
                  placeholder="http://10.8.0.x:8141"
                  className="w-full h-9 px-2.5 border border-gray-300 rounded-lg font-mono text-xs"
                />
              </div>
              <div>
                <label className="block text-xs font-medium text-gray-700 mb-1">
                  Bearer Token {editId ? '(leave blank to keep current)' : '*'}
                </label>
                <input
                  type="password"
                  value={form.token}
                  onChange={(e) => setForm({ ...form, token: e.target.value })}
                  placeholder={editId ? '••••••••' : 'EXECUTOR_TOKEN (>= 16 chars)'}
                  className="w-full h-9 px-2.5 border border-gray-300 rounded-lg font-mono text-xs"
                />
              </div>
              <div className="grid grid-cols-2 gap-3">
                <div>
                  <label className="block text-xs font-medium text-gray-700 mb-1">Max Concurrent Jobs</label>
                  <input
                    type="number"
                    min={1}
                    max={16}
                    value={form.max_concurrency}
                    onChange={(e) => setForm({ ...form, max_concurrency: Math.max(1, Number(e.target.value) || 1) })}
                    className="w-full h-9 px-2.5 border border-gray-300 rounded-lg"
                  />
                </div>
                <div>
                  <label className="block text-xs font-medium text-gray-700 mb-1">Max Queue Size</label>
                  <input
                    type="number"
                    min={0}
                    max={100}
                    value={form.max_queue}
                    onChange={(e) => setForm({ ...form, max_queue: Math.max(0, Number(e.target.value) || 0) })}
                    className="w-full h-9 px-2.5 border border-gray-300 rounded-lg"
                  />
                </div>
              </div>
              <div className="flex flex-wrap gap-4 pt-1">
                <label className="inline-flex items-center gap-2 text-xs text-gray-700 cursor-pointer">
                  <input type="checkbox" checked={form.enabled} onChange={(e) => setForm({ ...form, enabled: e.target.checked })} className="rounded border-gray-300" />
                  Enabled for scheduling
                </label>
                <label className="inline-flex items-center gap-2 text-xs text-gray-700 cursor-pointer">
                  <input type="checkbox" checked={form.is_local} onChange={(e) => setForm({ ...form, is_local: e.target.checked })} className="rounded border-gray-300" />
                  Local app-host worker (supports <code className="font-mono">case_create</code>)
                </label>
              </div>
              <div>
                <label className="block text-xs font-medium text-gray-700 mb-1">Notes</label>
                <input
                  type="text"
                  value={form.notes}
                  onChange={(e) => setForm({ ...form, notes: e.target.value })}
                  placeholder="Optional VM spec or notes"
                  className="w-full h-9 px-2.5 border border-gray-300 rounded-lg"
                />
              </div>
              {formErr && (
                <p role="alert" className="text-xs text-red-700 bg-red-50 border border-red-200 rounded px-2.5 py-1.5">
                  {formErr}
                </p>
              )}
            </div>
              <div className="shrink-0 px-5 py-3 bg-gray-50 border-t border-gray-200 flex justify-end gap-2">
                <button type="button" onClick={() => setModalOpen(false)} className="btn btn-secondary h-8 px-3 text-sm">
                  Cancel
                </button>
                <SubmitButton loading={saving} loadingLabel="Saving…" onClick={saveWorker} className="btn btn-primary h-8 px-3 text-sm">
                  {editId ? 'Save changes' : 'Add worker'}
                </SubmitButton>
              </div>
            </div>
          </div>,
          document.body,
        )}
    </div>
  );
}
