// Writer controls for catalog editing (docs/designs/CATALOG_EDITING.md): the edit and history
// buttons of module, sub-module and feature rows, the release status menu, and the
// "as of / updated" line. Dialogs and the menu render in a portal: rows hide their actions
// with opacity until hovered, and a dialog must not inherit that.
import { KeyboardEvent, ReactNode, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ChevronDown, History } from 'lucide-react';
import { CatalogEdit, CatalogEntityType, RELEASE_STATUSES } from './api';
import CatalogEditModal, { EditTarget } from './CatalogEditModal';
import HistoryModal from './HistoryModal';
import { ReleaseChip } from './ui';
import { formatInZone, useSystemTimezone } from '../../lib/time';

const iconBtn = 'p-1.5 min-h-8 min-w-8 inline-flex items-center justify-center rounded shrink-0 text-gray-400 hover:text-primary-600 focus-visible:text-primary-600';
const textBtn = 'btn btn-secondary text-sm inline-flex items-center gap-1.5 min-h-8';

/** Opens the edit dialog for `target`. Icon only unless `text` is given. */
export function EditAction({ pid, target, label, icon, text, autoOpen = false, shortcut = false, onDone }: { pid: number; target: EditTarget; label: string; icon: ReactNode; text?: string; /** Open on mount (an `?edit=1` link). */ autoOpen?: boolean; /** The page's main edit button: the `e` key clicks it. */ shortcut?: boolean; onDone?: (e: CatalogEdit) => void }) {
  const [open, setOpen] = useState(autoOpen);
  return (
    <>
      <button type="button" data-edit-shortcut={shortcut || undefined} className={text ? textBtn : iconBtn} aria-label={text ? undefined : label} title={label} onClick={() => setOpen(true)}>
        {icon}
        {text}
      </button>
      {open && createPortal(<CatalogEditModal pid={pid} target={target} onClose={() => setOpen(false)} onDone={onDone} />, document.body)}
    </>
  );
}

/** Opens the history dialog of one entity. */
export function HistoryAction({ pid, type, code, text }: { pid: number; type: CatalogEntityType; code: string; text?: string }) {
  const [open, setOpen] = useState(false);
  const label = `History of ${code}`;
  return (
    <>
      <button type="button" className={text ? textBtn : iconBtn} aria-label={text ? undefined : label} title={label} onClick={() => setOpen(true)}>
        <History className="w-4 h-4" aria-hidden="true" />
        {text}
      </button>
      {open && createPortal(<HistoryModal pid={pid} type={type} code={code} onClose={() => setOpen(false)} />, document.body)}
    </>
  );
}

/**
 * Row actions that only show on hover or focus where hover exists, and always on touch screens
 * (`.kb-actions` in index.css). Hidden below `sm`, where they would crowd out the name; the
 * entity pages have them too.
 */
export function RowActions({ children, className = 'hidden sm:flex' }: { children: ReactNode; className?: string }) {
  return <span className={`kb-actions relative z-[1] items-center shrink-0 ${className}`}>{children}</span>;
}

/** "as of 2026-12-01" and "updated 04 Dec 2026, 06:30 WIB" in small grey text; nothing when both are unknown. */
export function FeatureDates({ asOf, updatedAt, className = '', stacked }: { asOf?: string | null; updatedAt?: string | null; className?: string; stacked?: boolean }) {
  const tz = useSystemTimezone();
  const as = asOf && asOf !== '—' ? asOf : '';
  const up = formatInZone(updatedAt, tz, { seconds: false });
  if (!as && !up) return <span className={className} />;
  return (
    <span className={`text-[11px] leading-tight text-gray-500 tabular-nums ${stacked ? 'flex flex-col' : 'inline-flex flex-wrap gap-x-2'} ${className}`}>
      {as && <span className="whitespace-nowrap">as of {as}</span>}
      {up && (
        <time dateTime={updatedAt ?? undefined} className="whitespace-nowrap" title="When the catalogue row last changed">
          updated {up}
        </time>
      )}
    </span>
  );
}

/**
 * The release chip; for writers a button that opens a menu of statuses. Picking one asks for a
 * confirmation, then sends `feature_status` and follows it (CatalogEditModal).
 */
