// Configuration and secrets (docs/designs/CONFIGURATION_AND_SECRETS.md). Types mirror
// ai-backend/internal/api/config_admin.go and runner_env.go; the server is the authority and
// never returns a secret value.
import { api } from '../products/api';
import type { AuthUser } from '../../auth/api';

export type Source = 'app' | 'env' | 'unset';

export interface ConfigKey {
  key: string;
  label: string;
  help: string;
  placeholder: string;
  secret: boolean;
  allow_empty: boolean;
  /** A git host token row: the host it authenticates. */
  host?: string;
  /** A token of a host that is no longer listed (Clear only). */
  orphan?: boolean;
  source: Source;
  set: boolean;
  length_class?: 'short' | 'medium' | 'long';
  /** Non-secret keys only. */
  value: string | null;
  updated_by?: string;
  updated_at?: string;
  pending: boolean;
  error?: string;
}

export interface ConfigGroup {
  id: 'gaos' | 'git' | 'ai' | 'executor' | 'objectstore' | string;
  label: string;
  status: string;
  keys: ConfigKey[];
}

export interface ConfigResponse {
  storage_enabled: boolean;
  storage_reason: string;
  key_id: string;
  boot_id: string;
  booted_at?: string;
  pending_restart: number;
  pending: { key: string; label: string }[];
  can_edit: boolean;
  can_restart: boolean;
  read_only_reason: '' | 'impersonating' | 'role' | 'storage_disabled' | string;
  groups: ConfigGroup[];
}

export interface TestResult {
  ok: boolean;
  message: string;
}

export interface ActiveJob {
  id: string;
  type: string;
  status: string;
  product_id?: number;
  case_code?: string;
  started_at?: string;
}

export interface RestartPreview {
  boot_id: string;
  pending: { key: string; label: string }[];
  active_jobs: ActiveJob[];
  restarting: boolean;
  available: boolean;
}

export interface AuditEntry {
  id: number;
  at: string;
  actor_name: string;
  scope: string;
  k: string;
  action: 'set' | 'clear' | 'restart' | 'import';
  ip: string;
}

export const getConfig = (signal?: AbortSignal) => api<ConfigResponse>('/api/config', { signal });
export const putConfig = (key: string, value: string) =>
  api<ConfigResponse>(`/api/config/${encodeURIComponent(key)}`, { method: 'PUT', body: JSON.stringify({ value }) });
export const clearConfig = (key: string) => api<ConfigResponse>(`/api/config/${encodeURIComponent(key)}`, { method: 'DELETE' });
export const testConfig = (group: string, values: Record<string, string>, host?: string) =>
  api<TestResult>(`/api/config/test/${encodeURIComponent(group)}`, { method: 'POST', body: JSON.stringify(host ? { values, host } : { values }) });
export const getAudit = (scope: string, signal?: AbortSignal) =>
  api<{ entries: AuditEntry[] }>(`/api/config/audit?limit=200${scope ? `&scope=${encodeURIComponent(scope)}` : ''}`, { signal });
export const getRestartPreview = (signal?: AbortSignal) => api<RestartPreview>('/api/admin/restart/preview', { signal });
export const restartServer = (force: boolean) =>
  api<{ boot_id: string; active_jobs: number; pending: number }>('/api/admin/restart', { method: 'POST', body: JSON.stringify({ confirm: 'restart', force }) });

/** Groups with a test button (objectstore has none; git is tested per host). */
export const TESTABLE_GROUPS = new Set(['gaos', 'ai', 'executor']);

/** Admin and DevOps see the configuration (effective role; the server checks too). */
export const canSeeConfig = (u: AuthUser | null) => !!u && ['Admin', 'DevOps'].includes(u.role);

// ---- client-side validation (mirrors configstore/registry.go; the server stays the authority) ----

const URL_KEYS = new Set(['GAOS_API_URL', 'GAOS_WEB_URL', 'AI_MANAGER_URL', 'PLAYWRIGHT_EXECUTOR_URL']);
const HOST_RE = /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$/;
const MIN_NO_SPACE: Record<string, number> = { RESULTS_INGEST_TOKEN: 32, GH_TOKEN: 20, PLAYWRIGHT_EXECUTOR_TOKEN: 16 };
const MIN_LEN: Record<string, number> = { AI_MANAGER_SECRET_KEY: 8, MINIO_ACCESS_KEY: 3, MINIO_SECRET_KEY: 8 };

export function hostProblem(h: string): string | null {
  return HOST_RE.test(h) ? null : `"${h}" is not a plain hostname (no scheme, port or path)`;
}

