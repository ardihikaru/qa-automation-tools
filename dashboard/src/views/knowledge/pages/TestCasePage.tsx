import { Link } from 'react-router-dom';
import { Pencil } from 'lucide-react';
import { Summary, TestCaseDetail, entityHref, getSummary } from '../api';
import { EditAction, HistoryAction } from '../CatalogActions';
import { LinkedFromStories } from '../StoryAuthoring';
import CaseAutomation from '../CaseAutomation';
import { useLoad } from '../hooks';
import { Scenario } from '../EntityPanel';
import JobHistory from '../JobHistory';
import VideoEvidencePanel from '../VideoEvidencePanel';
import BlockersControl from '../Blockers';
import VerificationControl from '../Verification';
import EntityShell from './EntityShell';
import { CoverageRow, CoverageSection, Fields, LinkedFeatures, SectionHead, StatusLabel } from './kit';
import { PageCtx, crumbTo } from './data';

const POLARITY: Record<string, string> = { '+': 'Positive (+)', '-': 'Negative (−)' };

export default function TestCasePage({ ctx, e }: { ctx: PageCtx; e: TestCaseDetail }) {
  const { pid } = ctx;
  const epic = e.epic?.[0];
  const story = e.story?.[0];
  const features = e.features ?? [];
  const { data: summary } = useLoad<Summary>(`${pid}:summary`, (sig) => getSummary(pid, sig));
  // Synced cases are edited through an auto-merged pull request; drafts keep the draft dialog.
  const edit = ctx.canWrite && !e.removed_at && e.origin !== 'local';
  const linkedFrom = e.linked_from_stories ?? [];

  return (
    <EntityShell
      ctx={ctx}
      entity={e}
      title={e.code}
      codeIsTitle
      crumbs={[
        ...crumbTo(pid, 'epic', e.epic_code, epic?.name),
        ...(e.story_code ? [{ label: e.story_code, title: story?.name ?? e.story_code, to: entityHref(pid, 'story', e.story_code) }] : []),
        { label: e.code },
      ]}
      meta={
        <>
          <StatusLabel status={e.status} />
          {edit && (
            <span className="inline-flex flex-wrap gap-2">
              <EditAction pid={pid} target={{ kind: 'test_case_update', code: e.code }} label={`Edit test case ${e.code} (E)`} text="Edit" autoOpen={ctx.autoEdit} shortcut icon={<Pencil className="w-4 h-4" aria-hidden="true" />} onDone={ctx.onChanged} />
              <HistoryAction pid={pid} type="test_case" code={e.code} text="History" />
            </span>
          )}
        </>
      }
      repoEditable={edit}
      related={<LinkedFeatures pid={pid} refs={features} />}
      details={[
        ['Epic', epic ? `${epic.code} ${epic.name}` : e.epic_code],
        ['Story', e.story_code],
      ]}
      draftTab="test-cases"
    >
      <section aria-labelledby="kb-scenario" className="space-y-3">
        <SectionHead id="kb-scenario" title="Scenario" />
        <div className="rounded-lg border border-gray-200 bg-white px-4 py-3">
          <Scenario text={e.scenario} />
        </div>
      </section>

      <section aria-labelledby="kb-attrs" className="space-y-3">
        <SectionHead id="kb-attrs" title="Automation" />
        <CaseAutomation pid={pid} code={e.code} specPaths={e.spec_paths} hasRepo={!!summary?.repo} canWrite={ctx.canWrite} removed={!!e.removed_at} level={e.level} />
        <Fields
          rows={[
            ['Status', <StatusLabel status={e.status} />],
            ['Automated', e.automated ? 'Yes' : 'Not automated yet'],
            ['Reason', [e.reason_category, e.reason_detail].filter(Boolean).join(': ')],
            ['Polarity', POLARITY[e.polarity] ?? e.polarity],
            ['Level', e.level],
            ['Priority', e.priority],
            [
              'Spec paths',
              e.spec_paths?.length ? (
                <ul className="space-y-0.5">
                  {e.spec_paths.map((p) => (
                    <li key={p} className="font-mono text-xs text-gray-700 break-all">
                      {p}
                    </li>
                  ))}
                </ul>
              ) : (
                <span className="text-gray-500">No spec yet</span>
              ),
            ],
          ]}
        />
      </section>

      {!e.automated && (
        <section aria-labelledby="kb-blockers" className="space-y-3">
          <SectionHead id="kb-blockers" title="Automation blockers" />
          <BlockersControl key={e.code} pid={pid} code={e.code} initial={e.automation_review} canWrite={ctx.canWrite && !e.removed_at} />
        </section>
      )}

      <section aria-labelledby="kb-verify" className="space-y-3">
        <SectionHead id="kb-verify" title="Verification" />
        <VerificationControl key={e.code} pid={pid} code={e.code} initial={e.verification} canWrite={ctx.canWrite} removed={!!e.removed_at} />
      </section>

      <VideoEvidencePanel pid={pid} code={e.code} />

      <section aria-labelledby="kb-runs" className="space-y-3">
        <SectionHead id="kb-runs" title="Run history" />
        <JobHistory pid={pid} code={e.code} limit={10} />
      </section>

      <section aria-labelledby="kb-story" className="space-y-3">
        <SectionHead id="kb-story" title="User story" />
        {e.story_code ? (
          <Link to={entityHref(pid, 'story', e.story_code)} className="kb-row block rounded-lg border border-gray-200 bg-white px-3 py-2.5">
            <span className={`font-mono text-xs ${story?.removed_at ? 'line-through text-gray-400' : 'text-gray-500'}`}>{e.story_code}</span>
            {story?.name && <span className="block text-sm text-gray-900 break-words mt-0.5">{story.name}</span>}
          </Link>
        ) : (
          <p className="text-sm text-gray-500">Not linked to a story.</p>
        )}
      </section>

      {linkedFrom.length > 0 && (
        <section aria-labelledby="kb-linked-from" className="space-y-3">
          <SectionHead id="kb-linked-from" title="Also linked from stories" count={linkedFrom.length} />
          <p className="text-sm text-gray-500">These stories reuse this test case; its own story stays the one above.</p>
          <div className="rounded-lg border border-gray-200 bg-white p-1">
            <LinkedFromStories pid={pid} refs={linkedFrom} />
          </div>
        </section>
      )}

      <CoverageSection
        id="kb-features"
        title="Features"
        items={features}
        noun="features"
        empty="Its story is not linked to a feature."
        render={(f) => <CoverageRow pid={pid} type="feature" code={f.code} name={f.name} origin={f.origin} removed={!!f.removed_at} coverage={f.coverage} />}
      />

      <section aria-labelledby="kb-epic" className="space-y-3">
        <SectionHead id="kb-epic" title="Epic" />
        <Link to={entityHref(pid, 'epic', e.epic_code)} className="kb-row block rounded-lg border border-gray-200 bg-white px-3 py-2.5">
          <span className="font-mono text-xs text-gray-500">{e.epic_code}</span>
          {epic?.name && <span className="block text-sm text-gray-900 break-words mt-0.5">{epic.name}</span>}
        </Link>
      </section>
    </EntityShell>
  );
}
