// One stored AI conversation as a list of LLM calls (docs/designs/AI_CONVERSATIONS.md section 6):
// one accordion per call, holding the files it sent, its prompt and the answer.
// Replies and reviewer feedback are markdown (safe renderer: React elements only, no raw HTML);
// prompts, refusals and run results are machine-built text shown as text nodes in a <pre>.
// v2 role conversations (CASE_AUTOMATION_AGENT.md section 9) add read_request / read_result (the
// read protocol: one compact, muted line each, open on demand) and handoff / review (the reply's
// HANDOFF: / REVIEW: JSON block, shown as a summary and pretty-printed JSON).
// Each call also shows its ai-manager request-reply status (pending, processing, completed,
// failed, abandoned); a call that is still running is listed before its answer is stored.
import { useMemo, useState } from 'react';
import type { ReactNode } from 'react';
// Bot is the icon of the "LLM call" badge; Loader2 spins on a running request.
import { Bot, ChevronRight, Loader2 } from 'lucide-react';
import Markdown from '../views/assistants/Markdown';
import type { ConvMessage, LLMRequest } from '../views/conversations/api';
import { formatBytes, isRunning } from '../views/conversations/api';
import type { Attachment, LLMCall } from '../views/conversations/calls';
import { callStatus, groupCalls, wasSent } from '../views/conversations/calls';

const LONG = 600;

const LABEL: Record<string, string> = {
  prompt: 'Prompt',
  message: 'Message',
  reply: 'AI reply',
  feedback: 'Reviewer feedback',
  refusal: 'Reply refused',
  run_result: 'Run result',
  rebuilt: 'Note',
  error: 'Call failed',
  read_request: 'Read request',
  read_result: 'Read result',
  handoff: 'Handoff',
  review: 'Review',
};

const TONE: Record<string, string> = {
  prompt: 'border-gray-200 bg-gray-50',
  message: 'border-gray-200 bg-white',
  reply: 'border-primary-200 bg-white',
  feedback: 'border-amber-300 bg-amber-50',
  refusal: 'border-red-200 bg-red-50/60',
  run_result: 'border-gray-200 bg-gray-50',
  rebuilt: 'border-dashed border-gray-300 bg-white',
  error: 'border-red-300 bg-red-50',
  read_request: 'border-gray-100 bg-gray-50/60',
  read_result: 'border-gray-100 bg-gray-50/60',
  handoff: 'border-primary-200 bg-white',
  review: 'border-violet-200 bg-white',
};

/** The read protocol: machine traffic, shown on one muted line and collapsed. */
const COMPACT_KINDS = new Set(['read_request', 'read_result']);

/** The fenced block after the first `<marker>:` line of a role reply, parsed as JSON (null when absent or invalid). */
function markerJSON(content: string, marker: 'HANDOFF' | 'REVIEW'): Record<string, unknown> | null {
  const lines = content.split('\n');
  const at = lines.findIndex((l) => l.trim() === `${marker}:`);
  if (at < 0) return null;
  let i = at + 1;
  while (i < lines.length && !/^\s*(```|~~~)/.test(lines[i])) i++;
  const body: string[] = [];
  for (i++; i < lines.length && !/^\s*(```|~~~)\s*$/.test(lines[i]); i++) body.push(lines[i]);
  try {
    const v = JSON.parse(body.join('\n'));
    return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
  } catch {
    return null;
  }
}

const str = (v: unknown) => (typeof v === 'string' ? v : '');
const list = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);

const STATUS_TONE: Record<string, string> = {
  READY_FOR_REVIEW: 'bg-blue-100 text-blue-800',
  APPROVED: 'badge-success',
  CHANGES_REQUIRED: 'bg-amber-100 text-amber-800',
  BLOCKED: 'badge-error',
};

