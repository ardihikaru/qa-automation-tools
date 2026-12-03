// Runner environment of a product (CONFIGURATION_AND_SECRETS.md 8.4): the variables a case run
// gets, stored encrypted in the app and sent with the next run. Without one, runs use the host
// env file. Secret values are never sent back to the browser: a kept secret shows as "set".
import { FormEvent, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { FileUp, KeyRound, Plus, Trash2 } from 'lucide-react';
import SecretField from '../../components/SecretField';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { useUnsavedChangesGuard } from '../../lib/useUnsavedChangesGuard';
import { errorText, isAbort } from '../knowledge/api';
import { inputCls } from '../knowledge/styles';
import { ApiError, Product } from './api';
import { RunnerEnvResponse, RunnerVarIn, ago, envNameProblem, getRunnerEnv, importRunnerEnv, looksSecret, previewDotenv, putRunnerEnv } from '../settings/api';

interface Row {
  id: number;
  name: string;
  secret: boolean;
  /** null = keep the stored secret value (never in the browser). */
  value: string | null;
  /** The variable was stored as a secret (it cannot become plain without a new value). */
  storedSecret: boolean;
}

// A line break is allowed (a PEM key); other control characters are not (the server refuses them).
// eslint-disable-next-line no-control-regex
const BAD_CHARS = /[\u0000-\u0009\u000b-\u001f\u007f]/;

let nextId = 1;
const toRows = (r: RunnerEnvResponse): Row[] =>
  r.vars.map((v) => ({ id: nextId++, name: v.name, secret: v.secret, value: v.secret ? null : v.value ?? '', storedSecret: v.secret }));
const snapshot = (rows: Row[]) => JSON.stringify(rows.map((r) => [r.name, r.secret, r.value]));

export default function RunnerEnvCard({ product }: { product: Product }) {
  const toast = useToast();
  const [data, setData] = useState<RunnerEnvResponse | null>(null);
  const [rows, setRows] = useState<Row[]>([]);
  const [initial, setInitial] = useState('[]');
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const [hidden, setHidden] = useState(false);
  const [busy, setBusy] = useState<'save' | 'import' | null>(null);
  const [saveErr, setSaveErr] = useState<string | null>(null);
  const [importOpen, setImportOpen] = useState(false);
  const [importText, setImportText] = useState('');
  const [importMode, setImportMode] = useState<'merge' | 'replace'>('merge');
  const lastNameRef = useRef<HTMLInputElement | null>(null);

  const apply = useCallback((r: RunnerEnvResponse) => {
    const rs = toRows(r);
    setData(r);
    setRows(rs);
    setInitial(snapshot(rs));
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    getRunnerEnv(product.id, ac.signal)
      .then(apply)
      .catch((e) => {
        if (isAbort(e)) return;
        if (e instanceof ApiError && e.status === 403) setHidden(true);
        else setLoadErr(errorText(e, 'Could not load the runner environment'));
      });
    return () => ac.abort();
  }, [product.id, apply]);

  const dirty = snapshot(rows) !== initial;
  const importDirty = importText.trim() !== '';
  useUnsavedChangesGuard(dirty || importDirty);

  const problems = useMemo(() => {
    const out: Record<number, string> = {};
    const seen = new Map<string, number>();
    for (const r of rows) {
      const n = r.name.trim();
      const p = !n ? 'Name is required.' : envNameProblem(n);
      if (p) out[r.id] = p;
      else if (seen.has(n)) out[r.id] = 'Listed twice.';
      else if (r.value !== null && BAD_CHARS.test(r.value)) out[r.id] = 'No control characters (a line break is fine).';
      else if (r.value !== null && new TextEncoder().encode(r.value).length > 4096) out[r.id] = 'At most 4 KiB.';
      else if (r.value === null && r.storedSecret && !r.secret) out[r.id] = 'Enter a new value to make a secret plain.';
      else if (r.value === null && !r.storedSecret) out[r.id] = 'Enter a value.';
      seen.set(n, r.id);
    }
    return out;
  }, [rows]);
  const tooMany = rows.length > 100;
  const valid = !tooMany && Object.keys(problems).length === 0;

  if (hidden) return null;

  const canEdit = !!data?.can_edit;
  const update = (id: number, patch: Partial<Row>) => {
    setRows((cur) => cur.map((r) => (r.id === id ? { ...r, ...patch } : r)));
    setSaveErr(null);
  };
  const addRow = () => {
    setRows((cur) => [...cur, { id: nextId++, name: '', secret: false, value: '', storedSecret: false }]);
    window.setTimeout(() => lastNameRef.current?.focus(), 0);
  };

  const save = async (e?: FormEvent) => {
    e?.preventDefault();
    if (!dirty || !valid || busy) return;
    setBusy('save');
    setSaveErr(null);
    try {
      const vars: RunnerVarIn[] = rows.map((r) => (r.value === null ? { name: r.name.trim(), secret: r.secret } : { name: r.name.trim(), secret: r.secret, value: r.value }));
      const r = await putRunnerEnv(product.id, vars);
      apply(r);
      toast.success(vars.length ? 'Runner environment saved. It applies to the next run.' : 'Runner environment cleared. Runs use the host env file again.');
    } catch (err) {
      setSaveErr(errorText(err, 'Could not save'));
    } finally {
      setBusy(null);
    }
  };

  const preview = importText.trim() ? previewDotenv(importText) : null;
  const doImport = async () => {
    if (!preview || preview.names.length === 0 || busy) return;
    if (dirty && !window.confirm('Importing reloads the table and drops your unsaved edits. Continue?')) return;
    setBusy('import');
    setSaveErr(null);
    try {
      const r = await importRunnerEnv(product.id, importText, importMode);
      apply(r);
      setImportText('');
      setImportOpen(false);
      const bad = r.bad_lines?.length ? ` ${r.bad_lines.length} line(s) were not KEY=value and were skipped (line ${r.bad_lines.slice(0, 5).join(', ')}).` : '';
      toast.success(`Imported ${r.imported?.length ?? 0} variable(s).${bad}`);
    } catch (err) {
      setSaveErr(errorText(err, 'Could not import'));
    } finally {
      setBusy(null);
    }
  };

  const readOnlyWhy =
    data?.read_only_reason === 'impersonating'
      ? 'You are viewing as another user: stop impersonating to edit.'
      : data?.read_only_reason === 'storage_disabled'
        ? 'Configuration storage is off on this server (QATOOL_CONFIG_KEY is not set).'
        : data?.read_only_reason === 'role'
          ? 'Read-only: only an Admin can change the runner environment.'
          : null;

  return (
    <section className="card" aria-labelledby={`runner-env-${product.id}`}>
      <div className="card-header flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 id={`runner-env-${product.id}`} className="text-lg font-semibold">
            Runner environment
          </h3>
          <p className="text-sm text-gray-500">Variables a case run of this product gets (target URLs, test accounts). Applies to the next run; no restart needed.</p>
        </div>
        {data?.stored && data.updated_by && (
          <span className="text-xs text-gray-500" title={data.updated_at}>
            Saved by {data.updated_by} · {ago(data.updated_at)}
          </span>
        )}
      </div>
      <div className="card-body space-y-4">
        {loadErr && (
          <p role="alert" className="text-sm text-red-700">
            {loadErr}
          </p>
        )}
        {!data && !loadErr && (
          <div className="space-y-2 animate-pulse" aria-busy="true" aria-label="Loading the runner environment">
            <div className="h-9 bg-gray-100 rounded-lg" />
            <div className="h-9 bg-gray-100 rounded-lg" />
          </div>
        )}
        {data && (
          <>
            {data.error && (
              <p role="status" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2">
                {data.error}
              </p>
            )}
            {!data.stored && !dirty && (
              <p className="text-sm text-gray-700 bg-gray-50 border border-gray-200 rounded-lg px-3 py-2">
                Not set in the app: runs use the host env file <code className="text-xs">{data.env_file}</code>. {canEdit ? 'Add variables or import that file to manage them here.' : ''}
              </p>
            )}
            {readOnlyWhy && <p className="text-sm text-gray-600">{readOnlyWhy}</p>}

            {rows.length > 0 && (
              <form onSubmit={save} className="space-y-2" aria-label="Runner variables">
                <div className="hidden md:grid grid-cols-[minmax(10rem,16rem)_1fr_auto_auto] gap-2 text-xs font-medium uppercase tracking-wide text-gray-500 px-1">
                  <span>Name</span>
                  <span>Value</span>
                  <span>Secret</span>
                  <span className="sr-only">Remove</span>
                </div>
                <ul className="space-y-2">
                  {rows.map((r, i) => {
                    const err = problems[r.id];
                    const errId = `rv-${r.id}-err`;
                    return (
                      <li key={r.id} className="grid grid-cols-1 md:grid-cols-[minmax(10rem,16rem)_1fr_auto_auto] gap-2 items-start">
                        <input
                          ref={i === rows.length - 1 ? lastNameRef : undefined}
                          className={`${inputCls} w-full font-mono ${err ? 'border-red-400' : ''}`}
                          value={r.name}
                          onChange={(e) => {
                            const name = e.target.value.trim();
                            // A new row picks up the secret flag from its name until the user sets it.
                            update(r.id, r.storedSecret || r.value === null ? { name } : { name, secret: r.secret || looksSecret(name) });
                          }}
                          placeholder="BASE_URL"
                          aria-label={`Variable ${i + 1} name`}
                          aria-invalid={!!err || undefined}
                          aria-describedby={err ? errId : undefined}
                          disabled={!canEdit}
                          spellCheck={false}
                          autoComplete="off"
                        />
                        <div className="min-w-0">
                          {r.value === null ? (
                            <div className="flex flex-wrap items-center gap-2">
                              <span className="inline-flex items-center gap-2 h-9 px-3 rounded-lg bg-gray-50 border border-gray-200 text-sm text-gray-600">
                                <KeyRound className="w-4 h-4 text-gray-400" aria-hidden="true" />
                                <span aria-hidden="true" className="tracking-widest">
                                  ••••••
                                </span>
                                set<span className="sr-only"> (secret value kept)</span>
                              </span>
                              {canEdit && (
                                <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={() => update(r.id, { value: '' })} aria-label={`Replace the value of ${r.name || `variable ${i + 1}`}`}>
                                  Replace
                                </button>
                              )}
                            </div>
                          ) : r.secret ? (
                            <SecretField label={`Value of ${r.name || `variable ${i + 1}`}`} value={r.value} onChange={(v) => update(r.id, { value: v })} disabled={!canEdit} placeholder="secret value" />
                          ) : (
                            <input
                              className={`${inputCls} w-full font-mono`}
                              value={r.value}
                              onChange={(e) => update(r.id, { value: e.target.value })}
                              aria-label={`Value of ${r.name || `variable ${i + 1}`}`}
                              disabled={!canEdit}
                              spellCheck={false}
                              autoComplete="off"
                            />
                          )}
                        </div>
                        <label className="inline-flex items-center gap-1.5 h-9 text-sm text-gray-700">
                          <input
                            type="checkbox"
                            checked={r.secret}
                            onChange={(e) => update(r.id, { secret: e.target.checked })}
                            disabled={!canEdit}
                            className="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
                          />
                          <span className="md:sr-only">Secret</span>
                          <span className="sr-only">{` ${r.name || `variable ${i + 1}`}`}</span>
                        </label>
                        {canEdit ? (
                          <button
                            type="button"
                            className="h-9 w-9 inline-flex items-center justify-center rounded-md text-gray-500 hover:text-red-700 hover:bg-red-50"
                            onClick={() => setRows((cur) => cur.filter((x) => x.id !== r.id))}
                            aria-label={`Remove ${r.name || `variable ${i + 1}`}`}
                          >
                            <Trash2 className="w-4 h-4" aria-hidden="true" />
                          </button>
                        ) : (
                          <span />
                        )}
                        {err && (
                          <p id={errId} role="alert" className="md:col-span-4 -mt-1 text-xs text-red-700">
                            {r.name || `Variable ${i + 1}`}: {err}
                          </p>
                        )}
                      </li>
                    );
                  })}
                </ul>
                {tooMany && (
                  <p role="alert" className="text-xs text-red-700">
                    At most 100 variables.
                  </p>
                )}
              </form>
            )}

            {saveErr && (
              <p role="alert" className="text-sm text-red-700 break-words">
                {saveErr}
              </p>
            )}

            {canEdit && (
              <div className="flex flex-wrap items-center gap-2">
                <button type="button" className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1.5" onClick={addRow} disabled={busy !== null}>
                  <Plus className="w-4 h-4" aria-hidden="true" /> Add variable
                </button>
                <button
                  type="button"
                  className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1.5"
                  onClick={() => setImportOpen((o) => !o)}
                  aria-expanded={importOpen}
                  aria-controls={`runner-import-${product.id}`}
                  disabled={busy !== null}
                >
                  <FileUp className="w-4 h-4" aria-hidden="true" /> Import from .env
                </button>
                <span className="flex-1" />
                {dirty && (
                  <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={() => setRows(toRows(data))} disabled={busy !== null}>
                    Discard changes
                  </button>
                )}
                <SubmitButton loading={busy === 'save'} loadingLabel="Saving…" disabled={!dirty || !valid || busy !== null} onClick={() => void save()} className="btn btn-primary h-9 px-3 text-sm">
                  {rows.length === 0 && data.stored ? 'Save (clear all)' : 'Save'}
                </SubmitButton>
              </div>
            )}

            {canEdit && importOpen && (
              <div id={`runner-import-${product.id}`} className="border border-gray-200 rounded-lg p-4 space-y-3 bg-gray-50">
                <label className="block text-sm">
                  <span className="block font-medium text-gray-900 mb-1">Paste the contents of an env file</span>
                  <textarea
                    className="w-full min-h-[8rem] px-3 py-2 border border-gray-300 rounded-lg font-mono text-xs focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent"
                    value={importText}
                    onChange={(e) => setImportText(e.target.value)}
                    placeholder={'BASE_URL=https://staging.example.com\nADMIN_PASSWORD=…'}
                    spellCheck={false}
                    autoComplete="off"
                  />
                </label>
                <fieldset className="flex flex-wrap gap-4 text-sm">
                  <legend className="sr-only">Import mode</legend>
                  <label className="inline-flex items-center gap-1.5">
                    <input type="radio" name={`imp-mode-${product.id}`} checked={importMode === 'merge'} onChange={() => setImportMode('merge')} /> Merge (add and update, keep the others)
                  </label>
                  <label className="inline-flex items-center gap-1.5">
                    <input type="radio" name={`imp-mode-${product.id}`} checked={importMode === 'replace'} onChange={() => setImportMode('replace')} /> Replace everything
                  </label>
                </fieldset>
                <p className="text-xs text-gray-600" aria-live="polite">
                  {preview
                    ? preview.names.length
                      ? `${preview.names.length} variable(s): ${preview.names.slice(0, 8).join(', ')}${preview.names.length > 8 ? ', …' : ''}. Marked secret: ${preview.secret.size ? [...preview.secret].join(', ') : 'none'}.${preview.bad ? ` ${preview.bad} line(s) will be skipped.` : ''}`
                      : 'No KEY=value line found.'
                    : 'Names that look like passwords, tokens or keys are marked secret automatically. The values are encrypted on the server and not shown again.'}
                </p>
                <div className="flex justify-end gap-2">
                  <button
                    type="button"
                    className="btn btn-secondary h-9 px-3 text-sm"
                    onClick={() => {
                      setImportText('');
                      setImportOpen(false);
                    }}
                    disabled={busy === 'import'}
                  >
                    Cancel
                  </button>
                  <SubmitButton loading={busy === 'import'} loadingLabel="Importing…" disabled={!preview || preview.names.length === 0 || busy !== null} onClick={doImport} className="btn btn-primary h-9 px-3 text-sm">
                    Import
                  </SubmitButton>
                </div>
              </div>
            )}
          </>
        )}
      </div>
    </section>
  );
}
