// Option builders for SearchSelect (components/SearchSelect.tsx) in the knowledge views, so every
// epic, story, feature and module picker shows the same "code + title" rows.
import type { SelectOption } from '../../components/SearchSelect';
import type { Epic } from './api';

/** Story and scenario texts may hold `<br>`: one line for a picker row. */
export const flatText = (s: string | null | undefined) => (s ?? '').replace(/<br\s*\/?>/gi, ' ').replace(/\s+/g, ' ').trim();

/** Every epic picker: code chip, the title (or "Untitled epic"), and its test case count when known. */
export function epicOptions(epics: Epic[]): SelectOption[] {
  return epics.map((e) => ({
    value: e.code,
    code: e.code,
    label: e.title?.trim() || 'Untitled epic',
    hint: e.test_cases !== undefined ? `${e.test_cases} test case${e.test_cases === 1 ? '' : 's'}` : undefined,
  }));
}

/** Stories: code chip plus the flattened story text. */
export function storyOptions(stories: { code: string; text: string }[]): SelectOption[] {
  return stories.map((s) => ({ value: s.code, code: s.code, label: flatText(s.text) || 'No text' }));
}

/** Features or modules: code chip plus name. */
export function codeNameOptions(items: { code: string; name: string }[]): SelectOption[] {
  return items.map((x) => ({ value: x.code, code: x.code, label: x.name?.trim() || x.code }));
}

/** A value that is not in the list (removed since) still shows as an option. */
export function withCurrent(opts: SelectOption[] | null, value: string): SelectOption[] | null {
  if (!opts || !value || opts.some((o) => o.value === value)) return opts;
  return [{ value, code: value, label: 'Not in the active list', hint: 'Current value' }, ...opts];
}
