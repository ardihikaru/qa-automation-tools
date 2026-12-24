// The job page's v2 (role-based) case_create parts (docs/designs/CASE_AUTOMATION_AGENT.md section 10):
// the approval card's additions (files per role as a tree, slice handoff, review, check, "passed N×",
// diff stat) and the "Case agent" card. Data: the `agent` field of GET /api/jobs/{id}/events, which is
// absent for v1 jobs (nothing here renders then).
import { ChevronRight, File, Folder } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import type { AgentApprovalCard, AgentCheck, AgentReview, AgentRunVerdict, JobAgent } from './knowledge/api';

const ROLE_ORDER = ['slice', 'spec'];
const ROLE_LABEL: Record<string, string> = { slice: 'Slice role (page objects, helpers)', spec: 'Spec role (spec)' };

const COUNTER_LABEL: Record<string, string> = {
  llm_calls: 'LLM calls',
  slice_fixes: 'Slice fixes',
  review_changes: 'Review change rounds',
  reviewer_refusals: 'Reviewer refusals',
  spec_repairs: 'Spec repairs',
  po_requests: 'Page object requests',
  change_rounds: 'Needs-changes rounds',
  spec_review_changes: 'Spec review change rounds',
};

interface TreeNode {
  name: string;
  path: string;
  dirs: Map<string, TreeNode>;
  files: string[];
}

function buildTree(paths: string[]): TreeNode {
  const root: TreeNode = { name: '', path: '', dirs: new Map(), files: [] };
  for (const p of [...new Set(paths)].sort()) {
    const parts = p.split('/').filter(Boolean);
    let node = root;
    for (let i = 0; i < parts.length - 1; i++) {
      const name = parts[i];
      let next = node.dirs.get(name);
      if (!next) {
        next = { name, path: node.path ? `${node.path}/${name}` : name, dirs: new Map(), files: [] };
        node.dirs.set(name, next);
      }
      node = next;
    }
    if (parts.length) node.files.push(parts[parts.length - 1]);
  }
  return root;
}

/** Folders with a single child folder are shown as one "a/b/c" row. */
function compact(node: TreeNode): TreeNode {
  let n = node;
  while (n.files.length === 0 && n.dirs.size === 1) {
    const only = [...n.dirs.values()][0];
    n = { ...only, name: n.name ? `${n.name}/${only.name}` : only.name };
  }
  return n;
}

function TreeList({ node }: { node: TreeNode }) {
  return (
    <ul className="space-y-0.5 pl-4">
      {[...node.dirs.values()].map((d) => {
        const c = compact(d);
        return (
          <li key={c.path}>
            <span className="inline-flex items-center gap-1 text-gray-600">
              <Folder className="h-3.5 w-3.5 shrink-0 text-gray-400" aria-hidden="true" />
              <span className="break-all">{c.name}/</span>
            </span>
            <TreeList node={c} />
          </li>
        );
      })}
      {node.files.map((f) => (
        <li key={f} className="inline-flex w-full items-center gap-1 text-gray-900">
          <File className="h-3.5 w-3.5 shrink-0 text-gray-400" aria-hidden="true" />
          <span className="break-all">{f}</span>
        </li>
      ))}
    </ul>
  );
}

/** The files a v2 job wrote, one tree per role. */
export function RoleFileTree({ byRole, epicFile }: { byRole: Record<string, string[] | null | undefined>; epicFile?: string }) {
  const roles = [...ROLE_ORDER.filter((r) => r in byRole), ...Object.keys(byRole).filter((r) => !ROLE_ORDER.includes(r))];
  const any = roles.some((r) => (byRole[r] ?? []).length > 0) || !!epicFile;
  if (!any) return <p className="text-sm text-gray-500">No files written yet.</p>;
  return (
    <div className="space-y-2 font-mono text-xs" data-testid="role-file-tree">
      {roles.map((r) => {
        const files = byRole[r] ?? [];
        return (
          <div key={r}>
            <p className="font-sans text-xs font-medium text-gray-700">
              {ROLE_LABEL[r] ?? r} <span className="font-normal text-gray-500">· {files.length} file(s)</span>
            </p>
            {files.length > 0 ? <div className="-ml-4">{<TreeList node={buildTree(files)} />}</div> : <p className="pl-4 font-sans text-gray-500">none</p>}
          </div>
        );
      })}
      {epicFile && (
        <div>
          <p className="font-sans text-xs font-medium text-gray-700">Catalog (written by the backend)</p>
          <div className="-ml-4">
            <TreeList node={buildTree([epicFile])} />
          </div>
        </div>
      )}
    </div>
  );
}

