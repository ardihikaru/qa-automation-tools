import { randomUUID } from 'crypto';
import { CaseRunParams, EVENT_RING, RunEventLevel, RunRecord } from './types';
import { RunRequest } from './validate';

/**
 * Runs up to `maxConcurrency` jobs at a time (default 1). `signal` aborts when
 * a run exceeds its timeout or the service shuts down; handlers must close their
 * browser when it fires.
 */
export type EmitEvent = (level: RunEventLevel, step: string, message: string) => void;

export type RunHandler = (run: RunRecord, signal: AbortSignal, emit: EmitEvent) => Promise<Record<string, unknown>>;

export interface QueueOptions {
  maxQueue: number;
  maxConcurrency?: number;
  timeoutMs: number;
  ttlMs: number;
  log?: (msg: string, fields?: Record<string, unknown>) => void;
}

export interface QueueJobSummary {
  id: string;
  job_id: string;
  type: string;
  case_code?: string;
  created_at: string;
  started_at?: string;
  position?: number;
}

export interface QueueSnapshot {
  max_concurrency: number;
  max_queue: number;
  active: QueueJobSummary[];
  queued: QueueJobSummary[];
}

export class RunQueue {
  private runs = new Map<string, RunRecord>();
  private pending: string[] = [];
  private active = new Map<string, { id: string; ctrl: AbortController }>();
  private stopped = false;
  private eventSeq = new Map<string, number>();
  private readonly maxConcurrency: number;

  constructor(private handler: RunHandler, private opts: QueueOptions) {
    this.maxConcurrency = Math.max(1, opts.maxConcurrency ?? 1);
  }

  /** Returns the queued record, or null when the queue is full or stopped. */
  submit(req: RunRequest, instance = ''): RunRecord | null {
    if (this.stopped) return null;
    const waiting = this.pending.length;
    if (this.active.size >= this.maxConcurrency && waiting >= this.opts.maxQueue) return null;
    this.prune();
    const run: RunRecord = {
      id: `run-${randomUUID()}`,
      job_id: req.job_id,
      type: req.type,
      params: req.params,
      instance,
      status: 'queued',
      events: [],
      created_at: new Date().toISOString(),
    };
    this.runs.set(run.id, run);
    this.pending.push(run.id);
    queueMicrotask(() => void this.pump());
    return run;
  }

  /** The record; with `since`, a copy holding only events whose n > since. */
  get(id: string, since?: number): RunRecord | undefined {
    const r = this.runs.get(id);
    if (!r || since === undefined) return r;
    return { ...r, events: r.events.filter((e) => e.n > since) };
  }

  /** Appends an event to the run's ring (last EVENT_RING kept). */
  emit(run: RunRecord, level: RunEventLevel, step: string, message: string): void {
    const n = (this.eventSeq.get(run.id) ?? 0) + 1;
    this.eventSeq.set(run.id, n);
    run.events.push({ n, at: new Date().toISOString(), level, step, message });
    if (run.events.length > EVENT_RING) run.events.splice(0, run.events.length - EVENT_RING);
  }

  stats(): { busy: boolean; queued: number; active?: string; active_count: number; max_concurrency: number; max_queue: number } {
    const firstActive = this.active.keys().next().value as string | undefined;
    return {
      busy: this.active.size >= this.maxConcurrency,
      queued: this.pending.length,
      active: firstActive,
      active_count: this.active.size,
      max_concurrency: this.maxConcurrency,
      max_queue: this.opts.maxQueue,
    };
  }

  /** Detailed snapshot of active and queued runs (for worker monitoring UI). */
  snapshot(): QueueSnapshot {
    const summarize = (r: RunRecord, position?: number): QueueJobSummary => ({
      id: r.id,
      job_id: r.job_id,
      type: r.type,
      ...(r.type === 'case_run' ? { case_code: (r.params as CaseRunParams).case_code } : {}),
      created_at: r.created_at,
      ...(r.started_at ? { started_at: r.started_at } : {}),
      ...(position !== undefined ? { position } : {}),
    });
    const active: QueueJobSummary[] = [];
    for (const id of this.active.keys()) {
      const r = this.runs.get(id);
      if (r) active.push(summarize(r));
    }
    const queued: QueueJobSummary[] = [];
    this.pending.forEach((id, i) => {
      const r = this.runs.get(id);
      if (r) queued.push(summarize(r, i + 1));
    });
    return { max_concurrency: this.maxConcurrency, max_queue: this.opts.maxQueue, active, queued };
  }

  /** Stop accepting runs and abort all active ones. Resolves when they finish. */
  async stop(): Promise<void> {
    this.stopped = true;
    for (const id of this.pending.splice(0)) {
      const r = this.runs.get(id);
      if (r) this.finish(r, 'failed', undefined, 'executor shutting down');
    }
    for (const a of this.active.values()) {
      a.ctrl.abort(new Error('executor shutting down'));
    }
    while (this.active.size > 0) await new Promise((r) => setTimeout(r, 50));
  }

  private pump(): void {
    while (!this.stopped && this.active.size < this.maxConcurrency && this.pending.length > 0) {
      const id = this.pending.shift();
      if (!id) break;
      const run = this.runs.get(id);
      if (!run) continue;
      void this.runOne(run);
    }
  }

  private async runOne(run: RunRecord): Promise<void> {
    const ctrl = new AbortController();
    this.active.set(run.id, { id: run.id, ctrl });
    run.status = 'running';
    run.started_at = new Date().toISOString();
    this.opts.log?.('run started', { id: run.id, type: run.type, job_id: run.job_id });

    const timer = setTimeout(
      () => ctrl.abort(new Error(`run exceeded ${Math.round(this.opts.timeoutMs / 1000)}s timeout`)),
      this.opts.timeoutMs,
    );
    const work = Promise.resolve().then(() => this.handler(run, ctrl.signal, (l, st, m) => this.emit(run, l, st, m)));
    try {
      const aborted = new Promise<never>((_, reject) => {
        ctrl.signal.addEventListener('abort', () => reject(ctrl.signal.reason), { once: true });
      });
      const result = await Promise.race([work, aborted]);
      this.finish(run, 'completed', result);
    } catch (err) {
      this.finish(run, 'failed', undefined, err instanceof Error ? err.message : String(err));
      // Never start the next browser in this slot while the aborted one may still be alive:
      // wait for the handler to unwind (it closes its browser on abort), bounded.
      await Promise.race([work.catch(() => undefined), new Promise((r) => setTimeout(r, 30_000))]);
    } finally {
      clearTimeout(timer);
      this.active.delete(run.id);
      this.pump();
    }
  }

  private finish(run: RunRecord, status: 'completed' | 'failed', result?: Record<string, unknown>, error?: string) {
    run.status = status;
    run.result = result;
    run.error = error;
    run.completed_at = new Date().toISOString();
    if (run.started_at) run.duration_ms = Date.parse(run.completed_at) - Date.parse(run.started_at);
    this.opts.log?.('run finished', { id: run.id, status, duration_ms: run.duration_ms, error });
  }

  private prune(): void {
    const cutoff = Date.now() - this.opts.ttlMs;
    for (const [id, r] of this.runs) {
      if (r.completed_at && Date.parse(r.completed_at) < cutoff) {
        this.runs.delete(id);
        this.eventSeq.delete(id);
      }
    }
  }
}
