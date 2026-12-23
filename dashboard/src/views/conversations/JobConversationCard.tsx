// The job page's "AI conversation" card: polls new messages (since_seq) every 2 s while the job runs.
// A v2 case_create job (CASE_AUTOMATION_AGENT.md section 9) has no job conversation but one per
// role ("roles": refs "<job id>:slice", ":spec", ":reviewer-<n>"): one thread per role, as tabs.
import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import ConversationThread from '../../components/ConversationThread';
import { ApiError, errorText, isAbort } from '../knowledge/api';
import ArchiveButton from './ArchiveButton';
import { ConvMessage, Conversation, LLMRequest, conversationHref, conversationRole, formatBytes, getConversation, getJobConversation } from './api';

const POLL_MS = 2000;

export default function JobConversationCard({ jobId, terminal }: { jobId: string; terminal: boolean }) {
  const [conv, setConv] = useState<Conversation | null>(null);
  const [messages, setMessages] = useState<ConvMessage[]>([]);
  // Request-reply rows: small, so every poll returns the whole list and replaces it.
  const [requests, setRequests] = useState<LLMRequest[]>([]);
  const [restricted, setRestricted] = useState(false);
  const [roles, setRoles] = useState<Conversation[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [reload, setReload] = useState(0);
  const seq = useRef(0);

  useEffect(() => {
    seq.current = 0;
    setMessages([]);
    setRequests([]);
    setConv(null);
    setRoles([]);
    setLoaded(false);
  }, [jobId, reload]);

  useEffect(() => {
    const ac = new AbortController();
    let timer: number | undefined;
    let finalPass = false;
    const tick = async () => {
      try {
        const r = await getJobConversation(jobId, seq.current, ac.signal);
        if (ac.signal.aborted) return;
        setConv(r.conversation);
        setRestricted(!!r.restricted);
        if (Array.isArray(r.roles)) {
          const next = r.roles;
          setRoles((cur) => (sameRoles(cur, next) ? cur : next));
        }
        setRequests((cur) => sameRequests(cur, r.requests ?? []) ? cur : (r.requests ?? []));
        const fresh = r.messages.filter((m) => m.seq > seq.current);
        if (fresh.length) {
          seq.current = Math.max(...fresh.map((m) => m.seq));
          setMessages((cur) => [...cur, ...fresh]);
        }
        setError(null);
        setLoaded(true);
      } catch (e) {
        if (ac.signal.aborted || isAbort(e)) return;
        setError(errorText(e, 'Could not load the conversation'));
      }
      // Poll while the job runs, then once more to pick up the last reply.
      if (!terminal || !finalPass) {
        finalPass = terminal;
        timer = window.setTimeout(tick, POLL_MS);
      }
    };
    tick();
    return () => {
      ac.abort();
      window.clearTimeout(timer);
    };
  }, [jobId, terminal, reload]);

  return (
    <section aria-labelledby="job-conversation" className="card min-w-0">
      <div className="card-header flex flex-wrap items-center gap-2">
        <h2 id="job-conversation" className="font-medium text-gray-900">
          AI conversation
        </h2>
        {conv && (
          <span className="text-xs text-gray-500 tabular-nums">
            {conv.message_count} messages · {formatBytes(conv.bytes)}
            {conv.model && ` · ${conv.model}`}
          </span>
        )}
        {conv && (
          <span className="ml-auto flex items-center gap-2">
            {!conv.archived_at && (
              <Link to={conversationHref(conv.id)} className="text-sm text-primary-700 hover:underline">
                Open
              </Link>
            )}
            {!restricted && <ArchiveButton conversation={conv} onDone={() => setReload((n) => n + 1)} compact />}
          </span>
        )}
      </div>
      <div className="card-body min-w-0">
        {error && (
          <p role="alert" className="mb-2 text-sm text-amber-800">
            {error}
          </p>
        )}
        {!loaded ? (
          <p className="text-sm text-gray-500">Loading the conversation…</p>
        ) : !conv && roles.length > 0 ? (
          <RoleThreads roles={roles} terminal={terminal} />
        ) : !conv ? (
          <p className="text-sm text-gray-500">{terminal ? 'No AI conversation is stored for this job (it may predate conversation history, or it was pruned).' : 'The conversation appears after the first AI reply.'}</p>
        ) : conv.archived_at ? (
          <p className="text-sm text-gray-600">
            This conversation is archived.{' '}
            <Link to={conversationHref(conv.id)} className="text-primary-700 hover:underline">
              Open it
            </Link>{' '}
            or unarchive it here.
          </p>
        ) : restricted ? (
          <p className="text-sm text-gray-600">Your role cannot read the messages of AI conversations.</p>
        ) : (
          <ConversationThread messages={messages} requests={requests} conversationId={conv.id} />
        )}
      </div>
    </section>
  );
}

/** Same request rows in the same state: keeps the array (and the thread's memo) when nothing changed. */
const sameRequests = (a: LLMRequest[], b: LLMRequest[]) =>
  a.length === b.length && a.every((r, i) => r.request_id === b[i].request_id && r.status === b[i].status && r.updated_at === b[i].updated_at);

const sameRoles = (a: Conversation[], b: Conversation[]) =>
  a.length === b.length && a.every((c, i) => c.id === b[i].id && c.message_count === b[i].message_count && c.archived_at === b[i].archived_at);

/** "slice" -> "Slice", "reviewer-2" -> "Reviewer 2". */
const roleLabel = (c: Conversation) => {
  const r = conversationRole(c) || c.title || c.ref;
  const m = /^reviewer-(\d+)$/.exec(r);
  if (m) return `Reviewer ${m[1]}`;
  return r.charAt(0).toUpperCase() + r.slice(1);
};

/** One thread per role: a tab per role conversation; the open one polls its new messages. */
function RoleThreads({ roles, terminal }: { roles: Conversation[]; terminal: boolean }) {
  const [selected, setSelected] = useState<number>(roles[0].id);
  const current = roles.find((c) => c.id === selected) ?? roles[0];
  return (
    <div className="space-y-3 min-w-0">
      <div role="tablist" aria-label="Role conversations" className="flex flex-wrap gap-1 border-b border-gray-200">
        {roles.map((c) => {
          const on = c.id === current.id;
          return (
            <button
              key={c.id}
              type="button"
              role="tab"
              id={`role-tab-${c.id}`}
              aria-selected={on}
              aria-controls={`role-panel-${c.id}`}
              onClick={() => setSelected(c.id)}
              className={`-mb-px inline-flex items-center gap-1.5 border-b-2 px-3 py-1.5 text-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 ${
                on ? 'border-primary-600 font-medium text-primary-700' : 'border-transparent text-gray-600 hover:text-gray-900'
              }`}
            >
              {roleLabel(c)}
              <span className="text-xs tabular-nums text-gray-500">{c.message_count}</span>
            </button>
          );
        })}
      </div>
      <div role="tabpanel" id={`role-panel-${current.id}`} aria-labelledby={`role-tab-${current.id}`} className="min-w-0">
        <RoleThread key={current.id} conv={current} terminal={terminal} />
      </div>
    </div>
  );
}

function RoleThread({ conv, terminal }: { conv: Conversation; terminal: boolean }) {
  const [messages, setMessages] = useState<ConvMessage[]>([]);
  // Request-reply rows: small, so every poll returns the whole list and replaces it.
  const [requests, setRequests] = useState<LLMRequest[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [denied, setDenied] = useState(false);
  const seq = useRef(0);
  const archived = !!conv.archived_at;

  useEffect(() => {
    if (archived) return;
    const ac = new AbortController();
    let timer: number | undefined;
    let finalPass = false;
    const tick = async () => {
      try {
        const r = await getConversation(conv.id, seq.current, ac.signal);
        if (ac.signal.aborted) return;
        setRequests((cur) => sameRequests(cur, r.requests ?? []) ? cur : (r.requests ?? []));
        const fresh = r.messages.filter((m) => m.seq > seq.current);
        if (fresh.length) {
          seq.current = Math.max(...fresh.map((m) => m.seq));
          setMessages((cur) => [...cur, ...fresh]);
        }
        setError(null);
        setLoaded(true);
      } catch (e) {
        if (ac.signal.aborted || isAbort(e)) return;
        if (e instanceof ApiError && e.status === 403) {
          setDenied(true);
          setLoaded(true);
          return;
        }
        setError(errorText(e, 'Could not load the conversation'));
      }
      if (!terminal || !finalPass) {
        finalPass = terminal;
        timer = window.setTimeout(tick, POLL_MS);
      }
    };
    tick();
    return () => {
      ac.abort();
      window.clearTimeout(timer);
    };
  }, [conv.id, terminal, archived]);

  return (
    <div className="space-y-2 min-w-0">
      <div className="flex flex-wrap items-center gap-2 text-xs text-gray-500">
        <span className="font-mono break-all">{conv.title || conv.ref}</span>
        <span className="tabular-nums">
          {conv.message_count} messages · {formatBytes(conv.bytes)}
          {conv.model && ` · ${conv.model}`}
        </span>
        <Link to={conversationHref(conv.id)} className="ml-auto text-sm text-primary-700 hover:underline">
          Open
        </Link>
      </div>
      {error && (
        <p role="alert" className="text-sm text-amber-800">
          {error}
        </p>
      )}
      {archived ? (
        <p className="text-sm text-gray-600">This conversation is archived.</p>
      ) : !loaded ? (
        <p className="text-sm text-gray-500">Loading the conversation…</p>
      ) : denied ? (
        <p className="text-sm text-gray-600">Your role cannot read the messages of AI conversations.</p>
      ) : (
        <ConversationThread messages={messages} requests={requests} conversationId={conv.id} />
      )}
    </div>
  );
}
