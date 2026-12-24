// AI story composer (KNOWLEDGE_AUTHORING.md). Step 1: the user describes a story in detail (EN or
// ID) and asks the AI (claude-ardi via ai-manager, may take minutes). Step 2: everything the AI
// proposed is editable (story text, description, testing flow, reused cases, new case drafts);
// Submit creates the story draft, its new case drafts and the links in one request.
import { FormEvent, useEffect, useRef, useState } from 'react';
import { ArrowLeft, Loader2, Plus, RefreshCw, Sparkles, Trash2 } from 'lucide-react';
import Modal from '../../components/Modal';
import SubmitButton from '../../components/SubmitButton';
import AutoGrowTextarea from '../../components/AutoGrowTextarea';
import InfoTip, { TipSection } from '../../components/InfoTip';
import { useAuth } from '../../auth/AuthContext';
import {
  CASE_LEVELS,
  CASE_POLARITIES,
  CASE_PRIORITIES,
  ComposeProposal,
  Epic,
  StoryDetail,
  composeStory,
  errorText,
  isAbort,
  isEmptyScenario,
  submitComposedStory,
} from './api';
import { selectCls } from './styles';
import FeaturePicker, { FeatureOption } from './FeaturePicker';
import SearchSelect from '../../components/SearchSelect';
import { epicOptions } from './pickerOptions';
import { LangToggle } from './TypingLang';
import { CaseLinksEditor, LinkRow, MermaidEditor, areaCls } from './StoryAuthoring';
import type { KbLang } from './lang';
import { AI_OFF_HINT, useAiEnabled } from '../../lib/ai';
import { confirmDiscard } from '../../lib/confirmDiscard';

/** A random id. Not crypto.randomUUID: that is missing when the page is opened over plain http. */
const randomId = () => Array.from(crypto.getRandomValues(new Uint8Array(16)), (x) => x.toString(16).padStart(2, '0')).join('');

interface Props {
  pid: number;
  epics: Epic[];
  /** Active features; null while loading. */
  features: FeatureOption[] | null;
  onClose: () => void;
  /** The story draft was created (code `L-S…`). */
  onCreated: (s: StoryDetail) => void;
}

interface NewCaseRow {
  key: number;
  scenario: string;
  polarity: string;
  level: string;
  priority: string;
  /** Why the AI proposed it (read-only hint). */
  reason?: string;
  /** The flow's name for the case ("NEW-1"); the server puts the draft's code there. */
  ref?: string;
}

const labelCls = 'block text-sm font-medium text-gray-700 mb-1';
const MAX_NEW_CASES = 50;
let rowKey = 0;

function Elapsed({ since }: { since: number }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, []);
  const s = Math.max(0, Math.floor((now - since) / 1000));
  return (
    <span className="tabular-nums">
      {Math.floor(s / 60)}:{String(s % 60).padStart(2, '0')}
    </span>
  );
}

function ComposerInfo() {
  return (
    <InfoTip label="About the AI story composer" title="What happens when you submit">
      <TipSection heading="Drafts">
        The story and every new test case are created as <strong>drafts</strong> (codes starting with <span className="font-mono">L-</span>), only in the QA tool. Publish
        them later from Local drafts.
      </TipSection>
      <TipSection heading="Reused test cases">Existing test cases you keep ticked stay under their own story; they are only linked to this one, with the reason you give.</TipSection>
      <TipSection heading="Languages">The AI writes in English. The Indonesian version is generated automatically after you submit.</TipSection>
    </InfoTip>
  );
}

