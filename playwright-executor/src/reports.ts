/**
 * Playwright HTML reports of case_run (docs/designs/PLAYWRIGHT_HTML_REPORT.md).
 *
 * Playwright writes the report to <repo>/.runs/<key>/report. After the run it is checked for
 * secrets, then moved out of the repo pool to <EXECUTOR_REPORT_DIR>/<run id>/, so a re-clone or
 * `git clean` of a pool repo cannot touch it. `GET /v1/runs/:id/report/<path>` serves files from
 * there. Reports older than the retention period, or over the total cap, are deleted.
 */
import * as fs from 'fs';
import * as path from 'path';
import { unzipSync, Unzip, UnzipInflate } from 'fflate';
import { createHash } from 'crypto';
import { within } from './caseFs';

export interface ReportConfig {
  /** EXECUTOR_HTML_REPORT, default on; '0' turns report generation off. */
  enabled: boolean;
  /** EXECUTOR_REPORT_DIR: where published reports live (outside the repo pool). */
  dir: string;
  /** EXECUTOR_REPORT_RETENTION_DAYS (default 7). */
  retentionDays: number;
  /** EXECUTOR_REPORT_MAX_MB (default 100), per report. */
  maxBytes: number;
  /** EXECUTOR_REPORT_TOTAL_MB (default 3072), all reports together. */
  totalBytes: number;
}

/** What GET /v1/runs/:id says about the run's report. */
export interface ReportHtml {
  available: boolean;
  bytes?: number;
  /** Why there is no report: disabled, no report written, too large, withheld: …, error. */
  reason?: string;
}

/** A run id as the queue makes it (run-<uuid>); the folder name of its report. */
export const REPORT_ID_RE = /^[A-Za-z0-9-]{1,80}$/;

/** Bytes of results.json the secret check reads at most; a larger file withholds the report. */
export const MAX_SCAN_BYTES = 64 * 1024 * 1024;

const TEXT_EXT = new Set(['.txt', '.json', '.md', '.log', '.html', '.htm', '.xml', '.csv', '.yml', '.yaml']);
const TEXT_TYPE = /^(text\/|application\/(json|xml|x-ndjson|yaml|javascript))/i;

type Emit = (level: 'info' | 'warn' | 'error', step: string, message: string) => void;

/** Total size in bytes of the files below `dir` (symlinks are not followed). */
export function dirBytes(dir: string): number {
  let total = 0;
  const walk = (d: string) => {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (e.isFile()) total += fs.statSync(p).size;
    }
  };
  try {
    walk(dir);
  } catch {
    /* gone meanwhile */
  }
  return total;
}

/**
 * Token shapes that withhold a report even when the value is not one of the run's secrets. Narrower
 * than the event redaction: a test titled "Bearer token required" must not withhold its report.
 */
const TOKEN_SHAPES: RegExp[] = [
  /\bBearer\s+[A-Za-z0-9._~+/=-]{20,}/i,
  /\bgh[pousr]_[A-Za-z0-9]{20,}/,
  /\bgithub_pat_[A-Za-z0-9_]{20,}/,
  /\bgaos_[A-Za-z0-9_-]{16,}/i,
  /\b[a-z][a-z0-9+.-]*:\/\/[^\s/@:]+:[^\s/@]+@/i,
];

/** True when `s` holds one of the run's secret values or a token shape. */
export function leaksSecret(s: string, secrets: string[]): boolean {
  if (s.length < 4) return false;
  for (const v of secrets) if (s.includes(v)) return true;
  return TOKEN_SHAPES.some((re) => re.test(s));
}

const SECRET_WORDS = new Set(['PASSWORD', 'PASSWD', 'PASS', 'PWD', 'SECRET', 'TOKEN', 'PRIVATE', 'APIKEY', 'CREDENTIAL', 'CREDENTIALS', 'COOKIE', 'SESSION']);

/** True for an env name whose value is a credential (…_PASSWORD, …_TOKEN, …_API_KEY, …_ACCESS_KEY, …). */
export function isSecretEnvName(name: string): boolean {
  const up = name.toUpperCase();
  if (/(^|_)(API|ACCESS|SECRET|PRIVATE|SIGNING|ENCRYPTION)_?KEY(_|$)/.test(up)) return true;
  return up.split('_').some((w) => SECRET_WORDS.has(w));
}