export function StatusMenu({ pid, code, status, asOf, canWrite, onDone }: { pid: number; code: string; status: string; asOf?: string; canWrite: boolean; onDone?: (e: CatalogEdit) => void }) {
  const [open, setOpen] = useState(false);
  const [pick, setPick] = useState<string | null>(null);
  const [pos, setPos] = useState<{ left: number; top?: number; bottom?: number } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLUListElement>(null);
  const current = status || 'UNKNOWN';

  // Fixed position under the chip (above it when there is no room below), clamped to the viewport.
  useLayoutEffect(() => {
    if (!open || !btn.current) return;
    const r = btn.current.getBoundingClientRect();
    const w = 176;
    const h = RELEASE_STATUSES.length * 36 + 8;
    const left = Math.max(8, Math.min(r.left, window.innerWidth - w - 8));
    setPos(r.bottom + h + 8 > window.innerHeight && r.top > h + 8 ? { left, bottom: window.innerHeight - r.top + 4 } : { left, top: r.bottom + 4 });
  }, [open]);

  useEffect(() => {
    if (!open) return;
    menu.current?.querySelector<HTMLElement>('[aria-checked="true"]')?.focus();
    const close = () => setOpen(false);
    const onDown = (e: MouseEvent) => {
      if (!menu.current?.contains(e.target as Node) && !btn.current?.contains(e.target as Node)) close();
    };
    document.addEventListener('mousedown', onDown);
    window.addEventListener('resize', close);
    window.addEventListener('scroll', close, true);
    return () => {
      document.removeEventListener('mousedown', onDown);
      window.removeEventListener('resize', close);
      window.removeEventListener('scroll', close, true);
    };
  }, [open, pos]);

  if (!canWrite) return <ReleaseChip status={status} asOf={asOf} />;

  const onMenuKey = (e: KeyboardEvent<HTMLUListElement>) => {
    const items = [...(menu.current?.querySelectorAll<HTMLElement>('[role="menuitemradio"]') ?? [])];
    const i = items.indexOf(document.activeElement as HTMLElement);
    let next = -1;
    if (e.key === 'ArrowDown') next = (i + 1) % items.length;
    else if (e.key === 'ArrowUp') next = (i - 1 + items.length) % items.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = items.length - 1;
    else if (e.key === 'Escape' || e.key === 'Tab') {
      if (e.key === 'Escape') e.preventDefault();
      setOpen(false);
      btn.current?.focus();
      return;
    }
    if (next < 0) return;
    e.preventDefault();
    items[next]?.focus();
  };

  return (
    <>
      <button
        ref={btn}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={`Release status of ${code}: ${current}. Change`}
        title={asOf && asOf !== '—' ? `Status as of ${asOf}. Click to change` : 'Change the release status'}
        onClick={() => setOpen((o) => !o)}
        className="relative z-[1] inline-flex items-center gap-0.5 rounded-full min-h-8 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-600"
      >
        <ReleaseChip status={status} />
        <ChevronDown className="w-3.5 h-3.5 text-gray-400" aria-hidden="true" />
      </button>
      {open &&
        pos &&
        createPortal(
          <ul
            ref={menu}
            role="menu"
            aria-label={`Release status of ${code}`}
            onKeyDown={onMenuKey}
            className="kb-pop-enter fixed z-50 w-44 rounded-lg border border-gray-200 bg-white p-1 shadow-lg"
            style={{ left: pos.left, top: pos.top, bottom: pos.bottom, transformOrigin: pos.top !== undefined ? 'top left' : 'bottom left' }}
          >
            {RELEASE_STATUSES.map((s) => (
              <li key={s} role="none">
                <button
                  type="button"
                  role="menuitemradio"
                  aria-checked={s === current}
                  className="w-full flex items-center justify-between gap-2 rounded-md px-2 min-h-8 text-left hover:bg-gray-50 focus-visible:bg-gray-50 focus-visible:outline-none"
                  onClick={() => {
                    setOpen(false);
                    setPick(s);
                  }}
                >
                  <ReleaseChip status={s} />
                  {s === current && <span className="text-[11px] text-gray-500">current</span>}
                </button>
              </li>
            ))}
          </ul>,
          document.body,
        )}
      {pick &&
        createPortal(
          <CatalogEditModal
            pid={pid}
            target={{ kind: 'feature_status', code, from: current, to: pick }}
            onClose={() => {
              setPick(null);
              btn.current?.focus();
            }}
            onDone={onDone}
          />,
          document.body,
        )}
    </>
  );
}
