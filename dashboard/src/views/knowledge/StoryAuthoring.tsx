// A story's "How it works" description, testing flow (Mermaid) and the existing test cases it
// also covers (KNOWLEDGE_AUTHORING.md). These live only in the QA tool, for drafts and synced
// stories alike: shown on the story page and drawer, edited in StoryDetailsModal, and proposed by
// the AI composer (StoryComposer.tsx, which reuses the editors below).
import { FormEvent, ReactNode, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Link } from 'react-router-dom';
import { ExternalLink, Loader2, Search, Workflow } from 'lucide-react';
import Modal from '../../components/Modal';
import MermaidDiagram from '../../components/MermaidDiagram';
import SubmitButton from '../../components/SubmitButton';
import AutoGrowTextarea from '../../components/AutoGrowTextarea';
import { useAuth } from '../../auth/AuthContext';
import { I18n, LinkedCase, Ref, StoryDetail, TestCase, entityHref, errorText, getEntityRaw, isAbort, listTestCases, putStoryDetails } from './api';
import { useDebounced } from './hooks';
import SearchSelect, { SelectOption } from '../../components/SearchSelect';
import { CaseStatusChip, CodeLabel, ErrorNote } from './ui';
import { inputCls } from './styles';
import { LangToggle, TranslateHint } from './TypingLang';
import type { KbLang } from './lang';
import { useAiEnabled } from '../../lib/ai';
import { confirmDiscard } from '../../lib/confirmDiscard';

export const areaCls = 'w-full px-3 py-2 border border-gray-300 rounded-lg text-sm focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent';
const labelCls = 'block text-sm font-medium text-gray-700 mb-1';
const MAX_LINKS = 50;
const MAX_MERMAID = 12000;
const MAX_DESC_BYTES = 20000;

const flat = (s: string | undefined) => (s ?? '').replace(/<br\s*\/?>/gi, ' ').replace(/\s+/g, ' ').trim();

// ---------------------------------------------------------------- read-only sections

function Block({ id, title, children }: { id: string; title: string; children: ReactNode }) {
  return (
    <section aria-labelledby={id} className="space-y-2 min-w-0">
      <h3 id={id} className="text-xs font-semibold uppercase tracking-wide text-gray-500">
        {title}
      </h3>
      {children}
    </section>
  );
}

/** One linked case: code (page link or quick peek), scenario, its own story, why it is linked. */
function LinkedCaseItem({ pid, c, onOpenCase }: { pid: number; c: LinkedCase; onOpenCase?: (code: string) => void }) {
  const removed = !!c.removed_at;
  const code = <CodeLabel code={c.code} origin={c.origin} removed={removed} />;
  return (
    <li className="rounded-lg border border-gray-200 bg-white px-3 py-2 space-y-1 min-w-0">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        {onOpenCase ? (
          <button type="button" className="min-h-8 inline-flex items-center hover:underline" onClick={() => onOpenCase(c.code)}>
            {code}
          </button>
        ) : (
          <Link to={entityHref(pid, 'test_case', c.code)} className="min-h-8 inline-flex items-center hover:underline">
            {code}
          </Link>
        )}
        <CaseStatusChip status={c.status} />
        {c.story_code && (
          <span className="text-xs text-gray-500">
            own story{' '}
            <Link to={entityHref(pid, 'story', c.story_code)} className="font-mono text-primary-700 hover:underline">
              {c.story_code}
            </Link>
          </span>
        )}
      </div>
      <p className={`text-sm break-words line-clamp-3 ${removed ? 'line-through text-gray-400' : 'text-gray-800'}`} title={flat(c.scenario)}>
        {flat(c.scenario)}
      </p>
      {c.link_reason && <p className="text-xs text-gray-600 break-words whitespace-pre-wrap">Why: {c.link_reason}</p>}
    </li>
  );
}

/**
 * "How it works", "Testing flow" and "Also covers" of a story. Empty sections say so only to
 * writers (`showEmpty`), so readers do not see three "nothing yet" lines.
 */
