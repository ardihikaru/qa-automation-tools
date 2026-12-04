import { FormEvent, useEffect, useRef, useState } from 'react';
import Modal from '../../components/Modal';
import SubmitButton from '../../components/SubmitButton';
import AutoGrowTextarea from '../../components/AutoGrowTextarea';
import { useAuth } from '../../auth/AuthContext';
import {
  ApiError,
  EntityDetail,
  Enums,
  Epic,
  I18n,
  LOCAL_CODE_RE,
  NEEDS_REASON,
  StoryDetail,
  TestCaseDetail,
  errorText,
  getEntityRaw,
  listStories,
  saveDraft,
} from './api';
import { inputCls, selectCls } from './styles';
import SearchSelect from '../../components/SearchSelect';
import FeaturePicker from './FeaturePicker';
import { epicOptions, storyOptions, withCurrent } from './pickerOptions';
import { LangToggle, TranslateHint } from './TypingLang';
import DraftInfoTip from './DraftInfo';
import type { KbLang } from './lang';

export type DraftKind = 'story' | 'test_case';

interface Props {
  pid: number;
  kind: DraftKind;
  /** Editing an existing local draft; absent for a new one. */
  existing?: StoryDetail | TestCaseDetail;
  enums: Enums;
  epics: Epic[];
  /** `{code, name}` of active features, for the story's feature links; null while loading. */
  features: { code: string; name: string }[] | null;
  onClose: () => void;
  onSaved: (e: EntityDetail) => void;
}

const labelCls = 'block text-sm font-medium text-gray-700 mb-1';
const areaCls =
  'w-full px-3 py-2 border border-gray-300 rounded-lg text-sm focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent';

const NEWLINE_HINT = 'Press Shift+Enter for a new line';

const i18nText = (i: I18n | undefined, f: string) => {
  const x = i?.fields?.[f];
  return x?.text && x.state !== 'missing' ? x.text : '';
};

