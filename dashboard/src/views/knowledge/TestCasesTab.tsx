import { useMemo, useState } from 'react';
import { Link, useSearchParams } from 'react-router-dom';
import { Bot, Pencil, Search, StickyNote } from 'lucide-react';
import { Enums, Epic, Page, TestCase, Verification, entityHref, listTestCases, listVerifiers } from './api';
import { BLOCKER_FILTERS, BlockerChips } from './Blockers';
import { VerdictIcon, useVerify } from './Verification';
import { formatInZone, useSystemTimezone } from '../../lib/time';
import SubmitButton from '../../components/SubmitButton';
import { useDebounced, useLoad } from './hooks';
import { CaseStatusChip, CodeLabel, MachineMark, Empty, ErrorNote, Pagination, SkeletonRows, PeekButton, RemovedBadge } from './ui';
import { inputCls, selectCls } from './styles';
import SearchSelect from '../../components/SearchSelect';
import { epicOptions } from './pickerOptions';
import { Target } from './EntityPanel';
import CaseAutomation from './CaseAutomation';
import EpicAutomation from './EpicAutomation';
import { Paging, useClampPage, useResetOnChange } from './paging';
import { EditAction, HistoryAction } from './CatalogActions';
import { DraftEditAction } from './DraftEditAction';


interface Props {
  pid: number;
  paging: Paging;
  enums: Enums;
  epics: Epic[];
  refreshKey: number;
  selected: string | null;
  onOpen: (t: Target) => void;
  canWrite?: boolean;
  hasRepo?: boolean;
  /** A test case edit was merged: reload. */
  onChanged?: () => void;
}

const VERIFIED_OPTS = [
  ['', 'Verification: all'],
  ['any', 'Verified by anyone'],
  ['valid', 'Valid'],
  ['invalid', 'Invalid'],
  ['none', 'Not verified yet'],
] as const;

function VerifyActions({ pid, c, onChanged }: { pid: number; c: TestCase; onChanged: () => void }) {
  const { busy, error, run } = useVerify(pid, c.code, () => onChanged());
  const cur = c.verification?.verdict;
  const btn = 'h-7 px-2 rounded border border-gray-300 bg-white text-xs hover:bg-gray-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500';
  return (
    <div className="flex items-center gap-1" title={error ?? undefined}>
      {cur !== 'valid' && (
        <SubmitButton loading={busy === 'valid'} disabled={busy !== null} onClick={() => run('valid')} className={btn} aria-label={`Mark ${c.code} valid`}>
          Valid
        </SubmitButton>
      )}
      {cur !== 'invalid' && (
        <SubmitButton loading={busy === 'invalid'} disabled={busy !== null} onClick={() => run('invalid')} className={btn} aria-label={`Mark ${c.code} invalid`}>
          Invalid
        </SubmitButton>
      )}
      {cur && (
        <SubmitButton loading={busy === 'clear'} disabled={busy !== null} onClick={() => run(null)} className={btn} aria-label={`Clear verification of ${c.code}`}>
          Clear
        </SubmitButton>
      )}
      {error && <span role="alert" className="text-xs text-red-700 truncate">{error}</span>}
    </div>
  );
}

function VerifiedBy({ v, tz }: { v: Verification | null | undefined; tz: string }) {
  if (!v) return <span className="text-gray-400">—</span>;
  return (
    <div className="min-w-0 leading-tight" title={v.note || undefined}>
      <p className="truncate text-xs text-gray-800">{v.verified_by_name}</p>
      <time dateTime={v.verified_at} className="block truncate text-[11px] text-gray-500 tabular-nums">
        {formatInZone(v.verified_at, tz)}
      </time>
    </div>
  );
}

const flat = (s: string) => s.replace(/<br\s*\/?>/gi, ' ').replace(/\s+/g, ' ').trim();

