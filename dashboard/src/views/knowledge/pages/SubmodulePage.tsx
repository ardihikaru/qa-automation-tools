import { useRef } from 'react';
import { useNavigate } from 'react-router-dom';
import { Pencil, Plus } from 'lucide-react';
import { CatalogEdit, SubmoduleDetail, devPeriodRollup, entityHref, periodText } from '../api';
import { EditAction, HistoryAction } from '../CatalogActions';
import { ReleaseChip } from '../ui';
import { CaseGridSection } from './CaseGrid';
import EntityShell from './EntityShell';
import { CoverageRow, CoverageSection } from './kit';
import { PageCtx, TreeIndex, crumbTo, useScopeCases } from './data';
import UntestedPanel from './Untested';

export default function SubmodulePage({ ctx, e, index }: { ctx: PageCtx; e: SubmoduleDetail; index: TreeIndex | null }) {
  const { pid } = ctx;
  const g = useScopeCases(pid, { submodule: e.code }, e.coverage);
  const mod = e.module?.[0];
  const partCode = index?.modules[e.module_code]?.part ?? null;
  const features = e.features ?? [];
  const navigate = useNavigate();
  const edit = ctx.canWrite && e.origin !== 'local' && !e.removed_at;
  // A rename changes the sub-module's code. onDone runs at the merge and again ~10 s later, after
  // the sync that creates the new code: refresh first, then follow it to the new page.
  const seen = useRef(new Set<number>());
  const renamed = (x: CatalogEdit) => {
    if (!x.entity_code || x.entity_code === e.code || !seen.current.has(x.id)) {
      seen.current.add(x.id);
      ctx.onChanged();
      return;
    }
    navigate(entityHref(pid, 'submodule', x.entity_code), { replace: true });
  };
  return (
    <EntityShell
      ctx={ctx}
      entity={e}
      title={e.name || e.code}
      crumbs={[
        ...crumbTo(pid, 'part', partCode, partCode ? index?.parts[partCode] : null),
        ...crumbTo(pid, 'module', e.module_code, mod?.name ?? index?.modules[e.module_code]?.name),
        ...crumbTo(pid, 'submodule', e.code, e.name),
      ]}
      coverage={e.coverage ?? null}
      repoEditable={edit}
      meta={
        edit && (
          <span className="inline-flex flex-wrap gap-2">
            <EditAction pid={pid} target={{ kind: 'submodule_update', code: e.code }} label={`Rename sub-module ${e.code}`} text="Rename" icon={<Pencil className="w-4 h-4" aria-hidden="true" />} onDone={renamed} />
            <EditAction
              pid={pid}
              target={{ kind: 'feature_create', moduleCode: e.module_code, submoduleCode: e.code }}
              label={`New feature in ${e.code}`}
              text="New feature"
              icon={<Plus className="w-4 h-4" aria-hidden="true" />}
              onDone={ctx.onChanged}
            />
            <HistoryAction pid={pid} type="submodule" code={e.code} text="History" />
          </span>
        )
      }
      details={[
        ['Module', mod ? `${mod.code} ${mod.name}` : e.module_code],
        ['Features', <span className="tabular-nums">{features.length}</span>],
        ['Periode pelaksanaan', periodText(devPeriodRollup(features))],
      ]}
    >
      {e.coverage?.test_cases === 0 ? (
        <UntestedPanel
          pid={pid}
          e={e}
          index={index}
          what={`None of the ${features.length === 1 ? 'one feature' : `${features.length} features`} in this sub-module has test cases yet.`}
          todo={(catalog, sync) => (
            <>
              Link user stories with test cases to its features in {catalog}, then {sync}.
            </>
          )}
        />
      ) : (
        <CaseGridSection pid={pid} cases={g.cases} loading={g.loading} error={g.error} onRetry={g.reload} empty="No test cases cover this sub-module yet." />
      )}
      <CoverageSection
        id="kb-features"
        title="Features"
        items={features}
        noun="features"
        empty="No features in this sub-module."
        render={(f) => (
          <CoverageRow
            pid={pid}
            type="feature"
            code={f.code}
            name={f.name}
            origin={f.origin}
            removed={!!f.removed_at}
            coverage={f.coverage}
            noted={!!f.annotation}
            extra={<ReleaseChip status={f.release_status} asOf={f.status_as_of} />}
          />
        )}
      />
    </EntityShell>
  );
}
