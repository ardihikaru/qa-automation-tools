// Small shared pieces of the configuration views.
import { ReactNode } from 'react';
import { Source } from './api';

const SOURCE: Record<Source, { label: string; cls: string; hint: string }> = {
  app: { label: 'Set in app', cls: 'bg-primary-50 text-primary-700 ring-1 ring-inset ring-primary-200', hint: 'Saved encrypted in the database; it overrides the deploy env file.' },
  env: { label: 'From deploy env', cls: 'bg-gray-100 text-gray-700 ring-1 ring-inset ring-gray-200', hint: 'Comes from the env file the server was deployed with.' },
  unset: { label: 'Not set', cls: 'bg-white text-gray-500 ring-1 ring-inset ring-gray-300', hint: 'Neither saved in the app nor set in the deploy env file.' },
};

export function SourceBadge({ source }: { source: Source }) {
  const s = SOURCE[source] ?? SOURCE.unset;
  return (
    <span className={`badge ${s.cls}`} title={s.hint}>
      {s.label}
    </span>
  );
}

export function PendingBadge() {
  return (
    <span className="badge bg-amber-100 text-amber-800 ring-1 ring-inset ring-amber-200" title="Saved, applies after the next restart">
      Pending restart
    </span>
  );
}

/** Text status of a group or service: green for ok, amber for not configured, red otherwise. */
export function StatusBadge({ status }: { status: string }) {
  const ok = status === 'ok' || status === 'configured' || status === 'connected' || /token set/.test(status);
  const warn = status === 'not_configured' || status === 'degraded' || /no GitHub token/.test(status);
  const cls = ok ? 'badge-success' : warn ? 'badge-warning' : 'badge-error';
  return <span className={`badge ${cls}`}>{status.replace(/_/g, ' ')}</span>;
}

export function Banner({ tone, icon, children }: { tone: 'info' | 'warn' | 'error'; icon?: ReactNode; children: ReactNode }) {
  const cls =
    tone === 'error' ? 'bg-red-50 border-red-200 text-red-800' : tone === 'warn' ? 'bg-amber-50 border-amber-200 text-amber-900' : 'bg-primary-50 border-primary-200 text-primary-900';
  return (
    <div className={`flex gap-3 items-start border rounded-lg px-4 py-3 text-sm ${cls}`}>
      {icon && <span className="mt-0.5 shrink-0">{icon}</span>}
      <div className="min-w-0 space-y-1">{children}</div>
    </div>
  );
}

export function SkeletonCard({ rows = 3 }: { rows?: number }) {
  return (
    <div className="card animate-pulse" aria-hidden="true">
      <div className="card-header">
        <div className="h-5 w-40 bg-gray-200 rounded" />
      </div>
      <div className="card-body space-y-4">
        {Array.from({ length: rows }, (_, i) => (
          <div key={i} className="space-y-2">
            <div className="h-4 w-56 bg-gray-200 rounded" />
            <div className="h-9 w-full bg-gray-100 rounded-lg" />
          </div>
        ))}
      </div>
    </div>
  );
}