/** HANDOFF / REVIEW reply: a short summary, then the JSON block pretty-printed, then the raw reply on demand. */
function StructuredReply({ m }: { m: ConvMessage }) {
  const marker = m.kind === 'review' ? 'REVIEW' : 'HANDOFF';
  const data = markerJSON(m.content, marker);
  const [raw, setRaw] = useState(false);
  if (!data) return <Pre text={m.content} />;
  const status = str(data.status);
  const findings = list(data.findings);
  const changed = list(data.changed).map(str).filter(Boolean);
  const blocked = str(data.blocked_reason);
  return (
    <div className="space-y-2 min-w-0">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-gray-700">
        {status && <span className={`badge ${STATUS_TONE[status] ?? 'bg-gray-100 text-gray-700'}`}>{status}</span>}
        {str(data.app) && (
          <span>
            app <span className="font-mono text-gray-900">{str(data.app)}</span>
          </span>
        )}
        {str(data.route) && (
          <span className="min-w-0 break-all">
            route <span className="font-mono text-gray-900">{str(data.route)}</span>
          </span>
        )}
        {m.kind === 'handoff' && <span>{changed.length} changed file(s)</span>}
        {m.kind === 'review' && <span>{findings.length} finding(s)</span>}
      </div>
      {blocked && <p className="text-sm text-red-800 break-words">Blocked: {blocked}</p>}
      <pre tabIndex={0} aria-label={`${marker} JSON`} className="max-h-[28rem] overflow-auto whitespace-pre-wrap break-words rounded bg-gray-50 p-3 font-mono text-xs text-gray-800 [overflow-wrap:anywhere]">
        {JSON.stringify(data, null, 2)}
      </pre>
      <button type="button" aria-expanded={raw} onClick={() => setRaw((o) => !o)} className="inline-flex items-center gap-1 rounded px-2 py-1 text-xs text-primary-700 hover:bg-gray-50">
        <ChevronRight className={`h-3.5 w-3.5 transition-transform ${raw ? 'rotate-90' : ''}`} aria-hidden="true" />
        {raw ? 'Hide the full reply' : 'Show the full reply'}
      </button>
      {raw && <Pre text={m.content} />}
    </div>
  );
}

/** read_request / read_result: one muted line, the text on demand. */
function CompactBlock({ m, startOpen }: { m: ConvMessage; startOpen: boolean }) {
  const [open, setOpen] = useState(startOpen);
  const first = m.content.split('\n').find((l) => l.trim() !== '') ?? '';
  return (
    <li className={`rounded border ${TONE[m.kind]} min-w-0`} data-kind={m.kind}>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
        className="flex w-full min-w-0 items-center gap-2 px-3 py-1 text-left text-xs text-gray-500 hover:text-gray-700"
      >
        <ChevronRight className={`h-3 w-3 shrink-0 transition-transform ${open ? 'rotate-90' : ''}`} aria-hidden="true" />
        <span className="shrink-0 font-medium">{LABEL[m.kind]}</span>
        <span className="shrink-0 tabular-nums">#{m.seq}</span>
        {!open && <span className="min-w-0 truncate font-mono">{first}</span>}
      </button>
      {open && (
        <div className="border-t border-black/5 px-3 py-2 min-w-0">
          <Pre text={m.content} />
        </div>
      )}
    </li>
  );
}

/** Written by a model or a person: rendered as markdown. */
const MARKDOWN_KINDS = new Set(['reply', 'feedback']);

const fmtTime = (at: string) => {
  const d = new Date(at);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString([], { hour12: false });
};

function Pre({ text }: { text: string }) {
  return (
    <pre tabIndex={0} className="max-h-[28rem] overflow-auto whitespace-pre-wrap break-words rounded bg-white/70 p-3 font-mono text-xs text-gray-800 [overflow-wrap:anywhere]">
      {text}
    </pre>
  );
}

/** startOpen shows text that is otherwise collapsed: the reader already opened the call around it. */
function MessageBlock({ m, idPrefix, startOpen }: { m: ConvMessage; idPrefix: string; startOpen: boolean }) {
  if (COMPACT_KINDS.has(m.kind)) return <CompactBlock m={m} startOpen={startOpen} />;
  return <FullBlock m={m} idPrefix={idPrefix} startOpen={startOpen} />;
}

