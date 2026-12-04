// One editable setting (CONFIGURATION_AND_SECRETS.md 8.2): label, help, source, pending state, and
// for a real Admin the inline editor. A stored secret is never in the browser: it is shown masked
// with Replace / Clear, and what is typed is dropped after save or cancel.
import { FormEvent, KeyboardEvent, useEffect, useRef, useState } from 'react';
import { CheckCircle2, KeyRound, Plus, X, XCircle } from 'lucide-react';
import Modal from '../../components/Modal';
import SecretField from '../../components/SecretField';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { errorText } from '../knowledge/api';
import { inputCls, selectCls } from '../knowledge/styles';
import { ConfigKey, ConfigResponse, TestResult, ago, clearConfig, hostProblem, putConfig, testConfig, valueProblem } from './api';
import { PendingBadge, SourceBadge } from './ui';

interface Props {
  k: ConfigKey;
  group: string;
  canEdit: boolean;
  /** The group has a server-side test (or this is a git token row). */
  testable: boolean;
  onSaved: (r: ConfigResponse) => void;
  onDirty: (key: string, dirty: boolean) => void;
}

const LENGTH: Record<string, string> = { short: 'short', medium: 'medium length', long: 'long' };

export default function ConfigRow({ k, group, canEdit, testable, onSaved, onDirty }: Props) {
  const toast = useToast();
  const id = `cfg-${k.key}`;
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(k.secret ? '' : k.value ?? '');
  const [busy, setBusy] = useState<'save' | 'clear' | 'test' | null>(null);
  const [serverErr, setServerErr] = useState<string | null>(null);
  const [test, setTest] = useState<TestResult | null>(null);
  const [confirmClear, setConfirmClear] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const replaceRef = useRef<HTMLButtonElement>(null);

  // A new answer from the server resets a non-secret draft to the saved value.
  useEffect(() => {
    if (!k.secret) setDraft(k.value ?? '');
  }, [k.secret, k.value]);

  const saved = k.secret ? '' : k.value ?? '';
  const dirty = k.secret ? editing && draft !== '' : draft.trim() !== saved;
  useEffect(() => onDirty(k.key, dirty), [k.key, dirty, onDirty]);
  useEffect(() => () => onDirty(k.key, false), [k.key, onDirty]);

  const problem = dirty || (k.secret && editing && draft !== '') ? valueProblem(k, draft) : null;
  const canSave = canEdit && dirty && !problem && busy === null;

  const startReplace = () => {
    setEditing(true);
    setDraft('');
    setServerErr(null);
    setTest(null);
    window.setTimeout(() => inputRef.current?.focus(), 0);
  };
  const cancel = () => {
    setEditing(false);
    setDraft(k.secret ? '' : saved);
    setServerErr(null);
    setTest(null);
    if (k.secret) window.setTimeout(() => replaceRef.current?.focus(), 0);
  };

  const save = async (e?: FormEvent) => {
    e?.preventDefault();
    if (!canSave) return;
    setBusy('save');
    setServerErr(null);
    try {
      const r = await putConfig(k.key, draft.trim());
      if (k.secret) {
        setEditing(false);
        setDraft('');
      }
      setTest(null);
      toast.success(`${k.label} saved. Restart the server to apply it.`);
      onSaved(r);
    } catch (err) {
      setServerErr(errorText(err, 'Could not save'));
    } finally {
      setBusy(null);
    }
  };

  const clear = async () => {
    setBusy('clear');
    setServerErr(null);
    try {
      const r = await clearConfig(k.key);
      setConfirmClear(false);
      setEditing(false);
      setDraft('');
      toast.success(`${k.label} cleared. The deploy env value applies after the restart.`);
      onSaved(r);
    } catch (err) {
      setConfirmClear(false);
      setServerErr(errorText(err, 'Could not clear'));
    } finally {
      setBusy(null);
    }
  };

  const runTest = async () => {
    setBusy('test');
    setTest(null);
    try {
      const values: Record<string, string> = {};
      if ((k.secret ? editing && draft !== '' : dirty) && !problem) values[k.key] = draft.trim();
      const host = group === 'git' ? k.host ?? 'github.com' : undefined;
      setTest(await testConfig(group, values, host));
    } catch (err) {
      setTest({ ok: false, message: errorText(err, 'The test could not run') });
    } finally {
      setBusy(null);
    }
  };

  const onKey = (e: KeyboardEvent) => {
    if (e.key === 'Escape' && (editing || dirty)) {
      e.stopPropagation();
      cancel();
    }
  };

  const errorId = `${id}-err`;
  const helpId = `${id}-help`;
  const shownError = serverErr ?? problem;

  return (
    <div data-config-key={k.key} className="py-4 first:pt-0 last:pb-0 border-b border-gray-100 last:border-0" onKeyDown={onKey}>
      <div className="flex flex-wrap items-center gap-2">
        <label htmlFor={id} className="text-sm font-medium text-gray-900">
          {k.label}
        </label>
        <SourceBadge source={k.source} />
        {k.pending && <PendingBadge />}
        <code className="text-[11px] text-gray-400">{k.key}</code>
      </div>
      {(k.help || k.updated_by) && (
        <p id={helpId} className="mt-0.5 text-xs text-gray-500">
          {k.help}
          {k.source === 'app' && k.updated_by && (
            <span className="text-gray-400" title={k.updated_at}>
              {k.help ? ' · ' : ''}updated by {k.updated_by} · {ago(k.updated_at)}
            </span>
          )}
        </p>
      )}
      {k.error && (
        <p className="mt-1 text-xs text-red-700" role="status">
          {k.error}
        </p>
      )}

      <div className="mt-2">
        {k.secret ? (
          editing && canEdit ? (
            <form onSubmit={save} className="flex flex-wrap items-center gap-2">
              <SecretField
                ref={inputRef}
                id={id}
                label={`New value for ${k.label}`}
                value={draft}
                onChange={(v) => {
                  setDraft(v);
                  setServerErr(null);
                }}
                placeholder={k.placeholder || 'Paste the new value'}
                invalid={!!shownError}
                aria-describedby={[shownError ? errorId : '', k.help ? helpId : ''].filter(Boolean).join(' ') || undefined}
                className="min-w-[16rem]"
              />
              <SubmitButton type="submit" loading={busy === 'save'} loadingLabel="Saving…" disabled={!canSave} className="btn btn-primary h-9 px-3 text-sm">
                Save
              </SubmitButton>
              {testable && (
                <SubmitButton loading={busy === 'test'} loadingLabel="Testing…" disabled={busy !== null || !!problem} onClick={runTest} className="btn btn-secondary h-9 px-3 text-sm">
                  Test
                </SubmitButton>
              )}
              <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={cancel} disabled={busy === 'save'}>
                Cancel
              </button>
            </form>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              <span id={id} className="inline-flex items-center gap-2 h-9 px-3 rounded-lg bg-gray-50 border border-gray-200 text-sm text-gray-700 min-w-[12rem]">
                <KeyRound className="w-4 h-4 text-gray-400" aria-hidden="true" />
                {k.set ? (
                  <>
                    <span aria-hidden="true" className="tracking-widest">
                      ••••••••
                    </span>
                    <span className="sr-only">A value is set.</span>
                    <span className="text-gray-500">set{k.length_class ? ` (${LENGTH[k.length_class]})` : ''}</span>
                  </>
                ) : (
                  <span className="text-gray-500">Not set</span>
                )}
              </span>
              {canEdit && !k.orphan && (
                <button ref={replaceRef} type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={startReplace} aria-label={`${k.set ? 'Replace' : 'Set'} ${k.label}`}>
                  {k.set ? 'Replace' : 'Set'}
                </button>
              )}
              {canEdit && testable && k.set && !k.orphan && (
                <SubmitButton loading={busy === 'test'} loadingLabel="Testing…" disabled={busy !== null} onClick={runTest} className="btn btn-secondary h-9 px-3 text-sm" aria-label={`Test ${k.label}`}>
                  Test
                </SubmitButton>
              )}
              {canEdit && k.source === 'app' && (
                <button type="button" className="h-9 px-3 text-sm rounded-md text-red-700 hover:bg-red-50" onClick={() => setConfirmClear(true)} aria-label={`Clear ${k.label}`}>
                  Clear
                </button>
              )}
            </div>
          )
        ) : canEdit ? (
          <form onSubmit={save} className="flex flex-wrap items-center gap-2">
            {k.key === 'QA_GIT_HOSTS' ? (
              <HostListEditor id={id} value={draft} onChange={(v) => { setDraft(v); setServerErr(null); }} describedBy={shownError ? errorId : undefined} />
            ) : k.key === 'QA_SPEC_AUTO_MERGE' ? (
              <select id={id} className={`${selectCls} w-40`} value={draft} onChange={(e) => { setDraft(e.target.value); setServerErr(null); }} aria-describedby={shownError ? errorId : undefined}>
                {draft === '' && <option value="">(not set: off)</option>}
                <option value="off">off</option>
                <option value="on">on</option>
              </select>
            ) : (
              <input
                id={id}
                className={`${inputCls} flex-1 min-w-[16rem] ${shownError ? 'border-red-400' : ''}`}
                value={draft}
                placeholder={k.placeholder || (k.allow_empty ? '(empty)' : '')}
                onChange={(e) => {
                  setDraft(e.target.value);
                  setServerErr(null);
                }}
                spellCheck={false}
                autoComplete="off"
                aria-invalid={!!shownError || undefined}
                aria-describedby={[shownError ? errorId : '', k.help ? helpId : ''].filter(Boolean).join(' ') || undefined}
              />
            )}
            <SubmitButton type="submit" loading={busy === 'save'} loadingLabel="Saving…" disabled={!canSave} className="btn btn-primary h-9 px-3 text-sm">
              Save
            </SubmitButton>
            {dirty && (
              <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={cancel} disabled={busy === 'save'}>
                Undo
              </button>
            )}
            {testable && (
              <SubmitButton loading={busy === 'test'} loadingLabel="Testing…" disabled={busy !== null || !!problem} onClick={runTest} className="btn btn-secondary h-9 px-3 text-sm" aria-label={`Test ${k.label}`}>
                Test
              </SubmitButton>
            )}
            {k.source === 'app' && !dirty && (
              <button type="button" className="h-9 px-3 text-sm rounded-md text-gray-600 hover:bg-gray-100" onClick={() => setConfirmClear(true)}>
                Use deploy value
              </button>
            )}
          </form>
        ) : (
          <p id={id} className="text-sm text-gray-900 break-all font-mono">
            {k.value ? k.value : <span className="text-gray-400 font-sans">{k.source === 'unset' ? 'Not set' : '(empty)'}</span>}
          </p>
        )}
      </div>

      {shownError && (
        <p id={errorId} role="alert" className="mt-1.5 text-xs text-red-700 break-words">
          {shownError}
        </p>
      )}
      <div aria-live="polite">
        {test && (
          <p className={`mt-1.5 inline-flex items-start gap-1.5 text-xs ${test.ok ? 'text-green-700' : 'text-red-700'}`}>
            {test.ok ? <CheckCircle2 className="w-4 h-4 shrink-0" aria-hidden="true" /> : <XCircle className="w-4 h-4 shrink-0" aria-hidden="true" />}
            <span>
              {test.ok ? 'Test passed: ' : 'Test failed: '}
              {test.message}
              {group === 'git' && test.ok ? ' (a public repository can pass without a valid token).' : ''}
            </span>
          </p>
        )}
      </div>

      {confirmClear && (
        <Modal title={`Clear ${k.label}?`} onClose={() => busy !== 'clear' && setConfirmClear(false)}>
          <p className="text-sm text-gray-700">
            The value saved in the app is deleted. After the next restart the server uses the deploy env value again{k.orphan ? '' : ', or nothing when the deploy env file has none'}.
          </p>
          <div className="mt-5 flex justify-end gap-2">
            <button type="button" className="btn btn-secondary h-9 px-3 text-sm" disabled={busy === 'clear'} onClick={() => setConfirmClear(false)} autoFocus>
              Cancel
            </button>
            <SubmitButton loading={busy === 'clear'} loadingLabel="Clearing…" onClick={clear} className="btn btn-danger h-9 px-3 text-sm">
              Clear value
            </SubmitButton>
          </div>
        </Modal>
      )}
    </div>
  );
}

