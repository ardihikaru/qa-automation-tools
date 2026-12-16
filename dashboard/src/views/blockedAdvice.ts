import type { JobAgent, JobEvent } from './knowledge/api';

export interface BlockedContext {
  jobId: string;
  jobUrl?: string;
  caseCode?: string;
  productId?: number;
  branch?: string;
  prUrl?: string;
  blockedReason: string;
  events: JobEvent[];
  agent?: JobAgent | null;
}

export interface BlockedRecommendation {
  title: string;
  detail: string;
}

export interface BlockedAdvice {
  category: 'staging_account' | 'spec_only_manifest' | 'missing_contract' | 'general';
  headline: string;
  specOnlyDetected: boolean;
  recommendations: BlockedRecommendation[];
}

const SPEC_ONLY_RE = /spec only:\s*the manifest has no api pipeline/i;
const STAGING_ACCOUNT_RE =
  /\b(no non-admin|non-admin account|not set on staging|credentials\.\w+\.json|skipUnless|loginAsRole|no account configured|missing account|test account)\b/i;
const ROLE_SCOPE_RE =
  /\b(cannot be modified by this role|nor may this role|only exposes|contract owner|NEEDS_CONTRACT|NEEDS_PAGE_OBJECT)\b/i;
const MISSING_ARTIFACT_RE =
  /\b(page object|selector|locator|route|client helper|contract slice|manifest)\b/i;

function detectSpecOnly(events: JobEvent[]): boolean {
  return events.some((e) => SPEC_ONLY_RE.test(e.message ?? ''));
}

function detectReusedPrBranch(events: JobEvent[]): boolean {
  return events.some((e) => /continuing the open pull request of an earlier job/i.test(e.message ?? ''));
}

/**
 * Classifies a BLOCKED job outcome into concrete next steps for a human operator or AI agent.
 */
export function analyzeBlocker(ctx: BlockedContext): BlockedAdvice {
  const reason = ctx.blockedReason || '';
  const specOnly = detectSpecOnly(ctx.events);
  const reusedPr = detectReusedPrBranch(ctx.events);
  const hasStagingAccountGap = STAGING_ACCOUNT_RE.test(reason);
  const hasRoleScopeGap = ROLE_SCOPE_RE.test(reason);

  if (hasStagingAccountGap) {
    const recommendations: BlockedRecommendation[] = [
      {
        title: 'Option 1 — Configure the missing staging account / role',
        detail:
          'Create or assign a real account for the required role on the staging SUT and register its credentials in the executor staging credentials file (never commit real secrets to git). Then start a new job.',
      },
      {
        title: 'Option 2 — Add a plain-user / impersonation helper in the API client contract',
        detail: specOnly
          ? 'This job ran in spec-only mode because `.qa-tool/case-agent.json` on the active branch has no `api` pipeline. Sync the automation repo to `main`, merge or rebase `main` into the reused PR branch (or close the stale PR), and start a new job so the API contract-slice role can extend the client helper.'
          : 'Add or extend the module client helper under `src/api/**` (following the repo contract-slice workflow) so specs can obtain a non-admin session without hard-skipping, then start a new job.',
      },
    ];
    if (reusedPr && !specOnly) {
      recommendations.push({
        title: 'Check the reused PR branch',
        detail:
          'This job continued an older open pull request. If `main` has newer credential loaders or manifest rules, merge/rebase `main` into that branch before starting a new job.',
      });
    }
    return {
      category: 'staging_account',
      headline: 'Missing staging account or role credentials prevented the test from running without skips.',
      specOnlyDetected: specOnly,
      recommendations,
    };
  }

  if (specOnly || hasRoleScopeGap) {
    return {
      category: 'spec_only_manifest',
      headline: specOnly
        ? 'The job ran in spec-only mode because `.qa-tool/case-agent.json` on this branch has no `api` pipeline.'
        : 'The active role is not allowed to modify the required client, page object, or helper files.',
      specOnlyDetected: specOnly,
      recommendations: [
        {
          title: 'Enable or sync the `api` pipeline in `.qa-tool/case-agent.json`',
          detail:
            'Confirm `.qa-tool/case-agent.json` on `main` defines the `api` roles (`slice`, `reviewer`, `spec`) and sync the automation repo in the product settings.',
        },
        {
          title: reusedPr ? 'Update or close the reused PR branch' : 'Run the contract / page-object slice first',
          detail: reusedPr
            ? 'Merge or rebase `origin/main` into the reused PR branch (or close the stale PR) so the next job picks up the latest manifest and contract helpers, then start a new job.'
            : 'Add the required helper or page object in the automation repository, merge it to `main`, then start a new job.',
        },
      ],
    };
  }

  if (MISSING_ARTIFACT_RE.test(reason)) {
    return {
      category: 'missing_contract',
      headline: 'Required automation contract, page object, or route context is missing.',
      specOnlyDetected: specOnly,
      recommendations: [
        {
          title: 'Update the automation repo contract or page object',
          detail:
            'Implement or adjust the missing page object, API client method, or manifest rule referenced in the blocked reason.',
        },
        {
          title: 'Start a new job after merging',
          detail: 'Sync the automation repo on the product page, then trigger a new automation job for this case.',
        },
      ],
    };
  }

  return {
    category: 'general',
    headline: 'A role could not proceed automatically without an environment, contract, or test-case fix.',
    specOnlyDetected: specOnly,
    recommendations: [
      {
        title: 'Resolve the root cause described above',
        detail:
          'Check whether the test case preconditions, staging environment/credentials, `.qa-tool/case-agent.json` manifest, or client/page-object helpers need an update.',
      },
      {
        title: 'Re-run after the fix lands',
        detail: 'Sync the product repository (and rebase/close any stale draft PR) before starting a new job.',
      },
    ],
  };
}

