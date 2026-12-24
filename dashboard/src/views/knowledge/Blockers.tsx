// What stops a test case from being automated: chips (list), full list and editor (page).
import { useState } from 'react';
import { Plus, X } from 'lucide-react';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { AutomationReview, CaseBlocker, BlockerKind, errorText, putAutomationReview } from './api';
import { inputCls, selectCls } from './styles';
import { formatInZone, useSystemTimezone } from '../../lib/time';

const RED = 'bg-red-100 text-red-800';
const AMBER = 'bg-amber-100 text-amber-900';
const GRAY = 'bg-gray-100 text-gray-700';

/** Label, chip colour and meaning of each kind. Red: a person must decide or repair something first. */
export const BLOCKER_KINDS: Record<BlockerKind, { label: string; cls: string; hint: string }> = {
  role: { label: 'Role', cls: AMBER, hint: 'Needs a test login that does not exist' },
  credential: { label: 'Credential', cls: AMBER, hint: 'Needs a key or token the server does not have' },
  data: { label: 'Test data', cls: AMBER, hint: 'Needs staging data a test cannot create or find' },
  not_deployed: { label: 'Not deployed', cls: AMBER, hint: 'The feature is not on staging' },
  dependency: { label: 'Dependency', cls: AMBER, hint: 'Needs another case that is itself blocked' },
  unsafe: { label: 'Unsafe', cls: RED, hint: 'Would change shared staging in a way it cannot undo' },
  defect: { label: 'Defect', cls: RED, hint: 'A known defect makes it fail' },
  decision: { label: 'Decision', cls: RED, hint: 'Waits for a decision by a person' },
  unclear: { label: 'Unclear', cls: RED, hint: 'The scenario has no checkable expected result' },
  external: { label: 'External', cls: GRAY, hint: 'Needs a real third party' },
  environment: { label: 'Environment', cls: GRAY, hint: 'Needs a service or setup staging does not offer' },
  tooling: { label: 'Tooling', cls: GRAY, hint: 'The test framework cannot do it' },
};
const KINDS = Object.keys(BLOCKER_KINDS) as BlockerKind[];

export const BLOCKER_FILTERS: [string, string][] = [
  ['', 'Blockers: all'],
  ['any', 'Has a blocker'],
  ['none', 'No blocker (ready)'],
  ['unreviewed', 'Not reviewed yet'],
  ...KINDS.map((k): [string, string] => [k, `Blocker: ${BLOCKER_KINDS[k].label}`]),
];

const kindOf = (k: string) => BLOCKER_KINDS[k as BlockerKind] ?? { label: k, cls: GRAY, hint: '' };

export function BlockerChip({ b }: { b: CaseBlocker }) {
  const k = kindOf(b.kind);
  return (
    <span className={`badge max-w-full ${k.cls}`} title={b.detail}>
      <span className="truncate">{b.ref ? `${k.label}: ${b.ref}` : k.label}</span>
    </span>
  );
}

/** The chips of one row. Same kind and ref collapse into one chip that carries every detail. */
export function BlockerChips({ review, automated }: { review: AutomationReview | null | undefined; automated: boolean }) {
  if (automated) return <span className="text-gray-400">—</span>;
  if (!review) return <span className="text-xs text-gray-500">Not reviewed</span>;
  const merged = new Map<string, CaseBlocker>();
  for (const b of review.blockers) {
    const key = `${b.kind}:${b.ref}`;
    const cur = merged.get(key);
    merged.set(key, cur ? { ...cur, detail: `${cur.detail}\n${b.detail}` } : b);
  }
  return (
    <span className="flex flex-wrap items-center gap-1 min-w-0">
      {merged.size === 0 && <span className="badge badge-success whitespace-nowrap">Ready</span>}
      {[...merged.entries()].map(([k, b]) => (
        <BlockerChip key={k} b={b} />
      ))}
      {review.stale && (
        <span className="text-[11px] text-gray-500" title="The scenario changed after this review">
          outdated
        </span>
      )}
    </span>
  );
}

interface Props {
  pid: number;
  code: string;
  initial: AutomationReview | null | undefined;
  canWrite: boolean;
}