/** A message for an invalid candidate, or null. Secret values are never quoted. */
export function valueProblem(k: ConfigKey, raw: string): string | null {
  const v = raw.trim();
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(v)) return 'Must not contain line breaks or control characters.';
  if (v.length > 4096) return 'At most 4096 characters.';
  if (!v) return k.allow_empty ? null : 'Required. Use Clear to go back to the deploy env value.';
  const key = k.key;
  if (URL_KEYS.has(key)) {
    try {
      const u = new URL(v);
      if (!['http:', 'https:'].includes(u.protocol) || !u.hostname) return 'Must be an http(s) URL.';
      if (u.username || u.password || u.search || u.hash) return 'Must not carry a user, a password, a query or a fragment.';
    } catch {
      return 'Must be an http(s) URL.';
    }
  }
  if (key === 'GAOS_API_TOKEN' || key === 'GAOS_INBOUND_TOKEN') {
    if (!v.startsWith('gaos_') || v.length < 37 || /\s/.test(v)) return 'Must start with gaos_ and have at least 37 characters.';
  }
  if (MIN_NO_SPACE[key] && (v.length < MIN_NO_SPACE[key] || /\s/.test(v))) return `Must have at least ${MIN_NO_SPACE[key]} characters and no spaces.`;
  if (MIN_LEN[key] && v.length < MIN_LEN[key]) return `Must have at least ${MIN_LEN[key]} characters.`;
  if (k.host && (v.length < 8 || /\s/.test(v))) return 'Must have at least 8 characters and no spaces.';
  if (key === 'QA_SPEC_AUTO_MERGE' && v !== 'on' && v !== 'off') return 'Must be on or off.';
  if (key === 'QA_GIT_HOSTS') {
    for (const h of v.split(',').map((x) => x.trim().toLowerCase()).filter(Boolean)) {
      const p = hostProblem(h);
      if (p) return p;
    }
  }
  if (key === 'REPO_POOL_ALLOWED_OWNERS' && v.split(',').some((o) => o.trim() && !/^[A-Za-z0-9][A-Za-z0-9-]{0,38}$/.test(o.trim()))) return 'Must be comma-separated GitHub owner names.';
  if ((key === 'AI_MANAGER_MODEL' || key === 'AI_TRANSLATION_MODEL') && !/^[A-Za-z0-9._:/-]{0,100}$/.test(v)) return 'Letters, digits and . _ : / - only.';
  if (key === 'MINIO_ENDPOINT' && (/:\/\/|[/ ]/.test(v) || !/^[^:]+:\d+$/.test(v))) return 'Must be host:port without a scheme or path.';
  if (key === 'MINIO_BUCKET' && !/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(v)) return '3 to 63 lower-case letters, digits, dots or hyphens.';
  if (key === 'AI_MANAGER_LOGIN_ID' && v.length > 100) return 'At most 100 characters.';
  return null;
}

// ---- runner env (section 7) ----

export interface RunnerVar {
  name: string;
  secret: boolean;
  set: boolean;
  value: string | null;
}

export interface RunnerEnvResponse {
  stored: boolean;
  storage_enabled: boolean;
  can_edit: boolean;
  read_only_reason: string;
  env_file: string;
  updated_by?: string;
  updated_at?: string;
  error?: string;
  vars: RunnerVar[];
  imported?: string[];
  bad_lines?: number[];
}

export interface RunnerVarIn {
  name: string;
  secret: boolean;
  /** Omitted = keep the stored value. */
  value?: string;
}

const runnerBase = (pid: number) => `/api/products/${pid}/runner-env`;
export const getRunnerEnv = (pid: number, signal?: AbortSignal) => api<RunnerEnvResponse>(runnerBase(pid), { signal });
export const putRunnerEnv = (pid: number, vars: RunnerVarIn[]) => api<RunnerEnvResponse>(runnerBase(pid), { method: 'PUT', body: JSON.stringify({ vars }) });
export const importRunnerEnv = (pid: number, text: string, mode: 'merge' | 'replace') =>
  api<RunnerEnvResponse>(`${runnerBase(pid)}/import`, { method: 'POST', body: JSON.stringify({ text, mode }) });

export const ENV_NAME_RE = /^[A-Za-z_][A-Za-z0-9_]{0,99}$/;
const RESERVED = new Set(['PATH', 'HOME', 'NODE_OPTIONS', 'LD_PRELOAD', 'LD_LIBRARY_PATH', 'PLAYWRIGHT_JSON_OUTPUT_NAME', 'VENDOR_E2E_RUN', 'TEST_ENV', 'QA_NAV_OUTPUT']);
export const looksSecret = (name: string) => /(PASSWORD|PASSWD|PASS|PWD|TOKEN|SECRET|KEY|CREDENTIAL|PRIVATE|AUTH)/i.test(name);

export function envNameProblem(name: string): string | null {
  if (!ENV_NAME_RE.test(name) || name.startsWith('__')) return 'Letters, digits and _; not starting with a digit.';
  const up = name.toUpperCase();
  if (RESERVED.has(up) || up.startsWith('BRAIN_TOWN_')) return 'Reserved by the executor.';
  return null;
}

