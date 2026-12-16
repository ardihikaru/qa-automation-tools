/**
 * playwright-executor HTTP API.
 *
 *   GET  /health        public: status, queue, Chromium, cgroup memory
 *   POST /v1/runs       bearer: enqueue {job_id, type, params}  -> 202 {id, status}
 *   GET  /v1/runs/:id   bearer: run status/result; ?since=n returns only events with n > since
 *   GET  /v1/runs/:id/report/<path>  bearer: a file of the run's Playwright HTML report (Range supported)
 *
 * The executor never calls ai-backend or any LLM: the backend submits runs and
 * polls for results.
 */
import * as fs from 'fs';
import * as http from 'http';
import * as path from 'path';
import { chromium } from 'playwright';
import { checkBearer } from './auth';
import { ExecutorConfig, loadConfig } from './config';
import { EmitEvent, RunQueue } from './queue';
import { caseCheck } from './runs/caseCheck';
import { caseRun } from './runs/caseRun';
import { runSmokeTest } from './runs/smokeTest';
import { CaseCheckParams, CaseRunParams, RunRecord } from './types';
import { parseRunRequest } from './validate';
import { contentTypeFor, reportStoreStats, resolveReportFile, resolveVideoFile, sweepReports } from './reports';

const MAX_BODY = 64 * 1024;

function log(msg: string, fields: Record<string, unknown> = {}): void {
  process.stdout.write(`${JSON.stringify({ ts: new Date().toISOString(), msg, ...fields })}\n`);
}

/** Memory of this service's cgroup (the systemd unit), in MiB. */
function cgroupMemory(): { current_mb?: number; max_mb?: number; peak_mb?: number } {
  try {
    const rel = fs.readFileSync('/proc/self/cgroup', 'utf8').trim().split('\n').find((l) => l.startsWith('0::'))?.slice(3);
    if (!rel) return {};
    const dir = path.join('/sys/fs/cgroup', rel);
    const read = (f: string) => {
      try {
        const v = fs.readFileSync(path.join(dir, f), 'utf8').trim();
        return v === 'max' ? undefined : Math.round(Number(v) / 1048576);
      } catch {
        return undefined;
      }
    };
    return { current_mb: read('memory.current'), max_mb: read('memory.max'), peak_mb: read('memory.peak') };
  } catch {
    return {};
  }
}

function makeHandler(cfg: ExecutorConfig) {
  // Both run types drive child processes in the repo pool, not an executor-owned browser.
  // case_run also keeps its Playwright HTML report (PLAYWRIGHT_HTML_REPORT.md) and optional video evidence.
  return (run: RunRecord, signal: AbortSignal, emit: EmitEvent) =>
    run.type === 'case_check'
      ? caseCheck({ cfg, signal, runId: run.id, emit }, run.params as CaseCheckParams)
      : caseRun(
          {
            cfg,
            signal,
            runId: run.id,
            emit,
            instance: run.instance ?? '',
            onReport: (r) => (run.report_html = r),
            onVideo: (v) => (run.video = v),
          },
          run.params as CaseRunParams,
        );
}

/** The run as GET /v1/runs/:id returns it: never the runner env or git_token values. */
export function publicRun(run: RunRecord): RunRecord {
  if (run.type !== 'case_run') return run;
  const p = run.params as CaseRunParams;
  if (!p.env && !p.git_token) return run;
  const { env: _env, git_token: _tok, ...rest } = p;
  return { ...run, params: { ...rest } as CaseRunParams };
}

function send(res: http.ServerResponse, status: number, body: unknown): void {
  const data = JSON.stringify(body);
  res.writeHead(status, { 'Content-Type': 'application/json', 'Content-Length': Buffer.byteLength(data) });
  res.end(data);
}