/**
 * The values the publish gate looks for: only variables named like credentials. Every env value is
 * masked in run events, but a base URL or a browser name shows up in almost every report, so
 * checking all values would withhold every report.
 */
export function reportSecretValues(env: Record<string, string>): string[] {
  const out = new Set<string>();
  for (const [k, v] of Object.entries(env)) {
    if (!isSecretEnvName(k)) continue;
    for (const part of [v, ...(v.includes('\n') ? v.split('\n').map((l) => l.trim()) : [])]) {
      if (part.length >= 4) out.add(part);
    }
  }
  return [...out].sort((a, b) => b.length - a.length);
}

/**
 * Every string of the JSON report, with attachment bodies (base64) of text content types decoded:
 * they are what the HTML report shows, and the HTML report itself embeds them compressed.
 */
function* reportStrings(node: unknown): Generator<string> {
  if (typeof node === 'string') {
    yield node;
    return;
  }
  if (Array.isArray(node)) {
    for (const v of node) yield* reportStrings(v);
    return;
  }
  if (node && typeof node === 'object') {
    const o = node as Record<string, unknown>;
    if (typeof o.body === 'string' && typeof o.contentType === 'string' && TEXT_TYPE.test(o.contentType)) {
      yield Buffer.from(o.body, 'base64').toString('utf8');
    }
    for (const [k, v] of Object.entries(o)) {
      yield k;
      yield* reportStrings(v);
    }
  }
}

/** Inspect ZIP attachments before exposing them. Limits apply to the sum of expanded entries. */
function scanArchive(file: string, secrets: string[]): string {
  try {
    if (fs.statSync(file).size > MAX_SCAN_BYTES) throw new Error('archive too large');
    let count = 0;
    let expanded = 0;
    const names = new Set<string>();
    const archive = fs.readFileSync(file);
    const entries = unzipSync(archive, { filter: (entry) => {
      if (names.has(entry.name)) throw new Error('duplicate archive entry');
      names.add(entry.name);
      if (++count > 10000 || entry.originalSize > MAX_SCAN_BYTES ||
          (expanded += entry.originalSize) > MAX_SCAN_BYTES) throw new Error('archive too large');
      return true;
    } });
    // unzipSync trusts central-directory sizes; verify the complete streamed contents too.
    const seen = new Set<string>();
    let streamedBytes = 0;
    let pending = 0;
    const unzip = new Unzip((entry) => {
      if (seen.has(entry.name) || !Object.hasOwn(entries, entry.name)) throw new Error('entry mismatch');
      seen.add(entry.name);
      pending++;
      let size = 0;
      const hash = createHash('sha256');
      entry.ondata = (error, chunk, final) => {
        if (error) throw error;
        size += chunk.length;
        streamedBytes += chunk.length;
        if (streamedBytes > MAX_SCAN_BYTES) throw new Error('archive too large');
        hash.update(chunk);
        if (final) {
          const expected = entries[entry.name];
          if (size !== expected.length || hash.digest('hex') !== createHash('sha256').update(expected).digest('hex'))
            throw new Error('entry content mismatch');
          pending--;
        }
      };
      entry.start();
    });
    unzip.register(UnzipInflate);
    for (let offset = 0; offset < archive.length; offset += 1024)
      unzip.push(archive.subarray(offset, offset + 1024), offset + 1024 >= archive.length);
    if (pending || seen.size !== names.size) throw new Error('incomplete archive');
    for (const [name, data] of Object.entries(entries)) {
      if (name.toLowerCase().endsWith('.zip')) throw new Error('nested archive');
      const content = Buffer.from(data).toString('utf8');
      if (leaksSecret(content, secrets)) return 'withheld: secret found in archive';
      for (const line of content.split('\n')) {
        try {
          for (const part of reportStrings(JSON.parse(line)))
            if (leaksSecret(part, secrets)) return 'withheld: secret found in archive';
        } catch { /* Binary and non-JSON entries are scanned as text above. */ }
      }
    }
    return '';
  } catch {
    return 'withheld: archive could not be checked';
  }
}

