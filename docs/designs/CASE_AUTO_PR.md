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

## 4. Resume and migration

* Orphan rule unchanged: a job with a `push`/`pr` event is not re-run (now true from the first checkpoint); the job fails with "check the automation repo, then start a new job", and its draft PR shows what it pushed.
* A job whose approval was still `open` when this ships resumes (`resumeCaseApprovals` → `Resume` → `finish`) straight to publish; `closeOpenApprovals` answers each open `qa-<job>-pr[N]` row as `approved` / `auto-pr`; it has no checkpoint PR, so publish opens a normal one. Its GAOS Inbox item is left to expire.

## 5. Target files

`ai-backend/internal/services/caseauto/{checkpoint.go,machine.go,machine_v2.go,answer_source.go,auto_pr_test.go,README.md}`, `ai-backend/internal/services/repopool/{worktree.go,prstatus.go,auto_pr_test.go,worktree_test.go,README.md}`, `ai-backend/internal/services/caseauto/reuse_pr_test.go`, `ai-backend/internal/api/{case_automation.go,case_auto_pr_test.go}`, `docs/designs/{CASE_AUTO_PR.md,CASE_AUTOMATION.md,SITEMAP.md}`.

## 6. Out of scope

The dashboard shows checkpoints and the draft PR through the existing event timeline; a `draft_pr_url` link on `/jobs/:id` is a follow-up. Removing the now unused approval paths of `case_create` (the approval card, `Needs changes`) is a later cleanup; the learning loop keeps its approvals.