/** QA_GIT_HOSTS as removable chips plus an add field; the value stays a comma-separated list. */
function HostListEditor({ id, value, onChange, describedBy }: { id: string; value: string; onChange: (v: string) => void; describedBy?: string }) {
  const hosts = value
    .split(',')
    .map((h) => h.trim().toLowerCase())
    .filter(Boolean);
  const [adding, setAdding] = useState('');
  const [err, setErr] = useState<string | null>(null);
  const add = () => {
    const h = adding.trim().toLowerCase();
    if (!h) return;
    if (h === 'github.com') return setErr('github.com is always allowed; it needs no entry.');
    const p = hostProblem(h);
    if (p) return setErr(p);
    if (hosts.includes(h)) return setErr(`${h} is already listed.`);
    onChange([...hosts, h].join(','));
    setAdding('');
    setErr(null);
  };
  return (
    <div className="flex-1 min-w-[16rem] space-y-2">
      <ul className="flex flex-wrap gap-1.5" aria-label="Allowed git hosts">
        <li className="badge bg-gray-100 text-gray-600" title="Always allowed">
          github.com
        </li>
        {hosts.map((h) => (
          <li key={h} className="badge bg-primary-50 text-primary-800 ring-1 ring-inset ring-primary-200 gap-1 pr-1">
            {h}
            <button type="button" onClick={() => onChange(hosts.filter((x) => x !== h).join(','))} aria-label={`Remove ${h}`} className="rounded-full p-0.5 hover:bg-primary-100">
              <X className="w-3 h-3" aria-hidden="true" />
            </button>
          </li>
        ))}
      </ul>
      <div className="flex gap-2">
        <input
          id={id}
          className={`${inputCls} flex-1`}
          value={adding}
          placeholder="git.example.com"
          onChange={(e) => {
            setAdding(e.target.value);
            setErr(null);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Enter') {
              e.preventDefault();
              add();
            }
          }}
          aria-label="Add a git host"
          aria-describedby={describedBy}
          spellCheck={false}
          autoComplete="off"
        />
        <button type="button" className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1" onClick={add} disabled={!adding.trim()}>
          <Plus className="w-4 h-4" aria-hidden="true" /> Add host
        </button>
      </div>
      {err && (
        <p role="alert" className="text-xs text-red-700">
          {err}
        </p>
      )}
    </div>
  );
}
