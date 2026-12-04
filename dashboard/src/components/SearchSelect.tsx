import { KeyboardEvent, ReactNode, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Check, ChevronDown, Loader2, Search, X } from 'lucide-react';

export interface SelectOption {
  value: string;
  /** Shown as a mono chip before the label (epic, story, feature, module code). */
  code?: string;
  label: string;
  /** A muted second line (counts, the story of a case, …); also searched. */
  hint?: string;
  disabled?: boolean;
}

interface BaseProps {
  /** null while loading (a spinner row shows). */
  options: SelectOption[] | null;
  /** Name of the field ("Epic"). The trigger is announced as "Epic: <current value>". */
  'aria-label': string;
  placeholder?: string;
  searchPlaceholder?: string;
  /** Shown when nothing matches; a function gets the typed query. */
  emptyText?: string | ((q: string) => string);
  loadingText?: string;
  /** An error inside the popover (e.g. a failed server search or lazy load). */
  error?: string | null;
  disabled?: boolean;
  /** A write is in flight: the trigger shows a spinner and is disabled. */
  busy?: boolean;
  /** Called each time the popover opens (lazy loading). */
  onOpen?: () => void;
  /** Server-side search: the typed text goes here (debounce it) and `options` are shown as given. */
  onQuery?: (q: string) => void;
  id?: string;
  /** Classes of the wrapper (width, margins). */
  className?: string;
  size?: 'sm' | 'md';
  /** A row pinned at the end of the list whatever the search (e.g. "New sub-module…"). */
  footerOption?: SelectOption;
  /** Custom trigger content (multi mode); defaults to the placeholder plus a count. */
  trigger?: ReactNode;
}

interface SingleProps extends BaseProps {
  multiple?: false;
  value: string;
  onChange: (v: string) => void;
  /** Adds a clear button that sets the value to ''. */
  clearable?: boolean;
}

interface MultiProps extends BaseProps {
  multiple: true;
  value: string[];
  onChange: (v: string[]) => void;
  clearable?: never;
}

export type SearchSelectProps = SingleProps | MultiProps;

const SHOWN = 100;
const GAP = 4;
const MARGIN = 8;
const MIN_W = 288;
const MAX_W = 448;
const MAX_H = 420;

interface Pos {
  left: number;
  width: number;
  maxHeight: number;
  top?: number;
  bottom?: number;
  origin: string;
}

/** Wraps every case-insensitive match of `q` in a <mark>. */
function mark(text: string, q: string): ReactNode {
  const n = q.trim().toLowerCase();
  if (!n) return text;
  const lower = text.toLowerCase();
  const out: ReactNode[] = [];
  let i = 0;
  let k = 0;
  for (let j = lower.indexOf(n); j !== -1; j = lower.indexOf(n, i)) {
    if (j > i) out.push(text.slice(i, j));
    out.push(
      <mark key={k++} className="bg-amber-100 text-inherit rounded-sm">
        {text.slice(j, j + n.length)}
      </mark>,
    );
    i = j + n.length;
  }
  if (out.length === 0) return text;
  if (i < text.length) out.push(text.slice(i));
  return out;
}

const SIZE = {
  sm: 'h-8 text-xs pl-2',
  md: 'h-9 text-sm pl-2.5',
} as const;

/**
 * A searchable dropdown (single or multi select) for long code lists: epics, stories, features,
 * modules, test cases. The trigger looks like a select; the popover renders in a portal with a
 * fixed position (so a modal or an `overflow-hidden` card cannot clip it), flips above when there
 * is no room below, and scales in from the trigger (`kb-pop-enter`, a fade under reduced motion).
 *
 * Keyboard: Enter, Space or ↓ on the trigger opens; in the search box ↑/↓/Home/End move, Enter
 * picks, Tab or Escape close (Escape is caught in the capture phase so a surrounding Modal or
 * Drawer stays open). A click or tap outside closes. Focus goes back to the trigger.
 */
