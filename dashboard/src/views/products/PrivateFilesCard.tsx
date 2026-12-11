// Private files of the product's automation repo clone (docs/designs/AUTOMATION_PRIVATE_FILES.md
// section 6): the git-ignored files of test-data/private/ (test accounts of the SUT staging) that
// the next run uses. Real Admin only; the server enforces it and a 403 hides the card.
// File content lives only in the editor modal's state: it is dropped when the modal closes, never
// cached, never stored as a draft and never put in the URL.
import { FormEvent, useCallback, useEffect, useState } from 'react';
import { FilePlus2, FileText, Lock, Trash2 } from 'lucide-react';
import Modal from '../../components/Modal';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { errorText, isAbort } from '../knowledge/api';
import { inputCls } from '../knowledge/styles';
import { ago } from '../settings/api';
import {
  ApiError,
  PRIVATE_MAX_BYTES,
  PrivateFileEntry,
  PrivateFilesList,
  Product,
  apiErrorCode,
  deletePrivateFile,
  getPrivateFile,
  isTemplateName,
  listPrivateFiles,
  privateNameProblem,
  putPrivateFile,
} from './api';

function sizeText(n: number): string {
  if (n < 1024) return `${n} B`;
  return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KiB`;
}

function describe(e: unknown, fallback: string): string {
  if (apiErrorCode(e) === 'not_ignored') return 'This file name is not git-ignored (or is tracked) in the automation repo, so it cannot be written here.';
  return errorText(e, fallback);
}

/** Client-side checks before a save; the server checks again. Returns an error text or null. */
function contentProblem(name: string, content: string): string | null {
  if (new TextEncoder().encode(content).length > PRIVATE_MAX_BYTES) return 'Content is larger than 256 KiB.';
  if (name.toLowerCase().endsWith('.json')) {
    try {
      JSON.parse(content);
    } catch (e) {
      return `Content is not valid JSON${e instanceof Error ? `: ${e.message}` : '.'}`;
    }
  }
  return null;
}

type EditorTarget = { kind: 'open'; file: PrivateFileEntry } | { kind: 'new' };

export default function PrivateFilesCard({ product }: { product: Product }) {
  const toast = useToast();
  const [data, setData] = useState<PrivateFilesList | null>(null);
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const [noRepo, setNoRepo] = useState<string | null>(null);
  const [hidden, setHidden] = useState(false);
  const [editor, setEditor] = useState<EditorTarget | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);

  const load = useCallback(
    (signal?: AbortSignal) =>
      listPrivateFiles(product.id, signal)
        .then((r) => {
          setData(r);
          setLoadErr(null);
          setNoRepo(null);
        })
        .catch((e) => {
          if (isAbort(e)) return;
          if (e instanceof ApiError && e.status === 403) setHidden(true);
          else if (apiErrorCode(e) === 'no_repo') setNoRepo(e instanceof Error ? e.message : 'No automation repo clone in the pool.');
          else setLoadErr(errorText(e, 'Could not load the private files'));
        }),
    [product.id],
  );

  useEffect(() => {
    const ac = new AbortController();
    void load(ac.signal);
    return () => ac.abort();
  }, [load]);

  if (hidden) return null;

  const files = data?.files ?? [];
  const templates = files.filter((f) => isTemplateName(f.name));

  const remove = async (f: PrivateFileEntry) => {
    if (deleting || f.read_only) return;
    if (!window.confirm(`Delete the private file "${f.name}" from the automation repo clone? This cannot be undone.`)) return;
    setDeleting(f.name);
    try {
      await deletePrivateFile(product.id, f.name);
      toast.success(`Deleted ${f.name}.`);
      await load();
    } catch (e) {
      toast.error(describe(e, `Could not delete ${f.name}`));
    } finally {
      setDeleting(null);
    }
  };

  const headingId = `private-files-${product.id}`;
  return (
    <section className="card" aria-labelledby={headingId}>
      <div className="card-header flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 id={headingId} className="text-lg font-semibold">
            Private files
          </h3>
          <p className="text-sm text-gray-500">
            Git-ignored files in <code className="text-xs">{data?.dir ?? 'test-data/private'}</code>
            {data ? (
              <>
                {' '}
                of <code className="text-xs">{data.automation_repo.name}</code>
              </>
            ) : null}
            . The next run uses them. Admin only.
          </p>
        </div>
        {data && (
          <button type="button" className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1.5" onClick={() => setEditor({ kind: 'new' })} disabled={deleting !== null}>
            <FilePlus2 className="w-4 h-4" aria-hidden="true" /> New file
          </button>
        )}
      </div>
      <div className="card-body space-y-3">
        {noRepo && <p className="text-sm text-gray-600">{noRepo}</p>}
        {loadErr && (
          <p role="alert" className="text-sm text-red-700">
            {loadErr}
          </p>
        )}
        {!data && !loadErr && !noRepo && (
          <div className="space-y-2 animate-pulse" aria-busy="true" aria-label="Loading the private files">
            <div className="h-9 bg-gray-100 rounded-lg" />
            <div className="h-9 bg-gray-100 rounded-lg" />
          </div>
        )}
        {data && files.length === 0 && <p className="text-sm text-gray-600">No files yet.</p>}
        {data && files.length > 0 && (
          <div className="overflow-x-auto">
            <table className="min-w-full text-sm">
              <thead className="text-left text-gray-500 text-xs uppercase tracking-wide">
                <tr>
                  <th className="px-2 py-2 font-medium">Name</th>
                  <th className="px-2 py-2 font-medium">Size</th>
                  <th className="px-2 py-2 font-medium">Modified</th>
                  <th className="px-2 py-2">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody className="divide-y divide-gray-100">
                {files.map((f) => (
                  <tr key={f.name}>
                    <td className="px-2 py-2">
                      <button
                        type="button"
                        className="inline-flex items-center gap-1.5 font-mono text-left text-primary-700 hover:underline break-all"
                        onClick={() => setEditor({ kind: 'open', file: f })}
                        aria-label={`${f.read_only ? 'View' : 'Edit'} ${f.name}`}
                      >
                        <FileText className="w-4 h-4 shrink-0 text-gray-400" aria-hidden="true" />
                        {f.name}
                      </button>
                      {f.read_only && (
                        <span className="badge ml-2 inline-flex items-center gap-1 text-xs bg-gray-100 text-gray-700">
                          <Lock className="w-3 h-3" aria-hidden="true" /> read-only
                        </span>
                      )}
                    </td>
                    <td className="px-2 py-2 text-gray-600 whitespace-nowrap">{sizeText(f.size)}</td>
                    <td className="px-2 py-2 text-gray-600 whitespace-nowrap" title={f.modified_at}>
                      {ago(f.modified_at)}
                    </td>
                    <td className="px-2 py-2 text-right">
                      {!f.read_only && (
                        <button
                          type="button"
                          className="h-8 w-8 inline-flex items-center justify-center rounded-md text-gray-500 hover:text-red-700 hover:bg-red-50 disabled:opacity-50"
                          onClick={() => void remove(f)}
                          disabled={deleting !== null}
                          aria-busy={deleting === f.name}
                          aria-label={`Delete ${f.name}`}
                        >
                          <Trash2 className="w-4 h-4" aria-hidden="true" />
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {editor && (
        <EditorModal
          productId={product.id}
          target={editor}
          existing={files.map((f) => f.name)}
          templates={templates.map((f) => f.name)}
          onClose={() => setEditor(null)}
          onSaved={(name) => {
            toast.success(`Saved ${name}. It applies to the next run.`);
            setEditor(null);
            void load();
          }}
        />
      )}
    </section>
  );
}

interface EditorProps {
  productId: number;
  target: EditorTarget;
  existing: string[];
  templates: string[];
  onClose: () => void;
  onSaved: (name: string) => void;
}

// Mounted only while open: all content state below is gone once it unmounts.
function EditorModal({ productId, target, existing, templates, onClose, onSaved }: EditorProps) {
  const isNew = target.kind === 'new';
  const [name, setName] = useState(isNew ? '' : target.file.name);
  const [template, setTemplate] = useState('');
  const [content, setContent] = useState('');
  const [initial, setInitial] = useState('');
  const [readOnly, setReadOnly] = useState(!isNew && target.file.read_only);
  const [loading, setLoading] = useState(!isNew);
  const [saving, setSaving] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  useEffect(() => {
    if (target.kind !== 'open') return;
    const ac = new AbortController();
    getPrivateFile(productId, target.file.name, ac.signal)
      .then((f) => {
        setContent(f.content);
        setInitial(f.content);
        setReadOnly(f.read_only);
      })
      .catch((e) => {
        if (!isAbort(e)) setErr(describe(e, `Could not open ${target.file.name}`));
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [productId, target]);

  // Loads a template into the textarea (new file only).
  useEffect(() => {
    if (!isNew || !template) return;
    const ac = new AbortController();
    setLoading(true);
    setErr(null);
    getPrivateFile(productId, template, ac.signal)
      .then((f) => setContent(f.content))
      .catch((e) => {
        if (!isAbort(e)) setErr(describe(e, `Could not load ${template}`));
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [isNew, productId, template]);

  const trimmed = name.trim();
  const nameErr = isNew && trimmed ? privateNameProblem(trimmed) ?? (existing.includes(trimmed) ? 'A file with this name exists: open it from the list to edit it.' : null) : null;
  const dirty = content !== initial || (isNew && (trimmed !== '' || template !== ''));

  const close = () => {
    if (saving) return;
    if (!readOnly && dirty && !window.confirm('Discard your changes to this file?')) return;
    onClose();
  };

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (readOnly || saving || loading) return;
    const problem = (isNew ? privateNameProblem(trimmed) ?? nameErr : null) ?? contentProblem(trimmed, content);
    if (problem) return setErr(problem);
    setSaving(true);
    setErr(null);
    try {
      const f = await putPrivateFile(productId, trimmed, content);
      onSaved(f.name);
    } catch (e2) {
      setErr(describe(e2, 'Could not save'));
      setSaving(false);
    }
  };

  const title = isNew ? 'New private file' : `${readOnly ? 'View' : 'Edit'}: ${target.file.name}`;
  return (
    <Modal title={title} onClose={close} widthClass="max-w-3xl">
      <form onSubmit={save} className="space-y-3">
        {isNew && (
          <div className="grid gap-3 sm:grid-cols-2">
            <label className="block text-sm">
              <span className="block font-medium text-gray-900 mb-1">File name</span>
              <input
                className={`${inputCls} w-full font-mono ${nameErr ? 'border-red-400' : ''}`}
                value={name}
                onChange={(e) => {
                  setName(e.target.value);
                  setErr(null);
                }}
                placeholder="accounts.json"
                aria-invalid={!!nameErr || undefined}
                aria-describedby={nameErr ? 'pf-name-err' : undefined}
                spellCheck={false}
                autoComplete="off"
                autoFocus
                required
              />
              {nameErr && (
                <span id="pf-name-err" role="alert" className="block mt-1 text-xs text-red-700">
                  {nameErr}
                </span>
              )}
            </label>
            <label className="block text-sm">
              <span className="block font-medium text-gray-900 mb-1">Start from template</span>
              <select className={`${inputCls} w-full`} value={template} onChange={(e) => setTemplate(e.target.value)} disabled={templates.length === 0 || saving}>
                <option value="">{templates.length ? 'Empty file' : 'No *.example.json templates'}</option>
                {templates.map((t) => (
                  <option key={t} value={t}>
                    {t}
                  </option>
                ))}
              </select>
            </label>
          </div>
        )}
        {readOnly && <p className="text-sm text-gray-600">Read-only: README.md and *.example.json are tracked templates and cannot be changed here.</p>}
        <label className="block text-sm">
          <span className="sr-only">Content</span>
          <textarea
            className="w-full min-h-[20rem] px-3 py-2 border border-gray-300 rounded-lg font-mono text-xs focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent disabled:bg-gray-50"
            value={content}
            onChange={(e) => {
              setContent(e.target.value);
              setErr(null);
            }}
            readOnly={readOnly}
            disabled={loading}
            aria-busy={loading}
            spellCheck={false}
            autoComplete="off"
            autoCorrect="off"
            autoCapitalize="off"
          />
        </label>
        {err && (
          <p role="alert" className="text-sm text-red-700 break-words">
            {err}
          </p>
        )}
        <div className="flex justify-end gap-2">
          <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={close} disabled={saving}>
            {readOnly ? 'Close' : 'Cancel'}
          </button>
          {!readOnly && (
            <SubmitButton type="submit" loading={saving} loadingLabel="Saving…" disabled={loading || (isNew && (!trimmed || !!nameErr)) || (!isNew && !dirty)} className="btn btn-primary h-9 px-3 text-sm">
              Save
            </SubmitButton>
          )}
        </div>
      </form>
    </Modal>
  );
}