function readJson(req: http.IncomingMessage): Promise<unknown> {
  return new Promise((resolve, reject) => {
    let size = 0;
    const chunks: Buffer[] = [];
    req.on('data', (c: Buffer) => {
      size += c.length;
      if (size > MAX_BODY) {
        reject(new Error('body too large'));
        req.destroy();
        return;
      }
      chunks.push(c);
    });
    req.on('end', () => {
      try {
        resolve(chunks.length ? JSON.parse(Buffer.concat(chunks).toString('utf8')) : {});
      } catch {
        reject(new Error('invalid JSON'));
      }
    });
    req.on('error', reject);
  });
}

export function createServer(cfg: ExecutorConfig, queue: RunQueue): http.Server {
  const chromiumPath = chromium.executablePath();
  const chromiumInstalled = fs.existsSync(chromiumPath);

  return http.createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', 'http://x');
    try {
      if (url.pathname === '/health' && req.method === 'GET') {
        return send(res, chromiumInstalled ? 200 : 503, {
          status: chromiumInstalled ? 'ok' : 'degraded',
          service: 'playwright-executor',
          ...queue.stats(),
          chromium: chromiumInstalled ? 'installed' : 'missing',
          memory: cgroupMemory(),
          rss_mb: Math.round(process.memoryUsage().rss / 1048576),
          ...(cfg.report?.enabled ? { report_store: reportStoreStats(cfg.report) } : {}),
        });
      }

      if (!url.pathname.startsWith('/v1/')) return send(res, 404, { error: 'not found' });
      const matched = cfg.tokens.find((t) => checkBearer(req.headers.authorization, t));
      if (matched === undefined) return send(res, 401, { error: 'unauthorized' });
      const instance = cfg.tokenInstances?.[matched] ?? '';

      if (url.pathname === '/v1/queue' && req.method === 'GET') {
        return send(res, 200, {
          ...queue.snapshot(),
          memory: cgroupMemory(),
          rss_mb: Math.round(process.memoryUsage().rss / 1048576),
        });
      }

      if (url.pathname === '/v1/smoke-test' && req.method === 'POST') {
        const result = await runSmokeTest();
        log('smoke-test', { ok: result.ok, duration_ms: result.duration_ms, seed: result.seed });
        return send(res, 200, result);
      }

      if (url.pathname === '/v1/runs' && req.method === 'POST') {
        let body: unknown;
        try {
          body = await readJson(req);
        } catch (err) {
          return send(res, 400, { error: (err as Error).message });
        }
        const parsed = parseRunRequest(body, { repoPool: cfg.repoPool, envDir: cfg.envDir });
        if (!parsed.ok) return send(res, 400, { error: parsed.error });
        const run = queue.submit(parsed.value, instance);
        if (!run) return send(res, 429, { error: 'queue full', ...queue.stats() });
        log('run queued', { id: run.id, type: run.type, job_id: run.job_id, ...(run.type === 'case_run' ? { case_code: (run.params as CaseRunParams).case_code } : { checks: (run.params as CaseCheckParams).checks }), instance });
        return send(res, 202, { id: run.id, status: run.status, job_id: run.job_id });
      }

      const vid = /^\/v1\/runs\/([A-Za-z0-9-]+)\/video$/.exec(url.pathname);
      if (vid && (req.method === 'GET' || req.method === 'HEAD')) {
        const file = cfg.report ? resolveVideoFile(cfg.report, vid[1], instance) : null;
        if (!file) return send(res, 404, { error: 'video not found' });
        return serveFile(req, res, file);
      }

      const rep = /^\/v1\/runs\/([A-Za-z0-9-]+)\/report\/(.+)$/.exec(url.pathname);
      if (rep && (req.method === 'GET' || req.method === 'HEAD')) {
        let rel: string;
        try {
          rel = decodeURIComponent(rep[2]);
        } catch {
          return send(res, 404, { error: 'not found' });
        }
        const file = cfg.report ? resolveReportFile(cfg.report, rep[1], rel, instance) : null;
        if (!file) return send(res, 404, { error: 'report file not found' });
        return serveFile(req, res, file);
      }

      const m = /^\/v1\/runs\/([A-Za-z0-9-]+)$/.exec(url.pathname);
      if (m && req.method === 'GET') {
        const sinceRaw = url.searchParams.get('since');
        let since: number | undefined;
        if (sinceRaw !== null) {
          if (!/^\d{1,12}$/.test(sinceRaw)) return send(res, 400, { error: 'since must be a non-negative integer' });
          since = Number(sinceRaw);
        }
        const run = queue.get(m[1], since);
        return run ? send(res, 200, publicRun(run)) : send(res, 404, { error: 'run not found' });
      }
      return send(res, 404, { error: 'not found' });
    } catch (err) {
      log('request error', { path: url.pathname, error: (err as Error).message });
      if (!res.headersSent) send(res, 500, { error: 'internal error' });
    }
  });
}

