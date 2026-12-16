import { useCallback, useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { Download, Film, RefreshCw } from 'lucide-react';
import { VideoEvidence, listCaseEvidences } from './api';
import { jobHref } from './CaseAutomation';
import { RelTime } from './ui';

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

function daysLeft(expiresAt: string): string {
  const ms = new Date(expiresAt).getTime() - Date.now();
  if (ms <= 0) return 'expiring soon';
  const d = Math.ceil(ms / 86_400_000);
  return `auto-deletes in ${d}d`;
}

export default function VideoEvidencePanel({ pid, code }: { pid: number; code: string }) {
  const [items, setItems] = useState<VideoEvidence[]>([]);
  const [loading, setLoading] = useState(true);
  const [selectedId, setSelectedId] = useState<string | null>(null);

  const load = useCallback(
    async (signal?: AbortSignal) => {
      setLoading(true);
      try {
        const list = await listCaseEvidences(pid, code, signal);
        if (!signal?.aborted) {
          setItems(list);
          setSelectedId((cur) => (cur && list.some((x) => x.id === cur) ? cur : (list[0]?.id ?? null)));
        }
      } catch {
        if (!signal?.aborted) setItems([]);
      } finally {
        if (!signal?.aborted) setLoading(false);
      }
    },
    [pid, code],
  );

  useEffect(() => {
    const ac = new AbortController();
    void load(ac.signal);
    const onUpdated = (e: Event) => {
      const detail = (e as CustomEvent<{ pid?: number; code?: string }>).detail;
      if (!detail || (detail.pid === pid && detail.code === code)) {
        void load();
      }
    };
    window.addEventListener('qa:evidence-updated', onUpdated);
    return () => {
      ac.abort();
      window.removeEventListener('qa:evidence-updated', onUpdated);
    };
  }, [pid, code, load]);

  if (!loading && items.length === 0) return null;

  const active = items.find((x) => x.id === selectedId) ?? items[0];

  return (
    <section aria-labelledby="kb-video-evidence" className="card">
      <div className="card-header flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Film className="w-4 h-4 text-primary-600" aria-hidden="true" />
          <h3 id="kb-video-evidence" className="text-base font-semibold text-gray-900">
            Video Evidence ({items.length}/3)
          </h3>
          <span className="text-xs text-gray-500">Max 3 latest · auto-deleted after 7 days · token-protected</span>
        </div>
        <button type="button" onClick={() => void load()} className="btn btn-secondary h-7 px-2.5 text-xs gap-1">
          <RefreshCw className={`w-3 h-3 ${loading ? 'animate-spin' : ''}`} aria-hidden="true" />
          Refresh
        </button>
      </div>

      {active && (
        <div className="card-body space-y-3">
          <div className="rounded-lg overflow-hidden bg-black border border-gray-200">
            <video key={active.id} controls preload="metadata" src={active.play_url} className="w-full max-h-[460px]" />
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 text-xs text-gray-600">
            <div className="flex flex-wrap items-center gap-2">
              <RelTime at={active.created_at} />
              <span>· {formatBytes(active.size_bytes)}</span>
              {active.worker_name && <span className="badge bg-gray-100 text-gray-700">{active.worker_name}</span>}
              <span>· {daysLeft(active.expires_at)}</span>
              <Link to={jobHref(active.job_id)} className="text-primary-700 hover:underline font-mono">
                Job #{active.job_id}
              </Link>
            </div>
            <a href={active.download_url} className="btn btn-primary h-7 px-3 text-xs gap-1.5">
              <Download className="w-3.5 h-3.5" aria-hidden="true" />
              Save .webm
            </a>
          </div>

          {items.length > 1 && (
            <div className="flex flex-wrap gap-2 pt-1 border-t border-gray-100">
              {items.map((ev, idx) => {
                const isSel = ev.id === active.id;
                return (
                  <button
                    key={ev.id}
                    type="button"
                    onClick={() => setSelectedId(ev.id)}
                    className={`px-2.5 py-1.5 rounded-lg border text-xs text-left transition ${
                      isSel ? 'border-primary-500 bg-primary-50 text-primary-900' : 'border-gray-200 hover:bg-gray-50 text-gray-700'
                    }`}
                  >
                    <div className="font-medium">
                      #{idx + 1} · {formatBytes(ev.size_bytes)}
                    </div>
                    <div className="text-[11px] text-gray-500">
                      <RelTime at={ev.created_at} />
                    </div>
                  </button>
                );
              })}
            </div>
          )}
        </div>
      )}
    </section>
  );
}
