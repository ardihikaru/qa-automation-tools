// Integrations & secrets (CONFIGURATION_AND_SECRETS.md 8.2): one card per group, a sticky
// "saved but not applied" bar and the guided restart.
import { useCallback, useEffect, useState } from 'react';
import { Info, Lock, RotateCw, ShieldAlert } from 'lucide-react';
import { useAuth } from '../../auth/AuthContext';
import { useToast } from '../../components/Toast';
import { errorText, isAbort } from '../knowledge/api';
import ConfigRow from './ConfigRow';
import AiProfilesSection from './AiProfilesSection';
import RestartDialog from './RestartDialog';
import { ConfigGroup, ConfigResponse, TESTABLE_GROUPS, getConfig } from './api';
import { Banner, SkeletonCard, StatusBadge } from './ui';

interface Props {
  /** Tells the page whether any row has an unsaved edit (for the leave guard). */
  onDirtyChange: (dirty: boolean) => void;
}

export default function IntegrationsTab({ onDirtyChange }: Props) {
  const { user } = useAuth();
  const toast = useToast();
  const [data, setData] = useState<ConfigResponse | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [restartOpen, setRestartOpen] = useState(false);
  const [dirtyKeys, setDirtyKeys] = useState<Set<string>>(new Set());

  const load = useCallback(async (signal?: AbortSignal) => {
    setLoading(true);
    setError(null);
    try {
      setData(await getConfig(signal));
    } catch (e) {
      if (!isAbort(e)) setError(errorText(e, 'Could not load the configuration'));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    void load(ac.signal);
    return () => ac.abort();
  }, [load]);

  const onDirty = useCallback((key: string, dirty: boolean) => {
    setDirtyKeys((cur) => {
      if (cur.has(key) === dirty) return cur;
      const next = new Set(cur);
      if (dirty) next.add(key);
      else next.delete(key);
      return next;
    });
  }, []);
  useEffect(() => onDirtyChange(dirtyKeys.size > 0), [dirtyKeys, onDirtyChange]);

  const backOnline = useCallback(() => {
    toast.success('The server restarted with the saved settings.');
    void load();
  }, [load, toast]);

  if (loading && !data) {
    return (
      <div className="space-y-6" aria-busy="true" aria-label="Loading the configuration">
        <SkeletonCard rows={2} />
        <SkeletonCard rows={4} />
      </div>
    );
  }
  if (error && !data) {
    return (
      <div className="card card-body space-y-3" role="alert">
        <p className="text-sm text-red-700">{error}</p>
        <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={() => void load()}>
          Retry
        </button>
      </div>
    );
  }
  if (!data) return null;

  const canEdit = data.can_edit;
  const pending = data.pending_restart;

  return (
    <div className="space-y-6">
      {pending > 0 && (
        <div className="sticky top-0 z-20 -mx-1 px-1 pt-1">
          <div role="status" className="flex flex-wrap items-center justify-between gap-3 bg-amber-50 border border-amber-300 text-amber-900 rounded-lg px-4 py-3 shadow-sm">
            <p className="text-sm">
              <strong>
                {pending} change{pending === 1 ? ' is' : 's are'} saved but not applied yet.
              </strong>{' '}
              <span className="text-amber-800">
                {data.pending
                  .slice(0, 4)
                  .map((p) => p.label)
                  .join(', ')}
                {data.pending.length > 4 ? ` and ${data.pending.length - 4} more` : ''}
              </span>
            </p>
            {data.can_restart ? (
              <button type="button" className="btn btn-primary h-9 px-3 text-sm inline-flex items-center gap-1.5" onClick={() => setRestartOpen(true)}>
                <RotateCw className="w-4 h-4" aria-hidden="true" /> Restart to apply
              </button>
            ) : (
              <span className="text-xs text-amber-800">An Admin applies them with a restart.</span>
            )}
          </div>
        </div>
      )}

      {!data.storage_enabled && (
        <Banner tone="warn" icon={<Lock className="w-4 h-4" aria-hidden="true" />}>
          <p className="font-medium">Configuration storage is off ({data.storage_reason || 'no key'}).</p>
          <p>
            Set <code>QATOOL_CONFIG_KEY</code> in this instance's deploy env file (generate it on the host with <code>openssl rand -base64 32</code>), run the database migration and redeploy. Until then this page is read-only and shows the deploy env values.
          </p>
        </Banner>
      )}
      {data.read_only_reason === 'impersonating' && (
        <Banner tone="info" icon={<ShieldAlert className="w-4 h-4" aria-hidden="true" />}>
          <p>You are viewing as another user. Stop impersonating to edit the configuration.</p>
        </Banner>
      )}
      {data.read_only_reason === 'role' && (
        <Banner tone="info" icon={<Info className="w-4 h-4" aria-hidden="true" />}>
          <p>Read-only: only an Admin can change the configuration{user?.role ? ` (you are ${user.role})` : ''}.</p>
        </Banner>
      )}
      {canEdit && (
        <p className="text-sm text-gray-600">
          Values saved here are encrypted in the database and override the deploy env file after a restart. Secrets are never shown again after they are saved.
        </p>
      )}

      <AiProfilesSection />

      {data.groups.map((g) => (
        <GroupCard key={g.id} group={g} canEdit={canEdit} onSaved={setData} onDirty={onDirty} />
      ))}

      {restartOpen && <RestartDialog onClose={() => setRestartOpen(false)} onBackOnline={backOnline} />}
    </div>
  );
}

function GroupCard({ group, canEdit, onSaved, onDirty }: { group: ConfigGroup; canEdit: boolean; onSaved: (r: ConfigResponse) => void; onDirty: (k: string, d: boolean) => void }) {
  const headingId = `cfg-group-${group.id}`;
  const testable = TESTABLE_GROUPS.has(group.id);
  return (
    <section className="card" aria-labelledby={headingId}>
      <div className="card-header flex flex-wrap items-center justify-between gap-2">
        <h3 id={headingId} className="text-lg font-semibold">
          {group.label}
        </h3>
        <span className="inline-flex items-center gap-2 text-xs text-gray-500">
          Running now: <StatusBadge status={group.status} />
        </span>
      </div>
      <div className="card-body">
        {group.id === 'ai' && (
          <p className="text-xs text-gray-500 mb-3 pb-3 border-b border-gray-100">
            Active AI gateways, credentials, and fallback chains are managed in <strong>AI Profiles</strong> above (no restart required). The <code>AI_MANAGER_*</code> entries below are legacy boot fallbacks used only when no AI Profiles exist; <code>AI_TRANSLATION_MODEL</code> controls knowledge translation (<code>standard</code> follows the active profile's standard tier).
          </p>
        )}
        {group.keys.length === 0 ? (
          <p className="text-sm text-gray-500">Nothing to configure here.</p>
        ) : (
          group.keys.map((k) => (
            <ConfigRow
              key={k.key}
              k={k}
              group={group.id}
              canEdit={canEdit && (!k.orphan || k.source === 'app')}
              testable={canEdit && !k.orphan && (testable ? isTestKey(group.id, k.key) : group.id === 'git' && (k.key === 'GH_TOKEN' || !!k.host))}
              onSaved={onSaved}
              onDirty={onDirty}
            />
          ))
        )}
      </div>
    </section>
  );
}

/** The keys whose test makes sense: the credential (or the URL for a reachability check). */
function isTestKey(group: string, key: string): boolean {
  switch (group) {
    case 'gaos':
      return key === 'GAOS_API_TOKEN' || key === 'GAOS_API_URL';
    case 'ai':
      return key === 'AI_MANAGER_URL';
    case 'executor':
      return key === 'PLAYWRIGHT_EXECUTOR_TOKEN' || key === 'PLAYWRIGHT_EXECUTOR_URL';
  }
  return false;
}
