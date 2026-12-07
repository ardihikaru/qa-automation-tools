import { useEffect, useState } from 'react';
import { GitCommit } from 'lucide-react';

/** Commit SHA of this dashboard bundle (set at build time, see vite.config.ts). */
export const UI_COMMIT = __APP_COMMIT__;
export const UI_BUILD_TIME = __APP_BUILD_TIME__;

interface BackendBuild {
  commit: string;
  builtAt: string;
}

/**
 * Sidebar footer showing which commit the dashboard (UI) and the backend (API, from
 * the public /health) were built from. A mismatch means the two images are out of sync.
 */
export default function BuildInfo() {
  const [api, setApi] = useState<BackendBuild | null>(null);
  const [apiError, setApiError] = useState(false);

  useEffect(() => {
    let cancelled = false;
    fetch('/health', { credentials: 'include', cache: 'no-store' })
      .then((res) => (res.ok ? res.json() : Promise.reject(new Error(String(res.status)))))
      .then((body: { commit?: string; built_at?: string }) => {
        if (!cancelled) setApi({ commit: body.commit || 'unknown', builtAt: body.built_at || '' });
      })
      .catch(() => {
        if (!cancelled) setApiError(true);
      });
    return () => {
      cancelled = true;
    };
  }, []);

  const apiCommit = api?.commit ?? (apiError ? 'unavailable' : '…');
  const mismatch = api !== null && api.commit !== UI_COMMIT;
  const title = [
    `Dashboard: ${UI_COMMIT}${UI_BUILD_TIME ? ` (built ${UI_BUILD_TIME})` : ''}`,
    `Backend: ${apiCommit}${api?.builtAt && api.builtAt !== 'unknown' ? ` (built ${api.builtAt})` : ''}`,
    mismatch ? 'The dashboard and backend were built from different commits.' : '',
  ]
    .filter(Boolean)
    .join('\n');

  return (
    <div className="px-4 py-3 border-t border-gray-800 text-xs text-gray-400" title={title} data-testid="build-info">
      <div className="flex items-center gap-1.5 mb-1 text-gray-500">
        <GitCommit className="w-3.5 h-3.5" aria-hidden="true" />
        Build
      </div>
      <dl className="grid grid-cols-[auto_1fr] gap-x-2 gap-y-0.5 font-mono">
        <dt className="text-gray-500">UI</dt>
        <dd data-testid="build-info-ui">{UI_COMMIT}</dd>
        <dt className="text-gray-500">API</dt>
        <dd data-testid="build-info-api" className={mismatch ? 'text-amber-400' : undefined}>
          {apiCommit}
        </dd>
      </dl>
    </div>
  );
}
