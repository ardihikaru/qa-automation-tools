// Groups the stored messages of a conversation into LLM calls and lists the files each call sent.
// Nothing here is stored as such: calls come from the insert time, files from the headers the
// backend writes into the prompt (ai-backend/internal/services/caseauto).
import type { ConvMessage, LLMRequest } from './api';

/** One file (or listing / search result) whose content was sent to the model as prompt text. */
export interface Attachment {
  /** What it was sent as, e.g. "Role prompt", "Changed file", "Read". */
  label: string;
  /** Repo-qualified path as written in the prompt; "" when the prompt does not name the file. */
  path: string;
  /** full, clipped, range, refused or not served; "" when the prompt does not say. */
  status: string;
  /** Bytes served, when recorded (read results only). */
  bytes?: number;
}

/** One LLM call: what was new in its prompt, and its outcome. */
export interface LLMCall {
  /** 1-based position in the conversation. */
  n: number;
  /** Messages this call added to the conversation, in order (without the outcome). */
  sent: ConvMessage[];
  /** The model's answer or the failure note; null when none is stored. */
  outcome: ConvMessage | null;
  /** Files sent by the new messages, without duplicates. */
  attachments: Attachment[];
  /** True when the backend sent the whole conversation again instead of extending it. */
  rebuilt: boolean;
  /** The call's ID from its messages or requests; "" for calls stored before call IDs. */
  callId: string;
  /** ai-manager request-reply requests of this call, oldest first (one per fallback step). */
  requests: LLMRequest[];
  /** UTF-8 size of the messages this call added to the prompt (the part shown under Prompt). */
  promptBytes: number;
  /** UTF-8 size of the whole prompt the model received: every earlier message plus the new ones. */
  contextBytes: number;
  /** Sum of the recorded sizes of the attachments that were sent (only read results record one). */
  attachmentBytes: number;
  /** True when at least one sent attachment records its size, so attachmentBytes means something. */
  attachmentBytesKnown: boolean;
  /** UTF-8 size of the answer or failure note; 0 when none is stored. */
  answerBytes: number;
}

/** Shared encoder: counts bytes as the backend stores them (UTF-8), not UTF-16 string length. */
const encoder = new TextEncoder();

/** UTF-8 size of the given messages' content, summed. */
export const messageBytes = (messages: ConvMessage[]) =>
  // Each message is measured on its own; the backend stores them as separate rows.
  messages.reduce((sum, m) => sum + encoder.encode(m.content).length, 0);

/** The request-reply status of a call: its latest request's, or "" when none was recorded. */
export const callStatus = (call: LLMCall) => call.requests[call.requests.length - 1]?.status ?? '';

/** The statuses of a file that was asked for but whose content never reached the model. */
const NOT_SENT = new Set(['refused', 'not served']);

/** True when the content of the attachment really was part of the prompt. */
export const wasSent = (a: Attachment) => !NOT_SENT.has(a.status);

/** "PAGE OBJECT OF THE ROUTE" -> "Page object of the route". */
const sentence = (s: string) => s.charAt(0) + s.slice(1).toLowerCase();

/** The attachment a single prompt line announces, or null for an ordinary line. */
function attachmentOf(line: string): Attachment | null {
  // Stored read result: "[read <repo>:<path> @<sha> (<bytes>, <status>)]" (also list and grep).
  let m = /^\[(read|list|grep) (.+) @\S+ \((\d+), ([\w ]+)\)\]$/.exec(line);
  if (m) return { label: sentence(m[1].toUpperCase()), path: m[2], status: m[4], bytes: Number(m[3]) };
  // Role prompt file: "=== ROLE PROMPT <repo>:<path> ===".
  m = /^=== ROLE PROMPT (\S+) ===$/.exec(line);
  if (m) return { label: 'Role prompt', path: m[1], status: '' };
  // Always-included standards file: "=== <repo>:<path> (<sections>) ===".
  m = /^=== ([\w-]+:\S+(?: \(.+\))?) ===$/.exec(line);
  if (m) return { label: 'Standard', path: m[1], status: '' };
  // File put in the prompt by the backend: "<LABEL> <repo>:<path> (full|clipped):".
  m = /^((?:EXISTING |CHANGED |FRONTEND )?(?:PAGE OBJECT(?: OF THE (?:ROUTE|HANDOFF))?|FILE|SOURCE)) ([\w-]+:\S+) \((full|clipped)\):$/.exec(line);
  if (m) return { label: sentence(m[1]), path: m[2], status: m[3] };
  // The same labels when the file could not be read: "<LABEL> <path>: [not served: <why>]".
  m = /^((?:CHANGED |FRONTEND )?(?:PAGE OBJECT OF THE (?:ROUTE|HANDOFF)|FILE|SOURCE)) "?(.+?)"?: \[not served: .*\]$/.exec(line);
  if (m) return { label: sentence(m[1]), path: m[2], status: 'not served' };
  // The spec being updated: "CURRENT FILE <path>:".
  m = /^CURRENT FILE (\S+):$/.exec(line);
  if (m) return { label: 'Current file', path: m[1], status: '' };
  // Folder listing: "LIST <repo>:<path>".
  m = /^LIST ([\w-]+:\S+)$/.exec(line);
  if (m) return { label: 'List', path: m[1], status: '' };
  // Page object given to the spec role: "// automation:<path>".
  m = /^\/\/ (automation:\S+)$/.exec(line);
  if (m) return { label: 'Page object', path: m[1], status: '' };
  // The prompt includes these two files without naming them.
  if (line === 'FIXTURE FILE (clipped):') return { label: 'Fixture file', path: '', status: 'clipped' };
  if (line === 'EXAMPLE SPEC:') return { label: 'Example spec', path: '', status: '' };
  return null;
}