export function StorySections({ pid, story, onOpenCase, showEmpty, action }: { pid: number; story: StoryDetail; onOpenCase?: (code: string) => void; showEmpty?: boolean; action?: ReactNode }) {
  const desc = (story.description ?? '').trim();
  const flow = (story.flow_mermaid ?? '').trim();
  const links = story.linked_cases ?? [];
  if (!desc && !flow && links.length === 0 && !showEmpty) return null;
  const sid = `kb-story-${story.code}`;
  return (
    <div className="space-y-5 min-w-0">
      {action && <div className="flex flex-wrap gap-2">{action}</div>}
      <Block id={`${sid}-how`} title="How it works">
        {desc ? <p className="text-sm text-gray-800 whitespace-pre-wrap break-words">{desc}</p> : <p className="text-sm text-gray-500">No description yet.</p>}
      </Block>
      <Block id={`${sid}-flow`} title="Testing flow">
        {flow ? (
          <div className="rounded-lg border border-gray-200 bg-white p-3">
            <MermaidDiagram source={flow} label={`Testing flow of ${story.code}`} />
          </div>
        ) : (
          <p className="text-sm text-gray-500">No testing flow yet.</p>
        )}
      </Block>
      <Block id={`${sid}-also`} title={`Also covers${links.length ? ` (${links.length})` : ''}`}>
        {links.length ? (
          <ul className="space-y-2">
            {links.map((c) => (
              <LinkedCaseItem key={c.code} pid={pid} c={c} onOpenCase={onOpenCase} />
            ))}
          </ul>
        ) : (
          <p className="text-sm text-gray-500">No test cases of other stories are linked.</p>
        )}
      </Block>
    </div>
  );
}

/** "Also linked from stories" of a test case. */
export function LinkedFromStories({ pid, refs, onOpenStory }: { pid: number; refs: Ref[] | undefined; onOpenStory?: (code: string) => void }) {
  if (!refs?.length) return null;
  return (
    <ul className="space-y-1">
      {refs.map((r) => {
        const inner = (
          <>
            <CodeLabel code={r.code} origin={r.origin} removed={!!r.removed_at} />
            {r.name && <span className={`text-sm min-w-0 line-clamp-2 break-words ${r.removed_at ? 'line-through text-gray-400' : 'text-gray-800'}`}>{r.name}</span>}
          </>
        );
        const cls = 'kb-row w-full text-left flex items-start gap-2 rounded-md px-2 py-1.5 min-h-8 min-w-0';
        return (
          <li key={r.code}>
            {onOpenStory ? (
              <button type="button" className={cls} onClick={() => onOpenStory(r.code)} title={r.name || r.code}>
                {inner}
              </button>
            ) : (
              <Link to={entityHref(pid, 'story', r.code)} className={cls} title={r.name || r.code}>
                {inner}
              </Link>
            )}
          </li>
        );
      })}
    </ul>
  );
}

// ---------------------------------------------------------------- editors

/** Mermaid source with a live preview (debounced): side by side on wide screens, stacked below. */
export function MermaidEditor({ value, onChange, id }: { value: string; onChange: (v: string) => void; id: string }) {
  const preview = useDebounced(value, 500);
  return (
    <div className="grid gap-3 lg:grid-cols-2 min-w-0">
      <label className="block min-w-0" htmlFor={id}>
        <span className={labelCls}>Testing flow (Mermaid)</span>
        <textarea
          id={id}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          rows={12}
          maxLength={MAX_MERMAID}
          spellCheck={false}
          className={`${areaCls} font-mono text-xs leading-relaxed`}
          placeholder={'flowchart TD\n  A[Open the form] --> B{Valid?}\n  B -- yes --> C[Saved]\n  B -- no --> D[Error shown]'}
        />
        <span className="block text-xs text-gray-500 mt-1">
          Mermaid syntax, e.g. <span className="font-mono">flowchart TD</span>. Leave empty for no diagram.
        </span>
      </label>
      <div className="min-w-0">
        <span className={labelCls} aria-hidden="true">
          Preview
        </span>
        <div className="rounded-lg border border-gray-200 bg-gray-50 p-3 min-h-[10rem] overflow-auto" aria-live="polite">
          {preview.trim() ? (
            <MermaidDiagram source={preview} label="Testing flow preview" />
          ) : (
            <p className="text-sm text-gray-500 inline-flex items-center gap-2">
              <Workflow className="w-4 h-4" aria-hidden="true" /> The diagram shows here.
            </p>
          )}
        </div>
      </div>
    </div>
  );
}

