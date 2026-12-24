# CASE_AUTO_PR: checkpoint commits, immediate push and pull request for case creation

Status: **Draft**, 2026-12-05, requested by the product owner ("autoPR dan commit push setiap proses menjalankan create test case"; "khusus untuk jobs pembuatan test case langsungkan otomatis PR ketika commit setiap (checkpoint) dan langsung push dan PR"). Shipped with its implementation in one PR. Amends [CASE_AUTOMATION.md](CASE_AUTOMATION.md) Decision 3 and §5 steps 5–6, and the *approval* step of [CASE_AUTOMATION_AGENT.md](CASE_AUTOMATION_AGENT.md) §7. Applies to `case_create` jobs only; `case_run`, the learning loop and knowledge publishing are unchanged.

## 1. Problem

Every `case_create` job (v1 and v2) wrote its files into a local worktree only, waited for a human answer (dashboard approval card or GAOS Inbox, up to 72 h), and only then committed, pushed and opened the pull request. Work of a job that failed (for example an ai-manager timeout in a repair round) was never visible on the git host, and the PR review was a second human gate on the same change. For v2 the per-product lock was held through the approval wait.

## 2. Decision

* `caseauto.Machine.AutoPR`. The api adapter (`newMachine`) sets it for **every** create job.
* **Checkpoints** (`caseauto/checkpoint.go`). Each write of the job's files is a checkpoint: v1 after each generate/repair write (before that round's run); v2 after each role's `write` batch (slice, spec) and after the catalog write. A checkpoint commits the job's files (`test(<code>): checkpoint N (<label>)`; skipped when the files' bytes did not change; git "nothing to commit" counts as done) and pushes the branch at once.
* **The first checkpoint opens a draft pull request** (GitHub `gh pr create --draft`; GitLab a `Draft: ` title). Its URL goes to `payload.draft_pr_url` and a `pr` event, not to `pr_url`, because the orphan resume treats `pr_url` as a completed job.
* **No approval step.** After the run passes, `finish()` (v1 and v2) calls `publish()` with a synthetic answer: status `approved`, source `auto-pr` (`SourceAutoPR`, label "auto PR"). No `case_approvals` row and no GAOS Inbox item are created.
* **publish** commits what changed since the last checkpoint (normally nothing), pushes, sets the final title and body (run result, evidence, "Opened automatically after the run passed (auto PR); no person has reviewed it yet") and marks the PR ready (`gh pr edit` + `gh pr ready`). If that fails the PR stays a draft and the job logs a `warn`; `pr_url` is recorded either way. On GitLab the MR keeps its draft title and body (no edit API in this change).
* **A failed job** leaves its draft PR; every `fail` comments the reason on it (`gh pr comment`, best effort, redacted). A failure before the first write (for example the LLM call of `generate`) pushes nothing and opens no PR.
* **The PR review is the human gate.** A draft cannot be merged by accident; reviewers comment on the PR. The *Needs changes* regeneration round is gone: close the PR and start a new create job.
* **Unchanged:** `Validate` / the v2 write rules / secret screening run before a file is written, so before it is pushed; push and every PR operation go through `repoWriteAllowed(RepoOpPush|RepoOpOpenPR)`; push is never forced.
* **Auto-merge stays off.** `spec_auto_merge.go` requires a `qa-tool:` answer source; `auto-pr` is refused (`refused:not-approved-in-qa-tool`). v2 stays `refused:multi-file`.

## 3. One branch per job

The case's branch was `qa-auto/<code>`. A failed job now leaves that branch pushed, so the next job's (non-forced) push would be rejected. A create job's branch is therefore `qa-auto/<code>-<UTC yyyymmddhhmmss>` (`repopool.AutoJobBranch`), chosen at enqueue and stored in `payload.branch`; `caseJobFor` reads it back (`jobBranch`), falling back to `qa-auto/<code>` for a job enqueued before this change so its worktree is found on resume. `activeCaseJob` still allows one active job per case.

### 3.1 Continuing a still-open pull request (amendment, 2026-12-06)

Requested by the product owner: "ketika sudah bikin automation (create-automation) otomatis buat worktree dan otomatis PR, harusnya kalau sudah pernah dilakukan tidak perlu buat worktree lagi dan PR lagi (kalau masih ada)". One branch per job left one draft PR per attempt of the same case.

* When a new (not resumed) `case_create` job starts, `adoptOpenPR` (`internal/api/case_automation.go`) looks at the last five earlier `case_create` jobs of the same product and case. A candidate has a `qa-auto/<code>` branch and a PR URL (`payload.pr_url`, else `payload.draft_pr_url`). The newest one whose PR is **OPEN** (`gh pr view`, `PRStatus`) and whose head branch equals the recorded branch wins: its branch replaces the fresh one in `payload.branch`, and its URL goes to `payload.reuse_pr_url` (`Job.ReusePRURL`; a resumed job reads it back).
* Prepare then uses `repopool.ContinueWorktree`: the worktree starts at `origin/<branch>` (so the checkpoint push is a fast-forward, never forced), and an existing worktree that is still on that branch is kept (reset to `origin/<branch>`, untracked files cleaned) instead of being created again.
* No new draft: the checkpointer starts with the reused PR; every checkpoint is pushed onto it, `publish` edits its title and body and marks it ready (a no-op when it already is), and a failure comments on it.
* v2: the files the branch already adds over the default branch (`BranchAddedFiles`) count as created by this job, so the spec role may rewrite the earlier job's spec.
* A merged or closed PR, a GitLab automation repo (`PRStatus` is GitHub-only) or any lookup error keeps the fresh `qa-auto/<code>-<timestamp>` branch and opens a new draft, as before. `activeCaseJob` still allows one active job per case, so two jobs never share the branch.
* Limit: files of the earlier job that the new job does not write again stay on the branch (for example an earlier spec under a different file name). Reviewers see them in the PR.

### 3.2 Ready signal on the pull request (amendment, 2026-12-10)

Requested by the product owner: "ketika ada PR terkait itu tolong kasih tanda bahwa test case A sudah dibuat dan ini ready PR nya". The only sign today is that the draft turns into a normal PR, and reviewers miss it in the PR list. The owner chose: a **label + comment**, a **title prefix** (stripped again when the tool merges), and a **state in GAOS and the dashboard**.

**When a PR is ready.** `finalPR` (`caseauto/checkpoint.go`) returns `(url string, ready bool, err error)`:

* no checkpoint PR → `OpenPR` opens a normal PR → `ready = true`;
* checkpoint PR that is a draft → `ReadyPR`: `nil` → `true`; `errors.Is(err, caseauto.ErrEditAfterReady)` → `true` (ready, title/body not updated: a `warn` that says the body may still read "Work in progress"); any other error → `false` (stays a draft, the existing `warn`, `pr_state = draft`);
* checkpoint PR that is not a draft, or a repo without `PRDrafter` → `true`.

The ready signals below are applied only when `ready` is true, on the v1 (`machine.go`) and v2 (`machine_v2.go`) publish paths alike. A failed job never gets them.

**`ReadyPR` order** (`repopool/worktree.go`): validate the title, then `gh pr ready <url>` (exits 0 on a PR that is ready already), then `gh pr edit --title --body`. A failed edit is returned wrapped in the new sentinel `repopool.ErrEditAfterReady`. `poolRepo` (`api/case_automation.go`, `prHostErr`) maps it to `caseauto.ErrEditAfterReady`, and `repopool.ErrNotGitHub` to `caseauto.ErrPRNotSupported`.

**Signals, in this order, after `ready`** (`caseauto/ready_signal.go`, `readySignals`; the order matters because `jobs_resume.go` treats a job with `pr_url` as completed):

1. `setPayload("pr_state", "ready")`.
2. **Label** `qa-auto:ready` (`caseauto.ReadyLabel`) via the new optional `caseauto.PRLabeler { LabelPR; UnlabelPR; DraftPR }` on `RepoOps`, implemented by `poolRepo`: `repopool.(*Pool).EnsureLabel` (`prTarget` check, then `gh label create <label> --color 0E8A16 --description "QA tool: test case automated, PR ready" --force`: idempotent, safe when two jobs race, gh's output is not parsed) and the existing `LabelPR` (`gh pr edit <url> --add-label`, also used by the learning loop; its `labelRe` now accepts `:`). Behind `repoWriteAllowed(RepoOpOpenPR)`.
3. **Comment** (`PRDrafter.CommentPR`, redacted): `✅ Test case **<code>** sudah dibuat dan pull request ini siap di-review / di-merge (ready).`, the staging run line (v1: `Run on staging: <message> (passed N, failed N, skipped N).`, v2: `Run on staging: passed N×.`), `Job: <job_url>` and `Saat squash-merge manual, hapus prefix `[READY]` dari judul commit.` Bahasa Indonesia is the owner's choice for this text; the rest of the PR stays English. A repo without `PRDrafter` gets no comment.
4. `setPayload("pr_url", url)` (as today), then auto-merge (§2, unchanged).

A crash between 1 and 4 leaves no `pr_url`, so the orphan rule fails the job with its usual message; the label or comment may then be missing or present, and the next job's reuse (§3.1) resets them. Label and comment failures are `warn` events (`pr` step, redacted, clipped to 300 chars); a `ErrPRNotSupported` failure is silent. They never fail the job.

**Title prefix.** The PR title given to `OpenPR` / `ReadyPR` at publish is `readyTitle(msg)`: `[READY] ` + the commit message (`test(<code>): automate|update <title>`, at most ~110 chars, starts with `[`, so the 250-char and leading-`-` checks hold), prefixed once. The commit message itself is unchanged; the draft title has no prefix.

**Stripping the prefix at merge.** Checkpoint PRs have several commits, so a squash merge takes the PR title as the commit subject. `EnableAutoMerge` (`repopool/automerge.go`) therefore reads the PR's current title (`gh pr view --json title`) and, when it starts with `[READY] `, passes the rest as `--subject`; a failed read keeps today's call. `MergePR` merges only catalog-edit PRs, which never carry the prefix, and is unchanged. A **manual** merge in GitHub shows the prefixed title in the commit box: the person merging removes `[READY] ` (the comment of step 3 says so).

**Reused PR (§3.1).** When a new job adopts an open PR (`startCheckpoints` → `resetReusedPR`), it first clears the earlier job's signals so a running or failed job never looks ready: `setPayload("pr_state", "draft")`, `DraftPR` (`gh pr ready --undo <url>`, then the draft title via `gh pr edit --title`), `UnlabelPR` (`EnsureLabel`, then `gh pr edit --remove-label`; gh refuses to remove a label the repository does not have). Each is best effort (`warn`). The resume paths (`machine.go`, `machine_v2.go`) go straight to publish, which sets the signals again, so they do not reset.

**State `pr_state`.** `draft` when a checkpoint draft opens or a reused PR is reset, `ready` per the rule above, `draft` when `ReadyPR` failed outright. Exposed next to the PR link:

* `GET /api/jobs/{id}/events` → `pr_state`, and `draft_pr_url` while there is no `pr_url` (`job_events.go`);
* `GET /api/v1/gaos/automation/{id}` → `pr_state`, only when `gaosPRURL(job)` is non-empty (GAOS keeps reading `pr_url`; showing the state in GAOS is a GAOS change, out of scope);
* dashboard `/jobs/:id` header (`JobView.tsx`, type in `views/knowledge/api.ts`): the existing PR link uses `pr_url ?? draft_pr_url`, and a badge `PR ready` (green) or `PR draft` (grey) sits next to it. A job without `pr_state` (older jobs) shows the link only. This closes the `draft_pr_url` follow-up of §6.

**GitLab.** `prTarget` refuses GitLab URLs, so `ReadyPR` fails there as today: the MR keeps its `Draft: ` title (§2), `pr_state` stays `draft` and no signal is added. The reused-PR reset is skipped without an event.

**Bot token.** Labels need write access to labels: a classic token with `repo`, or a fine-grained token with *Issues: write* and *Pull requests: write*. Documented in `repopool/README.md`.

**Unchanged:** auto-merge decisions (`spec_auto_merge.go`), `case_run`, the learning loop and knowledge publishing.

### 3.3 Rebase onto the base before ready (amendment, 2026-12-24)

Before publish marks a draft pull request ready, the job branch is brought on top of the latest base, so the pull request never goes ready on a stale base (the automation repo's base is `staging`, the branch the QA tool runs from):

* `finalPR` (`caseauto/checkpoint.go`) calls the optional `caseauto.BaseRebaser.RebaseOnBase(ws)` right before `ReadyPR`. `poolRepo` implements it behind `repoWriteAllowed(RepoOpPush)`.
* `repopool.(*Pool).RebaseOnBase(wt, branch, base)`: `syncWithOrigin` (take in pushes to the pull request's branch), `git fetch origin +refs/heads/<base>:refs/remotes/origin/<base>`, no-op when `origin/<base>` is already an ancestor of `HEAD`, otherwise `git rebase origin/<base>` (hooks off, bot identity) and `git push --force-with-lease=refs/heads/<branch>:<old tip> origin <branch>`. A conflict runs `git rebase --abort` and is returned; origin is untouched.
* Events: `info` "rebasing … onto origin/<base>", then `info` "rebased onto origin/<base> and force-pushed …" when the branch changed. A failure logs a `warn` ("… the pull request stays a draft"), sets `pr_state=draft` and skips `ReadyPR`; `pr_url` is recorded as for any other ready failure.
* GitLab origins are skipped (no-op): the write-token push path does not force-push.
* The spec is not re-run after the rebase: the run result in the body is from the pre-rebase commit.

## 4. Resume and migration

* Orphan rule unchanged: a job with a `push`/`pr` event is not re-run (now true from the first checkpoint); the job fails with "check the automation repo, then start a new job", and its draft PR shows what it pushed.
* A job whose approval was still `open` when this ships resumes (`resumeCaseApprovals` → `Resume` → `finish`) straight to publish; `closeOpenApprovals` answers each open `qa-<job>-pr[N]` row as `approved` / `auto-pr`; it has no checkpoint PR, so publish opens a normal one. Its GAOS Inbox item is left to expire.

## 5. Target files

`ai-backend/internal/services/caseauto/{checkpoint.go,machine.go,machine_v2.go,answer_source.go,auto_pr_test.go,README.md}`, `ai-backend/internal/services/repopool/{worktree.go,prstatus.go,auto_pr_test.go,worktree_test.go,README.md}`, `ai-backend/internal/services/caseauto/reuse_pr_test.go`, `ai-backend/internal/api/{case_automation.go,case_auto_pr_test.go}`, `docs/designs/{CASE_AUTO_PR.md,CASE_AUTOMATION.md,SITEMAP.md}`.

§3.2 (ready signal): `ai-backend/internal/services/caseauto/{checkpoint.go,machine.go,machine_v2.go,ready_signal.go,ready_signal_test.go,auto_pr_test.go,caseauto_test.go,README.md}`, `ai-backend/internal/services/repopool/{worktree.go,automerge.go,prstatus.go,auto_pr_test.go,README.md}`, `ai-backend/internal/api/{case_automation.go,job_events.go,gaos_automation.go,ready_signal_test.go,README.md}`, `dashboard/src/views/{JobView.tsx,knowledge/api.ts}`, `dashboard/README.md`, `docs/designs/{CASE_AUTO_PR.md,SITEMAP.md}`.

## 6. Out of scope

The dashboard shows checkpoints and the draft PR through the existing event timeline; a `draft_pr_url` link on `/jobs/:id` was a follow-up, done by §3.2. Removing the now unused approval paths of `case_create` (the approval card, `Needs changes`) is a later cleanup; the learning loop keeps its approvals.