/** files[{path, role}] -> {role: paths}. */
function filesByRole(agent: JobAgent): Record<string, string[]> {
  const out: Record<string, string[]> = { slice: [], spec: [] };
  for (const f of agent.files ?? []) (out[f.role] ??= []).push(f.path);
  return out;
}

const REVIEW_TONE: Record<string, string> = {
  APPROVED: 'badge-success',
  CHANGES_REQUIRED: 'bg-amber-100 text-amber-800',
  BLOCKED: 'badge-error',
};

function ReviewLine({ review }: { review: AgentReview }) {
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <span className={`badge ${REVIEW_TONE[review.status] ?? 'bg-gray-100 text-gray-700'}`}>{review.status || 'unknown'}</span>
      <span className="text-gray-700">
        {review.findings_count} finding(s), {review.changes} change round(s)
      </span>
    </span>
  );
}

function CheckLine({ check }: { check: AgentCheck }) {
  const errs = check.new_errors ?? [];
  return (
    <div className="space-y-1 min-w-0">
      <span className="inline-flex flex-wrap items-center gap-2">
        <span className={`badge ${check.ok ? 'badge-success' : 'badge-error'}`}>{check.ok ? 'green' : `${errs.length} new error(s)`}</span>
        {(check.checks ?? []).length > 0 && <span className="text-gray-600">{(check.checks ?? []).join(', ')}</span>}
      </span>
      {errs.length > 0 && (
        <ul className="list-disc space-y-0.5 pl-5 font-mono text-xs text-red-800">
          {errs.slice(0, 10).map((e, i) => (
            <li key={i} className="break-words [overflow-wrap:anywhere]">
              {e}
            </li>
          ))}
          {errs.length > 10 && <li className="font-sans text-gray-600">and {errs.length - 10} more</li>}
        </ul>
      )}
    </div>
  );
}

function VerdictLine({ v }: { v: AgentRunVerdict }) {
  const results = Object.entries(v.results ?? {});
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <span className={`badge ${v.pass ? 'badge-success' : 'badge-error'}`}>{v.pass ? `passed ${v.repeat_each}×` : 'not passed'}</span>
      <span className="text-gray-700">
        {v.tests} test(s){results.length > 0 && `: ${results.map(([k, n]) => `${n} ${k}`).join(', ')}`}
      </span>
      {v.message && <span className="text-gray-600 break-words">{v.message}</span>}
    </span>
  );
}

/** "refused:multi-file" and the other auto_merge outcomes, in words. */
function autoMergeText(v?: string): string | null {
  if (!v) return null;
  if (v === 'refused:multi-file') return 'auto-merge: not available (multi-file, human merge)';
  if (v === 'enabled') return 'auto-merge: enabled';
  if (v === 'pending') return 'auto-merge: pending';
  if (v === 'off') return 'auto-merge: off';
  if (v.startsWith('refused:')) return `auto-merge: not enabled (${v.slice('refused:'.length)})`;
  return `auto-merge: ${v}`;
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="grid gap-1 sm:grid-cols-[9rem_1fr] min-w-0">
      <dt className="text-gray-500">{label}</dt>
      <dd className="min-w-0 text-gray-900">{children}</dd>
    </div>
  );
}

/** The approval card's v2 additions (§7.2 approval). */
export function AgentApprovalDetails({ card, autoMerge }: { card: AgentApprovalCard; autoMerge?: string }) {
  const [stat, setStat] = useState(false);
  const h = card.handoff;
  const am = autoMergeText(autoMerge);
  return (
    <div className="space-y-3 rounded-lg border border-gray-200 bg-gray-50/60 p-3 text-sm" data-testid="agent-approval">
      <dl className="space-y-2">
        <Row label="Run">
          <span className={`badge ${card.passed.startsWith('passed') ? 'badge-success' : 'badge-error'}`}>{card.passed || 'not passed'}</span>
        </Row>
        {card.check && (
          <Row label="Check">
            <CheckLine check={card.check} />
          </Row>
        )}
        {card.review && (
          <Row label="Last review">
            <ReviewLine review={card.review} />
          </Row>
        )}
        {card.spec_review && (
          <Row label="Spec review">
            <ReviewLine review={card.spec_review} />
          </Row>
        )}
        {h && (
          <Row label="Slice handoff">
            <span className="inline-flex flex-wrap items-center gap-x-3 gap-y-1">
              <span className="badge bg-gray-100 text-gray-700">{h.status}</span>
              {h.app && (
                <span>
                  app <span className="font-mono">{h.app}</span>
                </span>
              )}
              {h.route && (
                <span className="break-all">
                  route <span className="font-mono">{h.route}</span>
                </span>
              )}
              <span className="text-gray-600">{(h.changed ?? []).length} changed</span>
            </span>
            {(h.assumptions ?? []).length > 0 && (
              <ul className="mt-1 list-disc space-y-0.5 pl-5 text-gray-700">
                {(h.assumptions ?? []).map((a, i) => (
                  <li key={i} className="break-words">
                    {a}
                  </li>
                ))}
              </ul>
            )}
          </Row>
        )}
        {am && <Row label="Merge">{am}</Row>}
      </dl>
      <div>
        <p className="mb-1 text-xs font-medium uppercase tracking-wide text-gray-500">Files per role</p>
        <RoleFileTree byRole={card.files_by_role ?? {}} epicFile={card.epic_file} />
      </div>
      {card.diff_stat && (
        <div>
          <button type="button" aria-expanded={stat} onClick={() => setStat((o) => !o)} className="inline-flex items-center gap-1 rounded px-1 py-0.5 text-xs text-primary-700 hover:bg-white">
            <ChevronRight className={`h-3.5 w-3.5 transition-transform ${stat ? 'rotate-90' : ''}`} aria-hidden="true" />
            Diff stat
          </button>
          {stat && <pre className="mt-1 max-h-60 overflow-auto rounded bg-white p-2 font-mono text-xs text-gray-800 whitespace-pre">{card.diff_stat}</pre>}
        </div>
      )}
    </div>
  );
}