/** The files announced in the given messages, first mention first, each listed once. */
export function listAttachments(messages: ConvMessage[]): Attachment[] {
  // Keyed by everything shown, so the same file read twice with another status stays visible.
  const found = new Map<string, Attachment>();
  for (const m of messages) {
    // The model's own text never attaches anything; it only asks for files.
    if (m.role === 'assistant' || m.role === 'note') continue;
    for (const line of m.content.split('\n')) {
      const a = attachmentOf(line.trimEnd());
      // Unnamed files cannot be told apart, so every mention counts.
      if (a) found.set(a.path ? `${a.label}|${a.path}|${a.status}` : `#${found.size}`, a);
    }
  }
  return [...found.values()];
}

/** The last message of an exchange when it is the answer (role assistant) or the failure note. */
const isOutcome = (m: ConvMessage) => m.role === 'assistant' || m.kind === 'error';

/**
 * Splits the messages into LLM calls. The backend stores a call with one INSERT, so its messages
 * share created_at (milliseconds). Grouping on that, not on each assistant message, keeps old
 * replies that a rebuilt conversation sends again inside the call that sent them.
 */
export function groupCalls(messages: ConvMessage[], requests: LLMRequest[] = []): LLMCall[] {
  // Consecutive messages with the same insert time form one exchange.
  const groups: ConvMessage[][] = [];
  for (const m of messages) {
    const current = groups[groups.length - 1];
    if (current && current[0].created_at === m.created_at) current.push(m);
    else groups.push([m]);
  }
  // Requests by call ID, in the order the backend recorded them.
  const byCall = new Map<string, LLMRequest[]>();
  for (const r of requests) byCall.set(r.call_id, [...(byCall.get(r.call_id) ?? []), r]);
  // Running UTF-8 size of every message stored before the current call (its prompt context).
  let earlierBytes = 0;
  const calls: LLMCall[] = groups.map((group, i) => {
    const last = group[group.length - 1];
    const outcome = isOutcome(last) ? last : null;
    const sent = outcome ? group.slice(0, -1) : group;
    const callId = group.find((m) => m.call_id)?.call_id ?? '';
    const own = (callId && byCall.get(callId)) || [];
    byCall.delete(callId);
    const attachments = listAttachments(sent);
    const rebuilt = sent.some((m) => m.kind === 'rebuilt');
    // Only attachments whose content reached the model count towards the total.
    const sized = attachments.filter((a) => wasSent(a) && a.bytes !== undefined);
    const promptBytes = messageBytes(sent);
    const answerBytes = outcome ? messageBytes([outcome]) : 0;
    // A rebuilt call sends its own messages as the whole conversation; otherwise earlier ones ride along.
    const contextBytes = rebuilt ? promptBytes : earlierBytes + promptBytes;
    // The next call's context is this call's context plus its answer.
    earlierBytes = contextBytes + answerBytes;
    return {
      n: i + 1,
      sent,
      outcome,
      attachments,
      rebuilt,
      callId,
      requests: own,
      promptBytes,
      contextBytes,
      // Sum of the recorded sizes; 0 when none was recorded.
      attachmentBytes: sized.reduce((sum, a) => sum + (a.bytes ?? 0), 0),
      attachmentBytesKnown: sized.length > 0,
      answerBytes,
    };
  });
  // Requests whose call has no stored messages yet: the call is still running (or its exchange
  // was not stored). Shown after the stored calls, in submit order.
  for (const [callId, own] of byCall) {
    // Nothing is stored for a running call yet, so its prompt, attachment and answer sizes are 0;
    // its context is everything stored so far.
    calls.push({
      n: calls.length + 1,
      sent: [],
      outcome: null,
      attachments: [],
      rebuilt: false,
      callId,
      requests: own,
      promptBytes: 0,
      contextBytes: earlierBytes,
      attachmentBytes: 0,
      attachmentBytesKnown: false,
      answerBytes: 0,
    });
  }
  return calls;
}
