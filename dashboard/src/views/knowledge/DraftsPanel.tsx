import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { ExternalLink, GitPullRequest } from 'lucide-react';
import SubmitButton from '../../components/SubmitButton';
import {
  Blocker,
  DraftPreview,
  Publication,
  PublishPreview,
  StoryItem,
  PublicationState,
  EntityType,
  entityHref,
  errorText,
  isAbort,
  isActivePublication,
  listPublications,
  listStories,
  listAllTestCases,
  publishDrafts,
  blockersOf,
  getPublishPreview,
  getEntityRaw,
  TestCaseDetail,
  saveDraft,
} from './api';
import { CodeLabel, Disclosure, ErrorNote } from './ui';
import SearchSelect from '../../components/SearchSelect';
import { storyOptions } from './pickerOptions';
import DraftInfoTip from './DraftInfo';

const POLL_MS = 4000;

interface Draft {
  type: EntityType;
  code: string;
  epic: string;
  text: string;
}

/** What a publish would do with one draft: ready, a new story for it, or why it is blocked. */
function PreviewChip({ p }: { p?: DraftPreview }) {
  if (!p) return null;
  if (p.locked) return <span className="badge bg-gray-100 text-gray-700 shrink-0">in an open PR</span>;
  if (p.auto_story)
    return (
      <span className="badge bg-amber-50 text-amber-800 shrink-0" title={`Has no story: published under a new story draft ${p.auto_story}`}>
        new story
      </span>
    );
  if (p.publishable) return <span className="badge bg-green-50 text-green-800 shrink-0">ready</span>;
  return null;
}

