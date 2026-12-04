// History of one module, sub-module, feature, story or test case: the catalog edits made here and,
// for features, the status changes syncs saw (docs/designs/CATALOG_EDITING.md,
// KNOWLEDGE_AUTHORING.md, GET {type}/{code}/history).
import { ExternalLink, GitPullRequest } from 'lucide-react';
import Modal from '../../components/Modal';
import { CatalogEditKind, CatalogEditState, CatalogEntityType, HistoryEntry, Summary, TYPE_LABEL, getEntityHistory, getSummary } from './api';
import { useLoad } from './hooks';
import { ErrorNote, ReleaseChip, ShaLink, SkeletonRows } from './ui';
import { formatInZone, useSystemTimezone } from '../../lib/time';

const KIND_LABEL: Record<CatalogEditKind, string> = {
  module_create: 'Created the module',
  module_update: 'Renamed the module',
  submodule_create: 'Created the sub-module',
  submodule_update: 'Renamed the sub-module',
  feature_create: 'Created the feature',
  feature_update: 'Edited the feature',
  feature_status: 'Changed the status',
  story_update: 'Edited the story',
  test_case_update: 'Edited the test case',
};

const FIELD_LABEL: Record<string, string> = {
  code: 'Code',
  feature_code: 'Code',
  part: 'Part',
  name: 'Name',
  submodule: 'Sub-module',
  repo_entry: 'Repo / entry point',
  status: 'Status',
  status_as_of: 'Status as of',
  prod_since: 'Prod since',
  dev_period: 'Development period',
  evidence: 'Evidence',
  notes: 'Notes',
  text: 'Story',
  feature_codes: 'Features',
  story_code: 'Story',
  scenario: 'Scenario',
  polarity: 'Polarity',
  level: 'Level',
  priority: 'Priority',
  spec_paths: 'Spec paths',
  reason_category: 'Reason',
  reason_detail: 'Reason detail',
};
const FIELD_ORDER = Object.keys(FIELD_LABEL);

const STATE_CLASS: Record<CatalogEditState, string> = {
  queued: 'bg-gray-100 text-gray-700',
  running: 'bg-blue-100 text-blue-800',
  merged: 'bg-green-100 text-green-800',
  failed: 'bg-red-100 text-red-800',
};

/** Keys whose value differs between before and after (every key of `after` for a create). */
function changedKeys(before: Record<string, string> | null | undefined, after: Record<string, string> | null | undefined): string[] {
  const keys = [...new Set([...Object.keys(before ?? {}), ...Object.keys(after ?? {})])];
  const rank = (k: string) => (FIELD_ORDER.includes(k) ? FIELD_ORDER.indexOf(k) : FIELD_ORDER.length);
  return keys.filter((k) => (before?.[k] ?? '') !== (after?.[k] ?? '')).sort((a, b) => rank(a) - rank(b) || a.localeCompare(b));
}

// Story text and scenarios may span lines.
const Val = ({ v }: { v: string | undefined }) => (v ? <span className="break-words whitespace-pre-wrap">{v}</span> : <span className="text-gray-400">—</span>);

