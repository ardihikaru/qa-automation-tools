'use strict';
/**
 * Draws a visible mouse cursor in evidence videos (case_run with record_video=true).
 *
 * Playwright records the page's own pixels and its mouse is synthetic, so no operating system
 * cursor is ever in the video. The evidence config that caseRun.ts generates imports this file;
 * Playwright loads that config in every worker process, where install() wraps the public browser
 * API of the repo's own Playwright so that each new context gets pageScript as an init script.
 * Nothing in the automation repo changes, NODE_OPTIONS is not used, and runs without video never
 * load this file. Every failure is swallowed: no cursor is better than a failed test.
 */

const PATCHED = Symbol.for('qa.videoCursor.patched');

/**
 * Runs in every document of a recorded context, before any page script. Serialised with
 * toString(), so it must stay self-contained.
 *
 * - CSP / Trusted Types safe: only DOM and CSSOM calls, no markup, style tags or script text.
 * - A closed shadow root, aria-hidden and pointer-events:none keep it away from locators,
 *   accessibility snapshots, hit testing and actionability checks.
 * - A manual popover puts it in the top layer, above modal dialogs.
 * - Every frame draws its own cursor, only while the pointer is in that frame.
 */
function pageScript() {
  try {
    const TAG = 'qa-video-cursor';
    const KEY = '__qa_video_cursor';
    const MOVE_MS = 150;
    const RIPPLE_MS = 600;
    const MAX_ATTACH = 500;
    const SVG = 'http://www.w3.org/2000/svg';
    const isTop = window.top === window;
    // Taken now: the page may replace these later.
    const getItem = Storage.prototype.getItem;
    const setItem = Storage.prototype.setItem;
    const removeItem = Storage.prototype.removeItem;

    let host;
    let layer;
    let arrow;
    let root; // documentElement being observed
    let attached = 0;
    let visible = false;
    let x = 0;
    let y = 0;
    let lastPointer = ''; // coordinates of the last real pointer event

    const safe = (fn) => (e) => {
      try {
        fn(e);
      } catch {
        /* the overlay must never disturb the page */
      }
    };
    const css = (el, props, priority) => {
      for (const k of Object.keys(props)) el.style.setProperty(k, props[k], priority || '');
    };

    const build = () => {
      host = document.createElement(TAG);
      host.setAttribute('aria-hidden', 'true');
      host.setAttribute('popover', 'manual');
      css(
        host,
        {
          all: 'initial',
          display: 'block',
          position: 'fixed',
          inset: '0',
          width: '100%',
          height: '100%',
          'max-width': 'none',
          'max-height': 'none',
          margin: '0',
          padding: '0',
          border: '0',
          background: 'transparent',
          overflow: 'hidden',
          'pointer-events': 'none',
          'z-index': '2147483647',
        },
        'important',
      );
      layer = host.attachShadow({ mode: 'closed' });
      try {
        const sheet = new CSSStyleSheet();
        sheet.replaceSync('@media print { svg, div { display: none !important } }');
        layer.adoptedStyleSheets = [sheet];
      } catch {
        /* only affects printing */
      }
      arrow = document.createElementNS(SVG, 'svg');
      arrow.setAttribute('viewBox', '-2 -2 20 27');
      const shape = document.createElementNS(SVG, 'path');
      shape.setAttribute('d', 'M0 0 L0 19 L4.6 15 L7.8 22.4 L11.2 21 L8 13.7 L14 13.7 Z');
      shape.setAttribute('fill', '#111');
      shape.setAttribute('stroke', '#fff');
      shape.setAttribute('stroke-width', '3.4');
      shape.setAttribute('stroke-linejoin', 'round');
      shape.setAttribute('paint-order', 'stroke');
      arrow.appendChild(shape);
      css(arrow, {
        position: 'absolute',
        // The tip of the arrow (0,0 of the viewBox) is the pointer position.
        left: '-2.4px',
        top: '-2.4px',
        width: '24px',
        height: '32.4px',
        overflow: 'visible',
        filter: 'drop-shadow(0 1px 2px rgba(0,0,0,.6))',
        visibility: 'hidden',
      });
      layer.appendChild(arrow);
    };

    /** (Re)enters the top layer, so the cursor is above a dialog opened after it. */
    const raise = () => {
      if (!host || !host.isConnected || typeof host.showPopover !== 'function') return;
      try {
        if (host.matches(':popover-open')) host.hidePopover();
        host.showPopover();
      } catch {
        /* z-index still applies */
      }
    };

    const render = (jump) => {
      if (!arrow) return;
      const instant = jump || arrow.style.visibility === 'hidden';
      css(arrow, {
        transition: instant ? 'none' : `transform ${MOVE_MS}ms ease-out`,
        transform: `translate(${x}px, ${y}px)`,
        visibility: visible ? 'visible' : 'hidden',
      });
    };

    const attach = () => {
      const doc = document.documentElement;
      if (!doc || !(doc instanceof HTMLElement)) return;
      if (doc !== root) {
        root = doc;
        observer.observe(doc, { childList: true });
      }
      // After <body>, so the parser and `html > :first-child` are not affected.
      if (!document.body || (host && host.isConnected) || attached >= MAX_ATTACH) return;
      attached++;
      if (!host) build();
      doc.appendChild(host);
      if (isTop && !visible && !lastPointer) {
        let from = null;
        try {
          from = getItem.call(sessionStorage, KEY);
          removeItem.call(sessionStorage, KEY);
        } catch {
          /* opaque origin */
        }
        const [px, py, ...last] = (from || '').split(',').map(Number);
        const known = from && Number.isFinite(px) && Number.isFinite(py);
        x = known ? px : Math.round(window.innerWidth / 2);
        y = known ? py : Math.round(window.innerHeight / 2);
        if (known) lastPointer = last.join(',');
        visible = true;
      }
      raise();
      render(true);
    };

    const isFrame = (el) => !!el && /^(iframe|frame|object|embed)$/i.test(el.nodeName || '');

    const onPointer = safe((e) => {
      if (!e.isTrusted) return;
      // Chromium reports 0,0 after a layout while the mouse has never moved.
      if (e.type !== 'pointerdown' && !lastPointer && e.clientX === 0 && e.clientY === 0) return;
      const path = e.composedPath ? e.composedPath() : [e.target];
      if (isFrame(path[0])) {
        // The frame draws its own cursor.
        visible = false;
        render();
        return;
      }
      const at = `${e.clientX},${e.clientY}`;
      // Browsers repeat the last position after a layout change. Not a move, and it would pull
      // the cursor back from a field being typed in.
      if (e.type !== 'pointerdown' && visible && at === lastPointer) return;
      lastPointer = at;
      x = e.clientX;
      y = e.clientY;
      attach();
      visible = true;
      render();
      if (e.type === 'pointerdown') ripple();
    });

    const onOut = safe((e) => {
      // relatedTarget null: the pointer left this frame. The top frame has nowhere to hand it to.
      if (isTop || !e.isTrusted || e.relatedTarget) return;
      visible = false;
      render();
    });

    const ripple = () => {
      if (!layer) return;
      raise();
      const ring = document.createElement('div');
      css(ring, {
        position: 'absolute',
        left: `${x - 24}px`,
        top: `${y - 24}px`,
        width: '48px',
        height: '48px',
        'box-sizing': 'border-box',
        border: '4px solid #ff3b30',
        'border-radius': '50%',
        background: 'rgba(255,59,48,.3)',
      });
      layer.insertBefore(ring, arrow);
      const done = () => ring.remove();
      const a = ring.animate(
        [
          { transform: 'scale(.25)', opacity: 1 },
          { transform: 'scale(1)', opacity: 0 },
        ],
        { duration: RIPPLE_MS, easing: 'ease-out', fill: 'forwards' },
      );
      a.onfinish = done;
      a.oncancel = done;
    };

    /** fill(), press() and selectOption() do not move the mouse: show the cursor at the field. */
    const onType = safe((e) => {
      if (!visible) return;
      const el = e.composedPath ? e.composedPath()[0] : e.target;
      if (!(el instanceof HTMLElement)) return;
      const editable =
        el.isContentEditable ||
        /^(textarea|select)$/i.test(el.nodeName) ||
        (/^input$/i.test(el.nodeName) && !/^(checkbox|radio|button|submit|reset|image|file|range|color|hidden)$/i.test(el.type));
      if (!editable) return;
      const r = el.getBoundingClientRect();
      if (r.width < 2 || r.height < 2 || r.right <= 0 || r.bottom <= 0 || r.left >= window.innerWidth || r.top >= window.innerHeight) return;
      if (x >= r.left && x <= r.right && y >= r.top && y <= r.bottom) return;
      x = Math.round(r.left + Math.min(r.width * 0.75, r.width - 1));
      y = Math.round(r.top + r.height / 2);
      render();
    });

    const onHide = safe(() => {
      // Hands the position to the next same-origin document, which removes it before any page
      // script runs: the page and the test never see the key.
      if (isTop && visible) setItem.call(sessionStorage, KEY, `${x},${y}${lastPointer && `,${lastPointer}`}`);
    });

    const listen = () => {
      const o = { capture: true, passive: true };
      // Pointer events: preventDefault() on pointerdown suppresses the mouse events.
      for (const t of ['pointermove', 'pointerover', 'pointerdown', 'dragover']) window.addEventListener(t, onPointer, o);
      window.addEventListener('pointerout', onOut, o);
      for (const t of ['input', 'keydown']) window.addEventListener(t, onType, o);
      window.addEventListener('pagehide', onHide, o);
      window.addEventListener('toggle', onToggle, o);
    };
    const onToggle = safe((e) => {
      if (e.target !== host) raise();
    });

    // document.open()/write() (page.setContent) drops every node and listener but keeps the
    // observer, so each change of the document's or root's children re-installs what is missing.
    const observer = new MutationObserver(
      safe(() => {
        listen();
        attach();
      }),
    );
    observer.observe(document, { childList: true });
    // showModal() sets `open`.
    new MutationObserver(safe(raise)).observe(document, { attributes: true, attributeFilter: ['open'], subtree: true });
    listen();
    attach();
  } catch {
    /* no cursor in this document */
  }
}

