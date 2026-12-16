import { useCallback, useEffect, useRef, useState } from 'react';
import { ArrowDown, ArrowUp, CheckCircle2, Plus, ShieldCheck, Trash2, Wrench, X, XCircle, Zap } from 'lucide-react';
import { useToast } from '../../components/Toast';
import { api } from '../products/api';

export interface FallbackStep {
  provider: string;
  heavy_model: string;
  standard_model: string;
  fallback_on: string[];
}

export interface AIProfile {
  id: string;
  name: string;
  description?: string;
  gateway_type: string;
  base_url: string;
  auth_type: 'basic' | 'bearer' | 'none';
  has_secret: boolean;
  default_tier: 'heavy' | 'standard';
  chain: FallbackStep[];
  is_default: boolean;
  updated_by_name?: string;
  updated_at?: string;
}

interface ProfilesResponse {
  storage_enabled: boolean;
  can_edit: boolean;
  profiles: AIProfile[];
}

interface ProbeResult {
  ok: boolean;
  message: string;
  latency_ms: number;
  steps?: { step: number; provider: string; available: boolean; note?: string }[];
}

const emptyStep = (): FallbackStep => ({
  provider: '',
  heavy_model: '',
  standard_model: '',
  fallback_on: ['quota', 'unavailable'],
});

function hostOf(raw: string): string {
  try {
    const u = new URL(raw);
    return `${u.protocol}//${u.host}`;
  } catch {
    return raw;
  }
}

