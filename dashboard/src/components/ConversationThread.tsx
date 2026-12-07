// One stored AI conversation, message by message (docs/designs/AI_CONVERSATIONS.md section 6).
// Replies and reviewer feedback are markdown (safe renderer: React elements only, no raw HTML);
// prompts, refusals and run results are machine-built text shown as text nodes in a <pre>.
// v2 role conversations (CASE_AUTOMATION_AGENT.md section 9) add read_request / read_result (the
// read protocol: one compact, muted line each, open on demand) and handoff / review (the reply's
// HANDOFF: / REVIEW: JSON block, shown as a summary and pretty-printed JSON).
import { useState } from 'react';
import { ChevronRight } from 'lucide-react';
import Markdown from '../views/assistants/Markdown';
import type { ConvMessage } from '../views/conversations/api';
import { formatBytes } from '../views/conversations/api';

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
function CompactBlock({ m }: { m: ConvMessage }) {
  const [open, setOpen] = useState(false);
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

function MessageBlock({ m, idPrefix }: { m: ConvMessage; idPrefix: string }) {
  if (COMPACT_KINDS.has(m.kind)) return <CompactBlock m={m} />;
  return <FullBlock m={m} idPrefix={idPrefix} />;
}

function FullBlock({ m, idPrefix }: { m: ConvMessage; idPrefix: string }) {
  const long = m.content.length > LONG;
  const collapsible = (m.kind === 'prompt' || m.kind === 'run_result' || m.kind === 'refusal' || m.role === 'system') && long;
  const [open, setOpen] = useState(!collapsible);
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

export default function ConversationThread({ messages, conversationId }: { messages: ConvMessage[]; conversationId: number }) {
  if (messages.length === 0) return <p className="text-sm text-gray-500">No messages stored.</p>;
  return (
    <ol className="space-y-3" aria-label="AI conversation">
      {messages.map((m) => (
        <MessageBlock key={m.seq} m={m} idPrefix={`c${conversationId}-${m.seq}-`} />
      ))}
    </ol>
  );
}
