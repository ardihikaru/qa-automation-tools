// Searchable multi-select of feature codes: chips of the picked ones, a filter box, and a short
// scrollable list of checkboxes (touch friendly, no hover needed).
import { useId, useMemo, useState } from 'react';
import { Search, X } from 'lucide-react';
import { inputCls } from './styles';

export interface FeatureOption {
  code: string;
  name: string;
}

const SHOWN = 60;

export default function FeaturePicker({
  features,
  value,
  onChange,
  label = 'Features',
  disabled,
}: {
  /** Active features; null while loading. */
  features: FeatureOption[] | null;
  value: string[];
  onChange: (codes: string[]) => void;
  label?: string;
  disabled?: boolean;
}) {
  const [q, setQ] = useState('');
  const id = useId();
  const name = useMemo(() => new Map((features ?? []).map((f) => [f.code, f.name])), [features]);
  const hits = useMemo(() => {
    const t = q.trim().toLowerCase();
    const all = features ?? [];
    return t ? all.filter((f) => f.code.toLowerCase().includes(t) || f.name.toLowerCase().includes(t)) : all;
  }, [features, q]);
  const toggle = (c: string) => onChange(value.includes(c) ? value.filter((x) => x !== c) : [...value, c]);

  return (
    <fieldset className="min-w-0" disabled={disabled}>
      <legend className="block text-sm font-medium text-gray-700 mb-1">
        {label} <span className="font-normal text-gray-500">({value.length} picked)</span>
      </legend>
      {value.length > 0 && (
        <ul className="mb-2 flex flex-wrap gap-1.5" aria-label={`Picked ${label.toLowerCase()}`}>
          {value.map((c) => (
            <li key={c} className="badge bg-primary-50 text-primary-800 gap-1 max-w-full" title={name.get(c) ?? 'Not an active feature'}>
              <span className="font-mono">{c}</span>
              {name.get(c) && <span className="truncate max-w-[14rem]">{name.get(c)}</span>}
              <button type="button" className="inline-flex items-center justify-center min-h-6 min-w-6 -my-1 -mr-1" aria-label={`Remove ${c}`} onClick={() => toggle(c)}>
                <X className="w-3 h-3" aria-hidden="true" />
              </button>
            </li>
          ))}
        </ul>
      )}
      <label className="relative block">
        <Search className="w-4 h-4 text-gray-400 absolute left-2.5 top-1/2 -translate-y-1/2" aria-hidden="true" />
        <input value={q} onChange={(e) => setQ(e.target.value)} placeholder="Filter by code or name" aria-label={`Filter ${label.toLowerCase()}`} aria-controls={id} className={`${inputCls} w-full pl-8`} />
      </label>
      <div id={id} className="mt-1 max-h-48 overflow-y-auto rounded-lg border border-gray-200 bg-white">
        {features === null ? (
          <p className="px-3 py-2 text-sm text-gray-500">Loading features…</p>
        ) : hits.length === 0 ? (
          <p className="px-3 py-2 text-sm text-gray-500">{features.length === 0 ? 'No features yet.' : `No feature matches “${q}”.`}</p>
        ) : (
          <ul className="divide-y divide-gray-50">
            {hits.slice(0, SHOWN).map((f) => (
              <li key={f.code}>
                <label className="flex items-start gap-2 px-3 py-1.5 min-h-8 text-sm cursor-pointer hover:bg-gray-50">
                  <input type="checkbox" className="mt-0.5" checked={value.includes(f.code)} onChange={() => toggle(f.code)} />
                  <span className="font-mono text-xs text-gray-600 shrink-0 pt-px">{f.code}</span>
                  <span className="min-w-0 break-words text-gray-800">{f.name}</span>
                </label>
              </li>
            ))}
            {hits.length > SHOWN && <li className="px-3 py-1.5 text-xs text-gray-500">{hits.length - SHOWN} more: type to narrow the list.</li>}
          </ul>
        )}
      </div>
    </fieldset>
  );
}