/** Streams one report file, honouring a single `bytes=a-b` Range (videos seek with it). */
export function serveFile(req: http.IncomingMessage, res: http.ServerResponse, file: string): void {
  const size = fs.statSync(file).size;
  const headers: http.OutgoingHttpHeaders = {
    'Content-Type': contentTypeFor(file),
    'Accept-Ranges': 'bytes',
    'X-Content-Type-Options': 'nosniff',
    'Cache-Control': 'private, max-age=300',
  };
  let start = 0;
  let end = size - 1;
  let status = 200;
  const range = req.headers.range;
  if (range) {
    const m = /^bytes=(\d*)-(\d*)$/.exec(range.trim());
    if (m && (m[1] !== '' || m[2] !== '')) {
      if (m[1] === '') {
        start = Math.max(0, size - Number(m[2]));
      } else {
        start = Number(m[1]);
        if (m[2] !== '') end = Math.min(end, Number(m[2]));
      }
      if (start > end || start >= size) {
        res.writeHead(416, { 'Content-Range': `bytes */${size}` });
        return void res.end();
      }
      status = 206;
      headers['Content-Range'] = `bytes ${start}-${end}/${size}`;
    }
  }
  headers['Content-Length'] = size === 0 ? 0 : end - start + 1;
  res.writeHead(status, headers);
  if (req.method === 'HEAD' || size === 0) return void res.end();
  const stream = fs.createReadStream(file, { start, end });
  stream.on('error', () => res.destroy());
  res.on('close', () => stream.destroy());
  stream.pipe(res);
}

async function main(): Promise<void> {
  const cfg = loadConfig();
  const queue = new RunQueue(makeHandler(cfg), {
    maxQueue: cfg.maxQueue,
    maxConcurrency: cfg.maxConcurrency,
    timeoutMs: cfg.runTimeoutMs,
    ttlMs: 24 * 3_600_000,
    log,
  });
  const server = createServer(cfg, queue);
  // PLAYWRIGHT_HTML_REPORT.md: retention and total cap, at start and every hour.
  if (cfg.report?.enabled) {
    const report = cfg.report;
    const sweep = () => {
      try {
        const n = sweepReports(report);
        if (n > 0) log('reports swept', { deleted: n });
      } catch (err) {
        log('report sweep failed', { error: (err as Error).message });
      }
    };
    sweep();
    setInterval(sweep, 3_600_000).unref();
  }
  server.listen(cfg.port, cfg.bind, () =>
    log('listening', {
      bind: cfg.bind,
      port: cfg.port,
      allowed_hosts: cfg.allowedHosts,
      memory: cgroupMemory(),
    }),
  );

  const shutdown = async (sig: string) => {
    log('shutting down', { signal: sig });
    server.close();
    await queue.stop();
    process.exit(0);
  };
  process.on('SIGTERM', () => void shutdown('SIGTERM'));
  process.on('SIGINT', () => void shutdown('SIGINT'));
}

if (require.main === module) {
  main().catch((err) => {
    log('fatal', { error: (err as Error).message });
    process.exit(1);
  });
}
