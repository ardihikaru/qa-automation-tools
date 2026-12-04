// Searchable multi-select of feature codes: chips of the picked ones, and a dropdown (SearchSelect
// in multi mode) with a search box and a checkbox row per feature (touch friendly, no hover needed).
import { useMemo } from 'react';
import { X } from 'lucide-react';
import SearchSelect from '../../components/SearchSelect';
import { codeNameOptions } from './pickerOptions';

export interface FeatureOption {
  code: string;
  name: string;
}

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
  const name = useMemo(() => new Map((features ?? []).map((f) => [f.code, f.name])), [features]);
  const options = useMemo(() => (features ? codeNameOptions(features) : null), [features]);
  const remove = (c: string) => onChange(value.filter((x) => x !== c));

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
              <button type="button" className="inline-flex items-center justify-center min-h-6 min-w-6 -my-1 -mr-1" aria-label={`Remove ${c}`} onClick={() => remove(c)}>
                <X className="w-3 h-3" aria-hidden="true" />
              </button>
            </li>
          ))}
        </ul>
      )}
      <SearchSelect
        multiple
        aria-label={label}
        options={options}
        value={value}
        onChange={onChange}
        disabled={disabled}
        placeholder={value.length ? `Add or remove ${label.toLowerCase()}…` : `Pick ${label.toLowerCase()}…`}
        searchPlaceholder="Filter by code or name"
        loadingText="Loading features…"
        emptyText={(q) => (q ? `No feature matches “${q}”.` : 'No features yet.')}
      />
    </fieldset>
  );
}
