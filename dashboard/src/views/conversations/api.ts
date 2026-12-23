// Stored AI conversations (docs/designs/AI_CONVERSATIONS.md, ai-backend/internal/api/conversations.go).
import type { AuthUser } from '../../auth/api';
import { api } from '../products/api';

export interface Conversation {
  id: number;
  kind: 'job' | 'sync' | 'call' | string;
  ref: string;
  product_id: number | null;
  product_name: string;
  feature: string;
  title: string;
  provider: string;
  model: string;
  message_count: number;
  bytes: number;
  created_at: string;
  updated_at: string;
  archived_at: string | null;
  archived_by_name: string;
}

export interface ConvMessage {
  seq: number;
  role: 'system' | 'user' | 'assistant' | 'note' | string;
  kind: 'prompt' | 'message' | 'reply' | 'feedback' | 'refusal' | 'run_result' | 'rebuilt' | 'error' | 'read_request' | 'read_result' | 'handoff' | 'review' | string;
  content: string;
  created_at: string;
  /** The LLM call this message belongs to; absent on messages stored before call IDs. */
  call_id?: string;
}

/** Status of an ai-manager request-reply request; "abandoned" = the backend stopped waiting. */
export type RequestStatus = 'pending' | 'processing' | 'completed' | 'failed' | 'abandoned' | string;

/** One ai-manager request-reply request of an LLM call (ai_llm_requests). */
export interface LLMRequest {
  request_id: string;
  call_id: string;
  /** Upstream provider the request was sent to (one per fallback step). */
  provider: string;
  status: RequestStatus;
  /** Final HTTP status of the AI call; null while it runs. */
  http_status: number | null;
  error: string | null;
  created_at: string;
  updated_at: string;
}

/** True while ai-manager may still answer the request. */
export const isRunning = (r: LLMRequest) => r.status === 'pending' || r.status === 'processing';

export interface Totals {
  conversations: number;
  messages: number;
  bytes: number;
}

export interface ConversationPage {
  items: Conversation[];
  total: number;
  page: number;
  page_size: number;
  totals: { archived: Totals; all: Totals };
}

export interface PrunePreview extends Totals {
  archived_before: string | null;
}

export interface PruneEntry {
  id: number;
  at: string;
  action: string;
  actor_name: string;
  as_user_id: string | null;
  detail: { archived_before?: string; conversations?: number; messages?: number; bytes?: number; error?: string };
}

const json = (body: unknown = {}): RequestInit => ({ method: 'POST', body: JSON.stringify(body) });

function qs(f: Record<string, string | number | undefined>): string {
  const u = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) if (v !== undefined && v !== '') u.set(k, String(v));
  const s = u.toString();
  return s ? `?${s}` : '';
}

export const listConversations = (f: Record<string, string | number | undefined>, signal?: AbortSignal) =>
  api<ConversationPage>(`/api/conversations${qs(f)}`, { signal });

export const getConversation = (id: number, sinceSeq = 0, signal?: AbortSignal) =>
  api<{ conversation: Conversation; messages: ConvMessage[]; requests?: LLMRequest[] }>(`/api/conversations/${id}${qs({ since_seq: sinceSeq || undefined })}`, { signal });

export const getJobConversation = (jobId: string, sinceSeq = 0, signal?: AbortSignal) =>
  api<{ conversation: Conversation | null; messages: ConvMessage[]; requests?: LLMRequest[]; restricted?: boolean; roles?: Conversation[] }>(
    `/api/jobs/${encodeURIComponent(jobId)}/conversation${qs({ since_seq: sinceSeq || undefined })}`,
    { signal },
  );

export const archiveConversation = (id: number) => api<Conversation>(`/api/conversations/${id}/archive`, json());
export const unarchiveConversation = (id: number) => api<Conversation>(`/api/conversations/${id}/unarchive`, json());

export const getPrunePreview = (signal?: AbortSignal) => api<PrunePreview>('/api/conversations/prune', { signal });
export const pruneArchived = (archivedBefore: string) => api<Totals>('/api/conversations/prune', json({ confirm: 'prune', archived_before: archivedBefore }));
export const listPrunes = (signal?: AbortSignal) => api<{ items: PruneEntry[] }>('/api/conversations/prunes', { signal });

/** Mirrors the backend: canVerify roles read messages and archive. */
export const canReadMessages = (u: AuthUser | null) => !!u && ['Admin', 'DevOps', 'Developer', 'QA', 'QC'].includes(u.role);

/** Prune is for an Admin acting as itself (never while impersonating). */
export const canPrune = (u: AuthUser | null) => !!u && u.role === 'Admin' && !u.impersonator;

export const conversationHref = (id: number) => `/conversations/${id}`;

export function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GB`;
}

/** A v2 role conversation's role from its ref "<job id>:<role>" (slice, spec, reviewer-<n>); "" for others. */
export function conversationRole(c: Pick<Conversation, 'kind' | 'ref'>): string {
  if (c.kind !== 'job') return '';
  const i = c.ref.indexOf(':');
  return i > 0 ? c.ref.slice(i + 1) : '';
}

export const KIND_LABEL: Record<string, string> = { job: 'Build', sync: 'Knowledge sync', call: 'Single call' };

/** Where a conversation's owner lives in the dashboard (null when it has no page). */
export function ownerHref(c: Pick<Conversation, 'kind' | 'ref' | 'product_id'>): string | null {
  if (c.kind === 'job') return `/jobs/${encodeURIComponent(conversationRole(c) ? c.ref.slice(0, c.ref.indexOf(':')) : c.ref)}`;
  if (c.kind === 'sync' && c.product_id) return `/products/${c.product_id}/knowledge?tab=syncs`;
  return null;
}