function FullBlock({ m, idPrefix, startOpen }: { m: ConvMessage; idPrefix: string; startOpen: boolean }) {
  const long = m.content.length > LONG;
  const collapsible = (m.kind === 'prompt' || m.kind === 'run_result' || m.kind === 'refusal' || m.role === 'system') && long;
  const [open, setOpen] = useState(startOpen || !collapsible);
  const label = m.role === 'system' ? 'System prompt' : (LABEL[m.kind] ?? m.kind);
  const structured = m.kind === 'handoff' || m.kind === 'review';
  const md = !structured && (MARKDOWN_KINDS.has(m.kind) || m.role === 'assistant');
  const note = m.role === 'note';

  return (
    <li className={`rounded-lg border ${TONE[m.kind] ?? 'border-gray-200 bg-white'} min-w-0`} data-kind={m.kind}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-xs text-gray-600">
        <span className="font-semibold text-gray-800">{label}</span>
        {!note && <span className="font-mono">{m.role}</span>}
        <span className="tabular-nums">#{m.seq}</span>
        <time dateTime={m.created_at}>{fmtTime(m.created_at)}</time>
        {collapsible && (
          <button type="button" aria-expanded={open} onClick={() => setOpen((o) => !o)} className="ml-auto inline-flex items-center gap-1 rounded px-2 py-1 text-primary-700 hover:bg-white">
            <ChevronRight className={`h-3.5 w-3.5 transition-transform ${open ? 'rotate-90' : ''}`} aria-hidden="true" />
            {open ? 'Hide' : `Show (${formatBytes(new TextEncoder().encode(m.content).length)})`}
          </button>
        )}
      </div>
      {open && (
        <div className="border-t border-black/5 px-3 py-3 min-w-0">
          {note ? (
            <p className={`text-sm ${m.kind === 'error' ? 'text-red-800' : 'text-gray-600'} break-words`}>{m.content}</p>
          ) : structured ? (
            <StructuredReply m={m} />
          ) : md ? <Markdown source={m.content} idPrefix={idPrefix} showLinkHost empty="(empty)" /> : <Pre text={m.content} />}
        </div>
      )}
    </li>
  );
}

/** Badge colour of an attachment status; other statuses are grey. */
const ATTACHMENT_TONE: Record<string, string> = {
  full: 'badge-success',
  clipped: 'bg-amber-100 text-amber-800',
  range: 'bg-blue-100 text-blue-800',
  refused: 'badge-error',
  'not served': 'badge-error',
};

/** The files a call sent, one per line: what it was sent as, path, size and status. */
function AttachmentList({ items }: { items: Attachment[] }) {
  // Say so explicitly: an empty section would look like missing data.
  if (items.length === 0) return <p className="text-sm text-gray-500">No files found in this prompt.</p>;
  return (
    <ul className="max-h-60 divide-y divide-gray-100 overflow-auto rounded border border-gray-200 bg-white" tabIndex={0} aria-label="Attached files">
      {items.map((a, i) => (
        // The list never reorders, so the index is a stable key.
        <li key={i} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 text-xs text-gray-600">
          <span className="font-medium text-gray-700">{a.label}</span>
          {/* Long paths wrap instead of widening the page. */}
          <span className="min-w-0 break-all font-mono text-gray-900">{a.path || '(file name not recorded)'}</span>
          <span className="ml-auto flex shrink-0 items-center gap-2">
            {/* The size is only recorded for read results that were served. */}
            {a.bytes !== undefined && wasSent(a) && <span className="tabular-nums">{formatBytes(a.bytes)}</span>}
            {a.status && <span className={`badge ${ATTACHMENT_TONE[a.status] ?? 'bg-gray-100 text-gray-700'}`}>{a.status}</span>}
          </span>
        </li>
      ))}
    </ul>
  );
}

/** Badge colour of a request-reply status; unknown statuses are grey. */
const REQUEST_TONE: Record<string, string> = {
  pending: 'bg-gray-100 text-gray-700',
  processing: 'bg-blue-100 text-blue-800',
  completed: 'badge-success',
  failed: 'badge-error',
  abandoned: 'bg-amber-100 text-amber-800',
};

/** What each status means, for the badge tooltip and screen readers. */
const REQUEST_HINT: Record<string, string> = {
  pending: 'Queued in ai-manager, waiting for a free slot',
  processing: 'ai-manager is running the AI call',
  completed: 'ai-manager finished the AI call',
  failed: 'ai-manager finished the AI call with an error',
  abandoned: 'This backend stopped waiting; ai-manager may still finish it',
};