/** Adds the overlay to one context; never rejects. */
async function addCursor(context) {
  try {
    const add = () => context.addInitScript({ content: `(${pageScript.toString()})();` });
    // Keeps the call out of the report's steps where Playwright offers that.
    if (typeof context._wrapApiCall === 'function') await context._wrapApiCall(add, { internal: true });
    else await add();
  } catch {
    /* recorded without a cursor */
  }
}

/** Replaces proto[name] with a version that awaits after(result) before returning the result. */
function wrap(proto, name, after) {
  const original = proto && proto[name];
  if (typeof original !== 'function' || original[PATCHED]) return;
  const wrapped = async function (...args) {
    const result = await original.apply(this, args);
    try {
      await after(result);
    } catch {
      /* never fail the caller */
    }
    return result;
  };
  wrapped[PATCHED] = true;
  proto[name] = wrapped;
}

/** Wraps the browser types of a Playwright module; browser.newPage() goes through newContext(). */
function patch(playwright) {
  // The Browser class is not exported: reach its prototype through the first browser.
  const onBrowser = (browser) => wrap(Object.getPrototypeOf(browser), 'newContext', addCursor);
  for (const name of ['chromium', 'firefox', 'webkit']) {
    const type = playwright && playwright[name];
    if (!type) continue;
    const proto = Object.getPrototypeOf(type);
    wrap(proto, 'launch', onBrowser);
    wrap(proto, 'connect', onBrowser);
    wrap(proto, 'launchPersistentContext', addCursor);
  }
}

/** Patches the Playwright that `repoDir` itself resolves (the one the runner uses). Never throws. */
function install(repoDir) {
  for (const id of ['@playwright/test', 'playwright/test', 'playwright']) {
    try {
      patch(require(require.resolve(id, { paths: [repoDir] })));
      return true;
    } catch {
      /* try the next package name */
    }
  }
  return false;
}

module.exports = { install, patch, pageScript };