export default function TestCasesTab({ pid, paging, enums, epics, refreshKey, selected, onOpen, canWrite = false, hasRepo = false, onChanged }: Props) {
  const [query, setQuery] = useState('');
  const [status, setStatus] = useState('');
  const [level, setLevel] = useState('');
  const [priority, setPriority] = useState('');
  const [epic, setEpic] = useState('');
  const [automated, setAutomated] = useState('');
  const [origin, setOrigin] = useState('');
  const [tag, setTag] = useState('');
  const [includeRemoved, setIncludeRemoved] = useState(false);
  const [bump, setBump] = useState(0);
  const tz = useSystemTimezone();
  const epicOpts = useMemo(() => epicOptions(epics), [epics]);
  // Verification filters live in the URL and the blocker filter (?verified=, ?verified_by=, ?blocker=) so a link or reload keeps them.
  const [sp, setSp] = useSearchParams();
  const verified = VERIFIED_OPTS.some(([v]) => v === sp.get('verified')) ? (sp.get('verified') as string) : '';
  const verifiedBy = verified === 'none' ? '' : (sp.get('verified_by') ?? '');
  const blocker = BLOCKER_FILTERS.some(([v]) => v === sp.get('blocker')) ? (sp.get('blocker') as string) : '';
  const setUrlFilter = (k: 'verified' | 'verified_by' | 'blocker', v: string) =>
    setSp(
      (cur) => {
        const n = new URLSearchParams(cur);
        if (v) n.set(k, v);
        else n.delete(k);
        if (k === 'verified' && v === 'none') n.delete('verified_by');
        return n;
      },
      { replace: true },
    );
  const { data: verifiers } = useLoad(`${pid}:verifiers:${refreshKey}:${bump}`, (s) => listVerifiers(pid, s).catch(() => []));
  const { page, size } = paging;
  const q = useDebounced(query.trim(), 300);
  const t = useDebounced(tag.trim(), 300);

  useResetOnChange(JSON.stringify([q, status, level, priority, epic, automated, origin, t, includeRemoved, verified, verifiedBy, blocker]), () => paging.setPage(1, true));

  const filter = { q, status, level, priority, epic, automated, origin, tag: t, include_removed: includeRemoved, verified, verified_by: verifiedBy, blocker, page, page_size: size };
  const { data, loading, error, reload } = useLoad<Page<TestCase>>(`${pid}:${JSON.stringify(filter)}:${refreshKey}:${bump}`, (s) => listTestCases(pid, filter, s));
  useClampPage(paging, data?.total);
  const filtered = !!(q || status || level || priority || epic || automated || origin || t || verified || verifiedBy || blocker);

  const enumSelect = (label: string, value: string, set: (v: string) => void, opts: string[]) => (
    <select value={value} onChange={(e) => set(e.target.value)} aria-label={label} className={selectCls}>
      <option value="">{label}: all</option>
      {opts.map((o) => (
        <option key={o} value={o}>
          {o}
        </option>
      ))}
    </select>
  );

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <label className="relative flex-1 min-w-[14rem]">
          <Search className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
          <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search code or scenario" aria-label="Search test cases" className={`${inputCls} w-full pl-8`} />
        </label>
        {/* Draft filter: a draft is a local case (origin=local) that is not published to the automation repo yet. */}
        <select value={origin} onChange={(e) => setOrigin(e.target.value)} aria-label="Origin" className={selectCls}>
          {/* No origin sent: drafts and published cases together. */}
          <option value="">Draft: all</option>
          {/* Only cases synced from the automation repo. */}
          <option value="sync">Not draft</option>
          {/* Only local drafts. */}
          <option value="local">Draft</option>
        </select>
        {enumSelect('Status', status, setStatus, enums.status)}
        {enumSelect('Level', level, setLevel, enums.level)}
        {enumSelect('Priority', priority, setPriority, enums.priority)}
        <SearchSelect
          aria-label="Epic"
          className="w-64 max-w-full"
          options={epicOpts}
          value={epic}
          onChange={setEpic}
          clearable
          placeholder="All epics"
          searchPlaceholder="Search epics by code or title"
          emptyText={(s) => (s ? `No epic matches “${s}”.` : 'No epics yet.')}
        />
        <select value={automated} onChange={(e) => setAutomated(e.target.value)} aria-label="Automated" className={selectCls}>
          <option value="">Automated: any</option>
          <option value="1">Automated</option>
          <option value="0">Not automated</option>
        </select>
        <select value={blocker} onChange={(e) => setUrlFilter('blocker', e.target.value)} aria-label="Blockers" className={selectCls}>
          {BLOCKER_FILTERS.map(([v, l]) => (
            <option key={v} value={v}>
              {l}
            </option>
          ))}
        </select>
        <select value={verified} onChange={(e) => setUrlFilter('verified', e.target.value)} aria-label="Verification" className={selectCls}>
          {VERIFIED_OPTS.map(([v, l]) => (
            <option key={v} value={v}>
              {l}
            </option>
          ))}
        </select>
        <select value={verifiedBy} onChange={(e) => setUrlFilter('verified_by', e.target.value)} disabled={verified === 'none'} aria-label="Verified by" className={`${selectCls} max-w-[12rem]`}>
          <option value="">Verified by: anyone</option>
          {verifiedBy && !verifiers?.some((x) => x.id === verifiedBy) && <option value={verifiedBy}>{verifiedBy}</option>}
          {(verifiers ?? []).map((x) => (
            <option key={x.id} value={x.id}>
              {x.name} ({x.count})
            </option>
          ))}
        </select>
        <input value={tag} onChange={(e) => setTag(e.target.value)} placeholder="Tag" aria-label="Tag" className={`${inputCls} w-28`} />
        <label className="inline-flex items-center gap-2 text-sm text-gray-700 min-h-8">
          <input type="checkbox" checked={includeRemoved} onChange={(e) => setIncludeRemoved(e.target.checked)} />
          Include removed
        </label>
      </div>

      {epic !== '' && hasRepo && canWrite && <EpicAutomation pid={pid} epic={epic} />}

      {error && <ErrorNote onRetry={reload}>{error}</ErrorNote>}
      {loading && !data && <SkeletonRows rows={size} label="Loading test cases" />}
      {data && data.items.length === 0 && <Empty>{filtered ? 'No test cases match these filters.' : 'No test cases yet.'}</Empty>}

      {data && data.items.length > 0 && (
        <div className={`card overflow-x-auto ${loading ? 'opacity-60' : ''}`} aria-busy={loading}>
          <table className={`w-full ${canWrite ? 'min-w-[115rem]' : 'min-w-[110rem]'} table-fixed text-sm`}>
            <colgroup>
              <col className="w-[11rem]" />
              <col />
              <col className="w-[10rem]" />
              <col className="w-[4.5rem]" />
              <col className="w-[4.5rem]" />
              <col className="w-[3rem]" />
              <col className="w-[8rem]" />
              <col className="w-[14rem]" />
              <col className="w-[13rem]" />
              <col className="w-[4.5rem]" />
              <col className="w-[10rem]" />
              <col className={canWrite ? 'w-[15rem]' : 'w-[10rem]'} />
              <col className="w-[3rem]" />
            </colgroup>
            <thead className="bg-gray-50 text-left text-gray-600">
              <tr>
                <th className="px-3 py-2 font-medium">Code</th>
                <th className="px-3 py-2 font-medium">Scenario</th>
                <th className="px-3 py-2 font-medium">Story</th>
                <th className="px-3 py-2 font-medium">Level</th>
                <th className="px-3 py-2 font-medium">Priority</th>
                <th className="px-3 py-2 font-medium" title="Polarity">±</th>
                <th className="px-3 py-2 font-medium">Status</th>
                <th className="px-3 py-2 font-medium" title="What stops it from being automated">Blockers</th>
                <th className="px-3 py-2 font-medium">Automation</th>
                <th className="px-3 py-2 font-medium">Verified</th>
                <th className="px-3 py-2 font-medium">Verified by</th>
                <th className="px-3 py-2 font-medium lg:sticky lg:right-[3rem] bg-gray-50">
                  {canWrite ? 'Action' : <span className="sr-only">Action</span>}
                </th>
                <th className="px-1 py-2 font-medium lg:sticky lg:right-0 bg-gray-50">
                  <span className="sr-only">Quick peek</span>
                </th>
              </tr>
            </thead>
            <tbody className="divide-y divide-gray-100">
              {data.items.map((c) => {
                const removed = !!c.removed_at;
                const scen = flat(c.scenario);
                return (
                  <tr key={c.code} className={`kb-row ${selected === c.code ? 'bg-primary-50' : ''}`}>
                    <td className="px-3 py-2">
                      <Link to={entityHref(pid, 'test_case', c.code)} className="flex items-center gap-1.5 min-w-0 min-h-8 text-left hover:underline">
                        <CodeLabel code={c.code} origin={c.origin} removed={removed} />
                        {c.annotation && <StickyNote className="w-3.5 h-3.5 text-amber-500 shrink-0" aria-label="has a note" />}
                      </Link>
                      {removed && <RemovedBadge syncId={c.removed_sync_id} />}
                    </td>
                    <td className="px-3 py-2 truncate" title={scen}>
                      <Link to={entityHref(pid, 'test_case', c.code)} tabIndex={-1} className={`hover:underline ${removed ? 'line-through text-gray-400' : 'text-gray-800'}`}>
                        {scen}
                      </Link>{' '}
                      <MachineMark i18n={c.i18n} />
                    </td>
                    <td className="px-3 py-2 font-mono text-xs text-gray-600 truncate" title={c.story_code ?? ''}>
                      {c.story_code || <span className="text-gray-400">—</span>}
                    </td>
                    <td className="px-3 py-2 text-xs">{c.level}</td>
                    <td className="px-3 py-2 text-xs">{c.priority}</td>
                    <td className="px-3 py-2 text-xs">{c.polarity === '-' ? '−' : c.polarity}</td>
                    <td className="px-3 py-2">
                      <span className="inline-flex items-center gap-1">
                        <CaseStatusChip status={c.status} />
                        {c.automated && c.status !== 'automated' && <Bot className="w-3.5 h-3.5 text-green-600" aria-label="automated" />}
                      </span>
                    </td>
                    <td className="px-3 py-1.5">
                      <BlockerChips review={c.automation_review} automated={c.automated} />
                    </td>
                    <td className="px-3 py-1.5">
                      {c.origin === 'local' && !removed && (
                        <span className="badge bg-gray-100 text-gray-700 whitespace-nowrap" title="A local draft has no TC- code yet: publish it (Local drafts, above) to run or automate it">
                          Publish first
                        </span>
                      )}
                      <CaseAutomation pid={pid} code={c.code} specPaths={c.spec_paths} hasRepo={hasRepo} canWrite={canWrite} removed={removed} level={c.level} compact />
                    </td>
                    <td className="px-3 py-2">
                      <span className="inline-flex items-center gap-1">
                        <VerdictIcon verdict={c.verification?.verdict} />
                        {(c.verification_count ?? 0) > 1 && <span className="text-[11px] text-gray-500 tabular-nums" title="Times verified">×{c.verification_count}</span>}
                      </span>
                    </td>
                    <td className="px-3 py-1.5">
                      <VerifiedBy v={c.verification} tz={tz} />
                    </td>
                    <td className={`px-3 py-1.5 lg:sticky lg:right-[3rem] ${selected === c.code ? 'bg-primary-50' : 'bg-white'}`}>
                      {canWrite && !removed && (
                        <div className="flex items-center gap-1">
                          {c.origin !== 'local' ? (
                            <>
                              <EditAction pid={pid} target={{ kind: 'test_case_update', code: c.code }} label={`Edit test case ${c.code}`} icon={<Pencil className="w-4 h-4" aria-hidden="true" />} onDone={onChanged} />
                              <HistoryAction pid={pid} type="test_case" code={c.code} />
                            </>
                          ) : (
                            <DraftEditAction pid={pid} kind="test_case" code={c.code} label={`Edit draft ${c.code}`} icon={<Pencil className="w-4 h-4" aria-hidden="true" />} onSaved={onChanged} />
                          )}
                          <VerifyActions pid={pid} c={c} onChanged={() => setBump((n) => n + 1)} />
                        </div>
                      )}
                    </td>
                    <td className={`px-1 py-1 lg:sticky lg:right-0 ${selected === c.code ? 'bg-primary-50' : 'bg-white'}`}>
                      <PeekButton label={`Quick peek at test case ${c.code}`} active={selected === c.code} onClick={() => onOpen({ type: 'test_case', code: c.code })} />
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
      {data && data.total > 0 && <Pagination page={page} pageSize={size} total={data.total} onPage={paging.setPage} onPageSize={paging.setSize} noun="Test cases" disabled={loading} />}
    </div>
  );
}
