import { useCallback, useEffect } from 'react';

export const UNSAVED_MESSAGE = 'You have unsaved changes. Leave without saving them?';

/**
 * While `dirty`, asks before the page is left: `beforeunload` for a reload or a closed tab, and a
 * capture-phase click handler for in-app links (the app uses BrowserRouter, so react-router's
 * useBlocker is not available). The browser's Back and Forward buttons are not intercepted.
 * Returns `confirmLeave()` for in-page navigation such as switching tabs.
 */
export function useUnsavedChangesGuard(dirty: boolean, message = UNSAVED_MESSAGE): () => boolean {
  useEffect(() => {
    if (!dirty) return;
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault();
      e.returnValue = '';
    };
    const onClick = (e: MouseEvent) => {
      if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const a = (e.target as Element | null)?.closest?.('a[href]') as HTMLAnchorElement | null;
      if (!a || a.target === '_blank' || a.hasAttribute('download')) return;
      const url = new URL(a.href, window.location.href);
      if (url.origin !== window.location.origin) return;
      if (url.pathname === window.location.pathname && url.search === window.location.search) return;
      if (!window.confirm(message)) {
        e.preventDefault();
        e.stopPropagation();
      }
    };
    window.addEventListener('beforeunload', onBeforeUnload);
    document.addEventListener('click', onClick, true);
    return () => {
      window.removeEventListener('beforeunload', onBeforeUnload);
      document.removeEventListener('click', onClick, true);
    };
  }, [dirty, message]);
  return useCallback(() => !dirty || window.confirm(message), [dirty, message]);
}
