/**
 * The optional `env` param of a case_run (CONFIGURATION_AND_SECRETS.md 7.2): the product's runner
 * env stored, sealed, in the qa-tool database and sent with the run. The same limits as the
 * backend (ai-backend/internal/services/configstore/runnerenv.go). Error messages name variables,
 * never values (they become the job's error text).
 */
import { CaseError } from './caseFs';

export const MAX_ENV_VARS = 100;
export const MAX_ENV_VALUE_BYTES = 4 * 1024;
export const MAX_ENV_TOTAL_BYTES = 32 * 1024;

const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,99}$/;
const RESERVED = new Set([
  'PATH',
  'HOME',
  'NODE_OPTIONS',
  'LD_PRELOAD',
  'LD_LIBRARY_PATH',
  'PLAYWRIGHT_JSON_OUTPUT_NAME',
  'VENDOR_E2E_RUN',
  'TEST_ENV',
  'QA_NAV_OUTPUT',
]);
// A line break is allowed (a PEM key); any other control character is not.
// eslint-disable-next-line no-control-regex
const BAD_CHARS = /[\u0000-\u0009\u000b-\u001f\u007f]/;

/** Validates `params.env`; returns a fresh plain object (no prototype keys). */
export function parseRunEnv(v: unknown): Record<string, string> {
  if (!v || typeof v !== 'object' || Array.isArray(v)) throw new CaseError('params.env must be an object of strings');
  const entries = Object.entries(v as Record<string, unknown>);
  if (entries.length > MAX_ENV_VARS) throw new CaseError(`params.env has more than ${MAX_ENV_VARS} variables`);
  const out: Record<string, string> = Object.create(null);
  let total = 0;
  for (const [name, value] of entries) {
    if (!ENV_NAME_RE.test(name) || name.startsWith('__')) throw new CaseError('params.env has an invalid variable name');
    const up = name.toUpperCase();
    if (RESERVED.has(up) || up.startsWith('BRAIN_TOWN_')) throw new CaseError(`params.env: ${name} is reserved by the executor`);
    if (typeof value !== 'string') throw new CaseError(`params.env: ${name} must be a string`);
    const bytes = Buffer.byteLength(value, 'utf8');
    if (bytes > MAX_ENV_VALUE_BYTES) throw new CaseError(`params.env: ${name} is longer than ${MAX_ENV_VALUE_BYTES} bytes`);
    if (BAD_CHARS.test(value)) throw new CaseError(`params.env: ${name} contains a control character`);
    total += bytes;
    out[name] = value;
  }
  if (total > MAX_ENV_TOTAL_BYTES) throw new CaseError(`params.env values exceed ${MAX_ENV_TOTAL_BYTES} bytes together`);
  return { ...out };
}

/** Values to mask: each value, and each line of a multi-line value (redaction works per line). */
export function runEnvSecretSources(env: Record<string, string>): Record<string, string> {
  const out: Record<string, string> = {};
  let i = 0;
  for (const v of Object.values(env)) {
    out[`v${i++}`] = v;
    if (v.includes('\n')) for (const line of v.split('\n')) out[`v${i++}`] = line.trim();
  }
  return out;
}