export default function SearchSelect(props: SearchSelectProps) {
  const {
    options,
    placeholder = 'Pick…',
    searchPlaceholder = 'Type to search',
    emptyText,
    loadingText = 'Loading…',
    error,
    disabled,
    busy,
    onOpen,
    onQuery,
    id,
    className = '',
    size = 'md',
    footerOption,
    trigger,
  } = props;
  const name = props['aria-label'];
  const multi = props.multiple === true;
  const values = useMemo(() => (props.multiple ? props.value : props.value ? [props.value] : []), [props.multiple, props.value]);

  const [open, setOpen] = useState(false);
  const [q, setQ] = useState('');
  const [active, setActive] = useState(0);
  const [pos, setPos] = useState<Pos | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const wrap = useRef<HTMLDivElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const uid = useId();
  const listId = `${uid}-list`;
  const optId = (i: number) => `${uid}-o${i}`;

  const hits = useMemo(() => {
    const all = options ?? [];
    if (onQuery) return all;
    const t = q.trim().toLowerCase();
    if (!t) return all;
    return all.filter((o) => `${o.code ?? ''} ${o.label} ${o.hint ?? ''}`.toLowerCase().includes(t));
  }, [options, q, onQuery]);
  const shown = hits.length > SHOWN ? hits.slice(0, SHOWN) : hits;
  const rows = footerOption ? [...shown, footerOption] : shown;
  const act = Math.max(0, Math.min(active, rows.length - 1));

  const place = useCallback(() => {
    const r = btn.current?.getBoundingClientRect();
    if (!r) return;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const width = Math.min(Math.max(r.width, MIN_W), MAX_W, vw - 2 * MARGIN);
    const left = Math.max(MARGIN, Math.min(r.left, vw - width - MARGIN));
    const below = vh - r.bottom - GAP - MARGIN;
    const above = r.top - GAP - MARGIN;
    const down = below >= 280 || below >= above;
    const ox = Math.max(0, Math.min(width, r.left + r.width / 2 - left));
    setPos({
      left,
      width,
      maxHeight: Math.max(120, Math.min(MAX_H, down ? below : above)),
      // Anchored by its bottom edge when above, so a shrinking list stays next to the trigger.
      top: down ? r.bottom + GAP : undefined,
      bottom: down ? undefined : vh - r.top + GAP,
      origin: `${ox}px ${down ? 'top' : 'bottom'}`,
    });
  }, []);

  const close = useCallback((refocus: boolean) => {
    setOpen(false);
    setPos(null);
    if (refocus) btn.current?.focus({ preventScroll: true });
  }, []);

  function openPopover() {
    if (disabled || busy) return;
    if (!onQuery) setQ('');
    const sel = (options ?? []).findIndex((o) => values.includes(o.value));
    setActive(sel >= 0 && sel < SHOWN ? sel : 0);
    setOpen(true);
    onOpen?.();
  }

  // Measure on open, and again when the value changes: picked chips above a multi trigger can
  // wrap onto a new line and move it.
  useLayoutEffect(() => {
    if (open) place();
  }, [open, place, values]);

  // A write started (busy) or the field was disabled while open: close.
  useEffect(() => {
    if (open && (disabled || busy)) close(false);
  }, [open, disabled, busy, close]);

  useEffect(() => {
    if (!open) return;
    // Capture phase on window: runs before a surrounding Modal's or Drawer's Escape handler.
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.stopPropagation();
      e.preventDefault();
      close(true);
    };
    const onDown = (e: Event) => {
      const t = e.target as Node;
      if (!pop.current?.contains(t) && !wrap.current?.contains(t)) close(false);
    };
    const onScroll = (e: Event) => {
      if (pop.current?.contains(e.target as Node)) return;
      place();
    };
    window.addEventListener('keydown', onKey, true);
    document.addEventListener('mousedown', onDown);
    document.addEventListener('touchstart', onDown, { passive: true });
    window.addEventListener('resize', place);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      window.removeEventListener('keydown', onKey, true);
      document.removeEventListener('mousedown', onDown);
      document.removeEventListener('touchstart', onDown);
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', onScroll, true);
    };
  }, [open, close, place]);

  const placed = pos !== null;
  // Focus the search box once placed: a `visibility: hidden` popover cannot take focus.
  useEffect(() => {
    if (open && placed) input.current?.focus({ preventScroll: true });
  }, [open, placed]);

  // Keep the active row in view.
  useEffect(() => {
    if (!open || !placed) return;
    document.getElementById(optId(act))?.scrollIntoView({ block: 'nearest' });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, placed, act]);

  function pick(o: SelectOption) {
    if (o.disabled) return;
    if (props.multiple) {
      const cur = props.value;
      props.onChange(cur.includes(o.value) ? cur.filter((v) => v !== o.value) : [...cur, o.value]);
      return;
    }
    props.onChange(o.value);
    close(true);
  }

  function onInputKey(e: KeyboardEvent<HTMLInputElement>) {
    const last = rows.length - 1;
    if (e.key === 'ArrowDown') {
      e.preventDefault();
      setActive(act >= last ? 0 : act + 1);
    } else if (e.key === 'ArrowUp') {
      e.preventDefault();
      setActive(act <= 0 ? last : act - 1);
    } else if (e.key === 'Home' && rows.length) {
      e.preventDefault();
      setActive(0);
    } else if (e.key === 'End' && rows.length) {
      e.preventDefault();
      setActive(last);
    } else if (e.key === 'Enter') {
      e.preventDefault();
      const o = rows[act];
      if (o) pick(o);
    } else if (e.key === 'Tab') {
      e.preventDefault();
      close(true);
    }
  }

  function onTriggerKey(e: KeyboardEvent<HTMLButtonElement>) {
    if ((e.key === 'ArrowDown' || e.key === 'ArrowUp') && !open) {
      e.preventDefault();
      openPopover();
    }
  }

  // ---- trigger content
  const single = !props.multiple ? props.value : '';
  const current: SelectOption | null = !multi && single
    ? (options ?? []).find((o) => o.value === single) ?? (footerOption?.value === single ? footerOption : null) ?? { value: single, label: single }
    : null;
  const spoken = multi ? (values.length ? `${values.length} picked` : placeholder) : current ? [current.code, current.label].filter(Boolean).join(' ') : placeholder;
  const clearable = !multi && props.clearable && !!single && !disabled && !busy;

  const triggerContent = multi ? (
    trigger ?? (
      <span className="truncate text-gray-500">
        {placeholder}
        {values.length > 0 && <span className="text-gray-400"> ({values.length} picked)</span>}
      </span>
    )
  ) : current ? (
    <>
      {current.code && <span className="font-mono text-xs text-gray-700 bg-gray-100 rounded px-1.5 py-0.5 shrink-0">{current.code}</span>}
      {current.label !== current.code && <span className="truncate text-gray-900">{current.label}</span>}
    </>
  ) : (
    <span className="truncate text-gray-500">{placeholder}</span>
  );

  const empty = typeof emptyText === 'function' ? emptyText(q.trim()) : emptyText ?? (q.trim() ? `No match for “${q.trim()}”.` : 'Nothing to pick yet.');

  return (
    <div ref={wrap} className={`relative min-w-0 ${className}`}>
      <button
        ref={btn}
        id={id}
        type="button"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? listId : undefined}
        aria-label={`${name}: ${spoken}`}
        aria-busy={busy || undefined}
        disabled={disabled || busy}
        onClick={() => (open ? close(false) : openPopover())}
        onKeyDown={onTriggerKey}
        className={`${SIZE[size]} ${clearable ? 'pr-14' : 'pr-8'} w-full flex items-center gap-2 text-left border border-gray-300 rounded-lg bg-white min-w-0 focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 focus-visible:border-transparent disabled:bg-gray-50 disabled:text-gray-500 disabled:cursor-not-allowed ${open ? 'ring-2 ring-primary-500 border-transparent' : ''}`}
      >
        {triggerContent}
      </button>
      <span className="pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 text-gray-500" aria-hidden="true">
        {busy ? <Loader2 className="w-4 h-4 motion-safe:animate-spin" /> : <ChevronDown className={`w-4 h-4 kb-caret ${open ? 'rotate-180' : ''}`} />}
      </span>
      {clearable && (
        <button
          type="button"
          aria-label={`Clear ${name.toLowerCase()}`}
          onClick={() => {
            if (!props.multiple) props.onChange('');
            btn.current?.focus({ preventScroll: true });
          }}
          className="absolute right-7 top-1/2 -translate-y-1/2 inline-flex items-center justify-center w-6 h-6 rounded text-gray-400 hover:text-gray-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-600"
        >
          <X className="w-3.5 h-3.5" aria-hidden="true" />
        </button>
      )}
      {open &&
        createPortal(
          <div
            ref={pop}
            role="dialog"
            aria-label={name}
            // Keeps a click inside from reaching a modal backdrop through the React tree.
            onMouseDown={(e) => e.stopPropagation()}
            className={`${pos ? 'kb-pop-enter' : 'invisible'} fixed z-[60] flex flex-col overflow-hidden rounded-lg border border-gray-200 bg-white text-left text-sm font-normal normal-case tracking-normal shadow-lg`}
            style={{ left: pos?.left ?? 0, top: pos?.top, bottom: pos?.bottom, width: pos?.width, maxHeight: pos?.maxHeight, transformOrigin: pos?.origin }}
          >
            <div className="p-2 border-b border-gray-100 shrink-0">
              <div className="relative">
                <Search className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
                <input
                  ref={input}
                  role="combobox"
                  aria-expanded="true"
                  aria-controls={listId}
                  aria-autocomplete="list"
                  aria-activedescendant={rows.length ? optId(act) : undefined}
                  aria-label={searchPlaceholder}
                  placeholder={searchPlaceholder}
                  value={q}
                  onChange={(e) => {
                    setQ(e.target.value);
                    setActive(0);
                    onQuery?.(e.target.value);
                  }}
                  onKeyDown={onInputKey}
                  autoComplete="off"
                  spellCheck={false}
                  className="h-9 w-full pl-8 pr-8 border border-gray-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent"
                />
                {onQuery && options === null && (
                  <Loader2 className="w-4 h-4 text-gray-400 absolute right-2.5 top-1/2 -translate-y-1/2 motion-safe:animate-spin" aria-hidden="true" />
                )}
              </div>
            </div>
            {error && (
              <p role="alert" className="px-3 py-2 text-xs text-red-700 bg-red-50 break-words shrink-0">
                {error}
              </p>
            )}
            {options === null && !error && (
              <p className="px-3 py-2 text-sm text-gray-500 inline-flex items-center gap-2 shrink-0">
                <Loader2 className="w-4 h-4 motion-safe:animate-spin" aria-hidden="true" /> {loadingText}
              </p>
            )}
            {options !== null && hits.length === 0 && !error && <p className="px-3 py-2 text-sm text-gray-500 break-words shrink-0">{empty}</p>}
            <ul id={listId} role="listbox" aria-label={name} aria-multiselectable={multi || undefined} className="min-h-0 flex-1 overflow-y-auto overscroll-contain py-1 empty:hidden">
              {rows.map((o, i) => {
                const sel = values.includes(o.value);
                const isActive = i === act;
                const footer = footerOption && i === rows.length - 1;
                return (
                  <li
                    key={`${footer ? 'f:' : ''}${o.value}`}
                    id={optId(i)}
                    role="option"
                    aria-selected={sel}
                    aria-disabled={o.disabled || undefined}
                    onMouseDown={(e) => e.preventDefault()}
                    onMouseMove={() => i !== act && setActive(i)}
                    onClick={() => pick(o)}
                    className={`mx-1 flex items-start gap-2 rounded-md px-2.5 py-1.5 min-h-8 ${footer ? 'mt-1 border-t border-gray-100 rounded-t-none' : ''} ${
                      o.disabled ? 'cursor-not-allowed opacity-50' : 'cursor-pointer'
                    } ${isActive ? (sel && !multi ? 'bg-primary-100' : 'bg-gray-100') : sel && !multi ? 'bg-primary-50' : ''}`}
                  >
                    {multi && (
                      <span
                        className={`mt-0.5 inline-flex h-4 w-4 shrink-0 items-center justify-center rounded border ${sel ? 'border-primary-600 bg-primary-600 text-white' : 'border-gray-300 bg-white'}`}
                        aria-hidden="true"
                      >
                        {sel && <Check className="w-3 h-3" strokeWidth={3} />}
                      </span>
                    )}
                    {o.code && <span className="mt-px shrink-0 rounded bg-gray-100 px-1.5 py-0.5 font-mono text-xs text-gray-700">{mark(o.code, q)}</span>}
                    <span className="min-w-0 flex-1">
                      <span className={`break-words line-clamp-2 ${footer ? 'text-primary-700 font-medium' : 'text-gray-800'}`}>{mark(o.label, q)}</span>
                      {o.hint && <span className="block truncate text-xs text-gray-500">{mark(o.hint, q)}</span>}
                    </span>
                    {!multi && sel && <Check className="mt-0.5 w-4 h-4 shrink-0 text-primary-600" aria-hidden="true" />}
                  </li>
                );
              })}
            </ul>
            {hits.length > SHOWN && <p className="px-3 py-1.5 text-xs text-gray-500 border-t border-gray-100 shrink-0">{hits.length - SHOWN} more: type to narrow the list.</p>}
            <span className="sr-only" role="status" aria-live="polite">
              {options === null ? loadingText : `${hits.length} ${hits.length === 1 ? 'result' : 'results'}`}
            </span>
          </div>,
          document.body,
        )}
    </div>
  );
}
