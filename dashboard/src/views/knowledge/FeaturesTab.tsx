import { useMemo, useState } from 'react';
import { FilePlus, Pencil, Search } from 'lucide-react';
import { FeatureItem, ModuleItem, Page, listFeatures, listModules } from './api';
import { useDebounced, useLoad } from './hooks';
import { Empty, MachineMark, ErrorNote, Pagination, SkeletonRows, PeekButton, ReleaseChip } from './ui';
import { inputCls, selectCls } from './styles';
import SearchSelect from '../../components/SearchSelect';
import { codeNameOptions, withCurrent } from './pickerOptions';
import { Target } from './EntityPanel';
import { CoverageRow } from './pages/kit';
import { Paging, useClampPage, useResetOnChange } from './paging';
import { EditAction, FeatureDates, HistoryAction, RowActions, StatusMenu } from './CatalogActions';

const COVERAGE_OPTIONS: { value: string; label: string }[] = [
  { value: '', label: 'Any coverage' },
  { value: 'untested', label: 'No test cases yet' },
  { value: 'none,partial', label: 'Not automated yet' },
  { value: 'none', label: 'None automated' },
  { value: 'partial', label: 'Partly automated' },
  { value: 'full', label: 'Fully automated' },
];

interface Props {
  pid: number;
  paging: Paging;
  releases: string[];
  refreshKey: number;
  selected: string | null;
  onOpen: (t: Target) => void;
  /** Writers get the status menu and the edit buttons (CATALOG_EDITING.md). */
  canWrite?: boolean;
  /** A catalog edit was merged: reload what shows the catalogue. */
  onChanged?: () => void;
}

export default function FeaturesTab({ pid, paging, releases, refreshKey, selected, onOpen, canWrite = false, onChanged }: Props) {
  const [query, setQuery] = useState('');
  const [module, setModule] = useState('');
  const [release, setRelease] = useState('');
  const [coverage, setCoverage] = useState('');
  const [sort, setSort] = useState<'tested' | 'code'>('tested');
  const { page, size } = paging;
  const q = useDebounced(query.trim(), 300);

  useResetOnChange(JSON.stringify([q, module, release, coverage, sort]), () => paging.setPage(1, true));

  const modules = useLoad<ModuleItem[]>(`${pid}:modules:${refreshKey}`, (s) => listModules(pid, false, s));
  const moduleOpts = useMemo(() => (modules.data ? withCurrent(codeNameOptions(modules.data), module) : modules.error ? [] : null), [modules.data, modules.error, module]);
  const filter = { q, module, release, coverage, sort, page, page_size: size };
  const { data, loading, error, reload } = useLoad<Page<FeatureItem>>(`${pid}:${JSON.stringify(filter)}:${refreshKey}`, (s) => listFeatures(pid, filter, s));
  useClampPage(paging, data?.total);
  const filtered = !!(q || module || release || coverage);

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center gap-2">
        <label className="relative flex-1 min-w-[14rem]">
          <Search className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
          <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder="Search code or name" aria-label="Search features" className={`${inputCls} w-full pl-8`} />
        </label>
        <SearchSelect
          aria-label="Module"
          className="w-64 max-w-full"
          options={moduleOpts}
          value={module}
          onChange={setModule}
          clearable
          placeholder="All modules"
          searchPlaceholder="Search modules by code or name"
          loadingText="Loading modules…"
          error={modules.error ? 'Could not load the modules.' : null}
          emptyText={(s) => (s ? `No module matches “${s}”.` : 'No modules yet.')}
        />
        <select value={release} onChange={(e) => setRelease(e.target.value)} aria-label="Release status" className={selectCls}>
          <option value="">Any release</option>
          {releases.map((r) => (
            <option key={r} value={r}>
              {r}
            </option>
          ))}
        </select>
        <select value={coverage} onChange={(e) => setCoverage(e.target.value)} aria-label="Coverage" className={selectCls}>
          {COVERAGE_OPTIONS.map((o) => (
            <option key={o.value} value={o.value}>
              {o.label}
            </option>
          ))}
        </select>
        <select value={sort} onChange={(e) => setSort(e.target.value as 'tested' | 'code')} aria-label="Sort" className={selectCls}>
          <option value="tested">Tested first</option>
          <option value="code">By code</option>
        </select>
        {canWrite && modules.data && (
          <span className="ml-auto">
            <EditAction
              pid={pid}
              target={{ kind: 'feature_create', moduleCode: module || undefined, modules: modules.data.filter((m) => !m.removed_at).map((m) => ({ code: m.code, name: m.name })) }}
              label={module ? `New feature in ${module}` : 'New feature'}
              text="New feature"
              icon={<FilePlus className="w-4 h-4" aria-hidden="true" />}
              onDone={onChanged}
            />
          </span>
        )}
      </div>

      {error && <ErrorNote onRetry={reload}>{error}</ErrorNote>}
      {loading && !data && <SkeletonRows rows={size} label="Loading features" />}
      {data && data.items.length === 0 && <Empty>{filtered ? 'No features match these filters.' : 'No features yet. Run a sync from the product page.'}</Empty>}

      {data && data.items.length > 0 && (
        <ul className={`rounded-lg border border-gray-200 bg-white divide-y divide-gray-100 ${loading ? 'opacity-60' : ''}`} aria-busy={loading}>
          {data.items.map((f) => {
            // The status menu is a button, so for writers it sits next to the row link, not inside it.
            const edit = canWrite && !f.removed_at;
            return (
              <li key={f.code} className={`kb-hover flex items-center gap-1 pr-1 ${selected === f.code ? 'bg-primary-50' : ''}`}>
                <div className="flex-1 min-w-0">
                  <CoverageRow
                    pid={pid}
                    type="feature"
                    code={f.code}
                    name={f.name}
                    origin={f.origin}
                    removed={!!f.removed_at}
                    coverage={f.coverage}
                    noted={!!f.annotation}
                    extra={
                      <span className="flex items-center gap-3">
                        <MachineMark i18n={f.i18n} />
                        <span className="hidden lg:inline font-mono text-xs text-gray-500" title="Module">
                          {f.module_code}
                        </span>
                        {!edit && <ReleaseChip status={f.release_status} asOf={f.status_as_of} />}
                      </span>
                    }
                  />
                </div>
                <FeatureDates asOf={f.status_as_of} updatedAt={f.updated_at} stacked className="hidden xl:flex w-44 shrink-0" />
                {edit && (
                  <>
                    <span className="shrink-0">
                      <StatusMenu pid={pid} code={f.code} status={f.release_status} asOf={f.status_as_of} canWrite onDone={onChanged} />
                    </span>
                    <RowActions>
                      <EditAction pid={pid} target={{ kind: 'feature_update', code: f.code }} label={`Edit feature ${f.code}`} icon={<Pencil className="w-4 h-4" aria-hidden="true" />} onDone={onChanged} />
                      <HistoryAction pid={pid} type="feature" code={f.code} />
                    </RowActions>
                  </>
                )}
                <PeekButton label={`Quick peek at feature ${f.code}`} active={selected === f.code} onClick={() => onOpen({ type: 'feature', code: f.code })} />
              </li>
            );
          })}
        </ul>
      )}
      {data && data.total > 0 && <Pagination page={page} pageSize={size} total={data.total} onPage={paging.setPage} onPageSize={paging.setSize} noun="Features" disabled={loading} />}
    </div>
  );
}