/** One request-reply status as a badge: text plus a spinner while running, never colour alone. */
function RequestBadge({ status }: { status: string }) {
  const running = status === 'pending' || status === 'processing';
  return (
    <span className={`badge shrink-0 gap-1 ${REQUEST_TONE[status] ?? 'bg-gray-100 text-gray-700'}`} title={REQUEST_HINT[status]}>
      {running && <Loader2 className="h-3 w-3 animate-spin motion-reduce:animate-none" aria-hidden="true" />}
      {status}
    </span>
  );
}

/** The ai-manager requests of a call: one line per fallback step, newest last. */
function RequestList({ items }: { items: LLMRequest[] }) {
  return (
    <ul className="divide-y divide-gray-100 rounded border border-gray-200 bg-white" aria-label="Request-reply requests">
      {items.map((r) => (
        <li key={r.request_id} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-1.5 text-xs text-gray-600">
          <RequestBadge status={r.status} />
          <span className="font-medium text-gray-700">{r.provider || 'provider not recorded'}</span>
          {/* The ID is what ai-manager knows the request by: selectable for a manual lookup. */}
          <span className="min-w-0 break-all font-mono text-gray-900 select-all">{r.request_id}</span>
          {r.http_status !== null && <span className="tabular-nums">HTTP {r.http_status}</span>}
          <time dateTime={r.updated_at} className="ml-auto">{fmtTime(r.updated_at)}</time>
          {r.error && <p className="w-full break-words text-red-800">{r.error}</p>}
        </li>
      ))}
    </ul>
  );
}

/** Heading of one part of an opened call. */
function PartTitle({ children }: { children: ReactNode }) {
  return <h4 className="text-xs font-semibold uppercase tracking-wide text-gray-500">{children}</h4>;
}

/** Stable empty default, so the memo above does not regroup on every render. */
const NO_REQUESTS: LLMRequest[] = [];