/** Picks a story for a blocked test-case draft (the epic's stories, synced and local). Saves on pick. */
function AssignStory({ pid, d, onSaved }: { pid: number; d: Draft; onSaved: () => void }) {
  const [stories, setStories] = useState<StoryItem[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const loading = useRef(false);
  const opts = useMemo(() => (stories ? storyOptions(stories.filter((s) => !s.removed_at)) : null), [stories]);
  const load = () => {
    if (stories || loading.current) return;
    loading.current = true;
    setLoadErr(null);
    listStories(pid, { epic: d.epic, page_size: 200 })
      .then((p) => setStories(p.items ?? []))
      // Stays unloaded: the next open tries again.
      .catch((e) => setLoadErr(errorText(e, 'Could not load stories')))
      .finally(() => {
        loading.current = false;
      });
  };
  async function pick(code: string) {
    if (!code || busy) return;
    setBusy(true);
    setErr('');
    try {
      // The list row is in the user's language; the save stores English, so it needs the stored text.
      const tc = await getEntityRaw<TestCaseDetail>(pid, 'test_case', d.code);
      await saveDraft(
        pid,
        'test_case',
        {
          epic_code: tc.epic_code,
          story_code: code,
          scenario: tc.scenario,
          polarity: tc.polarity,
          level: tc.level,
          priority: tc.priority,
          status: tc.status,
          spec_paths: tc.spec_paths ?? [],
          reason_category: tc.reason_category ?? '',
          reason_detail: tc.reason_detail ?? '',
        },
        tc.code,
      );
      onSaved();
    } catch (e) {
      setErr(errorText(e, 'Could not save'));
    } finally {
      setBusy(false);
    }
  }
  return (
    <span className="inline-flex flex-wrap items-center justify-end gap-1 shrink-0 max-w-full">
      <SearchSelect
        aria-label={`Story for ${d.code}`}
        size="sm"
        className="w-[15rem] max-w-full"
        options={opts}
        value=""
        onChange={(v) => void pick(v)}
        onOpen={load}
        busy={busy}
        error={loadErr}
        placeholder={busy ? 'Saving…' : 'Assign story…'}
        searchPlaceholder="Search stories by code or text"
        loadingText="Loading stories…"
        emptyText={(q) => (q ? `No story matches “${q}”.` : `No stories in epic ${d.epic || '—'} yet.`)}
      />
      {err && (
        <span role="alert" className="text-xs text-red-700">
          {err}
        </span>
      )}
    </span>
  );
}

const STATE_LABEL: Record<PublicationState, string> = {
  queued: 'Publishing…',
  running: 'Publishing…',
  pr_open: 'PR open',
  merged: 'Merged',
  failed: 'Failed',
};
const STATE_TONE: Record<PublicationState, string> = {
  queued: 'bg-blue-50 text-blue-800',
  running: 'bg-blue-50 text-blue-800',
  pr_open: 'bg-violet-100 text-violet-800',
  merged: 'bg-green-100 text-green-800',
  failed: 'bg-red-50 text-red-800',
};

/** State badge of a publication: links to the PR when there is one; the job page is the second link. */
function PubBadge({ p }: { p: Publication }) {
  const cls = `badge ${STATE_TONE[p.state]} gap-1 max-w-full`;
  const label = STATE_LABEL[p.state];
  return (
    <span className="inline-flex items-center gap-2 min-w-0">
      {p.pr_url && (p.state === 'pr_open' || p.state === 'merged') ? (
        <a href={p.pr_url} target="_blank" rel="noreferrer" className={`${cls} hover:underline`} title={p.pr_url}>
          <GitPullRequest className="w-3 h-3 shrink-0" aria-hidden="true" />
          {label}
          <ExternalLink className="w-3 h-3 shrink-0" aria-hidden="true" />
        </a>
      ) : (
        <span className={cls} aria-busy={isActivePublication(p)}>
          {label}
        </span>
      )}
      {p.job_id != null && p.job_id !== '' && (
        <Link to={`/jobs/${encodeURIComponent(String(p.job_id))}`} className="text-xs text-primary-600 hover:underline shrink-0">
          Job #{String(p.job_id)}
        </Link>
      )}
    </span>
  );
}

/**
 * Local drafts per epic with a "Publish drafts" button (one PR per epic on the automation repo)
 * and the state of each publication. Polls the publications while one is queued or running.
 * Shown only to roles that can write; the caller checks.
 */
export default function DraftsPanel({ pid, refreshKey = 0, onChanged }: { pid: number; refreshKey?: number; onChanged?: () => void }) {
  const [drafts, setDrafts] = useState<Draft[] | null>(null);
  const [pubs, setPubs] = useState<Publication[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [rowError, setRowError] = useState<Record<string, string>>({});
  const [rowBlockers, setRowBlockers] = useState<Record<string, Blocker[]>>({});
  const [previews, setPreviews] = useState<Record<string, PublishPreview>>({});
  const [capped, setCapped] = useState(false);
  const [publishing, setPublishing] = useState<Set<string>>(new Set());
  const inflight = useRef<Set<string>>(new Set());
  const [pollKey, setPollKey] = useState(0);
  const changedCb = useRef(onChanged);
  changedCb.current = onChanged;
  const hadActive = useRef(false);

  // Every local test case draft, and one page (200) of story drafts.
  useEffect(() => {
    const ac = new AbortController();
    Promise.all([listStories(pid, { origin: 'local', page_size: 200 }, ac.signal), listAllTestCases(pid, { origin: 'local' }, ac.signal)])
      .then(([s, t]) => {
        setCapped((s.total ?? 0) > 200);
        setError(null);
        setDrafts([
          ...(s.items ?? []).map((x) => ({
            type: 'story' as const,
            code: x.code,
            epic: x.epic_code,
            text: x.text,
          })),
          ...t.map((x) => ({
            type: 'test_case' as const,
            code: x.code,
            epic: x.epic_code,
            text: x.scenario,
          })),
        ]);
      })
      .catch((e) => !isAbort(e) && setError(errorText(e, 'Could not load drafts')));
    return () => ac.abort();
  }, [pid, refreshKey]);

  // Publications: load now, then keep polling while any is queued or running.
  useEffect(() => {
    const ac = new AbortController();
    let timer = 0;
    const tick = () => {
      listPublications(pid, ac.signal)
        .then((list) => {
          setPubs(list);
          setError(null);
          const active = list.some(isActivePublication);
          if (hadActive.current && !active) changedCb.current?.();
          hadActive.current = active;
          if (active) timer = window.setTimeout(tick, POLL_MS);
        })
        .catch((e) => {
          // A missing endpoint (older server) just means nothing was published.
          if (isAbort(e)) return;
          setError(errorText(e, 'Could not load publications'));
          // A blip while following a publish must not leave it on "Publishing…" forever.
          if (hadActive.current) timer = window.setTimeout(tick, POLL_MS);
        });
    };
    tick();
    return () => {
      ac.abort();
      window.clearTimeout(timer);
    };
  }, [pid, pollKey]);

  const byEpic = useMemo(() => {
    const m = new Map<string, Draft[]>();
    for (const d of drafts ?? []) m.set(d.epic, [...(m.get(d.epic) ?? []), d]);
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [drafts]);

  // What a publish of each epic would do with its drafts (ready, new story, or blocked and why).
  const epicKey = byEpic.map(([e]) => e).join(',');
  useEffect(() => {
    if (!epicKey) return;
    const ac = new AbortController();
    for (const epic of epicKey.split(',')) {
      getPublishPreview(pid, epic, ac.signal)
        .then((p) => setPreviews((m) => ({ ...m, [epic]: p })))
        .catch(() => {
          /* an older server has no preview; the panel works without it */
        });
    }
    return () => ac.abort();
  }, [pid, epicKey, pollKey, refreshKey]);

  // The newest publication of each epic decides the badge of that epic's drafts that are not mapped yet.
  const pubOf = useCallback(
    (d: Draft): Publication | undefined => {
      const mapped = pubs.find((p) => p.codes?.[d.code]);
      if (mapped) return mapped;
      return pubs.find((p) => p.epic_code === d.epic && isActivePublication(p));
    },
    [pubs],
  );

  async function publish(epic: string) {
    if (inflight.current.has(epic)) return;
    inflight.current.add(epic);
    setPublishing((s) => new Set(s).add(epic));
    setRowError((r) => ({ ...r, [epic]: '' }));
    setRowBlockers((r) => ({ ...r, [epic]: [] }));
    try {
      await publishDrafts(pid, epic);
      setPollKey((n) => n + 1);
    } catch (e) {
      setRowError((r) => ({
        ...r,
        [epic]: errorText(e, 'Could not start publishing'),
      }));
      setRowBlockers((r) => ({ ...r, [epic]: blockersOf(e) }));
    } finally {
      inflight.current.delete(epic);
      setPublishing((s) => {
        const n = new Set(s);
        n.delete(epic);
        return n;
      });
    }
  }

  if (error && !drafts && pubs.length === 0) return <ErrorNote>{error}</ErrorNote>;
  const recent = pubs.filter((p) => p.state !== 'queued' && p.state !== 'running');
  if (byEpic.length === 0 && pubs.length === 0) return null;

  return (
    <section className="card p-3 min-w-0" aria-label="Local drafts and publishing">
      <Disclosure
        extra={<DraftInfoTip />}
        summary={
          <>
            Local drafts{drafts ? ` (${drafts.length})` : ''}
            {pubs.some(isActivePublication) ? ' · publishing…' : ''}
          </>
        }
      >
        <div className="space-y-4">
          {error && <ErrorNote>{error}</ErrorNote>}
          <p className="text-xs text-gray-600">
            Drafts live only in the QA tool. Publish an epic’s drafts to open a pull request; after it is merged and synced they get their US-/TC- codes and can be run and automated.
          </p>
          {capped && <p className="text-xs text-amber-800">Only the first 200 story drafts are listed. Publishing an epic still takes all of its drafts.</p>}
          {byEpic.map(([epic, items]) => {
            const busy = publishing.has(epic) || pubs.some((p) => p.epic_code === epic && isActivePublication(p));
            const pv = previews[epic];
            const pvOf = new Map((pv?.drafts ?? []).map((x) => [x.type + ':' + x.code, x]));
            const ready = pv?.publishable;
            return (
              <div key={epic} className="min-w-0">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-sm font-medium text-gray-800 min-w-0 truncate" title={epic}>
                    Epic <span className="font-mono">{epic}</span>{' '}
                    <span className="text-gray-500">
                      · {items.length} {items.length === 1 ? 'draft' : 'drafts'}
                    </span>
                    {pv && (
                      <span className="text-gray-500">
                        {' '}
                        · {ready} ready
                        {pv.auto_stories.length > 0 && ` · ${pv.auto_stories.length} new ${pv.auto_stories.length === 1 ? 'story' : 'stories'}`}
                      </span>
                    )}
                  </h3>
                  <SubmitButton
                    className="btn btn-secondary text-sm min-h-8"
                    loading={busy}
                    loadingLabel="Publishing…"
                    onClick={() => void publish(epic)}
                    title="Open one pull request with these drafts on the automation repo"
                  >
                    Publish drafts
                  </SubmitButton>
                </div>
                {rowError[epic] && (
                  <div role="alert" className="mt-1 text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
                    {rowError[epic]}
                    {(rowBlockers[epic] ?? []).length > 0 && (
                      <ul className="mt-1 list-disc pl-5 text-xs">
                        {rowBlockers[epic].map((b) => (
                          <li key={b.type + b.code}>
                            <span className="font-mono">{b.code}</span>: {b.msg}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
                {pv && pv.auto_stories.length > 0 && (
                  <p className="mt-1 text-xs text-gray-600">
                    Test cases without a story are published under a new story per GAOS pull request
                    {pv.auto_stories.length === 1 ? '' : 's'} (not mapped to a feature yet). You can also pick a story for a case below.
                  </p>
                )}
                <ul className="mt-1 divide-y divide-gray-100">
                  {items.map((d) => {
                    const p = pubOf(d);
                    const dp = pvOf.get(d.type + ':' + d.code);
                    const blocked = dp && !dp.publishable && !dp.locked;
                    return (
                      <Fragment key={d.code}>
                        <li className="flex items-center gap-2 py-1.5 min-w-0">
                          <Link to={entityHref(pid, d.type, d.code)} className="shrink-0">
                            <CodeLabel code={d.code} origin="local" removed={false} />
                          </Link>
                          <span className="text-sm text-gray-700 truncate min-w-0 flex-1" title={d.text}>
                            {d.text.replace(/<br\s*\/?>/gi, ' ')}
                          </span>
                          {p ? <PubBadge p={p} /> : <PreviewChip p={dp} />}
                          {d.type === 'test_case' && !p && (blocked || dp?.auto_story) && (
                            <AssignStory pid={pid} d={d} onSaved={() => changedCb.current?.()} />
                          )}
                        </li>
                        {blocked && dp?.blocker && <li className="pb-1.5 -mt-1 pl-1 text-xs text-red-700 break-words">{dp.blocker}</li>}
                      </Fragment>
                    );
                  })}
                </ul>
              </div>
            );
          })}

          {recent.length > 0 && (
            <div>
              <h3 className="text-sm font-medium text-gray-800">Publications</h3>
              <ul className="mt-1 divide-y divide-gray-100">
                {recent.map((p) => (
                  <li key={String(p.id)} className="py-1.5 min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-xs text-gray-700">{p.epic_code}</span>
                      <PubBadge p={p} />
                      {p.branch && (
                        <span className="font-mono text-xs text-gray-500 truncate min-w-0" title={p.branch}>
                          {p.branch}
                        </span>
                      )}
                    </div>
                    {p.state === 'failed' && p.error && <p className="mt-1 text-xs text-red-700 break-words">{p.error}</p>}
                    {p.codes && Object.keys(p.codes).length > 0 && (
                      <ul className="mt-1 flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-gray-600">
                        {Object.entries(p.codes).map(([from, to]) => (
                          <li key={from} className="font-mono break-all">
                            {to} <span className="text-gray-500 font-sans">(was {from})</span>
                          </li>
                        ))}
                      </ul>
                    )}
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </Disclosure>
    </section>
  );
}