/** A case linked to a story while editing: `include` false means it will be dropped. */
export interface LinkRow {
  code: string;
  reason: string;
  include: boolean;
  scenario?: string;
  story_code?: string | null;
  status?: string;
}

const linkRowsOf = (cases: LinkedCase[] | undefined): LinkRow[] =>
  (cases ?? []).map((c) => ({ code: c.code, reason: c.link_reason ?? '', include: true, scenario: c.scenario, story_code: c.story_code, status: c.status }));

/**
 * The existing test cases a story reuses: a checkbox per case (unchecked ones are not sent), its
 * scenario and own story, an editable reason; plus a search to add more existing cases.
 */
export function CaseLinksEditor({ pid, rows, onChange, storyCode, disabled }: { pid: number; rows: LinkRow[]; onChange: (r: LinkRow[]) => void; storyCode?: string; disabled?: boolean }) {
  const [q, setQ] = useState('');
  const dq = useDebounced(q.trim(), 300);
  const [hits, setHits] = useState<TestCase[] | null>(null);
  const [searching, setSearching] = useState(false);
  const [searchError, setSearchError] = useState<string | null>(null);
  const included = rows.filter((r) => r.include).length;

  useEffect(() => {
    if (!dq) {
      setHits(null);
      setSearchError(null);
      return;
    }
    const ac = new AbortController();
    setSearching(true);
    setSearchError(null);
    listTestCases(pid, { q: dq, page_size: 10 }, ac.signal)
      .then((p) => {
        if (ac.signal.aborted) return;
        setHits(p.items ?? []);
        setSearching(false);
      })
      .catch((e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setSearchError(errorText(e, 'Search failed'));
        setSearching(false);
      });
    return () => ac.abort();
  }, [pid, dq]);

  const set = (i: number, patch: Partial<LinkRow>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const add = (c: TestCase) => {
    if (rows.some((r) => r.code === c.code)) return;
    onChange([...rows, { code: c.code, reason: '', include: true, scenario: c.scenario, story_code: c.story_code, status: c.status }]);
  };
  const shownHits = (hits ?? []).filter((c) => !c.removed_at && (!storyCode || c.story_code !== storyCode));
  const full = included >= MAX_LINKS;
  // Server-side search results as picker rows: already linked ones show checked and cannot be added twice.
  const typed = q.trim();
  const hitOptions: SelectOption[] | null =
    typed && (typed !== dq || searching || hits === null)
      ? null
      : shownHits.map((c) => {
          const have = rows.some((r) => r.code === c.code);
          return {
            value: c.code,
            code: c.code,
            label: flat(c.scenario) || 'No scenario',
            hint: [c.story_code ? `own story ${c.story_code}` : '', c.origin === 'local' ? 'local draft' : '', have ? 'added' : full ? `limit of ${MAX_LINKS} reached` : '']
              .filter(Boolean)
              .join(' · ') || undefined,
            disabled: have || full,
          };
        });
  const linked = rows.map((r) => r.code);

  return (
    <fieldset className="space-y-2 min-w-0" disabled={disabled}>
      <legend className="text-sm font-medium text-gray-700">
        Reused existing test cases <span className="font-normal text-gray-500">({included} linked)</span>
      </legend>
      <p className="text-xs text-gray-500">These keep their own story; they are only linked to this one. Untick a case to leave it out.</p>
      {rows.length === 0 ? (
        <p className="text-sm text-gray-500">None yet. Search below to link an existing test case.</p>
      ) : (
        <ul className="space-y-2">
          {rows.map((r, i) => (
            <li key={r.code} className={`rounded-lg border px-3 py-2 space-y-1.5 min-w-0 ${r.include ? 'border-gray-200 bg-white' : 'border-dashed border-gray-200 bg-gray-50'}`}>
              <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
                <label className="inline-flex items-center gap-2 min-h-8">
                  <input type="checkbox" checked={r.include} onChange={(e) => set(i, { include: e.target.checked })} />
                  <span className="sr-only">Link {r.code}</span>
                  <span className="font-mono text-xs text-gray-800">{r.code}</span>
                </label>
                <a href={entityHref(pid, 'test_case', r.code)} target="_blank" rel="noreferrer" className="inline-flex items-center text-primary-600 min-h-8 min-w-8 justify-center" aria-label={`Open ${r.code} in a new tab`}>
                  <ExternalLink className="w-3.5 h-3.5" aria-hidden="true" />
                </a>
                {r.status && <CaseStatusChip status={r.status} />}
                {r.story_code && (
                  <span className="text-xs text-gray-500">
                    own story <span className="font-mono">{r.story_code}</span>
                  </span>
                )}
              </div>
              {r.scenario && (
                <p className={`text-sm break-words line-clamp-3 ${r.include ? 'text-gray-800' : 'text-gray-400'}`} title={flat(r.scenario)}>
                  {flat(r.scenario)}
                </p>
              )}
              <label className="block">
                <span className="sr-only">Why {r.code} is linked</span>
                <input value={r.reason} onChange={(e) => set(i, { reason: e.target.value })} maxLength={500} disabled={!r.include} placeholder="Why it also covers this story" className={`${inputCls} w-full disabled:bg-gray-50`} />
              </label>
            </li>
          ))}
        </ul>
      )}
      {included >= MAX_LINKS && <p className="text-xs text-amber-700">At most {MAX_LINKS} linked test cases.</p>}
      <SearchSelect
        multiple
        aria-label="Add existing test cases"
        options={hitOptions}
        value={linked}
        onChange={(next) => {
          const code = next.find((c) => !linked.includes(c));
          const hit = code ? shownHits.find((c) => c.code === code) : undefined;
          if (hit) add(hit);
        }}
        onQuery={setQ}
        disabled={disabled}
        error={searchError}
        placeholder="Search existing test cases to link"
        trigger={
          <span className="inline-flex items-center gap-2 min-w-0 text-gray-500">
            <Search className="w-4 h-4 shrink-0 text-gray-400" aria-hidden="true" />
            <span className="truncate">Search existing test cases to link</span>
          </span>
        }
        searchPlaceholder="Code or words of a scenario"
        loadingText="Searching…"
        emptyText={(s) => (s ? `No test case matches “${s}”.` : 'Type a code or words of a scenario; Enter adds the highlighted case.')}
      />
    </fieldset>
  );
}

// ---------------------------------------------------------------- details dialog

const i18nText = (i: I18n | undefined, f: string) => {
  const x = i?.fields?.[f];
  return x?.text && x.state !== 'missing' ? x.text : '';
};

/** Edits the description (EN or ID), the flow and the linked cases of one story: PUT stories/{code}/details. */
export function StoryDetailsModal({ pid, code, onClose, onSaved }: { pid: number; code: string; onClose: () => void; onSaved: (s: StoryDetail) => void }) {
  const { language } = useAuth();
  const aiOn = useAiEnabled();
  const [lang, setLang] = useState<KbLang>(aiOn ? language : 'en');
  const [base, setBase] = useState<Record<KbLang, string> | null>(null);
  const [desc, setDesc] = useState('');
  const [flow, setFlow] = useState('');
  const [links, setLinks] = useState<LinkRow[]>([]);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadTry, setLoadTry] = useState(0);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inflight = useRef(false);
  const touched = useRef(false);
  const formRef = useRef<HTMLFormElement>(null);
  const requestClose = () => {
    if (!saving && confirmDiscard(touched.current)) onClose();
  };

  useEffect(() => {
    const ac = new AbortController();
    setLoadError(null);
    getEntityRaw<StoryDetail>(pid, 'story', code, ac.signal)
      .then((s) => {
        if (ac.signal.aborted) return;
        const en = s.description ?? '';
        const b = { en, id: i18nText(s.i18n, 'description') || en };
        setBase(b);
        setDesc(b[lang]);
        setFlow(s.flow_mermaid ?? '');
        setLinks(linkRowsOf(s.linked_cases));
      })
      .catch((e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setLoadError(errorText(e, 'Could not load the story'));
      });
    return () => ac.abort();
    // `lang` only picks the first prefill.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pid, code, loadTry]);

  useEffect(() => {
    if (base) formRef.current?.querySelector<HTMLElement>('textarea')?.focus();
  }, [base]);

  function switchLang(next: KbLang) {
    if (next === lang) return;
    if (base && desc === base[lang]) setDesc(base[next]);
    setLang(next);
  }

  async function submit(e?: FormEvent) {
    e?.preventDefault();
    if (inflight.current || !base) return;
    const t = desc.trim();
    if (new TextEncoder().encode(t).length > MAX_DESC_BYTES) return setError('The description is too long');
    const chosen = links.filter((l) => l.include);
    if (chosen.length > MAX_LINKS) return setError(`At most ${MAX_LINKS} linked test cases`);
    // An untouched description goes back in its stored English form (no conversion needed).
    const untouched = t === base.en.trim() || t === base.id.trim();
    inflight.current = true;
    setSaving(true);
    setError(null);
    try {
      const s = await putStoryDetails(pid, code, {
        lang: untouched ? 'en' : lang,
        description: untouched ? base.en.trim() : t,
        flow_mermaid: flow.trim(),
        links: chosen.map((l) => ({ code: l.code, reason: l.reason.trim() })),
      });
      onSaved(s);
    } catch (err) {
      setError(errorText(err, 'Could not save'));
    } finally {
      inflight.current = false;
      setSaving(false);
    }
  }

  return (
    <Modal title={`Story details: ${code}`} onClose={requestClose} widthClass="max-w-5xl">
      <form ref={formRef} onSubmit={submit} onChange={() => (touched.current = true)} className="space-y-4" noValidate>
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="flex-1 min-w-[14rem] space-y-0.5">
            <p className="text-xs text-gray-500">Kept only in the QA tool (not written to the repo), for drafts and published stories alike.</p>
            <TranslateHint />
          </div>
          <LangToggle value={lang} onChange={switchLang} disabled={!base} />
        </div>
        {loadError && <ErrorNote onRetry={() => setLoadTry((n) => n + 1)}>{loadError}</ErrorNote>}
        {!base && !loadError && (
          <p className="text-sm text-gray-500 inline-flex items-center gap-2">
            <Loader2 className="w-4 h-4 motion-safe:animate-spin" aria-hidden="true" /> Loading the story…
          </p>
        )}
        {base && (
          <>
            <label className="block">
              <span className={labelCls}>How it works</span>
              <AutoGrowTextarea value={desc} onChange={(e) => setDesc(e.target.value)} minRows={4} maxHeight={360} className={areaCls} placeholder="What the user does, what the system does, the rules that matter for testing." />
            </label>
            <MermaidEditor id={`kb-flow-${code}`} value={flow} onChange={setFlow} />
            <CaseLinksEditor pid={pid} rows={links}
              onChange={(r) => {
                touched.current = true;
                setLinks(r);
              }}
              storyCode={code} disabled={saving} />
          </>
        )}
        {error && (
          <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
            {error}
          </div>
        )}
        <div className="flex justify-end gap-2 pt-1">
          <button type="button" className="btn btn-secondary" disabled={saving} onClick={requestClose}>
            Cancel
          </button>
          <SubmitButton type="submit" className="btn btn-primary" loading={saving} loadingLabel="Saving…" disabled={!base}>
            Save details
          </SubmitButton>
        </div>
      </form>
    </Modal>
  );
}

/** "Edit flow and links" button for writers; the dialog renders in a portal (rows may hide actions with opacity). */
export function StoryDetailsAction({ pid, code, onSaved, className = 'btn btn-secondary text-sm inline-flex items-center gap-1.5 min-h-8' }: { pid: number; code: string; onSaved: (s: StoryDetail) => void; className?: string }) {
  const [open, setOpen] = useState(false);
  const btn = useRef<HTMLButtonElement>(null);
  return (
    <>
      <button ref={btn} type="button" className={className} onClick={() => setOpen(true)}>
        <Workflow className="w-4 h-4" aria-hidden="true" /> Edit flow and links
      </button>
      {open &&
        createPortal(
          <StoryDetailsModal
            pid={pid}
            code={code}
            onClose={() => {
              setOpen(false);
              btn.current?.focus();
            }}
            onSaved={(s) => {
              setOpen(false);
              onSaved(s);
              btn.current?.focus();
            }}
          />,
          document.body,
        )}
    </>
  );
}
