// One-click editing of a local draft (story or test case) from wherever it is listed: the
// test case table, the entity page, or an `?edit=1` link. It loads what the draft dialog
// needs (the entity, enums, epics and, for a story, the feature list) only when opened, so a
// table of drafts costs nothing until someone clicks Edit.
import { ReactNode, useEffect, useState } from 'react';
import { createPortal } from 'react-dom';
import { Loader2, Plus } from 'lucide-react';
import { EntityDetail, Enums, Epic, StoryDetail, TestCaseDetail, errorText, getEntity, getSummary, getTree, isAbort, listEpics } from './api';
import DraftModal, { DraftKind } from './DraftModal';
import Modal from '../../components/Modal';

const iconBtn = 'p-1.5 min-h-8 min-w-8 inline-flex items-center justify-center rounded shrink-0 text-gray-400 hover:text-primary-600 focus-visible:text-primary-600';
const textBtn = 'btn btn-secondary text-sm inline-flex items-center gap-1.5 min-h-8';

interface Loaded {
  entity: StoryDetail | TestCaseDetail;
  enums: Enums;
  epics: Epic[];
  features: { code: string; name: string }[] | null;
}

async function loadAll(pid: number, kind: DraftKind, code: string, known: StoryDetail | TestCaseDetail | undefined, signal: AbortSignal): Promise<Loaded> {
  const [entity, summary, epics] = await Promise.all([
    known ? Promise.resolve(known) : getEntity<StoryDetail | TestCaseDetail>(pid, kind, code, signal),
    getSummary(pid, signal),
    listEpics(pid, false, signal),
  ]);
  let features: Loaded['features'] = null;
  if (kind === 'story') {
    const t = await getTree(pid, false, signal);
    features = t.parts
      .flatMap((p) => p.modules.flatMap((m) => [...m.features_without_submodule, ...m.submodules.flatMap((s) => s.features)]))
      .filter((f) => !f.removed_at)
      .map((f) => ({ code: f.code, name: f.name }));
  }
  return { entity, enums: summary.enums, epics, features };
}

/** The draft dialog for `code`, loading its data first. Renders in a portal. */
export function DraftEditDialog({ pid, kind, code, entity, onClose, onSaved }: { pid: number; kind: DraftKind; code: string; entity?: StoryDetail | TestCaseDetail; onClose: () => void; onSaved?: (e: EntityDetail) => void }) {
  const [data, setData] = useState<Loaded | null>(null);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const ac = new AbortController();
    loadAll(pid, kind, code, entity, ac.signal)
      .then((d) => {
        if (ac.signal.aborted) return;
        if (d.entity.origin !== 'local') setError(`${code} is not a local draft. Edit it from its page instead.`);
        else setData(d);
      })
      .catch((e) => !ac.signal.aborted && !isAbort(e) && setError(errorText(e, `Could not load ${code}`)));
    return () => ac.abort();
    // The entity object may be re-created by a parent reload; the code is what matters.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pid, kind, code]);

  let body: ReactNode;
  if (data) {
    body = (
      <DraftModal
        pid={pid}
        kind={kind}
        existing={data.entity}
        enums={data.enums}
        epics={data.epics}
        features={data.features}
        onClose={onClose}
        onSaved={(e) => {
          onClose();
          onSaved?.(e);
        }}
      />
    );
  } else {
    body = (
      <Modal title={`Edit ${code}`} onClose={onClose}>
        {error ? (
          <div className="space-y-4">
            <p role="alert" className="text-sm text-red-700">
              {error}
            </p>
            <div className="flex justify-end">
              <button type="button" className="btn btn-secondary text-sm" onClick={onClose}>
                Close
              </button>
            </div>
          </div>
        ) : (
          <p role="status" className="flex items-center gap-2 text-sm text-gray-600">
            <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" /> Loading {code}…
          </p>
        )}
      </Modal>
    );
  }
  return createPortal(body, document.body);
}

/** An Edit button that opens the draft dialog in place. Icon only unless `text` is given. */
export function DraftEditAction({
  pid,
  kind,
  code,
  entity,
  label,
  icon,
  text,
  autoOpen = false,
  shortcut = false,
  onSaved,
}: {
  pid: number;
  kind: DraftKind;
  code: string;
  entity?: StoryDetail | TestCaseDetail;
  label: string;
  icon: ReactNode;
  text?: string;
  /** Open on mount (an `?edit=1` link). */
  autoOpen?: boolean;
  /** The page's main edit button: the `e` key clicks it. */
  shortcut?: boolean;
  onSaved?: (e: EntityDetail) => void;
}) {
  const [open, setOpen] = useState(autoOpen);
  return (
    <>
      <button type="button" data-edit-shortcut={shortcut || undefined} className={text ? textBtn : iconBtn} aria-label={text ? undefined : label} title={label} onClick={() => setOpen(true)}>
        {icon}
        {text}
      </button>
      {open && <DraftEditDialog pid={pid} kind={kind} code={code} entity={entity} onClose={() => setOpen(false)} onSaved={onSaved} />}
    </>
  );
}

/** The draft dialog for a new test case of one story: epic and story are filled in. */
function NewCaseDialog({ pid, epic, story, onClose, onSaved }: { pid: number; epic: string; story: string; onClose: () => void; onSaved: (e: EntityDetail) => void }) {
  const [data, setData] = useState<{ enums: Enums; epics: Epic[] } | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    const ac = new AbortController();
    Promise.all([getSummary(pid, ac.signal), listEpics(pid, false, ac.signal)])
      .then(([s, epics]) => !ac.signal.aborted && setData({ enums: s.enums, epics }))
      .catch((e) => !ac.signal.aborted && !isAbort(e) && setError(errorText(e, 'Could not load the form')));
    return () => ac.abort();
  }, [pid]);
  return createPortal(
    data ? (
      <DraftModal pid={pid} kind="test_case" preset={{ epic, story }} enums={data.enums} epics={data.epics} features={null} onClose={onClose} onSaved={onSaved} />
    ) : (
      <Modal title={`New test case for ${story}`} onClose={onClose}>
        {error ? (
          <p role="alert" className="text-sm text-red-700">
            {error}
          </p>
        ) : (
          <p role="status" className="flex items-center gap-2 text-sm text-gray-600">
            <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" /> Loading…
          </p>
        )}
      </Modal>
    ),
    document.body,
  );
}

/** "Add test case" on a story: creates a local draft case linked to it. */
export function NewCaseAction({ pid, epic, story, onSaved }: { pid: number; epic: string; story: string; onSaved: (e: EntityDetail) => void }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" className={textBtn} title={`Write a test case draft for ${story}`} onClick={() => setOpen(true)}>
        <Plus className="w-4 h-4" aria-hidden="true" /> Add test case
      </button>
      {open && (
        <NewCaseDialog
          pid={pid}
          epic={epic}
          story={story}
          onClose={() => setOpen(false)}
          onSaved={(e) => {
            setOpen(false);
            onSaved(e);
          }}
        />
      )}
    </>
  );
}