export default function DraftModal({ pid, kind, existing, enums, epics, features, onClose, onSaved }: Props) {
  const { language } = useAuth();
  const editing = !!existing;
  const story = existing?.type === 'story' ? (existing as StoryDetail) : undefined;
  const tc = existing?.type === 'test_case' ? (existing as TestCaseDetail) : undefined;
  const activeEpics = epics.filter((e) => !e.removed_at);

  const [code, setCode] = useState(existing?.code ?? 'L-');
  const [epic, setEpic] = useState(existing ? (existing as StoryDetail | TestCaseDetail).epic_code : activeEpics[0]?.code ?? '');
  // story
  const [text, setText] = useState(story?.text ?? '');
  const [featureCodes, setFeatureCodes] = useState<string[]>(story?.feature_codes ?? []);
  // test case
  const [storyCode, setStoryCode] = useState(tc?.story_code ?? '');
  const [scenario, setScenario] = useState(tc?.scenario ?? 'Given \nWhen \nThen ');
  const [polarity, setPolarity] = useState(tc?.polarity ?? enums.polarity[0] ?? '+');
  const [level, setLevel] = useState(tc?.level ?? enums.level[0] ?? '');
  const [priority, setPriority] = useState(tc?.priority ?? enums.priority[1] ?? enums.priority[0] ?? '');
  const [status, setStatus] = useState(tc?.status ?? 'planned');
  const [specs, setSpecs] = useState((tc?.spec_paths ?? []).join('\n'));
  const [reasonCat, setReasonCat] = useState(tc?.reason_category ?? '');
  const [reasonDetail, setReasonDetail] = useState(tc?.reason_detail ?? '');
  // Stories of `epic` (the epic they were loaded for, so a new pick shows the spinner again).
  const [storyList, setStoryList] = useState<{ epic: string; items: { code: string; text: string }[] } | null>(null);
  // The language the user types in; when editing, both stored texts so an untouched text can
  // follow the toggle and go back in its exact English form.
  const [lang, setLang] = useState<KbLang>(language);
  const [base, setBase] = useState<Record<KbLang, string> | null>(null);

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inflight = useRef(false);
  const formRef = useRef<HTMLFormElement>(null);

  // Move focus into the dialog (the code field, or the first enabled field when editing), so
  // Escape and Tab act on the modal rather than on the drawer behind it.
  useEffect(() => {
    formRef.current?.querySelector<HTMLElement>('input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button[aria-haspopup]:not([disabled])')?.focus();
  }, []);

  useEffect(() => {
    if (!existing) return;
    const ac = new AbortController();
    const field = existing.type === 'story' ? 'text' : 'scenario';
    getEntityRaw<StoryDetail | TestCaseDetail>(pid, existing.type, existing.code, ac.signal)
      .then((r) => {
        if (ac.signal.aborted) return;
        const en = (field === 'text' ? (r as StoryDetail).text : (r as TestCaseDetail).scenario) ?? '';
        setBase({ en, id: i18nText(r.i18n, field) || en });
      })
      // Without both texts the toggle only changes the language hint sent to the server.
      .catch(() => undefined);
    return () => ac.abort();
  }, [pid, existing]);

  function switchLang(next: KbLang) {
    if (next === lang) return;
    if (base) {
      const cur = kind === 'story' ? text : scenario;
      if (cur.trim() === base.en.trim() || cur.trim() === base.id.trim()) {
        if (kind === 'story') setText(base[next]);
        else setScenario(base[next]);
      }
    }
    setLang(next);
  }

  /** An untouched text goes back in its stored English form. */
  const out = (v: string) => {
    const t = v.trim();
    if (base && (t === base.en.trim() || t === base.id.trim())) return base.en.trim();
    return t;
  };

  // Story suggestions for a test case: the active stories of the chosen epic.
  useEffect(() => {
    if (kind !== 'test_case' || !epic) return;
    const ac = new AbortController();
    listStories(pid, { epic, page_size: 200 }, ac.signal)
      .then((p) => setStoryList({ epic, items: (p.items ?? []).filter((s) => !s.removed_at).map((s) => ({ code: s.code, text: s.text })) }))
      .catch(() => !ac.signal.aborted && setStoryList({ epic, items: [] }));
    return () => ac.abort();
  }, [pid, kind, epic]);

  const specList = specs
    .split('\n')
    .map((s) => s.trim())
    .filter(Boolean);
  const needsReason = NEEDS_REASON.includes(status);

  function problem(): string | null {
    if (!editing && !LOCAL_CODE_RE.test(code)) return 'Code must look like L-ABC-1 (L- then up to 30 of A–Z, 0–9 and -)';
    if (!epic) return 'Pick an epic';
    if (kind === 'story') {
      if (!text.trim()) return 'Story text is required';
      return null;
    }
    if (!scenario.trim()) return 'Scenario is required';
    if (specList.length > 20) return 'At most 20 spec paths';
    if (specList.some((s) => s.length > 300)) return 'A spec path is at most 300 characters';
    if (status === 'automated' && specList.length === 0) return 'An automated case needs at least one spec path';
    if (needsReason && (!reasonCat || !reasonDetail.trim())) return `Status ${status} needs a reason category and detail`;
    if ([...reasonDetail].length > 1000) return 'Reason detail is at most 1000 characters';
    return null;
  }

  async function submit(e?: FormEvent) {
    e?.preventDefault();
    if (inflight.current) return;
    const p = problem();
    if (p) return setError(p);
    inflight.current = true;
    setSaving(true);
    setError(null);
    try {
      const body =
        kind === 'story'
          ? { code, lang, epic_code: epic, text: out(text), feature_codes: featureCodes }
          : {
              code,
              lang,
              epic_code: epic,
              story_code: storyCode.trim(),
              scenario: out(scenario),
              polarity,
              level,
              priority,
              status,
              spec_paths: specList,
              reason_category: reasonCat,
              reason_detail: reasonDetail.trim(),
            };
      const saved = await saveDraft(pid, kind, body, editing ? existing!.code : undefined);
      onSaved(saved);
    } catch (err) {
      setError(err instanceof ApiError && err.status === 409 ? err.message : errorText(err, 'Could not save'));
    } finally {
      inflight.current = false;
      setSaving(false);
    }
  }

  const title = `${editing ? 'Edit' : 'New'} local ${kind === 'story' ? 'story' : 'test case'}${editing ? `: ${existing!.code}` : ''}`;
  const storyPicker = storyList && storyList.epic === epic ? withCurrent(storyOptions(storyList.items), storyCode) : null;

  return (
    <Modal title={title} onClose={() => !saving && onClose()} headerExtra={<DraftInfoTip variant={kind} />}>
      <form ref={formRef} onSubmit={submit} className="space-y-3" noValidate>
        <div className="flex flex-wrap items-start justify-between gap-2">
          <div className="flex-1 min-w-[14rem] space-y-0.5">
            <p className="text-xs text-gray-500">Drafts live only in this app and never collide with synced codes. Publish them to add them to the automation repo.</p>
            <TranslateHint />
          </div>
          <LangToggle value={lang} onChange={switchLang} />
        </div>
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="block">
            <span className={labelCls}>Code</span>
            <input
              value={code}
              onChange={(e) => setCode(e.target.value.toUpperCase())}
              disabled={editing}
              maxLength={32}
              className={`${inputCls} w-full font-mono disabled:bg-gray-50`}
              aria-invalid={!editing && code.length > 2 && !LOCAL_CODE_RE.test(code)}
            />
            <span className="block text-xs text-gray-500 mt-1">L- then A–Z, 0–9 or -</span>
          </label>
          <div>
            <span className={labelCls} aria-hidden="true">
              Epic
            </span>
            <SearchSelect
              aria-label="Epic"
              options={withCurrent(epicOptions(activeEpics), epic)}
              value={epic}
              onChange={setEpic}
              placeholder={activeEpics.length ? 'Pick an epic…' : 'No epics (sync first)'}
              searchPlaceholder="Search epics by code or title"
              emptyText={(q) => (q ? `No epic matches “${q}”.` : 'No epics (sync first).')}
            />
          </div>
        </div>

        {kind === 'story' ? (
          <>
            <label className="block">
              <span className={labelCls}>Story</span>
              <AutoGrowTextarea value={text} onChange={(e) => setText(e.target.value)} onSubmitKey={() => void submit()} minRows={4} className={areaCls} placeholder="As a … I want … so that …" />
              <span className="block text-xs text-gray-500 mt-1">{NEWLINE_HINT}</span>
            </label>
            <FeaturePicker features={features} value={featureCodes} onChange={setFeatureCodes} label="Features" />
          </>
        ) : (
          <>
            <div>
              <span className={labelCls} aria-hidden="true">
                Story (optional)
              </span>
              <SearchSelect
                aria-label="Story"
                options={storyPicker}
                value={storyCode}
                onChange={setStoryCode}
                clearable
                placeholder="No story"
                searchPlaceholder="Search stories by code or text"
                loadingText="Loading stories…"
                emptyText={(q) => (q ? `No story matches “${q}”.` : `No stories in epic ${epic || '—'} yet.`)}
              />
            </div>
            <label className="block">
              <span className={labelCls}>Scenario (Given / When / Then)</span>
              <AutoGrowTextarea value={scenario} onChange={(e) => setScenario(e.target.value)} onSubmitKey={() => void submit()} minRows={4} className={`${areaCls} font-mono`} />
              <span className="block text-xs text-gray-500 mt-1">{NEWLINE_HINT}</span>
            </label>
            <div className="grid gap-3 grid-cols-2 sm:grid-cols-4">
              {(
                [
                  ['Polarity', polarity, setPolarity, enums.polarity],
                  ['Level', level, setLevel, enums.level],
                  ['Priority', priority, setPriority, enums.priority],
                  ['Status', status, setStatus, enums.status],
                ] as [string, string, (v: string) => void, string[]][]
              ).map(([label, v, set, opts]) => (
                <label key={label} className="block">
                  <span className={labelCls}>{label}</span>
                  <select value={v} onChange={(e) => set(e.target.value)} className={`${selectCls} w-full`}>
                    {opts.map((o) => (
                      <option key={o} value={o}>
                        {o}
                      </option>
                    ))}
                  </select>
                </label>
              ))}
            </div>
            <label className="block">
              <span className={labelCls}>Spec paths {status === 'automated' && <span className="text-red-600">*</span>}</span>
              <textarea value={specs} onChange={(e) => setSpecs(e.target.value)} rows={2} className={`${areaCls} font-mono`} placeholder="tests/outreg/register.spec.ts (one per line)" />
            </label>
            <div className="grid gap-3 sm:grid-cols-[12rem_1fr]">
              <label className="block">
                <span className={labelCls}>Reason {needsReason && <span className="text-red-600">*</span>}</span>
                <select value={reasonCat} onChange={(e) => setReasonCat(e.target.value)} className={`${selectCls} w-full`}>
                  <option value="">—</option>
                  {enums.reason_category.map((o) => (
                    <option key={o} value={o}>
                      {o}
                    </option>
                  ))}
                </select>
              </label>
              <label className="block">
                <span className={labelCls}>Reason detail</span>
                <input value={reasonDetail} onChange={(e) => setReasonDetail(e.target.value)} maxLength={1000} className={`${inputCls} w-full`} />
              </label>
            </div>
          </>
        )}

        {error && (
          <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
            {error}
          </div>
        )}
        <div className="flex justify-end gap-2 pt-2">
          <button type="button" className="btn btn-secondary" disabled={saving} onClick={onClose}>
            Cancel
          </button>
          <SubmitButton type="submit" className="btn btn-primary" loading={saving} loadingLabel="Saving…">
            {editing ? 'Save' : 'Create draft'}
          </SubmitButton>
        </div>
      </form>
    </Modal>
  );
}