/** One LLM call as an accordion: the header names the outcome, the body holds files, prompt and answer. */
function CallBlock({ call, conversationId, startOpen }: { call: LLMCall; conversationId: number; startOpen: boolean }) {
  const [open, setOpen] = useState(startOpen);
  const { outcome, sent, attachments } = call;
  // Refused and unreadable files are listed, but not counted as sent.
  const files = attachments.filter(wasSent).length;
  // "3 file(s)", plus their total size when at least one size was recorded (read results only).
  const filesText = `${files} file(s)${call.attachmentBytesKnown ? `, ${formatBytes(call.attachmentBytes)}` : ''}`;
  // Tooltip of the prompt size: the new part is shown, the whole prompt sent is larger after call 1.
  const promptHint = `New in this call: ${formatBytes(call.promptBytes)}. Whole prompt sent (with earlier messages): ${formatBytes(call.contextBytes)}.`;
  // Tooltip of the attachment total: says which sizes it is made of.
  const filesHint = call.attachmentBytesKnown ? 'Total size of the attachments that record one (read results)' : 'No attachment of this call records its size';
  const failed = outcome?.kind === 'error';
  // Request-reply status of the call ("" when ai-manager was not called in that mode).
  const status = callStatus(call);
  const running = call.requests.some(isRunning);
  // Ties the header button to the panel it opens.
  const panelId = `c${conversationId}-call-${call.n}`;
  // A stored call has a message; a running one only has its first request.
  const at = (outcome ?? sent[0])?.created_at ?? call.requests[0]?.created_at ?? '';
  return (
    <li className={`min-w-0 rounded-lg border border-l-4 bg-white ${failed ? 'border-red-200 border-l-red-500' : 'border-gray-200 border-l-indigo-500'}`} data-call={call.n} data-request-status={status || undefined}>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={panelId}
        onClick={() => setOpen((o) => !o)}
        className="flex w-full min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-lg px-3 py-2 text-left text-xs text-gray-600 hover:bg-gray-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500"
      >
        <ChevronRight className={`h-4 w-4 shrink-0 transition-transform ${open ? 'rotate-90' : ''}`} aria-hidden="true" />
        {/* The marker of an LLM call: text plus icon, so it does not rely on colour alone. */}
        <span className="badge shrink-0 gap-1 bg-indigo-100 text-indigo-800">
          <Bot className="h-3 w-3" aria-hidden="true" />
          LLM call #{call.n}
        </span>
        {/* What came back: AI reply, Read request, Handoff, Review or Call failed. */}
        <span className={`font-semibold ${failed ? 'text-red-800' : 'text-gray-800'}`}>
          {outcome ? (LABEL[outcome.kind] ?? outcome.kind) : running ? 'Waiting for the answer' : 'No answer stored'}
        </span>
        {status && <RequestBadge status={status} />}
        {/* Sizes of the call: prompt sent, attachments, answer. Text labels, never colour alone. */}
        {sent.length > 0 && (
          <span className="tabular-nums" title={promptHint}>
            Prompt {formatBytes(call.promptBytes)}
          </span>
        )}
        {sent.length > 0 && (
          <span className="tabular-nums" title={filesHint}>
            Attachments {filesText}
          </span>
        )}
        {/* The answer size is only known once the answer is stored. */}
        {outcome && <span className="tabular-nums">Answer {formatBytes(call.answerBytes)}</span>}
        <time dateTime={at} className="ml-auto">{fmtTime(at)}</time>
      </button>
      {open && (
        <div id={panelId} className="min-w-0 space-y-4 border-t border-gray-100 px-3 py-3">
          {call.requests.length > 0 && (
            <section className="space-y-2">
              <PartTitle>Request-reply ({call.requests.length})</PartTitle>
              <RequestList items={call.requests} />
            </section>
          )}
          {/* The prompt is stored together with the answer, so a running call has none yet. */}
          {sent.length === 0 && !outcome && <p className="text-sm text-gray-500">The prompt and the answer are stored when the call finishes.</p>}
          {sent.length > 0 && (
          <section className="space-y-2">
            <PartTitle>Attachments ({filesText})</PartTitle>
            <AttachmentList items={attachments} />
          </section>
          )}
          {sent.length > 0 && (
          <section className="space-y-2">
            {/* New part first; the whole prompt sent differs from it only after the first call. */}
            <PartTitle>
              Prompt ({formatBytes(call.promptBytes)}
              {call.contextBytes !== call.promptBytes && `, whole prompt sent ${formatBytes(call.contextBytes)}`})
            </PartTitle>
            {/* The model always receives the whole conversation; only the new part is repeated here. */}
            {call.n > 1 && !call.rebuilt && <p className="text-xs text-gray-500">New in this call. The earlier messages of this conversation were sent along as context.</p>}
            <ol className="space-y-2">
              {sent.map((m) => (
                // A rebuilt call repeats many old messages, so its long ones stay collapsed.
                <MessageBlock key={m.seq} m={m} idPrefix={`c${conversationId}-${m.seq}-`} startOpen={!call.rebuilt} />
              ))}
            </ol>
          </section>
          )}
          {outcome && (
            <section className="space-y-2">
              <PartTitle>Answer ({formatBytes(call.answerBytes)})</PartTitle>
              <ol>
                <MessageBlock m={outcome} idPrefix={`c${conversationId}-${outcome.seq}-`} startOpen />
              </ol>
            </section>
          )}
        </div>
      )}
    </li>
  );
}

export default function ConversationThread({
  messages,
  requests = NO_REQUESTS,
  conversationId,
}: {
  messages: ConvMessage[];
  /** Request-reply rows of the conversation; their status is shown per call. */
  requests?: LLMRequest[];
  conversationId: number;
}) {
  // Prompts can be large and the job page re-renders while polling: regroup only on new data.
  const calls = useMemo(() => groupCalls(messages, requests), [messages, requests]);
  if (calls.length === 0) return <p className="text-sm text-gray-500">No messages stored.</p>;
  return (
    <ol className="space-y-3" aria-label="AI conversation">
      {calls.map((call) => (
        // A conversation with a single call opens it: there is nothing to choose from.
        <CallBlock key={call.n} call={call} conversationId={conversationId} startOpen={calls.length === 1} />
      ))}
    </ol>
  );
}
