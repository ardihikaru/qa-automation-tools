// "Edit by code" box of the knowledge base header: type or paste a test case or story code
// (e.g. L-G1500D8D6-0), press Enter, and land on its page with the edit dialog open.
// The `e` key focuses the box from anywhere on the knowledge view.
import { FormEvent, useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { Loader2, Pencil } from 'lucide-react';
import { ApiError, CODE_RE, EntityType, entityHref, errorText, getEntity } from './api';
import { withEdit } from './editShortcut';

const TYPES: EntityType[] = ['test_case', 'story'];

const typing = (t: EventTarget | null) => {
  const el = t as HTMLElement | null;
  return !!el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
};

/** First entity type (test case, then story) that has `code`; null when none does. */
async function resolve(pid: number, code: string, signal: AbortSignal): Promise<{ type: EntityType; code: string } | null> {
  const tries = code === code.toUpperCase() ? [code] : [code, code.toUpperCase()];
  for (const c of tries) {
    for (const type of TYPES) {
      try {
        const e = await getEntity(pid, type, c, signal);
        return { type, code: e.code };
      } catch (err) {
        if (!(err instanceof ApiError && err.status === 404)) throw err;
      }
    }
  }
  return null;
}

export default function EditByCode({ pid }: { pid: number }) {
  const navigate = useNavigate();
  const input = useRef<HTMLInputElement>(null);
  const ac = useRef<AbortController | null>(null);
  const [value, setValue] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key !== 'e' || ev.ctrlKey || ev.metaKey || ev.altKey || ev.shiftKey || ev.repeat || typing(ev.target)) return;
      if (document.querySelector('[role="dialog"]')) return;
      ev.preventDefault();
      input.current?.focus();
      input.current?.select();
    };
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('keydown', onKey);
      ac.current?.abort();
    };
  }, []);

  async function submit(ev: FormEvent) {
    ev.preventDefault();
    const code = value.trim();
    if (!code) return;
    if (!CODE_RE.test(code)) {
      setError('Codes use letters, digits, “.”, “_”, “~” and “-” only.');
      return;
    }
    ac.current?.abort();
    const c = new AbortController();
    ac.current = c;
    setBusy(true);
    setError(null);
    try {
      const hit = await resolve(pid, code, c.signal);
      if (c.signal.aborted) return;
      if (!hit) setError(`No test case or story has the code ${code}.`);
      else navigate(withEdit(entityHref(pid, hit.type, hit.code)));
    } catch (err) {
      if (!c.signal.aborted) setError(errorText(err, `Could not look up ${code}`));
    } finally {
      if (!c.signal.aborted) setBusy(false);
    }
  }

  return (
    <form onSubmit={submit} role="search" aria-label="Edit a test case or story by its code" className="relative">
      <label className="relative block">
        <span className="sr-only">Test case or story code</span>
        {busy ? (
          <Loader2 className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2 animate-spin" aria-hidden="true" />
        ) : (
          <Pencil className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
        )}
        <input
          ref={input}
          value={value}
          onChange={(e) => {
            setValue(e.target.value);
            if (error) setError(null);
          }}
          onKeyDown={(e) => {
            if (e.key === 'Escape') {
              setValue('');
              setError(null);
              e.currentTarget.blur();
            }
          }}
          placeholder="Edit by code, e.g. L-G1500D8D6-0"
          title="Type a test case or story code and press Enter to edit it. Press E to jump here."
          aria-invalid={!!error}
          aria-describedby={error ? 'kb-edit-by-code-error' : undefined}
          spellCheck={false}
          autoComplete="off"
          maxLength={64}
          className={`w-72 max-w-full h-8 pl-8 pr-8 rounded-lg border text-sm font-mono placeholder:font-sans focus:outline-none focus:ring-2 focus:ring-primary-500 ${error ? 'border-red-400' : 'border-gray-300'}`}
        />
        <kbd aria-hidden="true" className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 rounded border border-gray-200 bg-gray-50 px-1 text-[10px] font-sans text-gray-500">
          E
        </kbd>
      </label>
      {error && (
        <p id="kb-edit-by-code-error" role="alert" className="absolute left-0 top-full mt-1 z-10 w-max max-w-xs rounded-md border border-red-200 bg-red-50 px-2 py-1 text-xs text-red-700 shadow-sm">
          {error}
        </p>
      )}
    </form>
  );
}
