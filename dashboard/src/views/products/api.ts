// Shared by the product views: the fetch helper, API types and the form
// validation that mirrors the backend (ai-backend/internal/api/products.go,
// repopool.ValidateBranch). The server stays the authority.

export interface Check {
  name: string;
  ok: boolean;
  detail: string;
}
export interface VerifyReport {
  ok: boolean;
  checks: Check[];
  branch?: string;
  checked_at: string;
}
export interface BranchResult {
  name: string;
  status: 'ok' | 'error' | 'kept_dirty' | 'missing_remote';
  message: string;
}
export interface SyncReport {
  synced_at: string;
  results: BranchResult[];
}
export interface Repo {
  id: number;
  product_id: number;
  name: string;
  repo_url: string;
  root_dir: string;
  /** The automation project's directory inside the checkout (a monorepo); "" = root_dir itself. */
  sub_dir: string;
  is_main: boolean;
  is_automation: boolean;
  is_central: boolean;
  default_branch: string;
  branches: string[];
  playwright_accessible: boolean;
  last_verified_at: string | null;
  verify_report: VerifyReport | null;
  sync_report: SyncReport | null;
  created_at: string;
  updated_at: string;
}
/** The product's GAOS integration (GAOS_INTEGRATION.md). `last_status` is '' until the first push. */
export interface GaosState {
  integrated: boolean;
  product_id: string;
  last_sync_at: string | null;
  last_status: '' | 'ok' | 'partial' | 'failed';
  last_note: string;
}
/** Answer of POST /api/products/{id}/gaos/sync (200), or `{status: 'running'}` (202). */
export interface GaosPushResult {
  status: 'ok' | 'partial' | 'failed' | 'running' | '';
  note?: string;
}
/** One side of a GAOS decision comparison (GAOS's classification, or the QA tools' own). */
export interface GaosDecisionFields {
  epic: string;
  module: string;
  features: string[];
  user_story: string;
  polarity: string;
  level: string;
  pri: string;
}
export interface GaosDecisionItem {
  code: string;
  decision: 'planned' | 'blocked' | 'manual-only' | 'wont' | string;
  reason: string;
  cat_rev: string | number;
  updated_at: string;
  theirs: GaosDecisionFields;
  /** null: the case is not in the QA tools' push. */
  ours: GaosDecisionFields | null;
  /** Names of the fields where theirs and ours differ. */
  differs: string[];
}
/** Answer of GET /api/products/{id}/gaos/decisions. */
export interface GaosDecisionsPage {
  items: GaosDecisionItem[];
  total: number;
  page: number;
  page_size: number;
  decisions: number;
  differing: number;
}
export const GAOS_ID_RE = /^p-[0-9]+$/;

export interface Product {
  id: number;
  name: string;
  staging_url: string;
  allow_non_automation_work: boolean;
  /** Catalog format of the automation repo ("" = knowledge sync off). See PRODUCT_KNOWLEDGE_SYNC.md. */
  knowledge_format: string;
  gaos: GaosState;
  // Legacy fields, mirrored from the automation repo.
  repo_url: string;
  root_dir: string;
  branch: string;
  playwright_accessible: boolean;
  last_verified_at: string | null;
  verify_report: VerifyReport | null;
  repos: Repo[];
  created_at?: string;
  updated_at?: string;
}
export interface SyncResponse {
  product: Product;
  results: BranchResult[];
}

export class ApiError extends Error {
  status: number;
  /** The parsed JSON error body, e.g. `{error, sync_id}` for a 409 on a running knowledge sync. */
  body: Record<string, unknown>;
  constructor(message: string, status: number, body: Record<string, unknown> = {}) {
    super(message);
    this.status = status;
    this.body = body;
  }
}

export interface CaseResultsSummary {
  tests: number;
  cases: number;
  run_ref: string;
  run_at: string;
  stored: number;
  stale: number;
  unmatched: string[];
  unmatched_count: number;
  /** The run's id in the run history (0 when it could not be recorded). */
  run_id?: number;
}

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    credentials: 'include',
    ...init,
    headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
  });
  if (res.status === 204) return undefined as T;
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(body?.error || `Request failed (${res.status})`, res.status, body && typeof body === 'object' ? body : {});
  return body as T;
}

// ---- validation (mirrors the backend) ----

export const MAX_BRANCHES = 10;
export const MAX_SLUG = 100;

const BRANCH_RE = /^[A-Za-z0-9][A-Za-z0-9._/-]*$/;