function slug(s: string): string {
  return s
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, '-')
    .replace(/^-+|-+$/g, '');
}

/**
 * Generates a self-contained Markdown prompt file for handing off a BLOCKED job to an AI coding agent.
 */
export function buildBlockedPromptMarkdown(ctx: BlockedContext): { filename: string; markdown: string } {
  const advice = analyzeBlocker(ctx);
  const caseLabel = ctx.caseCode || 'test-case';
  const parts = ['unblock', slug(caseLabel), slug(ctx.jobId)].filter(Boolean);
  const filename = `${parts.join('-')}.md`;

  const verdict = ctx.agent?.run_verdict;
  const verdictLine = verdict
    ? `${verdict.pass ? 'pass' : 'fail'} — ${verdict.message || 'no message'}${
        verdict.results
          ? ` (passed: ${verdict.results.passed ?? 0}, failed: ${verdict.results.failed ?? 0}, skipped: ${verdict.results.skipped ?? 0})`
          : ''
      }`
    : 'none recorded';

  const readRoots = (ctx.agent?.read_roots ?? [])
    .map((r) => `- \`${r.repo}\`: \`${r.name}\` @ \`${r.branch}\` (\`${r.sha.slice(0, 12)}\`)`)
    .join('\n');

  const recLines = advice.recommendations
    .map((r, i) => `${i + 1}. **${r.title}**\n   ${r.detail}`)
    .join('\n');

  const lines = [
    `# Unblock Automation Job — ${caseLabel}`,
    '',
    '## Context',
    '',
    `- **Job ID:** \`${ctx.jobId}\``,
    ...(ctx.jobUrl ? [`- **Job URL:** ${ctx.jobUrl}`] : []),
    ...(ctx.caseCode ? [`- **Test Case:** \`${ctx.caseCode}\``] : []),
    ...(ctx.productId ? [`- **Product ID:** \`${ctx.productId}\``] : []),
    ...(ctx.branch ? [`- **Branch:** \`${ctx.branch}\``] : []),
    ...(ctx.prUrl ? [`- **Pull Request:** ${ctx.prUrl}`] : []),
    `- **Pipeline Mode:** ${advice.specOnlyDetected ? 'spec-only (`.qa-tool/case-agent.json` on this branch had no `api` pipeline)' : 'standard'}`,
    `- **Run Verdict:** ${verdictLine}`,
    ...(readRoots ? ['', '### Pinned Repositories', readRoots] : []),
    '',
    '## Exact `BLOCKED` Reason',
    '',
    '```text',
    ctx.blockedReason || 'A role answered BLOCKED (no reason recorded).',
    '```',
    '',
    '## Diagnosis & Recommended Resolution Paths',
    '',
    advice.headline,
    '',
    recLines,
    '',
    '## Instructions for the AI Agent',
    '',
    '1. Inspect the automation repository, active branch/PR, and `.qa-tool/case-agent.json` on both the PR branch and `main`.',
    '2. Confirm whether this blocker should be fixed by:',
    '   - Configuring the missing staging account/credentials on the test executor host (never commit real passwords, tokens, or private env files to git), **or**',
    '   - Bringing the PR branch up to `main` (so the `api` contract-slice pipeline is active) and/or extending the module API client helper / page object following the repository `AGENTS.md` rules.',
    '3. Do **not** weaken assertions, skip tests, or bypass role boundaries to force a green run.',
    '4. Verify the fix with typecheck + targeted Playwright execution on staging, push the changes, and start a new automation job for this case.',
    '',
  ];

  return { filename, markdown: lines.join('\n') };
}