/**
 * The publish gate: '' when the report may be published, else the reason it is withheld. Reads
 * results.json in full (parsed, so JSON escaping cannot hide a value) and every text file in
 * report/data. A report without a readable results.json is withheld: it cannot be checked.
 */
export function secretCheck(runDir: string, reportDir: string, secrets: string[]): string {
  const results = path.join(runDir, 'results.json');
  let report: unknown;
  try {
    const st = fs.statSync(results);
    if (st.size > MAX_SCAN_BYTES) return 'withheld: results.json too large to check';
    report = JSON.parse(fs.readFileSync(results, 'utf8'));
  } catch {
    return 'withheld: no readable results.json to check';
  }
  for (const s of reportStrings(report)) if (leaksSecret(s, secrets)) return 'withheld: secret found in the test output';
  const data = path.join(reportDir, 'data');
  let files: fs.Dirent[] = [];
  try {
    files = fs.readdirSync(data, { withFileTypes: true });
  } catch {
    /* no attachments */
  }
  for (const f of files) {
    if (!f.isFile()) continue;
    const p = path.join(data, f.name);
    if (path.extname(f.name).toLowerCase() === '.zip') {
      const reason = scanArchive(p, secrets);
      if (reason) return reason;
      continue;
    }
    if (!TEXT_EXT.has(path.extname(f.name).toLowerCase())) continue;
    if (fs.statSync(p).size > MAX_SCAN_BYTES) return `withheld: attachment ${f.name} too large to check`;
    if (leaksSecret(fs.readFileSync(p, 'utf8'), secrets)) return `withheld: secret found in attachment ${f.name}`;
  }
  return '';
}

/** rename, or copy then delete when the two folders are on different filesystems. */
function move(from: string, to: string): void {
  try {
    fs.renameSync(from, to);
  } catch (e) {
    if ((e as NodeJS.ErrnoException).code !== 'EXDEV') throw e;
    fs.cpSync(from, to, { recursive: true });
    fs.rmSync(from, { recursive: true, force: true });
  }
}

/** Report folders of `dir`, oldest first. */
function reportFolders(dir: string): Array<{ name: string; mtimeMs: number }> {
  let names: string[] = [];
  try {
    names = fs.readdirSync(dir);
  } catch {
    return [];
  }
  const out: Array<{ name: string; mtimeMs: number }> = [];
  for (const name of names) {
    if (!REPORT_ID_RE.test(name)) continue;
    try {
      const st = fs.lstatSync(path.join(dir, name));
      if (st.isDirectory()) out.push({ name, mtimeMs: st.mtimeMs });
    } catch {
      /* gone meanwhile */
    }
  }
  return out.sort((a, b) => a.mtimeMs - b.mtimeMs);
}

/** Deletes reports older than the retention period, then the oldest until the total fits. Returns the number deleted. */
export function sweepReports(cfg: ReportConfig, keep = '', now = Date.now()): number {
  const cutoff = now - cfg.retentionDays * 86_400_000;
  let deleted = 0;
  const left: Array<{ name: string; bytes: number }> = [];
  for (const f of reportFolders(cfg.dir)) {
    const p = path.join(cfg.dir, f.name);
    if (f.name !== keep && f.mtimeMs < cutoff) {
      fs.rmSync(p, { recursive: true, force: true });
      deleted++;
    } else {
      left.push({ name: f.name, bytes: dirBytes(p) });
    }
  }
  let total = left.reduce((n, f) => n + f.bytes, 0);
  for (const f of left) {
    if (total <= cfg.totalBytes) break;
    if (f.name === keep) continue;
    fs.rmSync(path.join(cfg.dir, f.name), { recursive: true, force: true });
    total -= f.bytes;
    deleted++;
  }
  return deleted;
}

/** Used and allowed bytes of the report store, for /health. */
export function reportStoreStats(cfg: ReportConfig): { used_mb: number; total_mb: number; retention_days: number; reports: number } {
  const folders = reportFolders(cfg.dir);
  const used = folders.reduce((n, f) => n + dirBytes(path.join(cfg.dir, f.name)), 0);
  return { used_mb: Math.round(used / 1048576), total_mb: Math.round(cfg.totalBytes / 1048576), retention_days: cfg.retentionDays, reports: folders.length };
}

