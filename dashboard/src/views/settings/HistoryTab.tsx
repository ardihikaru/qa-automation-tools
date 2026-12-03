// Configuration history (CONFIGURATION_AND_SECRETS.md 8.1): the append-only config_audit list.
// Rows never hold a value; a runner env row names the variables that changed.
import { useEffect, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { formatInZone } from '../../lib/time';
import { Product, api } from '../products/api';
import { errorText, isAbort } from '../knowledge/api';
import { selectCls } from '../knowledge/styles';
import { AuditEntry, getAudit } from './api';

const ACTION: Record<string, { label: string; cls: string }> = {
  set: { label: 'Saved', cls: 'bg-primary-50 text-primary-700' },
  import: { label: 'Imported', cls: 'bg-primary-50 text-primary-700' },
  clear: { label: 'Cleared', cls: 'bg-gray-100 text-gray-700' },
  restart: { label: 'Restart', cls: 'bg-amber-100 text-amber-800' },
};

export default function HistoryTab() {
  const [scope, setScope] = useState('');
  const [products, setProducts] = useState<Product[]>([]);
  const [rows, setRows] = useState<AuditEntry[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [tick, setTick] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    api<{ products: Product[] }>('/api/products', { signal: ac.signal })
      .then((r) => setProducts(r.products ?? []))
      .catch(() => undefined);
    return () => ac.abort();
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    setRows(null);
    setError(null);
    getAudit(scope, ac.signal)
      .then((r) => setRows(r.entries ?? []))
      .catch((e) => !isAbort(e) && setError(errorText(e, 'Could not load the history')));
    return () => ac.abort();
  }, [scope, tick]);

  const scopeLabel = (s: string) => {
    if (s === 'server') return 'Server';
    const id = Number(s.replace('product:', ''));
    const p = products.find((x) => x.id === id);
    return p ? `${p.name} (runner env)` : `Product ${id} (runner env)`;
  };

  return (
    <section className="card" aria-labelledby="cfg-history-title">
      <div className="card-header flex flex-wrap items-center justify-between gap-3">
        <h3 id="cfg-history-title" className="text-lg font-semibold">
          Configuration history
        </h3>
        <div className="flex items-center gap-2">
          <label htmlFor="cfg-history-scope" className="text-sm text-gray-600">
            Show
          </label>
          <select id="cfg-history-scope" className={selectCls} value={scope} onChange={(e) => setScope(e.target.value)}>
            <option value="">Everything</option>
            <option value="server">Server settings</option>
            {products.map((p) => (
              <option key={p.id} value={`product:${p.id}`}>
                {p.name}: runner env
              </option>
            ))}
          </select>
          <button type="button" className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1.5" onClick={() => setTick((n) => n + 1)}>
            <RefreshCw className="w-4 h-4" aria-hidden="true" /> Refresh
          </button>
        </div>
      </div>
      <div className="card-body p-0 overflow-x-auto">
        {error ? (
          <p role="alert" className="p-6 text-sm text-red-700">
            {error}
          </p>
        ) : rows === null ? (
          <div className="p-6 space-y-2 animate-pulse" aria-busy="true" aria-label="Loading the history">
            {Array.from({ length: 4 }, (_, i) => (
              <div key={i} className="h-6 bg-gray-100 rounded" />
            ))}
          </div>
        ) : rows.length === 0 ? (
          <p className="p-6 text-sm text-gray-500">No configuration change has been recorded yet.</p>
        ) : (
          <table className="min-w-full text-sm">
            <caption className="sr-only">Configuration changes and restarts, newest first. Values are never recorded.</caption>
            <thead className="bg-gray-50 text-left text-xs uppercase tracking-wide text-gray-500">
              <tr>
                <th scope="col" className="px-4 py-2">
                  When
                </th>
                <th scope="col" className="px-4 py-2">
                  Who
                </th>
                <th scope="col" className="px-4 py-2">
                  Action
                </th>
                <th scope="col" className="px-4 py-2">
                  Where
                </th>
                <th scope="col" className="px-4 py-2">
                  Setting
                </th>
                <th scope="col" className="px-4 py-2">
                  IP
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-100">
              {rows.map((r) => {
                const a = ACTION[r.action] ?? { label: r.action, cls: 'bg-gray-100 text-gray-700' };
                return (
                  <tr key={r.id}>
                    <td className="px-4 py-2 whitespace-nowrap tabular-nums text-gray-700">{formatInZone(r.at)}</td>
                    <td className="px-4 py-2 text-gray-900">{r.actor_name || '—'}</td>
                    <td className="px-4 py-2">
                      <span className={`badge ${a.cls}`}>{a.label}</span>
                    </td>
                    <td className="px-4 py-2 text-gray-700">{scopeLabel(r.scope)}</td>
                    <td className="px-4 py-2 font-mono text-xs text-gray-700 break-all">{r.k || '—'}</td>
                    <td className="px-4 py-2 text-gray-500 tabular-nums">{r.ip || '—'}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
    </section>
  );
}