export const slugOf = (branch: string) => branch.replace(/\//g, '--');

export function branchNameProblem(b: string): string | null {
  if (!b) return 'Branch name is empty';
  if (b.length > 200 || !BRANCH_RE.test(b)) return `"${b}" is not a valid branch name`;
  if (b.includes('..') || b.includes('//') || b.endsWith('/') || b.endsWith('.') || b.endsWith('.lock')) {
    return `"${b}" is not a valid branch name`;
  }
  if (slugOf(b).length > MAX_SLUG) return `"${b}": branch name too long for a worktree (slug over ${MAX_SLUG})`;
  return null;
}

export interface BranchDraft {
  branches: string[];
  default: string;
}

/** `allowLegacyEmpty`: a repo that already has no branches may stay that way. */
export function branchProblem(d: BranchDraft, allowLegacyEmpty = false): string | null {
  if (d.branches.length === 0) return allowLegacyEmpty && !d.default ? null : 'Add at least one branch';
  if (d.branches.length > MAX_BRANCHES) return `At most ${MAX_BRANCHES} branches per repo`;
  if (!d.default || !d.branches.includes(d.default)) return 'Pick one default branch';
  const slugs = new Map<string, string>();
  for (const b of d.branches) {
    const bad = branchNameProblem(b);
    if (bad) return bad;
    const s = slugOf(b);
    if (slugs.has(s)) {
      return slugs.get(s) === b ? `Duplicate branch "${b}"` : `"${b}" and "${slugs.get(s)}" collide on the same worktree directory`;
    }
    slugs.set(s, b);
  }
  return null;
}

export const normalizeRepoUrl = (u: string) =>
  u.trim().toLowerCase().replace(/\/+$/, '').replace(/\.git$/, '').replace(/\/+$/, '');

const normDir = (d: string) => d.trim().replace(/^\/+|\/+$/g, '').toLowerCase();

export interface RepoFields {
  name: string;
  repo_url: string;
  root_dir: string;
  sub_dir?: string;
}

/** Checks a sub_dir like the server does (empty allowed; else a safe relative path). */
export function subDirProblem(raw: string): string | null {
  const d = raw.trim().replace(/^\/+|\/+$/g, '');
  if (!d) return null;
  if (d.length > 200) return 'Subdirectory is at most 200 characters';
  const segs = d.split('/');
  if (segs.some((s) => !/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(s) || s.endsWith('.lock'))) {
    return 'Subdirectory must be a relative path of letters, digits, ".", "_" or "-" (no "..", no leading ".")';
  }
  if (segs.some((s) => s.toLowerCase().endsWith('.branches'))) {
    return 'Subdirectory cannot have a segment ending in ".branches"';
  }
  return null;
}

/** Checks one repo's text fields against its siblings (`others`). Returns an error text or null. */
export function repoFieldProblem(f: RepoFields, others: Repo[]): string | null {
  const name = f.name.trim();
  if (!name) return 'Repo name is required';
  if (name.length > 100) return 'Repo name is at most 100 characters';
  if (!f.repo_url.trim()) return 'Repo link is required';
  if (!f.root_dir.trim()) return 'Root dir is required';
  if (f.root_dir.length > 200) return 'Root dir is at most 200 characters';
  if (f.root_dir.split('/').some((s) => s.toLowerCase().endsWith('.branches'))) {
    return 'Root dir cannot have a segment ending in ".branches" (reserved for worktrees)';
  }
  const sub = subDirProblem(f.sub_dir ?? '');
  if (sub) return sub;
  if (others.some((o) => o.name.toLowerCase() === name.toLowerCase())) return 'A repo with this name already exists in the product';
  if (others.some((o) => normalizeRepoUrl(o.repo_url) === normalizeRepoUrl(f.repo_url))) return 'This repository is already listed for the product';
  const dir = normDir(f.root_dir);
  if (others.some((o) => {
    const od = normDir(o.root_dir);
    return od === dir || dir.startsWith(`${od}/`) || od.startsWith(`${dir}/`);
  })) {
    return 'Root dir overlaps another repo of this product';
  }
  return null;
}

export const CHECK_LABELS: Record<string, string> = {
  root_dir: 'Root dir exists in the pool',
  sub_dir: 'Subdirectory is valid',
  git_repo: 'Is a git repository',
  origin_matches: 'Origin matches repo link',
  playwright: 'Playwright present',
  staging_url: 'Staging URL reachable',
};

export function mainRepo(p: Product): Repo | undefined {
  return p.repos?.find((r) => r.is_main);
}

export function automationRepo(p: Product): Repo | undefined {
  return p.repos?.find((r) => r.is_automation);
}

// ---- private files of the automation repo (docs/designs/AUTOMATION_PRIVATE_FILES.md section 4) ----
// Real Admin only (the server answers 403 otherwise). Content is never cached by the client.

export interface PrivateFileEntry {
  name: string;
  size: number;
  modified_at: string;
  /** README.md and *.example.json: listed and readable, never written or deleted. */
  read_only: boolean;
}
export interface PrivateFilesList {
  automation_repo: { id: number; name: string };
  dir: string;
  files: PrivateFileEntry[];
}
export interface PrivateFile {
  name: string;
  content: string;
  read_only: boolean;
  modified_at: string;
}

const privateBase = (pid: number) => `/api/products/${pid}/private-files`;
const privatePath = (pid: number, name: string) => `${privateBase(pid)}/${encodeURIComponent(name)}`;
const noStore: RequestInit = { cache: 'no-store' };

export const listPrivateFiles = (pid: number, signal?: AbortSignal) => api<PrivateFilesList>(privateBase(pid), { ...noStore, signal });
export const getPrivateFile = (pid: number, name: string, signal?: AbortSignal) => api<PrivateFile>(privatePath(pid, name), { ...noStore, signal });
export const putPrivateFile = (pid: number, name: string, content: string) =>
  api<PrivateFile>(privatePath(pid, name), { method: 'PUT', body: JSON.stringify({ content }), cache: 'no-store' });
export const deletePrivateFile = (pid: number, name: string) => api<void>(privatePath(pid, name), { method: 'DELETE' });

/** The `code` of an API error body (e.g. `no_repo`, `not_ignored`, `invalid`, `forbidden`). */
export const apiErrorCode = (e: unknown): string => (e instanceof ApiError && typeof e.body.code === 'string' ? e.body.code : '');

const PRIVATE_NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,59}$/;
export const PRIVATE_MAX_BYTES = 256 * 1024;
export const isTemplateName = (n: string) => n.endsWith('.example.json');

/** Mirrors the server's name rule for a new editable file. Returns an error text or null. */
export function privateNameProblem(n: string): string | null {
  if (!n) return 'Name is required.';
  if (!PRIVATE_NAME_RE.test(n) || n.includes('..')) return 'Use 1 to 60 letters, digits, ".", "_" or "-", starting with a letter or digit.';
  if (n === 'README.md' || isTemplateName(n)) return 'README.md and *.example.json are read-only templates.';
  return null;
}