/** Names found in pasted .env text (preview only; the server parses for real). */
export function previewDotenv(text: string): { names: string[]; secret: Set<string>; bad: number } {
  const names: string[] = [];
  const secret = new Set<string>();
  let bad = 0;
  let inQuote: string | null = null;
  for (const raw of text.split(/\r?\n/)) {
    const line = raw.trim();
    if (inQuote) {
      if (line.endsWith(inQuote)) inQuote = null;
      continue;
    }
    if (!line || line.startsWith('#')) continue;
    const m = /^(?:export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$/.exec(line);
    if (!m) {
      bad++;
      continue;
    }
    const v = m[2];
    if ((v.startsWith('"') || v.startsWith("'")) && (v.length === 1 || !v.slice(1).includes(v[0]))) inQuote = v[0];
    if (!names.includes(m[1])) names.push(m[1]);
    if (looksSecret(m[1])) secret.add(m[1]);
  }
  return { names, secret, bad };
}

/** "2 h ago" style text for a timestamp. */
export function ago(iso?: string): string {
  if (!iso) return '';
  const s = Math.max(0, Math.round((Date.now() - new Date(iso).getTime()) / 1000));
  if (s < 60) return 'just now';
  if (s < 3600) return `${Math.floor(s / 60)} min ago`;
  if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
  return `${Math.floor(s / 86400)} d ago`;
}

// ---- role login credentials (docs/designs/ROLE_LOGIN_CREDENTIALS.md section 4) ----

export interface RoleCredential {
  role: string;
  username: string;
  password_set: boolean;
  env_username: string;
  env_password: string;
}

export type RoleDelivery = 'ok' | 'no_runner_env' | 'runner_env_unreadable' | 'over_limit' | 'none';

export interface RoleCredentialsResponse {
  stored: boolean;
  storage_enabled: boolean;
  can_edit: boolean;
  read_only_reason: '' | 'impersonating' | 'role' | 'storage_disabled' | string;
  /** The row's version; send it back with every write ("" = no row yet). */
  version: string;
  updated_by?: string;
  updated_at?: string;
  error?: string;
  automation_repo: { id: number; name: string } | null;
  delivery: RoleDelivery | string;
  delivery_message?: string;
  /** Runner env names starting with QA_ROLE_ (the role variable wins on submit). */
  clashes: string[] | null;
  roles: RoleCredential[] | null;
}

const roleBase = (pid: number) => `/api/products/${pid}/role-credentials`;
const roleOne = (pid: number, role: string) => `${roleBase(pid)}/${encodeURIComponent(role)}`;

export const getRoleCredentials = (pid: number, signal?: AbortSignal) => api<RoleCredentialsResponse>(roleBase(pid), { signal });
export const createRoleCredential = (pid: number, c: { role: string; username: string; password: string }, version: string) =>
  api<RoleCredentialsResponse>(roleBase(pid), { method: 'POST', body: JSON.stringify({ ...c, version }) });
/** `password` undefined = keep the stored password. */
export const updateRoleCredential = (pid: number, role: string, c: { username: string; password?: string }, version: string) =>
  api<RoleCredentialsResponse>(roleOne(pid, role), {
    method: 'PUT',
    body: JSON.stringify(c.password === undefined ? { username: c.username, version } : { username: c.username, password: c.password, version }),
  });
export const deleteRoleCredential = (pid: number, role: string, version: string) =>
  api<RoleCredentialsResponse>(`${roleOne(pid, role)}?version=${encodeURIComponent(version)}`, { method: 'DELETE' });
export const deleteAllRoleCredentials = (pid: number, version: string) =>
  api<RoleCredentialsResponse>(`${roleBase(pid)}?version=${encodeURIComponent(version)}`, { method: 'DELETE' });

export const ROLE_NAME_RE = /^[a-z0-9]+(-[a-z0-9]+)*$/;
export const MAX_ROLES = 30;
const PM_PLACEHOLDER = '__FROM_PASSWORD_MANAGER__';

// Client-side checks mirroring decisions 3 and 10; the server stays the authority. Values are never quoted.
export function roleNameProblem(role: string): string | null {
  if (!role) return 'Role is required.';
  if (role.length > 30) return 'At most 30 characters.';
  if (!ROLE_NAME_RE.test(role)) return 'Lower-case letters and digits, words joined by single hyphens (e.g. ward-nurse).';
  return null;
}

// eslint-disable-next-line no-control-regex
const CTRL = /[\u0000-\u001f\u007f]/;
const urlShaped = (v: string) => /^https?:\/\//i.test(v);

export function roleUsernameProblem(u: string): string | null {
  if (!u) return 'Username is required.';
  if ([...u].length > 100) return 'At most 100 characters.';
  if (CTRL.test(u)) return 'No control characters.';
  if (u.trim() !== u) return 'No leading or trailing spaces.';
  if (urlShaped(u)) return 'Must not be a URL.';
  if (u === PM_PLACEHOLDER) return 'Enter the real username, not the placeholder.';
  return null;
}

/** `required` = false on edit, where an empty password keeps the stored one. */
export function rolePasswordProblem(p: string, required: boolean): string | null {
  if (!p) return required ? 'Password is required.' : null;
  if ([...p].length < 8) return 'At least 8 characters.';
  if (new TextEncoder().encode(p).length > 4096) return 'At most 4 KiB.';
  if (CTRL.test(p)) return 'No control characters.';
  if (p.trim() !== p) return 'No leading or trailing spaces.';
  if (urlShaped(p)) return 'Must not be a URL.';
  if (p === PM_PLACEHOLDER) return 'Enter the real password, not the placeholder.';
  return null;
}