function PrLink({ url }: { url: string }) {
  const n = /\/pull\/(\d+)/.exec(url)?.[1];
  return (
    <a href={url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary-600 hover:underline" title={url}>
      <GitPullRequest className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
      {n ? `PR #${n}` : 'Pull request'}
      <ExternalLink className="w-3 h-3 shrink-0" aria-hidden="true" />
    </a>
  );
}

function Diff({ before, after }: { before?: Record<string, string> | null; after?: Record<string, string> | null }) {
  const keys = changedKeys(before, after);
  if (keys.length === 0) return null;
  const create = !before || Object.keys(before).length === 0;
  return (
    <dl className="grid grid-cols-[minmax(0,8rem)_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
      {keys.map((k) => (
        <div key={k} className="contents">
          <dt className="text-gray-500">{FIELD_LABEL[k] ?? k}</dt>
          <dd className="min-w-0 text-gray-800">
            {create ? (
              <Val v={after?.[k]} />
            ) : (
              <>
                <span className="text-gray-500 line-through decoration-gray-300">
                  <Val v={before?.[k]} />
                </span>
                <span className="text-gray-400" aria-label="changed to">
                  {' → '}
                </span>
                <Val v={after?.[k]} />
              </>
            )}
          </dd>
        </div>
      ))}
    </dl>
  );
}

function Entry({ h, repoUrl, tz }: { h: HistoryEntry; repoUrl: string | null; tz: string }) {
  const when = formatInZone(h.at, tz, { seconds: false });
  if (h.source === 'sync') {
    return (
      <li className="px-3 py-2.5 space-y-1 min-w-0">
        <p className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-gray-800">
          <span className="font-medium">Status</span>
          {h.prev_status ? <ReleaseChip status={h.prev_status} /> : <span className="text-gray-400">—</span>}
          <span className="text-gray-400" aria-label="changed to">
            →
          </span>
          <ReleaseChip status={h.status ?? ''} />
          <span className="text-gray-500 text-xs">{h.sync_id ? `(sync #${h.sync_id})` : '(sync)'}</span>
        </p>
        <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500">
          <time dateTime={h.at} className="tabular-nums">
            {when || '—'}
          </time>
          {h.commit_sha && (
            <span className="inline-flex items-center gap-1">
              commit <ShaLink sha={h.commit_sha} repoUrl={repoUrl} />
            </span>
          )}
        </p>
      </li>
    );
  }
  return (
    <li className="px-3 py-2.5 space-y-1.5 min-w-0">
      <p className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <span className="font-medium text-gray-900">{h.kind ? KIND_LABEL[h.kind] ?? h.kind : 'Edit'}</span>
        {h.state && <span className={`badge whitespace-nowrap ${STATE_CLASS[h.state] ?? 'bg-gray-100 text-gray-700'}`}>{h.state}</span>}
      </p>
      <p className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-500">
        <span className="truncate max-w-[16rem]" title={h.by || undefined}>
          {h.by || 'Unknown user'}
        </span>
        <time dateTime={h.at} className="tabular-nums">
          {when || '—'}
        </time>
        {h.pr_url && <PrLink url={h.pr_url} />}
        {h.merge_sha && (
          <span className="inline-flex items-center gap-1">
            merge <ShaLink sha={h.merge_sha} repoUrl={repoUrl} />
          </span>
        )}
      </p>
      <Diff before={h.before} after={h.after} />
      {h.state === 'failed' && h.error && <p className="text-xs text-red-700 break-words">{h.error}</p>}
    </li>
  );
}

interface Props {
  pid: number;
  type: CatalogEntityType;
  code: string;
  onClose: () => void;
}

export default function HistoryModal({ pid, type, code, onClose }: Props) {
  const tz = useSystemTimezone();
  const { data, loading, error, reload } = useLoad<HistoryEntry[]>(`${pid}:${type}:${code}`, (s) => getEntityHistory(pid, type, code, s));
  // Only for commit links; the list works without it.
  const summary = useLoad<Summary>(`${pid}:summary`, (s) => getSummary(pid, s));
  const repoUrl = summary.data?.repo?.url ?? null;

  return (
    <Modal title={`History of ${TYPE_LABEL[type].toLowerCase()} ${code}`} onClose={onClose} widthClass="max-w-2xl">
      <div className="space-y-3">
        {error && <ErrorNote onRetry={reload}>{error}</ErrorNote>}
        {loading && !data && <SkeletonRows rows={3} label="Loading history" />}
        {data && data.length === 0 && (
          <p className="text-sm text-gray-500">
            No changes recorded yet. Edits made here{type === 'feature' ? ', and status changes a sync finds,' : ''} show up in this list.
          </p>
        )}
        {data && data.length > 0 && (
          <ol className="rounded-lg border border-gray-200 bg-white divide-y divide-gray-100" aria-busy={loading}>
            {data.map((h, i) => (
              <Entry key={`${h.source}-${h.at}-${i}`} h={h} repoUrl={repoUrl} tz={tz} />
            ))}
          </ol>
        )}
        <div className="flex justify-end pt-1">
          <button type="button" className="btn btn-secondary" onClick={onClose}>
            Close
          </button>
        </div>
      </div>
    </Modal>
  );
}
