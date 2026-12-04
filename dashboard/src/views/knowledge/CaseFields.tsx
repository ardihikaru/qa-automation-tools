// The Polarity, Level, Priority and Status selects of a test case form (the draft dialog and the
// catalog edit dialog), each with an "i" popover that explains every value, so nobody has to
// remember what P1 or `manual-only` means. The values themselves never change; options only get
// a short name after them (e.g. "P0 · Critical").
import { useId } from 'react';
import InfoTip from '../../components/InfoTip';
import { selectCls } from './styles';

type CaseField = 'polarity' | 'level' | 'priority' | 'status';

interface Help {
  label: string;
  intro: string;
  /** value → [short name shown in the option (optional), explanation]. */
  values: Record<string, [string, string]>;
  outro?: string;
}

const CASE_FIELD_HELP: Record<CaseField, Help> = {
  polarity: {
    label: 'Polarity',
    intro: 'Which path of the story the case checks.',
    values: {
      '+': ['Positive', 'The happy path: valid input or a permitted action, and the system does what it should.'],
      '-': ['Negative', 'The unhappy path: invalid input, missing data or a forbidden action, and the system must refuse it or handle it cleanly (clear error, nothing saved).'],
    },
    outro: 'A story usually needs both: at least one + case and the − cases that matter.',
  },
  level: {
    label: 'Level',
    intro: 'Where the case is tested, which decides how it is automated.',
    values: {
      API: ['', 'Backend behaviour through a REST endpoint: request in, status and body out. No browser.'],
      GQL: ['', 'Backend behaviour through a GraphQL query or mutation. No browser.'],
      WEB: ['', 'One screen of the web app in a browser: what the user sees and clicks.'],
      E2E: ['', 'A whole journey across several screens or systems, end to end.'],
      MOB: ['', 'The mobile app. Listed and counted, but never run here: the executor has no device.'],
    },
  },
  priority: {
    label: 'Priority',
    intro: 'How much it hurts when this case fails. Higher priority is automated and run first.',
    values: {
      P0: ['Critical', 'The critical path. If it fails, users cannot do the core job (log in, register a patient, save a record) and the release stops.'],
      P1: ['High', 'An important feature. A failure hurts many users or the data, but there is a workaround or the core job still works.'],
      P2: ['Medium', 'Normal functionality with moderate impact. The default for most cases.'],
      P3: ['Low', 'Minor: rare edge cases, cosmetic or text issues, nice-to-have checks.'],
    },
  },
  status: {
    label: 'Status',
    intro: 'Where the case stands in automation.',
    values: {
      planned: ['', 'Written but not automated yet. Planned cases with no reason and no spec are the ones picked for automation.'],
      automated: ['', 'Has a Playwright spec that runs it. Needs at least one spec path.'],
      blocked: ['', 'Cannot be automated for now (a defect, missing test data or environment). Needs a reason.'],
      'manual-only': ['', 'Stays a manual test, for example it needs a person, hardware or a third party. Needs a reason.'],
      wont: ['', 'Will not be tested: not needed, unsafe, or covered by another case. Needs a reason.'],
    },
  },
};

const labelCls = 'text-sm font-medium text-gray-700';

function FieldTip({ field }: { field: CaseField }) {
  const h = CASE_FIELD_HELP[field];
  return (
    <InfoTip label={`What the ${h.label.toLowerCase()} values mean`} title={h.label} className="-my-1.5">
      <p className="text-[13px] text-gray-700">{h.intro}</p>
      <dl className="space-y-1.5">
        {Object.entries(h.values).map(([v, [name, text]]) => (
          <div key={v} className="grid grid-cols-[4.75rem_1fr] gap-x-2">
            <dt className="font-mono text-[12px] font-semibold text-gray-900 whitespace-nowrap">
              {v === '-' ? '−' : v}
              {name && <span className="block font-sans text-[11px] font-normal text-gray-500">{name}</span>}
            </dt>
            <dd className="text-[13px] text-gray-700">{text}</dd>
          </div>
        ))}
      </dl>
      {h.outro && <p className="text-[12px] text-gray-500">{h.outro}</p>}
    </InfoTip>
  );
}

/** Option text: the value, then its short name when it has one ("P0 · Critical"). */
const optionText = (field: CaseField, v: string) => {
  const name = CASE_FIELD_HELP[field].values[v]?.[0];
  return name ? `${v === '-' ? '−' : v} · ${name}` : v;
};

function FieldSelect({ field, value, onChange, options, keepUnknown }: { field: CaseField; value: string; onChange: (v: string) => void; options: string[]; keepUnknown?: boolean }) {
  const id = useId();
  return (
    <div>
      <div className="mb-1 flex items-center gap-0.5">
        <label htmlFor={id} className={labelCls}>
          {CASE_FIELD_HELP[field].label}
        </label>
        <FieldTip field={field} />
      </div>
      <select id={id} value={value} onChange={(e) => onChange(e.target.value)} className={`${selectCls} w-full`}>
        {keepUnknown && !options.includes(value) && <option value={value}>{value}</option>}
        {options.map((o) => (
          <option key={o} value={o}>
            {optionText(field, o)}
          </option>
        ))}
      </select>
    </div>
  );
}

interface CaseFieldValue {
  value: string;
  set: (v: string) => void;
  options: string[];
}

/** The four selects in a row (two on narrow screens). `keepUnknown` keeps a value outside the list selectable (synced rows). */
export default function CaseFields({ fields, keepUnknown }: { fields: Record<CaseField, CaseFieldValue>; keepUnknown?: boolean }) {
  return (
    <div className="grid gap-3 grid-cols-2 sm:grid-cols-4">
      {(['polarity', 'level', 'priority', 'status'] as CaseField[]).map((f) => (
        <FieldSelect key={f} field={f} value={fields[f].value} onChange={fields[f].set} options={fields[f].options} keepUnknown={keepUnknown} />
      ))}
    </div>
  );
}
