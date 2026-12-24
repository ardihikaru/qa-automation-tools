import { KeyboardEvent, ReactNode, RefObject, useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ChevronDown } from 'lucide-react';

const GAP = 4;
const MARGIN = 8;

export interface MenuOption {
  key: string;
  label: string;
  hint?: string;
  icon?: ReactNode;
  disabled?: boolean;
  title?: string;
  onSelect: () => void;
}

interface Props {
  /** Accessible name of the chevron button and its menu. */
  label: string;
  options: MenuOption[];
  disabled?: boolean;
  className?: string;
  /** The menu lines up with this element (e.g. the whole split button); default: the chevron. */
  anchorRef?: RefObject<HTMLElement>;
}

/**
 * The chevron half of a split button, plus its menu. The menu renders in a portal with a fixed
 * position clamped to the viewport, so neither the sidebar nor an `overflow-hidden` parent can
 * cover or clip it. It opens to the right of the anchor's left edge and flips above it when there
 * is no room below. Arrow keys, Home/End, Escape and Tab work as in a native menu.
 */
export default function DropdownMenu({ label, options, disabled, className = '', anchorRef }: Props) {
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ left: number; top: number; origin: string } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);

  const place = useCallback(() => {
    const a = (anchorRef?.current ?? btn.current)?.getBoundingClientRect();
    const m = menu.current;
    if (!a || !m) return;
    const w = m.offsetWidth;
    const h = m.offsetHeight;
    const left = Math.max(MARGIN, Math.min(a.left, window.innerWidth - w - MARGIN));
    const below = a.bottom + GAP + h + MARGIN <= window.innerHeight || a.top - GAP - h < MARGIN;
    setPos({ left, top: below ? a.bottom + GAP : a.top - GAP - h, origin: below ? 'top left' : 'bottom left' });
  }, [anchorRef]);

  const close = useCallback((refocus: boolean) => {
    setOpen(false);
    setPos(null);
    if (refocus) btn.current?.focus();
  }, []);

  // Measure after the menu mounts (hidden), then show it in place.
  useLayoutEffect(() => {
    if (open) place();
  }, [open, place]);

  const items = () => [...(menu.current?.querySelectorAll<HTMLElement>('[role="menuitem"]:not([disabled])') ?? [])];

  const placed = pos !== null;
  useEffect(() => {
    if (placed) items()[0]?.focus({ preventScroll: true });
  }, [placed]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: Event) => {
      const t = e.target as Node;
      if (!menu.current?.contains(t) && !btn.current?.contains(t)) close(false);
    };
    // Capture phase: runs before a surrounding Drawer's or Modal's own Escape handler.
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.stopPropagation();
      e.preventDefault();
      close(true);
    };
    document.addEventListener('pointerdown', onDown);
    window.addEventListener('keydown', onKey, true);
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      document.removeEventListener('pointerdown', onDown);
      window.removeEventListener('keydown', onKey, true);
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, close, place]);

  // The button can become disabled while the menu is open (a job starts elsewhere).
  useEffect(() => {
    if (disabled) close(false);
  }, [disabled, close]);

  const onMenuKey = (e: KeyboardEvent) => {
    if (e.key === 'Tab') {
      e.preventDefault();
      close(true);
      return;
    }
    const list = items();
    const i = list.indexOf(document.activeElement as HTMLElement);
    let next = -1;
    if (e.key === 'ArrowDown') next = (i + 1) % list.length;
    else if (e.key === 'ArrowUp') next = (i - 1 + list.length) % list.length;
    else if (e.key === 'Home') next = 0;
    else if (e.key === 'End') next = list.length - 1;
    if (next < 0) return;
    e.preventDefault();
    list[next]?.focus();
  };

  return (
    <>
      <button
        ref={btn}
        type="button"
        disabled={disabled}
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={label}
        onClick={() => (open ? close(false) : setOpen(true))}
        className={className}
      >
        <ChevronDown className="w-3.5 h-3.5" aria-hidden="true" />
      </button>
      {open &&
        createPortal(
          <div
            ref={menu}
            role="menu"
            aria-label={label}
            onKeyDown={onMenuKey}
            // Keeps a click inside from reaching a modal backdrop through the React tree.
            onMouseDown={(e) => e.stopPropagation()}
            className={`${pos ? 'kb-pop-enter' : 'invisible'} fixed z-[60] w-64 max-w-[calc(100vw-1rem)] rounded-lg border border-gray-200 bg-white py-1 text-left text-sm shadow-lg`}
            style={{ left: pos?.left ?? 0, top: pos?.top ?? 0, transformOrigin: pos?.origin }}
          >
            {options.map((o) => (
              <button
                key={o.key}
                type="button"
                role="menuitem"
                tabIndex={-1}
                disabled={o.disabled}
                title={o.title}
                onClick={() => {
                  close(true);
                  o.onSelect();
                }}
                className="w-full px-3 py-2 text-left flex items-start gap-2 hover:bg-gray-50 focus-visible:bg-gray-50 focus-visible:outline-none disabled:opacity-50 disabled:cursor-not-allowed [&:not(:first-child)]:border-t [&:not(:first-child)]:border-gray-100"
              >
                {o.icon && <span className="mt-0.5 shrink-0" aria-hidden="true">{o.icon}</span>}
                <span>
                  <span className="block font-medium text-gray-900">{o.label}</span>
                  {o.hint && <span className="block text-xs text-gray-500">{o.hint}</span>}
                </span>
              </button>
            ))}
          </div>,
          document.body,
        )}
    </>
  );
}