/**
 * After a run: publish <runDir>/report as <cfg.dir>/<runId> when it passes the size cap and the
 * secret check, else delete it. <runDir>/test-results is deleted either way (the report holds
 * copies of its screenshots and videos). Never throws.
 */
export function publishReport(cfg: ReportConfig, runDir: string, runId: string, instance: string, secrets: string[], emit: Emit): ReportHtml {
  const src = path.join(runDir, 'report');
  const cleanup = () => {
    for (const d of [src, path.join(runDir, 'test-results')]) fs.rmSync(d, { recursive: true, force: true });
  };
  try {
    if (!REPORT_ID_RE.test(runId)) return { available: false, reason: 'error' };
    if (!fs.existsSync(path.join(src, 'index.html'))) {
      cleanup();
      return { available: false, reason: 'no report written' };
    }
    const bytes = dirBytes(src);
    if (bytes > cfg.maxBytes) {
      cleanup();
      emit('warn', 'report', `HTML report not kept: ${Math.round(bytes / 1048576)} MB is over EXECUTOR_REPORT_MAX_MB`);
      return { available: false, reason: 'too large' };
    }
    const withheld = secretCheck(runDir, src, secrets);
    if (withheld) {
      cleanup();
      emit('warn', 'report', `HTML report not kept: ${withheld}`);
      return { available: false, reason: withheld };
    }
    fs.mkdirSync(cfg.dir, { recursive: true, mode: 0o700 });
    const dest = path.join(cfg.dir, runId);
    fs.rmSync(dest, { recursive: true, force: true });
    move(src, dest);
    fs.writeFileSync(path.join(dest, 'meta.json'), JSON.stringify({ instance, created_at: new Date().toISOString() }));
    cleanup();
    sweepReports(cfg, runId);
    emit('info', 'report', `HTML report kept (${Math.max(1, Math.round(bytes / 1024))} KB, ${cfg.retentionDays} days)`);
    return { available: true, bytes };
  } catch (e) {
    try {
      cleanup();
    } catch {
      /* best effort */
    }
    emit('warn', 'report', `HTML report not kept: ${(e as Error).message}`);
    return { available: false, reason: 'error' };
  }
}

const CONTENT_TYPES: Record<string, string> = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.gif': 'image/gif',
  '.svg': 'image/svg+xml',
  '.webm': 'video/webm',
  '.mp4': 'video/mp4',
  '.txt': 'text/plain; charset=utf-8',
  '.md': 'text/plain; charset=utf-8',
  '.log': 'text/plain; charset=utf-8',
  '.zip': 'application/zip',
  '.woff2': 'font/woff2',
  '.ttf': 'font/ttf',
};

export function contentTypeFor(file: string): string {
  return CONTENT_TYPES[path.extname(file).toLowerCase()] ?? 'application/octet-stream';
}

/**
 * The real path of <cfg.dir>/<runId>/<rel>, or null when it does not exist, is not a regular file,
 * lies outside the report (`..`, absolute, symlink), is meta.json, or belongs to another instance.
 */
export function resolveReportFile(cfg: ReportConfig, runId: string, rel: string, instance: string): string | null {
  if (!REPORT_ID_RE.test(runId) || rel.includes('\0') || rel.includes('\\')) return null;
  const parts = rel.split('/');
  if (parts.some((p) => p === '' || p === '.' || p === '..')) return null;
  if (rel === 'meta.json') return null;
  let root: string;
  let file: string;
  try {
    root = fs.realpathSync(path.join(cfg.dir, runId));
    file = fs.realpathSync(path.join(root, ...parts));
  } catch {
    return null;
  }
  if (!within(root, file) || file === root || !fs.statSync(file).isFile()) return null;
  try {
    const meta = JSON.parse(fs.readFileSync(path.join(root, 'meta.json'), 'utf8')) as { instance?: string };
    if ((meta.instance ?? '') !== instance) return null;
  } catch {
    return null;
  }
  return file;
}
