// "Language you type in" toggle of the knowledge edit forms, and the note that the other
// language follows on its own (KNOWLEDGE_TRANSLATION.md, KNOWLEDGE_AUTHORING.md).
import type { KbLang } from './lang';
import { AI_OFF_HINT, useAiEnabled } from '../../lib/ai';

export function LangToggle({ value, onChange, disabled }: { value: KbLang; onChange: (l: KbLang) => void; disabled?: boolean }) {
  const aiOn = useAiEnabled();
  return (
    <div role="group" aria-label="Language you type in" className="inline-flex items-center gap-2 shrink-0">
      <span className="text-xs text-gray-500 hidden sm:inline" aria-hidden="true">
        Typing in
      </span>
      <span className="inline-flex rounded-lg border border-gray-200 bg-white p-0.5">
        {(['en', 'id'] as const).map((l) => (
          <button
            key={l}
            type="button"
            aria-pressed={value === l}
            disabled={disabled || (l === 'id' && !aiOn)}
            title={l === 'id' && !aiOn ? AI_OFF_HINT : l === 'en' ? 'Typing in English' : 'Typing in Bahasa Indonesia (converted to English for the repo)'}
            onClick={() => onChange(l)}
            className={`rounded-md px-2.5 min-h-8 text-xs font-medium disabled:opacity-50 ${value === l ? 'bg-primary-50 text-primary-800' : 'text-gray-600 hover:text-gray-900'}`}
          >
            {l.toUpperCase()}
          </button>
        ))}
      </span>
    </div>
  );
}

export function TranslateHint({ className = '' }: { className?: string }) {
  const aiOn = useAiEnabled();
  return <p className={`text-xs text-gray-500 ${className}`}>{aiOn ? 'The other language is translated automatically.' : `${AI_OFF_HINT}: nothing is translated, so type in English.`}</p>;
}