export default function AiProfilesSection() {
  const toast = useToast();
  const [data, setData] = useState<ProfilesResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [probes, setProbes] = useState<Record<string, ProbeResult>>({});
  const [modalOpen, setModalOpen] = useState(false);
  const [editing, setEditing] = useState<AIProfile | null>(null);

  const load = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api<ProfilesResponse>('/api/settings/ai-profiles');
      setData(res);
    } catch (e) {
      setError(e instanceof Error ? e.message : 'Could not load AI profiles');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const setDefault = async (p: AIProfile) => {
    if (busyId) return;
    setBusyId(p.id);
    try {
      await api(`/api/settings/ai-profiles/${encodeURIComponent(p.id)}/default`, { method: 'POST' });
      toast.success(`Default AI profile set to ${p.name}. Active immediately.`);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Could not switch default profile');
    } finally {
      setBusyId(null);
    }
  };

  const testProfile = async (p: AIProfile) => {
    if (busyId) return;
    setBusyId(p.id);
    try {
      const res = await api<ProbeResult>(`/api/settings/ai-profiles/${encodeURIComponent(p.id)}/test`, { method: 'POST' });
      setProbes((cur) => ({ ...cur, [p.id]: res }));
      if (res.ok) toast.success(`${p.name}: ${res.message}`);
      else toast.error(`${p.name}: ${res.message}`);
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Connection test failed');
    } finally {
      setBusyId(null);
    }
  };

  const removeProfile = async (p: AIProfile) => {
    if (busyId || p.is_default) return;
    setBusyId(p.id);
    try {
      await api(`/api/settings/ai-profiles/${encodeURIComponent(p.id)}`, { method: 'DELETE' });
      toast.success(`Deleted AI profile ${p.name}.`);
      await load();
    } catch (e) {
      toast.error(e instanceof Error ? e.message : 'Could not delete profile');
    } finally {
      setBusyId(null);
    }
  };

  const profiles = data?.profiles ?? [];
  const canEdit = data?.can_edit ?? false;

  return (
    <section className="card" aria-labelledby="ai-profiles-heading">
      <div className="card-header flex flex-wrap items-center justify-between gap-3">
        <div>
          <h3 id="ai-profiles-heading" className="text-lg font-semibold flex items-center gap-2">
            <Zap className="w-4 h-4 text-primary-600" aria-hidden="true" />
            AI Profiles
          </h3>
          <p className="text-xs text-gray-500 mt-0.5">
            Single-gate AI connections with ordered tier-pair fallback chains. Switching default applies immediately without restart.
          </p>
        </div>
        {canEdit && (
          <button
            type="button"
            onClick={() => {
              setEditing(null);
              setModalOpen(true);
            }}
            className="btn btn-primary h-9 px-3 text-sm inline-flex items-center gap-1.5 transition-transform duration-150 active:scale-[0.97] motion-reduce:transition-none"
          >
            <Plus className="w-4 h-4" aria-hidden="true" /> Add Profile
          </button>
        )}
      </div>

      <div className="card-body space-y-3">
        {loading && !data && <p className="text-sm text-gray-500">Loading AI profiles…</p>}
        {error && (
          <div role="alert" className="text-sm text-red-700 flex items-center justify-between gap-2">
            <span>{error}</span>
            <button type="button" className="btn btn-secondary h-8 px-2.5 text-xs" onClick={() => void load()}>
              Retry
            </button>
          </div>
        )}
        {!loading && !error && profiles.length === 0 && (
          <p className="text-sm text-gray-500">No AI profiles configured yet. Add a profile to connect your AI REST gateway.</p>
        )}

        <div className="space-y-3">
          {profiles.map((p) => {
            const probe = probes[p.id];
            const isBusy = busyId === p.id;
            return (
              <div
                key={p.id}
                className={`rounded-xl border p-4 transition-colors duration-150 ${
                  p.is_default ? 'border-primary-500 bg-primary-50/30' : 'border-gray-200 bg-white'
                }`}
              >
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0 space-y-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-sm text-gray-900">{p.name}</span>
                      {p.is_default && (
                        <span className="inline-flex items-center gap-1 rounded-full bg-primary-100 text-primary-800 px-2 py-0.5 text-xs font-medium">
                          <ShieldCheck className="w-3.5 h-3.5" aria-hidden="true" /> Default
                        </span>
                      )}
                      <span className="rounded-full bg-gray-100 text-gray-700 px-2 py-0.5 text-xs font-mono">
                        {p.auth_type}
                      </span>
                      <span className="rounded-full bg-gray-100 text-gray-700 px-2 py-0.5 text-xs">
                        tier: {p.default_tier}
                      </span>
                    </div>
                    {p.description && <p className="text-xs text-gray-600">{p.description}</p>}
                    <p className="text-xs font-mono text-gray-500 break-all">{hostOf(p.base_url)}</p>
                  </div>

                  <div className="flex flex-wrap items-center gap-2 shrink-0">
                    {canEdit && (
                      <>
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => void testProfile(p)}
                          className="btn btn-secondary h-8 px-2.5 text-xs transition-transform duration-150 active:scale-[0.97] motion-reduce:transition-none"
                        >
                          {isBusy ? 'Working…' : 'Test'}
                        </button>
                        {!p.is_default && (
                          <button
                            type="button"
                            disabled={isBusy}
                            onClick={() => void setDefault(p)}
                            className="btn btn-primary h-8 px-2.5 text-xs transition-transform duration-150 active:scale-[0.97] motion-reduce:transition-none"
                          >
                            Set Default
                          </button>
                        )}
                        <button
                          type="button"
                          disabled={isBusy}
                          onClick={() => {
                            setEditing(p);
                            setModalOpen(true);
                          }}
                          className="btn btn-secondary h-8 px-2.5 text-xs inline-flex items-center gap-1 transition-transform duration-150 active:scale-[0.97] motion-reduce:transition-none"
                        >
                          <Wrench className="w-3.5 h-3.5" aria-hidden="true" /> Edit
                        </button>
                        <button
                          type="button"
                          disabled={isBusy || p.is_default}
                          title={p.is_default ? 'Set another profile as default before deleting this one' : 'Delete profile'}
                          onClick={() => void removeProfile(p)}
                          className="btn btn-secondary h-8 px-2 text-xs text-red-700 disabled:opacity-40 transition-transform duration-150 active:scale-[0.97] motion-reduce:transition-none"
                          aria-label={`Delete ${p.name}`}
                        >
                          <Trash2 className="w-3.5 h-3.5" aria-hidden="true" />
                        </button>
                      </>
                    )}
                  </div>
                </div>

                {/* Ordered Fallback Chain Pills (Miller's Law: scannable left-to-right flow) */}
                <div className="mt-3 flex flex-wrap items-center gap-1.5" aria-label="Fallback chain">
                  {p.chain.map((st, idx) => (
                    <div key={`${p.id}-s-${idx}`} className="inline-flex items-center gap-1.5">
                      <span className="inline-flex items-center gap-1.5 rounded-lg border border-gray-200 bg-gray-50 px-2.5 py-1 text-xs">
                        <span className="inline-flex h-4 w-4 items-center justify-center rounded-full bg-gray-200 text-[10px] font-semibold text-gray-700">
                          {idx + 1}
                        </span>
                        <span className="font-mono font-medium text-gray-900">{st.provider}</span>
                        {(st.heavy_model || st.standard_model) && (
                          <span className="text-gray-500 font-mono text-[11px]">
                            ({[st.heavy_model, st.standard_model].filter(Boolean).join(' / ')})
                          </span>
                        )}
                      </span>
                      {idx < p.chain.length - 1 && (
                        <span className="text-gray-400 text-xs" aria-hidden="true">
                          →
                        </span>
                      )}
                    </div>
                  ))}
                </div>

                {probe && (
                  <div
                    role="status"
                    className={`mt-3 rounded-lg px-3 py-2 text-xs flex flex-wrap items-center gap-2 ${
                      probe.ok ? 'bg-green-50 text-green-800 border border-green-200' : 'bg-red-50 text-red-800 border border-red-200'
                    }`}
                  >
                    {probe.ok ? (
                      <CheckCircle2 className="w-4 h-4 shrink-0" aria-hidden="true" />
                    ) : (
                      <XCircle className="w-4 h-4 shrink-0" aria-hidden="true" />
                    )}
                    <span className="font-medium">{probe.message}</span>
                    {probe.steps && probe.steps.length > 0 && (
                      <span className="text-gray-600">
                        · {probe.steps.map((s) => `${s.provider}: ${s.available ? 'ok' : s.note}`).join(', ')}
                      </span>
                    )}
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>

      {modalOpen && (
        <ProfileModal
          initial={editing}
          onClose={() => setModalOpen(false)}
          onSaved={async () => {
            setModalOpen(false);
            await load();
          }}
        />
      )}
    </section>
  );
}

function ProfileModal({
  initial,
  onClose,
  onSaved,
}: {
  initial: AIProfile | null;
  onClose: () => void;
  onSaved: () => Promise<void>;
}) {
  const toast = useToast();
  const isEdit = !!initial;
  const dialogRef = useRef<HTMLDivElement>(null);

  const [name, setName] = useState(initial?.name ?? '');
  const [description, setDescription] = useState(initial?.description ?? '');
  const [baseURL, setBaseURL] = useState(initial?.base_url ?? '');
  const [authType, setAuthType] = useState<'basic' | 'bearer' | 'none'>(initial?.auth_type ?? 'basic');
  const [loginID, setLoginID] = useState('');
  const [secretKey, setSecretKey] = useState('');
  const [bearerToken, setBearerToken] = useState('');
  const [defaultTier, setDefaultTier] = useState<'heavy' | 'standard'>(initial?.default_tier ?? 'heavy');
  const [chain, setChain] = useState<FallbackStep[]>(initial?.chain?.length ? initial.chain : [emptyStep()]);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [onClose]);

  const urlOrAuthChanged =
    isEdit && (baseURL.trim().replace(/\/+$/, '') !== (initial?.base_url ?? '').replace(/\/+$/, '') || authType !== initial?.auth_type);
  const needsFreshSecret =
    authType !== 'none' &&
    (!isEdit || urlOrAuthChanged || !initial?.has_secret);

  const secretValid =
    authType === 'none' ||
    !needsFreshSecret ||
    (authType === 'basic' ? loginID.trim() !== '' && secretKey.trim() !== '' : bearerToken.trim() !== '');

  const formValid =
    name.trim().length > 0 &&
    /^https?:\/\/[^/\s]+$/.test(baseURL.trim().replace(/\/+$/, '')) &&
    chain.length > 0 &&
    chain.every((s) => s.provider.trim().length > 0) &&
    secretValid;

  const updateStep = (idx: number, patch: Partial<FallbackStep>) => {
    setChain((cur) => cur.map((s, i) => (i === idx ? { ...s, ...patch } : s)));
  };

  const moveStep = (idx: number, dir: -1 | 1) => {
    setChain((cur) => {
      const next = [...cur];
      const target = idx + dir;
      if (target < 0 || target >= next.length) return cur;
      [next[idx], next[target]] = [next[target], next[idx]];
      return next;
    });
  };

  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!formValid || saving) return;
    setSaving(true);
    setErr(null);
    try {
      const payload = {
        id: initial?.id ?? '',
        name: name.trim(),
        description: description.trim(),
        gateway_type: 'ai-manager',
        base_url: baseURL.trim().replace(/\/+$/, ''),
        auth_type: authType,
        default_tier: defaultTier,
        credentials:
          authType === 'basic'
            ? { login_id: loginID.trim(), secret_key: secretKey.trim() }
            : authType === 'bearer'
              ? { bearer_token: bearerToken.trim() }
              : {},
        chain: chain.map((s) => ({
          provider: s.provider.trim(),
          heavy_model: s.heavy_model.trim(),
          standard_model: s.standard_model.trim(),
          fallback_on: s.fallback_on.length ? s.fallback_on : ['quota', 'unavailable'],
        })),
      };
      if (isEdit) {
        await api(`/api/settings/ai-profiles/${encodeURIComponent(initial!.id)}`, {
          method: 'PUT',
          body: JSON.stringify(payload),
        });
        toast.success(`Updated AI profile ${payload.name}.`);
      } else {
        await api('/api/settings/ai-profiles', {
          method: 'POST',
          body: JSON.stringify(payload),
        });
        toast.success(`Added AI profile ${payload.name}.`);
      }
      await onSaved();
    } catch (e2) {
      setErr(e2 instanceof Error ? e2.message : 'Could not save profile');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/40 p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="ai-profile-modal-title"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialogRef}
        style={{ transitionTimingFunction: 'cubic-bezier(0.23, 1, 0.32, 1)' }}
        className="w-full max-w-2xl max-h-[90vh] overflow-y-auto rounded-2xl bg-white shadow-xl border border-gray-200 animate-[fadeScaleIn_200ms_cubic-bezier(0.23,1,0.32,1)] motion-reduce:animate-none"
      >
        <div className="flex items-center justify-between px-5 py-4 border-b border-gray-100">
          <h4 id="ai-profile-modal-title" className="text-base font-semibold text-gray-900">
            {isEdit ? `Edit AI Profile — ${initial?.name}` : 'Add AI Profile'}
          </h4>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close modal"
            className="p-1.5 rounded-lg text-gray-500 hover:bg-gray-100 transition-colors duration-150"
          >
            <X className="w-4 h-4" />
          </button>
        </div>

        <form onSubmit={submit} className="p-5 space-y-4">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">Profile name</label>
              <input
                type="text"
                required
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder="e.g. Primary Pool -> Backup"
                className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm"
              />
            </div>
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">Default model tier</label>
              <select
                value={defaultTier}
                onChange={(e) => setDefaultTier(e.target.value as 'heavy' | 'standard')}
                className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm bg-white"
              >
                <option value="heavy">Heavy (Opus / Neon)</option>
                <option value="standard">Standard (Sonnet / Argon)</option>
              </select>
            </div>
          </div>

          <div>
            <label className="block text-xs font-medium text-gray-700 mb-1">Description (optional)</label>
            <input
              type="text"
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder="Short note on when to use this profile"
              className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm"
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div className="sm:col-span-2">
              <label className="block text-xs font-medium text-gray-700 mb-1">Gateway Base URL</label>
              <input
                type="url"
                required
                value={baseURL}
                onChange={(e) => setBaseURL(e.target.value)}
                placeholder="https://ai-gateway.example.com"
                className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm font-mono"
              />
            </div>
            <div>
              <label className="block text-xs font-medium text-gray-700 mb-1">Auth Type</label>
              <select
                value={authType}
                onChange={(e) => setAuthType(e.target.value as 'basic' | 'bearer' | 'none')}
                className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm bg-white"
              >
                <option value="basic">Basic Auth</option>
                <option value="bearer">Bearer Token</option>
                <option value="none">None</option>
              </select>
            </div>
          </div>

          {authType === 'basic' && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-3 rounded-xl bg-gray-50 p-3 border border-gray-200">
              <div>
                <label className="block text-xs font-medium text-gray-700 mb-1">Login ID</label>
                <input
                  type="text"
                  autoComplete="off"
                  value={loginID}
                  onChange={(e) => setLoginID(e.target.value)}
                  placeholder={isEdit && !urlOrAuthChanged ? 'Leave blank to keep saved' : 'login_id'}
                  className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm font-mono bg-white"
                />
              </div>
              <div>
                <label className="block text-xs font-medium text-gray-700 mb-1">Secret Key</label>
                <input
                  type="password"
                  autoComplete="new-password"
                  value={secretKey}
                  onChange={(e) => setSecretKey(e.target.value)}
                  placeholder={isEdit && !urlOrAuthChanged ? 'Leave blank to keep saved' : '••••••••'}
                  className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm font-mono bg-white"
                />
              </div>
              {urlOrAuthChanged && (
                <p className="sm:col-span-2 text-xs text-amber-800">
                  URL or auth type changed — enter fresh credentials (saved secrets are never forwarded to a different host).
                </p>
              )}
            </div>
          )}

          {authType === 'bearer' && (
            <div className="rounded-xl bg-gray-50 p-3 border border-gray-200 space-y-1">
              <label className="block text-xs font-medium text-gray-700">Bearer Token</label>
              <input
                type="password"
                autoComplete="new-password"
                value={bearerToken}
                onChange={(e) => setBearerToken(e.target.value)}
                placeholder={isEdit && !urlOrAuthChanged ? 'Leave blank to keep saved token' : 'sk-...'}
                className="w-full h-9 px-3 rounded-lg border border-gray-300 text-sm font-mono bg-white"
              />
            </div>
          )}

          {/* Fallback Chain Builder */}
          <div className="space-y-2">
            <div className="flex items-center justify-between">
              <label className="text-xs font-semibold text-gray-800">Ordered Fallback Chain (Tier Pair per Step)</label>
              {chain.length < 8 && (
                <button
                  type="button"
                  onClick={() => setChain((c) => [...c, emptyStep()])}
                  className="btn btn-secondary h-7 px-2 text-xs inline-flex items-center gap-1"
                >
                  <Plus className="w-3.5 h-3.5" /> Add Step
                </button>
              )}
            </div>

            <div className="space-y-2">
              {chain.map((step, idx) => (
                <div key={idx} className="rounded-xl border border-gray-200 p-3 bg-gray-50/70 space-y-2">
                  <div className="flex items-center justify-between">
                    <span className="text-xs font-semibold text-gray-700">
                      Step {idx + 1} {idx === 0 ? '(Primary)' : '(Fallback)'}
                    </span>
                    <div className="flex items-center gap-1">
                      <button
                        type="button"
                        disabled={idx === 0}
                        onClick={() => moveStep(idx, -1)}
                        className="p-1 rounded hover:bg-gray-200 disabled:opacity-30"
                        aria-label="Move step up"
                      >
                        <ArrowUp className="w-3.5 h-3.5" />
                      </button>
                      <button
                        type="button"
                        disabled={idx === chain.length - 1}
                        onClick={() => moveStep(idx, 1)}
                        className="p-1 rounded hover:bg-gray-200 disabled:opacity-30"
                        aria-label="Move step down"
                      >
                        <ArrowDown className="w-3.5 h-3.5" />
                      </button>
                      {chain.length > 1 && (
                        <button
                          type="button"
                          onClick={() => setChain((c) => c.filter((_, i) => i !== idx))}
                          className="p-1 rounded text-red-700 hover:bg-red-50"
                          aria-label="Remove step"
                        >
                          <Trash2 className="w-3.5 h-3.5" />
                        </button>
                      )}
                    </div>
                  </div>
                  <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
                    <input
                      type="text"
                      required
                      value={step.provider}
                      onChange={(e) => updateStep(idx, { provider: e.target.value })}
                      placeholder="Provider (e.g. antigravity)"
                      className="h-8 px-2.5 rounded-lg border border-gray-300 text-xs font-mono bg-white"
                    />
                    <input
                      type="text"
                      value={step.heavy_model}
                      onChange={(e) => updateStep(idx, { heavy_model: e.target.value })}
                      placeholder="Heavy model (optional)"
                      className="h-8 px-2.5 rounded-lg border border-gray-300 text-xs font-mono bg-white"
                    />
                    <input
                      type="text"
                      value={step.standard_model}
                      onChange={(e) => updateStep(idx, { standard_model: e.target.value })}
                      placeholder="Standard model (optional)"
                      className="h-8 px-2.5 rounded-lg border border-gray-300 text-xs font-mono bg-white"
                    />
                  </div>
                </div>
              ))}
            </div>
          </div>

          {err && (
            <p role="alert" className="text-xs text-red-700">
              {err}
            </p>
          )}

          <div className="flex items-center justify-end gap-2 pt-2 border-t border-gray-100">
            <button type="button" onClick={onClose} className="btn btn-secondary h-9 px-3 text-sm">
              Cancel
            </button>
            <button
              type="submit"
              disabled={!formValid || saving}
              className="btn btn-primary h-9 px-4 text-sm transition-transform duration-150 active:scale-[0.97] disabled:opacity-50 motion-reduce:transition-none"
            >
              {saving ? 'Saving…' : isEdit ? 'Save Changes' : 'Create Profile'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
