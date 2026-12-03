import { InputHTMLAttributes, forwardRef, useState } from 'react';
import { Eye, EyeOff } from 'lucide-react';

interface SecretFieldProps extends Omit<InputHTMLAttributes<HTMLInputElement>, 'type' | 'onChange' | 'value'> {
  value: string;
  onChange: (v: string) => void;
  /** Accessible name of the input (also used for the reveal toggle's label). */
  label: string;
  invalid?: boolean;
}

// Masked input for a secret being typed (CONFIGURATION_AND_SECRETS.md 8.5). The reveal toggle shows
// only what is being typed: a stored secret is never sent to the browser, so there is nothing else
// to reveal. Autocomplete and spell checking are off so the value is not kept by the browser.
const SecretField = forwardRef<HTMLInputElement, SecretFieldProps>(function SecretField({ value, onChange, label, invalid, className = '', ...rest }, ref) {
  const [shown, setShown] = useState(false);
  return (
    <div className={`relative flex-1 min-w-0 ${className}`}>
      <input
        {...rest}
        ref={ref}
        type={shown ? 'text' : 'password'}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        aria-label={label}
        aria-invalid={invalid || undefined}
        autoComplete="new-password"
        spellCheck={false}
        autoCapitalize="off"
        autoCorrect="off"
        className={`w-full h-9 pl-3 pr-10 border rounded-lg text-sm font-mono focus:outline-none focus:ring-2 focus:ring-primary-500 focus:border-transparent ${
          invalid ? 'border-red-400' : 'border-gray-300'
        }`}
      />
      <button
        type="button"
        onClick={() => setShown((s) => !s)}
        aria-label={shown ? `Hide ${label}` : `Show ${label}`}
        aria-pressed={shown}
        className="absolute inset-y-0 right-0 w-9 inline-flex items-center justify-center text-gray-500 hover:text-gray-800 rounded-r-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
      >
        {shown ? <EyeOff className="w-4 h-4" aria-hidden="true" /> : <Eye className="w-4 h-4" aria-hidden="true" />}
      </button>
    </div>
  );
});

export default SecretField;