export default function StoryComposer({ pid, epics, features, onClose, onCreated }: Props) {
  const { language } = useAuth();
  const activeEpics = epics.filter((e) => !e.removed_at);

  // step 1
  const [epic, setEpic] = useState('');
  const [featureCodes, setFeatureCodes] = useState<string[]>([]);
  const aiOn = useAiEnabled();
  const [lang, setLang] = useState<KbLang>(aiOn ? language : 'en');
  const [text, setText] = useState('');
  // the AI call
  const [composingSince, setComposingSince] = useState<number | null>(null);
  const [composeError, setComposeError] = useState<string | null>(null);
  const abort = useRef<AbortController | null>(null);
  // step 2
  // The same for every attempt of this composer, so submitting again after a lost answer makes no second story.
  const [submitKey] = useState(randomId);
  const [proposal, setProposal] = useState<ComposeProposal | null>(null);
  const [edited, setEdited] = useState(false);
  const [storyText, setStoryText] = useState('');
  const [description, setDescription] = useState('');
  const [flow, setFlow] = useState('');
  const [links, setLinks] = useState<LinkRow[]>([]);
  const [newCases, setNewCases] = useState<NewCaseRow[]>([]);
  const [step, setStep] = useState<'describe' | 'review'>('describe');
  // submit
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const inflight = useRef(false);
  const topRef = useRef<HTMLDivElement>(null);

  const composing = composingSince !== null;

  // Leaving the dialog cancels a running AI call.
  useEffect(() => () => abort.current?.abort(), []);

  useEffect(() => {
    topRef.current?.querySelector<HTMLElement>(step === 'describe' ? 'select, textarea' : 'textarea')?.focus();
    topRef.current?.closest('[role="dialog"]')?.scrollTo({ top: 0 });
  }, [step]);

  async function ask(e?: FormEvent) {
    e?.preventDefault();
    if (composing) return;
    if (!epic) return setComposeError('Pick an epic');
    if (!text.trim()) return setComposeError('Describe the story first');
    if (step === 'review' && edited && !window.confirm('Ask the AI again? Your changes to the current proposal are replaced.')) return;
    const ac = new AbortController();
    abort.current = ac;
    setComposeError(null);
    setComposingSince(Date.now());
    try {
      const p = await composeStory(pid, { lang, epic_code: epic, text: text.trim(), feature_codes: featureCodes }, ac.signal);
      if (ac.signal.aborted) return;
      setProposal(p);
      setStoryText(p.story_text);
      setDescription(p.description);
      setFlow(p.flow_mermaid);
      setLinks(p.linked_cases.map((c) => ({ code: c.code, reason: c.reason ?? '', include: true, scenario: c.scenario, story_code: c.story_code, status: c.status })));
      setNewCases(p.new_cases.map((c) => ({ key: ++rowKey, scenario: c.scenario, polarity: c.polarity || '+', level: c.level || 'WEB', priority: c.priority || 'P2', reason: c.reason, ref: c.ref })));
      setEdited(false);
      setSubmitError(null);
      setStep('review');
    } catch (err) {
      if (isAbort(err) || ac.signal.aborted) {
        setComposeError('Cancelled. Nothing was saved.');
      } else {
        setComposeError(errorText(err, 'The AI could not compose the story'));
      }
    } finally {
      if (abort.current === ac) abort.current = null;
      setComposingSince(null);
    }
  }

  function cancelAsk() {
    abort.current?.abort();
  }

  const touch = () => setEdited(true);
  const setCase = (key: number, patch: Partial<NewCaseRow>) => {
    touch();
    setNewCases((l) => l.map((c) => (c.key === key ? { ...c, ...patch } : c)));
  };

  async function submit(e?: FormEvent) {
    e?.preventDefault();
    if (inflight.current || composing) return;
    if (!storyText.trim()) return setSubmitError('The story text is required');
    const empty = newCases.findIndex((c) => isEmptyScenario(c.scenario));
    if (empty >= 0) return setSubmitError(`New test case ${empty + 1} has no scenario; fill it in or remove it`);
    if (newCases.length > MAX_NEW_CASES) return setSubmitError(`At most ${MAX_NEW_CASES} new test cases`);
    inflight.current = true;
    setSubmitting(true);
    setSubmitError(null);
    try {
      const s = await submitComposedStory(pid, {
        submit_key: submitKey,
        epic_code: epic,
        text: storyText.trim(),
        feature_codes: featureCodes,
        description: description.trim(),
        flow_mermaid: flow.trim(),
        links: links.filter((l) => l.include).map((l) => ({ code: l.code, reason: l.reason.trim() })),
        new_cases: newCases.map((c) => ({ scenario: c.scenario.trim(), polarity: c.polarity, level: c.level, priority: c.priority, ref: c.ref })),
      });
      onCreated(s);
    } catch (err) {
      setSubmitError(errorText(err, 'Could not create the story'));
    } finally {
      inflight.current = false;
      setSubmitting(false);
    }
  }

  function requestClose() {
    if (submitting) return;
    if (!confirmDiscard(!!proposal || !!text.trim(), proposal ? 'Close the composer? The proposal is not saved.' : 'Close the composer? What you typed is lost.')) return;
    abort.current?.abort();
    onClose();
  }

  const progress = composing && (
    <div role="status" className="rounded-lg border border-primary-100 bg-primary-50 px-3 py-2.5 text-sm text-primary-900 flex flex-wrap items-center gap-x-3 gap-y-2">
      <Loader2 className="w-4 h-4 motion-safe:animate-spin shrink-0" aria-hidden="true" />
      <span className="flex-1 min-w-[12rem]">
        Asking the AI… <Elapsed since={composingSince} /> elapsed. This can take up to about 3 minutes.
      </span>
      <button type="button" className="btn btn-secondary text-xs px-2 py-1 min-h-8" onClick={cancelAsk}>
        Cancel
      </button>
    </div>
  );

  // Cases the flow still names although they were removed from the list.
  const flowRefs = new Set(flow.match(/\bNEW-\d+\b/g) ?? []);
  const orphanRefs = [...flowRefs].filter((r) => !newCases.some((c) => c.ref === r));

  const epicTitle = activeEpics.find((x) => x.code === epic)?.title;

  return (
    <Modal title="New story (AI)" onClose={requestClose} widthClass="max-w-6xl">
      <div ref={topRef} className="space-y-4">
        <div className="flex flex-wrap items-start gap-2">
          <p className="text-sm text-gray-600 flex-1 min-w-[16rem]">
            {step === 'describe'
              ? 'Describe the story; the AI proposes the story text, how it works, a testing flow, existing test cases to reuse and new ones to write.'
              : 'Review and edit the proposal. The story and the new test cases are created as drafts; reused test cases keep their own story and are only linked. Write your changes in English; the Indonesian version is generated automatically.'}
          </p>
          <ComposerInfo />
        </div>

        {step === 'describe' ? (
          <form onSubmit={ask} className="space-y-4" noValidate>
            <div className="grid gap-4 lg:grid-cols-2">
              <div className="space-y-4 min-w-0">
                <div>
                  <span className={labelCls} aria-hidden="true">
                    Epic
                  </span>
                  <SearchSelect
                    aria-label="Epic"
                    options={epicOptions(activeEpics)}
                    value={epic}
                    onChange={setEpic}
                    disabled={composing}
                    placeholder={activeEpics.length ? 'Pick an epic…' : 'No epics (sync first)'}
                    searchPlaceholder="Search epics by code or title"
                    emptyText={(q) => (q ? `No epic matches “${q}”.` : 'No epics (sync first).')}
                  />
                </div>
                <FeaturePicker features={features} value={featureCodes} onChange={setFeatureCodes} label="Features" disabled={composing} />
              </div>
              <div className="space-y-2 min-w-0">
                <div className="flex flex-wrap items-end justify-between gap-2">
                  <label htmlFor="kb-compose-text" className="text-sm font-medium text-gray-700">
                    Describe the story in detail
                  </label>
                  <LangToggle value={lang} onChange={setLang} disabled={composing} />
                </div>
                <AutoGrowTextarea
                  id="kb-compose-text"
                  value={text}
                  onChange={(e) => setText(e.target.value)}
                  minRows={12}
                  maxHeight={520}
                  disabled={composing}
                  className={areaCls}
                  placeholder={'Who does what, in which screens, the rules and edge cases, what must not happen.\n\nExample: As a registration clerk I register an outpatient visit…'}
                />
                <p className="text-xs text-gray-500">More detail gives a better proposal. Nothing is saved until you submit in the next step.</p>
              </div>
            </div>
            {progress}
            {composeError && (
              <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
                {composeError}
              </div>
            )}
            <div className="flex flex-wrap justify-end gap-2">
              <button type="button" className="btn btn-secondary" onClick={requestClose}>
                Cancel
              </button>
              {proposal && (
                <button type="button" className="btn btn-secondary" disabled={composing} onClick={() => setStep('review')}>
                  Back to the proposal
                </button>
              )}
              <SubmitButton type="submit" className="btn btn-primary" loading={composing} loadingLabel="Asking the AI…" disabled={!aiOn} title={aiOn ? undefined : AI_OFF_HINT}>
                <Sparkles className="w-4 h-4" aria-hidden="true" /> Ask AI
              </SubmitButton>
            </div>
          </form>
        ) : (
          <form onSubmit={submit} className="space-y-5" noValidate>
            <p className="text-xs text-gray-500 flex flex-wrap gap-x-3 gap-y-1">
              <span>
                Epic <span className="font-mono">{epic}</span>
                {epicTitle ? ` — ${epicTitle}` : ''}
              </span>
              {featureCodes.length > 0 && <span>Features {featureCodes.join(', ')}</span>}
              {proposal && <span>The AI looked at {proposal.candidates.toLocaleString()} existing test cases.</span>}
            </p>
            {progress}
            {composeError && (
              <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
                {composeError}
              </div>
            )}
            {!!proposal?.notes.length && (
              <p role="status" className="text-sm text-amber-900 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2 break-words">
                {proposal.notes.join(' ')}
              </p>
            )}
            <fieldset disabled={composing || submitting} className="space-y-5 min-w-0">
              <div className="grid gap-4 lg:grid-cols-2">
                <label className="block min-w-0">
                  <span className={labelCls}>Story</span>
                  <AutoGrowTextarea
                    value={storyText}
                    onChange={(e) => {
                      touch();
                      setStoryText(e.target.value);
                    }}
                    minRows={4}
                    maxHeight={320}
                    className={areaCls}
                  />
                </label>
                <label className="block min-w-0">
                  <span className={labelCls}>How it works</span>
                  <AutoGrowTextarea
                    value={description}
                    onChange={(e) => {
                      touch();
                      setDescription(e.target.value);
                    }}
                    minRows={4}
                    maxHeight={320}
                    className={areaCls}
                  />
                </label>
              </div>

              <MermaidEditor
                id="kb-compose-flow"
                value={flow}
                onChange={(v) => {
                  touch();
                  setFlow(v);
                }}
              />
              {orphanRefs.length > 0 && (
                <p className="text-xs text-amber-800">
                  The flow names {orphanRefs.join(', ')}, which {orphanRefs.length === 1 ? 'is' : 'are'} not in the new test cases below. Remove {orphanRefs.length === 1 ? 'it' : 'them'} from the flow.
                </p>
              )}

              <CaseLinksEditor
                pid={pid}
                rows={links}
                onChange={(r) => {
                  touch();
                  setLinks(r);
                }}
              />

              <fieldset className="space-y-2 min-w-0">
                <legend className="text-sm font-medium text-gray-700">
                  New test cases (drafts) <span className="font-normal text-gray-500">({newCases.length})</span>
                </legend>
                {newCases.length === 0 && <p className="text-sm text-gray-500">None. Add one if the story needs a test case that does not exist yet.</p>}
                <ol className="space-y-3">
                  {newCases.map((c, i) => (
                    <li key={c.key} className="rounded-lg border border-gray-200 bg-white p-3 space-y-2 min-w-0">
                      <div className="flex items-center justify-between gap-2">
                        <span className="text-xs font-medium text-gray-500">New test case {i + 1}
                          {c.ref && <span className="font-normal"> ({c.ref} in the flow)</span>}
                        </span>
                        <button
                          type="button"
                          className="inline-flex items-center gap-1 text-xs text-red-700 min-h-8 px-2 rounded hover:bg-red-50"
                          onClick={() => {
                            touch();
                            setNewCases((l) => l.filter((x) => x.key !== c.key));
                          }}
                        >
                          <Trash2 className="w-3.5 h-3.5" aria-hidden="true" /> Remove
                        </button>
                      </div>
                      <label className="block">
                        <span className="sr-only">Scenario of new test case {i + 1}</span>
                        <AutoGrowTextarea value={c.scenario} onChange={(e) => setCase(c.key, { scenario: e.target.value })} minRows={3} maxHeight={280} className={`${areaCls} font-mono`} />
                      </label>
                      <div className="grid gap-2 grid-cols-3 sm:max-w-md">
                        {(
                          [
                            ['Polarity', 'polarity', CASE_POLARITIES],
                            ['Level', 'level', CASE_LEVELS],
                            ['Priority', 'priority', CASE_PRIORITIES],
                          ] as const
                        ).map(([label, k, opts]) => (
                          <label key={k} className="block">
                            <span className="block text-xs text-gray-600 mb-0.5">{label}</span>
                            <select value={c[k]} onChange={(e) => setCase(c.key, { [k]: e.target.value })} className={`${selectCls} w-full`}>
                              {!opts.includes(c[k]) && <option value={c[k]}>{c[k]}</option>}
                              {opts.map((o) => (
                                <option key={o} value={o}>
                                  {o}
                                </option>
                              ))}
                            </select>
                          </label>
                        ))}
                      </div>
                      {c.reason && <p className="text-xs text-gray-500 break-words">AI: {c.reason}</p>}
                    </li>
                  ))}
                </ol>
                <button
                  type="button"
                  className="btn btn-secondary text-sm inline-flex items-center gap-1.5 min-h-8"
                  disabled={newCases.length >= MAX_NEW_CASES}
                  onClick={() => {
                    touch();
                    setNewCases((l) => [...l, { key: ++rowKey, scenario: 'Given \nWhen \nThen ', polarity: '+', level: 'WEB', priority: 'P2' }]);
                  }}
                >
                  <Plus className="w-4 h-4" aria-hidden="true" /> Add test case
                </button>
              </fieldset>
            </fieldset>

            {submitError && (
              <div role="alert" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2 break-words">
                {submitError}
              </div>
            )}
            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-gray-100 pt-3">
              <div className="flex flex-wrap gap-2">
                <button type="button" className="btn btn-secondary inline-flex items-center gap-1.5" disabled={composing || submitting} onClick={() => setStep('describe')}>
                  <ArrowLeft className="w-4 h-4" aria-hidden="true" /> Edit the description
                </button>
                <SubmitButton className="btn btn-secondary" loading={composing} loadingLabel="Asking the AI…" disabled={!aiOn || submitting} title={aiOn ? undefined : AI_OFF_HINT} onClick={() => void ask()}>
                  <RefreshCw className="w-4 h-4" aria-hidden="true" /> Regenerate
                </SubmitButton>
              </div>
              <div className="flex flex-wrap gap-2">
                <button type="button" className="btn btn-secondary" disabled={submitting} onClick={requestClose}>
                  Cancel
                </button>
                <SubmitButton type="submit" className="btn btn-primary" loading={submitting} loadingLabel="Creating…" disabled={composing}>
                  Submit as drafts
                </SubmitButton>
              </div>
            </div>
          </form>
        )}
      </div>
    </Modal>
  );
}