const shortSha = (s: string) => s.slice(0, 10);

/** Side card of a v2 job: files per role, last review / check / run, counters, pinned sources. */
export function AgentCard({ agent }: { agent: JobAgent }) {
  const counters = Object.entries(agent.counters ?? {}).filter(([, n]) => typeof n === 'number');
  const roots = agent.read_roots ?? [];
  const am = autoMergeText(agent.auto_merge);
  return (
    <section aria-labelledby="job-agent" className="card">
      <div className="card-header flex items-center gap-2">
        <h2 id="job-agent" className="font-medium text-gray-900">
          Case agent
        </h2>
        <span className="badge bg-gray-100 text-gray-700">v{agent.version}</span>
        {agent.repeat_each ? <span className="text-xs text-gray-500">repeat each {agent.repeat_each}×</span> : null}
      </div>
      <div className="card-body space-y-3 text-sm min-w-0">
        <RoleFileTree byRole={filesByRole(agent)} epicFile={agent.epic_file} />
        <dl className="space-y-2">
          {agent.review && (
            <Row label="Last review">
              <ReviewLine review={agent.review} />
            </Row>
          )}
          {agent.spec_review && (
            <Row label="Spec review">
              <ReviewLine review={agent.spec_review} />
              {(agent.spec_review.findings ?? []).length > 0 && (
                <ul className="mt-1 list-disc space-y-0.5 pl-5 text-gray-700">
                  {(agent.spec_review.findings ?? []).slice(0, 10).map((f, i) => (
                    <li key={i} className="break-words [overflow-wrap:anywhere]">
                      {f.policy ? <span className="font-mono text-xs">{f.policy} </span> : null}
                      {f.rule}: {f.fix}
                    </li>
                  ))}
                </ul>
              )}
            </Row>
          )}
          {agent.coding_policy && (
            <Row label="Coding policy">
              <span className="break-all">
                {agent.coding_policy.repo}@<span className="font-mono">{shortSha(agent.coding_policy.sha)}</span>, {agent.coding_policy.rules} active rule(s)
              </span>
            </Row>
          )}
          {agent.check && (
            <Row label="Last check">
              <CheckLine check={agent.check} />
            </Row>
          )}
          {agent.run_verdict && (
            <Row label="Last run">
              <VerdictLine v={agent.run_verdict} />
            </Row>
          )}
          {am && <Row label="Merge">{am}</Row>}
        </dl>
        {counters.length > 0 && (
          <dl className="grid grid-cols-2 gap-x-3 gap-y-1 text-xs" aria-label="Counters">
            {counters.map(([k, n]) => (
              <div key={k} className="flex justify-between gap-2">
                <dt className="text-gray-500">{COUNTER_LABEL[k] ?? k}</dt>
                <dd className="tabular-nums text-gray-900">{n}</dd>
              </div>
            ))}
          </dl>
        )}
        {roots.length > 0 && (
          <div>
            <p className="mb-1 text-xs font-medium uppercase tracking-wide text-gray-500">Read-only sources</p>
            <ul className="space-y-0.5 font-mono text-xs text-gray-700">
              {roots.map((r) => (
                <li key={`${r.repo}-${r.name}`} className="break-all">
                  {r.repo} <span className="text-gray-500">({r.name})</span> {r.branch}@{shortSha(r.sha)}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
    </section>
  );
}
