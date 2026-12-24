/** Asks before a form dialog with unsaved input closes (Escape, backdrop, Cancel). True: go ahead. */
export const confirmDiscard = (dirty: boolean, message = 'Close without saving? What you typed is lost.') => !dirty || window.confirm(message);
