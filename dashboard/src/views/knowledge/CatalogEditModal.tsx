// Create or edit a module, sub-module or feature row of the catalogue, change a feature's release
// status, or edit a synced story or test case (docs/designs/CATALOG_EDITING.md,
// KNOWLEDGE_AUTHORING.md). The change becomes one PR that the server merges at once and then
// syncs; after submit the dialog follows the edit until it settles.
import { FormEvent, useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { Check, Circle, ExternalLink, GitPullRequest, Loader2, X } from 'lucide-react';
import Modal from '../../components/Modal';
import SubmitButton from '../../components/SubmitButton';
import AutoGrowTextarea from '../../components/AutoGrowTextarea';
import { useAuth } from '../../auth/AuthContext';
import {
  CASE_LEVELS,
  CASE_POLARITIES,
  CASE_PRIORITIES,
  CASE_STATUSES,
  CatalogEdit,
  CatalogEditInput,
  CatalogEditKind,
  FeatureDetail,
  I18n,
  ModuleDetail,
  NEEDS_REASON,
  REASON_CATEGORIES,
  RELEASE_STATUSES,
  StoryDetail,
  SubmoduleDetail,
  TestCaseDetail,
  createCatalogEdit,
  errorText,
  getCatalogEdit,
  getEntityRaw,
  getTree,
  isAbort,
  listStories,
} from './api';
import { jobHref } from './CaseAutomation';
import { ReleaseChip } from './ui';
import { inputCls, selectCls } from './styles';
import { LangToggle, TranslateHint } from './TypingLang';
import FeaturePicker, { FeatureOption } from './FeaturePicker';
import SearchSelect, { SelectOption } from '../../components/SearchSelect';
import { codeNameOptions, storyOptions as storyPickerRows, withCurrent } from './pickerOptions';

export type EditTarget =
  | { kind: 'module_create'; parts: { code: string; name: string }[]; partCode?: string }
  | { kind: 'module_update'; code: string }
  | { kind: 'submodule_create'; moduleCode: string }
  | { kind: 'submodule_update'; code: string }
  /** With `modules` (active modules) the dialog starts with a module picker; `moduleCode` preselects one. */
  | { kind: 'feature_create'; moduleCode?: string; submoduleCode?: string | null; modules?: { code: string; name: string }[] }
  | { kind: 'feature_update'; code: string }
  | { kind: 'feature_status'; code: string; from: string; to: string }
  | { kind: 'story_update'; code: string }
  | { kind: 'test_case_update'; code: string };

interface Props {
  pid: number;
  target: EditTarget;
  onClose: () => void;
  /** Called when the edit is merged, and once more ~10 s later (the sync after the merge). */
  onDone?: (e: CatalogEdit) => void;
}

type Lang = 'en' | 'id';
/** Text fields that have an Indonesian translation (mirrors knowledge `translatable`). */
type TextKey = 'name' | 'fname' | 'notes' | 'text' | 'scenario';
type Base = Record<Lang, Record<TextKey, string>>;

const labelCls = 'block text-sm font-medium text-gray-700 mb-1';
const hintCls = 'block text-xs text-gray-500 mt-1';
const areaCls = 'w-full px-3 py-2 border border-gray-300 rounded-lg text-sm focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent';
const NEW_SUB = '\u0000new';
const MONTH = '\\d{4}-(0[1-9]|1[0-2])';
const DEV_PERIOD_RE = new RegExp(`^${MONTH}(\\.\\.${MONTH})?$`);
const PROD_SINCE_RE = new RegExp(`^(${MONTH}(\\.\\.${MONTH})?|<${MONTH}|\\?)$`);
const FEATURE_RE = /^[A-D]\d{2}\.\d{2,3}(?:\.\d{2})?$/;
const STORY_ID_RE = /^US-[A-Z]{1,40}-\d{2}$/;
const MAX_TEXT_BYTES = 60000;
const POLL_MS = 3000;
const SETTLE_MS = 10_000;

const TITLES: Record<CatalogEditKind, string> = {
  module_create: 'New module',
  module_update: 'Rename module',
  submodule_create: 'New sub-module',
  submodule_update: 'Rename sub-module',
  feature_create: 'New feature',
  feature_update: 'Edit feature',
  feature_status: 'Change release status',
  story_update: 'Edit story',
  test_case_update: 'Edit test case',
};

const emptyBase = (): Base => ({
  en: { name: '', fname: '', notes: '', text: '', scenario: '' },
  id: { name: '', fname: '', notes: '', text: '', scenario: '' },
});

const i18nText = (i: I18n | undefined, f: string) => {
  const x = i?.fields?.[f];
  return x?.text && x.state !== 'missing' ? x.text : '';
};

const bytes = (s: string) => new TextEncoder().encode(s).length;
const lines = (s: string) =>
  s
    .split('\n')
    .map((x) => x.trim())
    .filter(Boolean);

/** One catalogue cell: one line, no pipe, at most `max` characters. Returns a problem or null. */
function cellProblem(label: string, v: string, required: boolean, max: number): string | null {
  const t = v.trim();
  if (required && !t) return `${label} is required`;
  if (/[\r\n]/.test(t)) return `${label} must be one line`;
  if (t.includes('|')) return `${label} cannot contain a | (it splits table cells)`;
  if ([...t].length > max) return `${label} is at most ${max} characters`;
  return null;
}

/** Active features of the tree, for the story form. */
async function activeFeatures(pid: number, signal: AbortSignal): Promise<FeatureOption[]> {
  const t = await getTree(pid, false, signal);
  return t.parts
    .flatMap((p) => p.modules.flatMap((m) => [...m.features_without_submodule, ...m.submodules.flatMap((s) => s.features)]))
    .filter((f) => !f.removed_at)
    .map((f) => ({ code: f.code, name: f.name }));
}

export default function CatalogEditModal({ pid, target, onClose, onDone }: Props) {
  const { language } = useAuth();
  const kind = target.kind;
  const isFeatureForm = kind === 'feature_create' || kind === 'feature_update' || kind === 'submodule_create';
  const isStory = kind === 'story_update';
  const isCase = kind === 'test_case_update';
  const hasName = kind === 'module_create' || kind === 'module_update' || kind === 'submodule_create' || kind === 'submodule_update';
  const needsLoad = kind === 'module_update' || kind === 'submodule_update' || kind === 'feature_update' || isStory || isCase;
  const wantsSubs = kind === 'feature_create' || kind === 'feature_update';
  const modulePicker = target.kind === 'feature_create' && target.modules ? target.modules : null;

  const [lang, setLang] = useState<Lang>(language);
  const [base, setBase] = useState<Base | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [loadTry, setLoadTry] = useState(0);
  const [loaded, setLoaded] = useState(!needsLoad);

  const [partCode, setPartCode] = useState(target.kind === 'module_create' ? target.partCode ?? target.parts[0]?.code ?? 'A' : '');
  const [moduleCode, setModuleCode] = useState(target.kind === 'feature_create' || target.kind === 'submodule_create' ? target.moduleCode ?? '' : '');
  const [name, setName] = useState('');
  const [subs, setSubs] = useState<{ code: string; en: string; id: string }[]>([]);
  const [subsState, setSubsState] = useState<'idle' | 'loading' | 'error'>('idle');
  const [sub, setSub] = useState('');
  const [newSub, setNewSub] = useState('');
  const [fname, setFname] = useState('');
  const [repoEntry, setRepoEntry] = useState('');
  const [status, setStatus] = useState('NOT-STARTED');
  const [statusAsOf, setStatusAsOf] = useState('');
  const [prodSince, setProdSince] = useState('');
  const [devPeriod, setDevPeriod] = useState('');
  const [evidence, setEvidence] = useState('');
  const [notes, setNotes] = useState('');

  // story_update
  const [text, setText] = useState('');
  const [featureCodes, setFeatureCodes] = useState<string[]>([]);
  const [features, setFeatures] = useState<FeatureOption[] | null>(null);
  // test_case_update
  const [epicCode, setEpicCode] = useState('');
  const [storyCode, setStoryCode] = useState('');
  const [storyOptions, setStoryOptions] = useState<{ code: string; text: string }[] | null>(null);
  const [scenario, setScenario] = useState('');
  const [polarity, setPolarity] = useState('+');
  const [level, setLevel] = useState('WEB');
  const [priority, setPriority] = useState('P2');
  const [caseStatus, setCaseStatus] = useState('planned');
  const [specs, setSpecs] = useState('');
  const [reasonCat, setReasonCat] = useState('');
  const [reasonDetail, setReasonDetail] = useState('');

  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [started, setStarted] = useState<{ editId: number; jobId: number | string } | null>(null);
  const inflight = useRef(false);
  const formRef = useRef<HTMLFormElement>(null);

  // Prefill from the entity as stored: English fields plus their Indonesian texts, so the form
  // can show either language and an untouched field is sent back in its exact English form.
  useEffect(() => {
    if (!needsLoad) return;
    const ac = new AbortController();
    setLoadError(null);
    (async () => {
      const t = target;
      const b = emptyBase();
      if (t.kind === 'module_update') {
        const m = await getEntityRaw<ModuleDetail>(pid, 'module', t.code, ac.signal);
        b.en.name = m.name;
        b.id.name = i18nText(m.i18n, 'name') || m.name;
      } else if (t.kind === 'submodule_update') {
        const s = await getEntityRaw<SubmoduleDetail>(pid, 'submodule', t.code, ac.signal);
        b.en.name = s.name;
        b.id.name = i18nText(s.i18n, 'name') || s.name;
        setModuleCode(s.module_code);
      } else if (t.kind === 'feature_update') {
        const f = await getEntityRaw<FeatureDetail>(pid, 'feature', t.code, ac.signal);
        b.en.fname = f.name;
        b.id.fname = i18nText(f.i18n, 'name') || f.name;
        b.en.notes = f.notes ?? '';
        b.id.notes = i18nText(f.i18n, 'notes') || (f.notes ?? '');
        setModuleCode(f.module_code);
        setSub(f.submodule?.[0]?.name ?? '');
        setRepoEntry(f.repo_entry ?? '');
        setStatus(f.release_status || 'UNKNOWN');
        setStatusAsOf(f.status_as_of ?? '');
        setProdSince(f.prod_since ?? '');
        setDevPeriod(f.dev_period ?? '');
        setEvidence(f.evidence ?? '');
      } else if (t.kind === 'story_update') {
        const s = await getEntityRaw<StoryDetail>(pid, 'story', t.code, ac.signal);
        b.en.text = s.text ?? '';
        b.id.text = i18nText(s.i18n, 'text') || (s.text ?? '');
        setFeatureCodes(s.feature_codes ?? (s.features ?? []).map((f) => f.code));
        setEpicCode(s.epic_code);
      } else if (t.kind === 'test_case_update') {
        const c = await getEntityRaw<TestCaseDetail>(pid, 'test_case', t.code, ac.signal);
        b.en.scenario = c.scenario ?? '';
        b.id.scenario = i18nText(c.i18n, 'scenario') || (c.scenario ?? '');
        setEpicCode(c.epic_code);
        setStoryCode(c.story_code ?? '');
        setPolarity(c.polarity || '+');
        setLevel(c.level || 'WEB');
        setPriority(c.priority || 'P2');
        setCaseStatus(c.status || 'planned');
        setSpecs((c.spec_paths ?? []).join('\n'));
        setReasonCat(c.reason_category ?? '');
        setReasonDetail(c.reason_detail ?? '');
      }
      if (ac.signal.aborted) return;
      setBase(b);
      setName(b[lang].name);
      setFname(b[lang].fname);
      setNotes(b[lang].notes);
      setText(b[lang].text);
      setScenario(b[lang].scenario);
      setLoaded(true);
    })().catch((e) => {
      if (ac.signal.aborted || isAbort(e)) return;
      setLoadError(errorText(e, 'Could not load the current values'));
    });
    return () => ac.abort();
    // Loads once per target (and on retry); `lang` only picks the first prefill.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pid, loadTry]);

  // Sub-modules of the chosen module (feature forms). A new module pick reloads them.
  useEffect(() => {
    if (!wantsSubs) return;
    if (!moduleCode) {
      setSubs([]);
      setSubsState('idle');
      return;
    }
    const ac = new AbortController();
    setSubsState('loading');
    getEntityRaw<ModuleDetail>(pid, 'module', moduleCode, ac.signal)
      .then((m) => {
        if (ac.signal.aborted) return;
        const list = (m.submodules ?? []).filter((s) => !s.removed_at).map((s) => ({ code: s.code, en: s.name, id: i18nText(s.i18n, 'name') || s.name }));
        setSubs(list);
        setSubsState('idle');
        if (target.kind === 'feature_create' && target.submoduleCode && moduleCode === target.moduleCode) {
          setSub(list.find((s) => s.code === target.submoduleCode)?.en ?? '');
        }
      })
      .catch((e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setSubsState('error');
      });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pid, moduleCode, wantsSubs, loadTry]);

  // Feature options of the story form.
  useEffect(() => {
    if (!isStory) return;
    const ac = new AbortController();
    activeFeatures(pid, ac.signal)
      .then((l) => !ac.signal.aborted && setFeatures(l))
      .catch(() => !ac.signal.aborted && setFeatures([]));
    return () => ac.abort();
  }, [pid, isStory]);

  // Story options of the case form: the synced stories of the case's epic (a repo case cannot
  // point at a local draft story).
  useEffect(() => {
    if (!isCase || !epicCode) return;
    const ac = new AbortController();
    listStories(pid, { epic: epicCode, origin: 'sync', page_size: 200 }, ac.signal)
      .then((p) => !ac.signal.aborted && setStoryOptions((p.items ?? []).filter((s) => !s.removed_at).map((s) => ({ code: s.code, text: s.text }))))
      .catch(() => !ac.signal.aborted && setStoryOptions([]));
    return () => ac.abort();
  }, [pid, isCase, epicCode]);

  // Focus the first field once the form is ready, so Escape and Tab act on the dialog.
  useEffect(() => {
    if (!loaded) return;
    formRef.current?.querySelector<HTMLElement>('input:not([disabled]), select:not([disabled]), textarea:not([disabled]), button[aria-haspopup]:not([disabled]), button[type="submit"]')?.focus();
  }, [loaded]);

  function switchLang(next: Lang) {
    if (next === lang) return;
    // Untouched text follows the language; text the user typed stays.
    if (base) {
      if (name === base[lang].name) setName(base[next].name);
      if (fname === base[lang].fname) setFname(base[next].fname);
      if (notes === base[lang].notes) setNotes(base[next].notes);
      if (text === base[lang].text) setText(base[next].text);
      if (scenario === base[lang].scenario) setScenario(base[next].scenario);
    }
    setLang(next);
  }

  /** The value to send: an untouched prefilled field goes back in its stored English form. */
  const out = (k: TextKey, v: string) => {
    const t = v.trim();
    if (base && (t === base.id[k].trim() || t === base.en[k].trim())) return base.en[k];
    return t;
  };

  const subName = sub === NEW_SUB ? newSub.trim() : sub;
  const specList = lines(specs);
  const needsReason = NEEDS_REASON.includes(caseStatus);

  function problem(): string | null {
    if (kind === 'feature_status') return null;
    if (isStory) {
      if (!text.trim()) return 'Story text is required';
      if (bytes(text.trim()) > MAX_TEXT_BYTES) return 'Story text is too long';
      const bad = featureCodes.find((c) => !FEATURE_RE.test(c));
      return bad ? `${bad} is not a feature code such as A01.02` : null;
    }
    if (isCase) {
      if (!STORY_ID_RE.test(storyCode)) return 'Pick the story of this test case';
      if (!scenario.trim()) return 'Scenario is required';
      if (bytes(scenario.trim()) > MAX_TEXT_BYTES) return 'Scenario is too long';
      if (specList.length > 20) return 'At most 20 spec paths';
      if (specList.some((s) => s.length > 300)) return 'A spec path is at most 300 characters';
      if (caseStatus === 'automated' && specList.length === 0) return 'An automated test case needs at least one spec path';
      if (needsReason && (!reasonCat || !reasonDetail.trim())) return `Status ${caseStatus} needs a reason category and detail`;
      if ([...reasonDetail].length > 1000) return 'Reason detail is at most 1000 characters';
      return null;
    }
    if (kind === 'feature_create' && !moduleCode) return 'Pick a module';
    if (hasName) {
      const p = cellProblem(kind.startsWith('module') ? 'Module name' : 'Sub-module name', name, true, kind.startsWith('module') ? 200 : 120);
      if (p) return p;
    }
    if (!isFeatureForm) return null;
    const checks: [string, string, boolean, number][] = [
      ['Feature name', fname, true, 300],
      ['Repo / entry point', repoEntry, false, 200],
      ['Evidence', evidence, false, 500],
      ['Notes', notes, false, 1000],
    ];
    if (kind !== 'submodule_create') checks.unshift(['Sub-module', subName, sub === NEW_SUB, 120]);
    for (const [l, v, r, m] of checks) {
      const p = cellProblem(l, v, r, m);
      if (p) return p;
    }
    if (!RELEASE_STATUSES.includes(status)) return 'Pick a release status';
    if (status === 'PROD' && prodSince.trim() && !PROD_SINCE_RE.test(prodSince.trim())) return 'Prod since must be YYYY-MM, YYYY-MM..YYYY-MM, <YYYY-MM or ?';
    if (devPeriod.trim() && !DEV_PERIOD_RE.test(devPeriod.trim())) return 'Development period must be YYYY-MM or YYYY-MM..YYYY-MM';
    return null;
  }

  function body(): CatalogEditInput {
    const t = target;
    const feature = () => ({
      submodule: kind === 'submodule_create' ? out('name', name) : subName,
      name: out('fname', fname),
      repo_entry: repoEntry.trim(),
      status,
      status_as_of: kind === 'feature_update' ? statusAsOf : '',
      prod_since: status === 'PROD' ? prodSince.trim() : '',
      dev_period: devPeriod.trim(),
      evidence: evidence.trim(),
      notes: out('notes', notes),
    });
    switch (t.kind) {
      case 'module_create':
        return { kind: t.kind, part_code: partCode, name: out('name', name), lang };
      case 'module_update':
      case 'submodule_update':
        return { kind: t.kind, code: t.code, name: out('name', name), lang };
      case 'submodule_create':
        return { kind: t.kind, module_code: moduleCode, name: out('name', name), feature: feature(), lang };
      case 'feature_create':
        return { kind: t.kind, module_code: moduleCode, feature: feature(), lang };
      case 'feature_update':
        return { kind: t.kind, code: t.code, feature: feature(), lang };
      case 'feature_status':
        return { kind: t.kind, code: t.code, feature: { status: t.to } };
      case 'story_update':
        return { kind: t.kind, code: t.code, story: { text: out('text', text), feature_codes: featureCodes }, lang };
      case 'test_case_update': {
        const automated = caseStatus === 'automated';
        return {
          kind: t.kind,
          code: t.code,
          test_case: {
            story_code: storyCode,
            scenario: out('scenario', scenario),
            polarity,
            level,
            priority,
            status: caseStatus,
            spec_paths: specList,
            reason_category: automated ? '' : reasonCat,
            reason_detail: automated ? '' : reasonDetail.trim(),
          },
          lang,
        };
      }
    }
  }

  async function submit(e?: FormEvent) {
    e?.preventDefault();
    if (inflight.current || started) return;
    const p = problem();
    if (p) return setError(p);
    inflight.current = true;
    setSaving(true);
    setError(null);
    try {
      const r = await createCatalogEdit(pid, body());
      setStarted({ editId: r.edit_id, jobId: r.job_id });
    } catch (err) {
      setError(errorText(err, 'Could not start the edit'));
    } finally {
      inflight.current = false;
      setSaving(false);
    }
  }

  const code = 'code' in target ? target.code : moduleCode;
  const presetModule = (target.kind === 'feature_create' && !target.modules) || target.kind === 'submodule_create' ? target.moduleCode : undefined;
  const title = `${TITLES[kind]}${'code' in target ? `: ${target.code}` : presetModule ? ` in ${presetModule}` : ''}`;

  if (started) {
    return (
      <Modal title={title} onClose={onClose}>
        <EditProgress pid={pid} editId={started.editId} jobId={started.jobId} onDone={onDone} />
        <div className="flex justify-end pt-4">
          <button type="button" className="btn btn-secondary" onClick={onClose}>
            Close
          </button>
        </div>
      </Modal>
    );
  }

  const statusTarget = target.kind === 'feature_status' ? target : null;
  const storyPickerOptions = storyOptions === null ? null : withCurrent(storyPickerRows(storyOptions), storyCode);

  return (
    <Modal title={title} onClose={() => !saving && onClose()} widthClass={isFeatureForm || isStory || isCase ? 'max-w-2xl' : 'max-w-lg'}>
      <form ref={formRef} onSubmit={submit} className="space-y-3" noValidate>
        {statusTarget ? (
          <p className="text-sm text-gray-700 flex flex-wrap items-center gap-x-1.5 gap-y-1">
            {statusTarget.from === statusTarget.to ? (
              <>
                Re-confirm <span className="font-mono">{code}</span> as <ReleaseChip status={statusTarget.to} />?
              </>
            ) : (
              <>
                Change <span className="font-mono">{code}</span> from <ReleaseChip status={statusTarget.from} /> to <ReleaseChip status={statusTarget.to} />?
              </>
            )}{' '}
            Dates are set automatically (WIB).
          </p>
        ) : (
          <div className="flex flex-wrap items-start justify-between gap-2">
            <div className="flex-1 min-w-[14rem] space-y-0.5">
              <p className="text-xs text-gray-500">Written to the repo in English as one pull request, merged at once, then synced.</p>
              <TranslateHint />
            </div>
            <LangToggle value={lang} onChange={switchLang} />
          </div>
        )}

        {loadError && (
          <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words flex flex-wrap items-center gap-2">
            {loadError}
            <button type="button" className="btn btn-secondary text-xs px-2 py-1 min-h-8" onClick={() => setLoadTry((n) => n + 1)}>
              Retry
            </button>
          </div>
        )}
        {!loaded && !loadError && (
          <p className="text-sm text-gray-500 inline-flex items-center gap-2">
            <Loader2 className="w-4 h-4 motion-safe:animate-spin" aria-hidden="true" /> Loading the current values…
          </p>
        )}

        {loaded && !statusTarget && (
          <>
            {target.kind === 'module_create' && (
              <label className="block">
                <span className={labelCls}>Part</span>
                <select value={partCode} onChange={(e) => setPartCode(e.target.value)} className={`${selectCls} w-full`}>
                  {(target.parts.length ? target.parts : ['A', 'B', 'C', 'D'].map((c) => ({ code: c, name: '' }))).map((p) => (
                    <option key={p.code} value={p.code}>
                      {p.code}
                      {p.name ? ` — ${p.name.length > 60 ? `${p.name.slice(0, 60)}…` : p.name}` : ''}
                    </option>
                  ))}
                </select>
                <span className={hintCls}>The code is the next free one of the part.</span>
              </label>
            )}
            {modulePicker && (
              <div>
                <span className={labelCls} aria-hidden="true">
                  Module
                </span>
                <SearchSelect
                  aria-label="Module"
                  options={withCurrent(codeNameOptions(modulePicker), moduleCode)}
                  value={moduleCode}
                  onChange={(v) => {
                    setModuleCode(v);
                    setSub('');
                    setNewSub('');
                  }}
                  placeholder={modulePicker.length ? 'Pick a module…' : 'No modules yet'}
                  searchPlaceholder="Search modules by code or name"
                  emptyText={(q) => (q ? `No module matches “${q}”.` : 'No modules yet.')}
                />
                <span className={hintCls}>The feature code is the next free one of the module.</span>
              </div>
            )}
            {hasName && (
              <label className="block">
                <span className={labelCls}>{kind.startsWith('module') ? 'Module name' : 'Sub-module name'}</span>
                <input value={name} onChange={(e) => setName(e.target.value)} maxLength={kind.startsWith('module') ? 200 : 120} className={`${inputCls} w-full`} />
                {kind === 'submodule_update' && <span className={hintCls}>Renames the sub-module cell in every feature row of the module, so its code changes.</span>}
              </label>
            )}
            {isFeatureForm && (!modulePicker || moduleCode) && (
              <>
                {subsState === 'error' && (
                  <p role="alert" className="text-xs text-red-700 flex flex-wrap items-center gap-2">
                    Could not load the sub-modules of {moduleCode}.
                    <button type="button" className="underline min-h-8" onClick={() => setLoadTry((n) => n + 1)}>
                      Retry
                    </button>
                  </p>
                )}
                <FeatureFields
                  kind={kind}
                  lang={lang}
                  subs={subs}
                  subsLoading={subsState === 'loading'}
                  sub={sub}
                  setSub={setSub}
                  newSub={newSub}
                  setNewSub={setNewSub}
                  fname={fname}
                  setFname={setFname}
                  repoEntry={repoEntry}
                  setRepoEntry={setRepoEntry}
                  status={status}
                  setStatus={setStatus}
                  prodSince={prodSince}
                  setProdSince={setProdSince}
                  devPeriod={devPeriod}
                  setDevPeriod={setDevPeriod}
                  evidence={evidence}
                  setEvidence={setEvidence}
                  notes={notes}
                  setNotes={setNotes}
                />
              </>
            )}
            {isStory && (
              <>
                <label className="block">
                  <span className={labelCls}>Story</span>
                  <AutoGrowTextarea value={text} onChange={(e) => setText(e.target.value)} minRows={4} maxHeight={320} className={areaCls} placeholder="As a … I want … so that …" />
                  <span className={hintCls}>
                    Epic <span className="font-mono">{epicCode}</span>. Several lines are fine.
                  </span>
                </label>
                <FeaturePicker features={features} value={featureCodes} onChange={setFeatureCodes} label="Linked features" />
                {featureCodes.length === 0 && <p className="text-xs text-gray-500">Without a feature the story is written as unmapped.</p>}
              </>
            )}
            {isCase && (
              <>
                <div>
                  <span className={labelCls} aria-hidden="true">
                    Story
                  </span>
                  <SearchSelect
                    aria-label="Story"
                    options={storyPickerOptions}
                    value={storyCode}
                    onChange={setStoryCode}
                    placeholder="Pick a story…"
                    searchPlaceholder="Search stories by code or text"
                    loadingText="Loading stories…"
                    emptyText={(q) => (q ? `No story matches “${q}”.` : `No synced stories in epic ${epicCode || '—'}.`)}
                  />
                  <span className={hintCls}>
                    A story of epic <span className="font-mono">{epicCode}</span> that is already in the repo.
                  </span>
                </div>
                <label className="block">
                  <span className={labelCls}>Scenario (Given / When / Then)</span>
                  <AutoGrowTextarea value={scenario} onChange={(e) => setScenario(e.target.value)} minRows={4} maxHeight={320} className={`${areaCls} font-mono`} />
                </label>
                <div className="grid gap-3 grid-cols-2 sm:grid-cols-4">
                  {(
                    [
                      ['Polarity', polarity, setPolarity, CASE_POLARITIES],
                      ['Level', level, setLevel, CASE_LEVELS],
                      ['Priority', priority, setPriority, CASE_PRIORITIES],
                      ['Status', caseStatus, setCaseStatus, CASE_STATUSES],
                    ] as [string, string, (v: string) => void, string[]][]
                  ).map(([label, v, set, opts]) => (
                    <label key={label} className="block">
                      <span className={labelCls}>{label}</span>
                      <select value={v} onChange={(e) => set(e.target.value)} className={`${selectCls} w-full`}>
                        {!opts.includes(v) && <option value={v}>{v}</option>}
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
                  <span className={labelCls}>Spec paths {caseStatus === 'automated' && <span className="text-red-600">*</span>}</span>
                  <textarea value={specs} onChange={(e) => setSpecs(e.target.value)} rows={2} className={`${areaCls} font-mono`} placeholder="tests/outreg/register.spec.ts (one per line)" />
                  <span className={hintCls}>One per line, at most 20.</span>
                </label>
                {caseStatus === 'automated' ? (
                  <p className="text-xs text-gray-500">An automated test case has no reason; any reason is cleared.</p>
                ) : (
                  <div className="grid gap-3 sm:grid-cols-[12rem_1fr]">
                    <label className="block">
                      <span className={labelCls}>Reason {needsReason && <span className="text-red-600">*</span>}</span>
                      <select value={reasonCat} onChange={(e) => setReasonCat(e.target.value)} className={`${selectCls} w-full`}>
                        <option value="">—</option>
                        {reasonCat && !REASON_CATEGORIES.includes(reasonCat) && <option value={reasonCat}>{reasonCat}</option>}
                        {REASON_CATEGORIES.map((o) => (
                          <option key={o} value={o}>
                            {o}
                          </option>
                        ))}
                      </select>
                    </label>
                    <label className="block">
                      <span className={labelCls}>Reason detail {needsReason && <span className="text-red-600">*</span>}</span>
                      <input value={reasonDetail} onChange={(e) => setReasonDetail(e.target.value)} maxLength={1000} className={`${inputCls} w-full`} />
                    </label>
                  </div>
                )}
              </>
            )}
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
          <SubmitButton type="submit" className="btn btn-primary" loading={saving} loadingLabel="Starting…" disabled={!loaded}>
            {statusTarget ? (statusTarget.from === statusTarget.to ? 'Re-confirm' : 'Change status') : kind.endsWith('_create') ? 'Create' : 'Save'}
          </SubmitButton>
        </div>
      </form>
    </Modal>
  );
}

interface FeatureFieldsProps {
  kind: CatalogEditKind;
  lang: Lang;
  subs: { code: string; en: string; id: string }[];
  subsLoading?: boolean;
  sub: string;
  setSub: (v: string) => void;
  newSub: string;
  setNewSub: (v: string) => void;
  fname: string;
  setFname: (v: string) => void;
  repoEntry: string;
  setRepoEntry: (v: string) => void;
  status: string;
  setStatus: (v: string) => void;
  prodSince: string;
  setProdSince: (v: string) => void;
  devPeriod: string;
  setDevPeriod: (v: string) => void;
  evidence: string;
  setEvidence: (v: string) => void;
  notes: string;
  setNotes: (v: string) => void;
}

function FeatureFields(p: FeatureFieldsProps) {
  // A sub-module that is not in the list (e.g. removed since) still shows as the current value.
  const known = !p.sub || p.sub === NEW_SUB || p.subs.some((s) => s.en === p.sub);
  const subOptions: SelectOption[] | null = p.subsLoading
    ? null
    : [
        ...(known ? [] : [{ value: p.sub, label: p.sub, hint: 'Current value' }]),
        ...p.subs.map((s) => ({ value: s.en, label: p.lang === 'id' && s.id !== s.en ? s.id : s.en, hint: p.lang === 'id' && s.id !== s.en ? s.en : undefined })),
      ];
  return (
    <div className="space-y-3">
      {p.kind === 'submodule_create' && <p className="text-xs text-gray-500">A sub-module has no row of its own: it is created with its first feature.</p>}
      <div className="grid gap-3 sm:grid-cols-2">
        {p.kind !== 'submodule_create' && (
          <div>
            <span className={labelCls} aria-hidden="true">
              Sub-module
            </span>
            <SearchSelect
              aria-label="Sub-module"
              options={subOptions}
              value={p.sub}
              onChange={p.setSub}
              clearable
              placeholder="No sub-module"
              searchPlaceholder="Search sub-modules"
              loadingText="Loading sub-modules…"
              emptyText={(q) => (q ? `No sub-module matches “${q}”.` : 'No sub-modules yet.')}
              footerOption={{ value: NEW_SUB, label: 'New sub-module…' }}
            />
            {p.sub === NEW_SUB && (
              <input value={p.newSub} onChange={(e) => p.setNewSub(e.target.value)} maxLength={120} placeholder="New sub-module name" aria-label="New sub-module name" className={`${inputCls} w-full mt-2`} />
            )}
          </div>
        )}
        <label className={`block ${p.kind === 'submodule_create' ? 'sm:col-span-2' : ''}`}>
          <span className={labelCls}>{p.kind === 'submodule_create' ? 'First feature name' : 'Feature name'}</span>
          <input value={p.fname} onChange={(e) => p.setFname(e.target.value)} maxLength={300} className={`${inputCls} w-full`} />
        </label>
      </div>
      <div className="grid gap-3 sm:grid-cols-3">
        <label className="block">
          <span className={labelCls}>Release status</span>
          <select value={p.status} onChange={(e) => p.setStatus(e.target.value)} className={`${selectCls} w-full`}>
            {RELEASE_STATUSES.map((s) => (
              <option key={s} value={s}>
                {s}
              </option>
            ))}
          </select>
          <span className={hintCls}>“Status as of” is set automatically (WIB).</span>
        </label>
        {p.status === 'PROD' && (
          <label className="block">
            <span className={labelCls}>Prod since (optional)</span>
            <input value={p.prodSince} onChange={(e) => p.setProdSince(e.target.value)} maxLength={20} placeholder="YYYY-MM" className={`${inputCls} w-full font-mono`} />
            <span className={hintCls}>YYYY-MM, YYYY-MM..YYYY-MM, &lt;YYYY-MM or ?. Empty: this month.</span>
          </label>
        )}
        <label className="block">
          <span className={labelCls}>Development period (optional)</span>
          <input value={p.devPeriod} onChange={(e) => p.setDevPeriod(e.target.value)} maxLength={20} placeholder="YYYY-MM..YYYY-MM" className={`${inputCls} w-full font-mono`} />
          <span className={hintCls}>YYYY-MM or YYYY-MM..YYYY-MM</span>
        </label>
      </div>
      <label className="block">
        <span className={labelCls}>Repo / entry point (optional)</span>
        <input value={p.repoEntry} onChange={(e) => p.setRepoEntry(e.target.value)} maxLength={200} className={`${inputCls} w-full font-mono`} />
      </label>
      <label className="block">
        <span className={labelCls}>Evidence (optional)</span>
        <input value={p.evidence} onChange={(e) => p.setEvidence(e.target.value)} maxLength={500} className={`${inputCls} w-full`} />
      </label>
      <label className="block">
        <span className={labelCls}>Notes (optional)</span>
        <input value={p.notes} onChange={(e) => p.setNotes(e.target.value)} maxLength={1000} className={`${inputCls} w-full`} />
        <span className={hintCls}>Each field is one table cell: one line, no “|”.</span>
      </label>
    </div>
  );
}

type Step = 'done' | 'active' | 'failed' | 'todo';

const STEPS = ['Queued', 'Writing the pull request', 'Merged, syncing', 'Done'];

function stepsOf(e: CatalogEdit | null, settled: boolean): Step[] {
  const at = !e || e.state === 'queued' ? 0 : e.state === 'running' ? 1 : e.state === 'merged' ? (settled ? 4 : 2) : -1;
  if (e?.state === 'failed') {
    // The step that failed: before the PR, or at the merge once a PR exists.
    const f = e.pr_url ? 2 : 1;
    return STEPS.map((_, i) => (i < f ? 'done' : i === f ? 'failed' : 'todo'));
  }
  return STEPS.map((_, i) => (i < at || (at === 4 && i === 3) ? 'done' : i === at ? 'active' : 'todo'));
}

function StepIcon({ s }: { s: Step }) {
  if (s === 'done') return <Check className="w-4 h-4 text-green-600 shrink-0" aria-hidden="true" />;
  if (s === 'active') return <Loader2 className="w-4 h-4 text-primary-600 shrink-0 motion-safe:animate-spin" aria-hidden="true" />;
  if (s === 'failed') return <X className="w-4 h-4 text-red-600 shrink-0" aria-hidden="true" />;
  return <Circle className="w-4 h-4 text-gray-300 shrink-0" aria-hidden="true" />;
}

/** Follows one edit (GET every 3 s) until it is merged or failed. */
export function EditProgress({ pid, editId, jobId, onDone }: { pid: number; editId: number; jobId: number | string | null; onDone?: (e: CatalogEdit) => void }) {
  const [edit, setEdit] = useState<CatalogEdit | null>(null);
  const [settled, setSettled] = useState(false);
  const [pollError, setPollError] = useState<string | null>(null);
  const done = useRef(onDone);
  done.current = onDone;

  useEffect(() => {
    const ac = new AbortController();
    let timer = 0;
    const tick = async () => {
      try {
        const e = await getCatalogEdit(pid, editId, ac.signal);
        if (ac.signal.aborted) return;
        setEdit(e);
        setPollError(null);
        if (e.state === 'merged') {
          done.current?.(e);
          // The sync after the merge may land a little later: refresh once more. This timer
          // outlives the dialog on purpose, so closing it early still refreshes the page.
          window.setTimeout(() => {
            done.current?.(e);
            if (!ac.signal.aborted) setSettled(true);
          }, SETTLE_MS);
          return;
        }
        if (e.state === 'failed') return;
      } catch (err) {
        if (ac.signal.aborted || isAbort(err)) return;
        setPollError(errorText(err, 'Could not read the edit'));
      }
      timer = window.setTimeout(tick, POLL_MS);
    };
    void tick();
    return () => {
      ac.abort();
      window.clearTimeout(timer);
    };
  }, [pid, editId]);

  const steps = stepsOf(edit, settled);
  const job = edit?.job_id ?? jobId;
  const prNo = edit?.pr_url ? /\/pull\/(\d+)/.exec(edit.pr_url)?.[1] : undefined;

  return (
    <div className="space-y-3" aria-live="polite">
      <ol className="space-y-2">
        {STEPS.map((label, i) => (
          <li key={label} className={`flex items-center gap-2 text-sm ${steps[i] === 'todo' ? 'text-gray-400' : steps[i] === 'failed' ? 'text-red-700' : 'text-gray-800'}`}>
            <StepIcon s={steps[i]} />
            {label}
          </li>
        ))}
      </ol>
      {edit?.state === 'failed' && (
        <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
          {edit.error || 'The edit failed.'}
          {edit.pr_url && ' The pull request is still open; merge or close it in the repo.'}
        </div>
      )}
      {pollError && <p className="text-xs text-amber-700 break-words">Could not refresh the progress ({pollError}); retrying.</p>}
      <p className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
        {edit?.pr_url && (
          <a href={edit.pr_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-primary-600 hover:underline min-h-8 break-all">
            <GitPullRequest className="w-4 h-4 shrink-0" aria-hidden="true" /> {prNo ? `Pull request #${prNo}` : 'Pull request'}
            <ExternalLink className="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
          </a>
        )}
        {job !== null && job !== undefined && job !== '' && (
          <Link to={jobHref(job)} className="text-primary-600 hover:underline min-h-8 inline-flex items-center">
            Job #{String(job)}
          </Link>
        )}
        {edit?.entity_code && <span className="text-gray-500 font-mono text-xs">{edit.entity_code}</span>}
      </p>
      {edit && edit.state !== 'failed' && !settled && <p className="text-xs text-gray-500">You can close this dialog; the edit carries on, and its history shows the result.</p>}
    </div>
  );
}
