import { ReactNode, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Info } from 'lucide-react';

interface Props {
  /** Accessible name of the button and of the popover, e.g. "About drafts". */
  label: string;
  /** Optional heading shown at the top of the popover. */
  title?: string;
  children: ReactNode;
  className?: string;
}

const GAP = 6;
const MARGIN = 8;

/**
 * An "i" button that opens a small explanatory popover on click, tap, Enter or Space (never a
 * native `title` tooltip, which touch screens cannot open). Escape and a click or tap outside
 * close it and give focus back to the button. The popover renders in a portal with a fixed
 * position, so a scrolling modal or an `overflow-hidden` card cannot clip it; it scales from the
 * button (140ms ease-out, a plain fade under reduced motion).
 */
export default function InfoTip({ label, title, children, className = '' }: Props) {
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ left: number; top: number; origin: string } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const pop = useRef<HTMLDivElement>(null);
  const id = useId();

  const place = useCallback(() => {
    const b = btn.current;
    const p = pop.current;
    if (!b || !p) return;
    const r = b.getBoundingClientRect();
    const w = p.offsetWidth;
    const h = p.offsetHeight;
    const vw = window.innerWidth;
    const vh = window.innerHeight;
    const left = Math.max(MARGIN, Math.min(r.left + r.width / 2 - w / 2, vw - w - MARGIN));
    const below = r.bottom + GAP + h + MARGIN <= vh || r.top - GAP - h < MARGIN;
    const top = below ? r.bottom + GAP : r.top - GAP - h;
    const ox = Math.max(0, Math.min(w, r.left + r.width / 2 - left));
    setPos({ left, top: Math.max(MARGIN, top), origin: `${ox}px ${below ? 'top' : 'bottom'}` });
  }, []);

  const close = useCallback((refocus: boolean) => {
    setOpen(false);
    setPos(null);
    if (refocus) btn.current?.focus();
  }, []);

  // Measure after the popover mounts (hidden), then show it in place.
  useLayoutEffect(() => {
    if (open) place();
  }, [open, place]);

  useEffect(() => {
    if (!open) return;
    pop.current?.focus({ preventScroll: true });
    // Capture phase on window: runs before a surrounding Modal's Escape handler, which must not
    // close the whole dialog when only this popover is open.
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.stopPropagation();
      e.preventDefault();
      close(true);
    };
    const onDown = (e: Event) => {
      const t = e.target as Node;
      if (!pop.current?.contains(t) && !btn.current?.contains(t)) close(false);
    };
    window.addEventListener('keydown', onKey, true);
    document.addEventListener('mousedown', onDown);
    document.addEventListener('touchstart', onDown, { passive: true });
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('keydown', onKey, true);
      document.removeEventListener('mousedown', onDown);
      document.removeEventListener('touchstart', onDown);
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, close, place]);

  return (
    <>
      <button
        ref={btn}
        type="button"
        aria-label={label}
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={() => (open ? close(false) : setOpen(true))}
        className={`inline-flex items-center justify-center min-h-8 min-w-8 rounded-full text-gray-400 hover:text-primary-600 focus-visible:text-primary-600 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-600 shrink-0 ${className}`}
      >
        <Info className="w-4 h-4" aria-hidden="true" />
      </button>
      {open &&
        createPortal(
          <div
            ref={pop}
            id={id}
            role="dialog"
            aria-label={label}
            tabIndex={-1}
            // Keeps a click inside from reaching a modal backdrop through the React tree.
            onMouseDown={(e) => e.stopPropagation()}
            className={`${pos ? 'kb-pop-enter' : 'invisible'} fixed z-[60] w-[22rem] max-w-[calc(100vw-1rem)] max-h-[min(70vh,32rem)] overflow-y-auto rounded-lg border border-gray-200 bg-white p-3 text-left text-sm font-normal normal-case tracking-normal text-gray-700 shadow-lg focus:outline-none`}
            style={{ left: pos?.left ?? 0, top: pos?.top ?? 0, transformOrigin: pos?.origin }}
          >
            {title && <p className="mb-1.5 font-semibold text-gray-900">{title}</p>}
            <div className="space-y-2 leading-snug">{children}</div>
          </div>,
          document.body,
        )}
    </>
  );
}

/** A small heading plus text block inside an InfoTip. */
export function TipSection({ heading, children }: { heading: string; children: ReactNode }) {
  return (
    <section>
      <h4 className="text-xs font-semibold uppercase tracking-wide text-gray-500">{heading}</h4>
      <div className="mt-0.5 text-[13px] text-gray-700">{children}</div>
    </section>
  );
}