/** Test case page: every blocker with its detail; writers add and remove them. */
export default function BlockersControl({ pid, code, initial, canWrite }: Props) {
  const tz = useSystemTimezone();
  const toast = useToast();
  const [review, setReview] = useState<AutomationReview | null>(initial ?? null);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [kind, setKind] = useState<BlockerKind>('role');
  const [ref, setRef] = useState('');
  const [detail, setDetail] = useState('');
  const list = review?.blockers ?? [];

  const save = async (what: string, next: CaseBlocker[], done?: () => void) => {
    if (busy) return;
    setBusy(what);
    setError(null);
    try {
      setReview(await putAutomationReview(pid, code, next));
      done?.();
      toast.success(`Blockers of ${code} saved.`);
    } catch (e) {
      const m = errorText(e, 'Could not save the blockers');
      setError(m);
      toast.error(m);
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="space-y-3">
      <div className="rounded-lg border border-gray-200 bg-white px-4 py-3 text-sm space-y-2">
        {!review && <p className="text-gray-600">Not reviewed yet.</p>}
        {review && list.length === 0 && <p className="text-gray-800">Nothing blocks this test case. It is ready to automate.</p>}
        {list.length > 0 && (
          <ul className="space-y-2">
            {list.map((b, i) => (
              <li key={`${b.kind}:${b.ref}:${b.detail}`} className="flex items-start gap-2 min-w-0">
                <span className="shrink-0 max-w-[14rem]" title={kindOf(b.kind).hint}>
                  <BlockerChip b={b} />
                </span>
                <p className="min-w-0 flex-1 text-gray-800 break-words [overflow-wrap:anywhere]">{b.detail}</p>
                {canWrite && (
                  <SubmitButton
                    loading={busy === `rm${i}`}
                    disabled={busy !== null}
                    onClick={() => save(`rm${i}`, list.filter((_, j) => j !== i))}
                    aria-label={`Remove blocker ${kindOf(b.kind).label}: ${b.detail}`}
                    className="h-7 px-1.5 rounded text-gray-500 hover:bg-gray-100 hover:text-gray-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
                  >
                    <X className="w-4 h-4" aria-hidden="true" />
                  </SubmitButton>
                )}
              </li>
            ))}
          </ul>
        )}
        {review && (
          <p className="text-xs text-gray-500">
            Reviewed by {review.reviewed_by_name || 'Unknown'}{' '}
            <time dateTime={review.reviewed_at} className="tabular-nums">
              {formatInZone(review.reviewed_at, tz)}
            </time>
            {review.stale && '. The scenario changed since then, so check this again.'}
          </p>
        )}
      </div>

      {canWrite && (
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            void save('add', [...list, { kind, ref: ref.trim(), detail: detail.trim() }], () => {
              setRef('');
              setDetail('');
            });
          }}
        >
          <select value={kind} onChange={(e) => setKind(e.target.value as BlockerKind)} aria-label="Blocker type" className={selectCls}>
            {KINDS.map((k) => (
              <option key={k} value={k}>
                {BLOCKER_KINDS[k].label}
              </option>
            ))}
          </select>
          <input value={ref} onChange={(e) => setRef(e.target.value)} maxLength={100} placeholder="Role, PR or defect (optional)" aria-label="Reference" className={`${inputCls} w-56 max-w-full`} />
          <input value={detail} onChange={(e) => setDetail(e.target.value)} maxLength={300} required placeholder="What is missing" aria-label="Detail" className={`${inputCls} flex-1 min-w-[14rem]`} />
          <SubmitButton type="submit" loading={busy === 'add'} loadingLabel="Saving…" disabled={busy !== null || !detail.trim()} className="btn btn-secondary h-8 px-3 text-sm gap-1.5">
            <Plus className="w-4 h-4" aria-hidden="true" /> Add blocker
          </SubmitButton>
          {!review && (
            <SubmitButton loading={busy === 'none'} loadingLabel="Saving…" disabled={busy !== null} onClick={() => save('none', [])} className="btn btn-secondary h-8 px-3 text-sm">
              Nothing blocks it
            </SubmitButton>
          )}
        </form>
      )}
      {error && (
        <p role="alert" className="text-sm text-red-700 break-words">
          {error}
        </p>
      )}
    </div>
  );
}
