// Shortcuts to the edit dialog of an entity page:
// - `?edit=1` on the page URL opens it on load (the "Edit by code" box and shared links use it);
//   the flag is dropped from the URL right away, so a reload or Back does not open it again.
// - the `e` key opens it, unless focus is in a field or a dialog is already open.
import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';

export const EDIT_PARAM = 'edit';

/** True once, on the first render of a page opened with `?edit=1`. */
export function useEditOnLoad(): boolean {
  const [sp, setSp] = useSearchParams();
  const [autoOpen] = useState(() => sp.get(EDIT_PARAM) === '1');
  useEffect(() => {
    if (!sp.has(EDIT_PARAM)) return;
    setSp(
      (cur) => {
        const n = new URLSearchParams(cur);
        n.delete(EDIT_PARAM);
        return n;
      },
      { replace: true },
    );
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  return autoOpen;
}

const typing = (t: EventTarget | null) => {
  const el = t as HTMLElement | null;
  return !!el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
};

/** `e` clicks the page's edit button (the one marked `data-edit-shortcut`). */
export function useEditKey(enabled: boolean) {
  useEffect(() => {
    if (!enabled) return;
    const onKey = (ev: KeyboardEvent) => {
      if (ev.key !== 'e' || ev.ctrlKey || ev.metaKey || ev.altKey || ev.shiftKey || ev.repeat || typing(ev.target)) return;
      if (document.querySelector('[role="dialog"]')) return;
      const btn = document.querySelector<HTMLButtonElement>('[data-edit-shortcut]');
      if (!btn || btn.disabled) return;
      ev.preventDefault();
      btn.click();
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, [enabled]);
}

/** Path of an entity page that opens its edit dialog on load. */
export const withEdit = (href: string) => `${href}${href.includes('?') ? '&' : '?'}${EDIT_PARAM}=1`;
