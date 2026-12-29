# CASE_MANUAL_COMPLETE: mark a failed case-creation build complete by hand

Status: **Implemented** (PR follows the spec PR #208), 2026-12-29, requested by the product owner ("bisa di set complete manual di build case automation asalkan sudah pernah ada spec yang dibuat dan sudah ada run case meskipun gagal"; "ketika set complete itu harusnya di fetch origin dan rebase branch untuk menghindari conflict dan push force"). Builds on [CASE_AUTO_PR.md](CASE_AUTO_PR.md) §3.1–§3.4. Applies to `case_create` jobs only. Revision 3 resolves the goldfish reviews of revision 1 (4 blockers, 8 majors) and revision 2 (1 blocker, 5 majors).

## 1. Problem

A `case_create` job that wrote a spec and ran it on staging, but did not pass within its repair budget (or failed on an ai-manager timeout after a run), ends `failed`. Its work is already on the git host: every write was a checkpoint commit pushed to `payload.branch`, and the first checkpoint opened a draft pull request (`payload.draft_pr_url`). Often the spec is good enough for a person to take over: the failure is in the SUT, the staging data or a flaky step. Today the only way forward is to fix the draft by hand on the git host and leave the job `failed`: the dashboard, the Builds tab and GAOS still show a failed build, and the pull request has none of the ready signals of §3.2.

## 2. Decision (owner's choices, 2026-12-29)

* A new action **Set Complete** on a failed `case_create` build.
* **Allowed only when** the job wrote a spec and has at least one recorded run (§3). A failed run counts.
* **It does what a passing job's publish does**, except that the run did not pass:
  1. fetch origin, rebase the job branch onto the latest `origin/<base>` and force-push it with a lease (§3.3, `RebaseOnBase`);
  2. **a rebase conflict is resolved by the LLM** (§3.4's resolver) with **no re-run gate** (§5.2);
  3. mark the draft pull request ready: `[READY] ` title, `qa-auto:ready` and `ai-assisted` labels, a body and a comment that say it was completed by hand, by whom, and that the last run did not pass;
  4. the job becomes `completed` with `pr_url` = the draft's URL and `pr_state=ready`.
* If any step fails, the job stays `failed` (its original `error` kept), the pull request stays a draft, and the reason is shown on the job page and commented on the pull request (one comment).
* Never auto-merged (no `qa-tool:` answer source; `spec_auto_merge.go` refuses it).

## 3. Preconditions

Role: `canVerify` (Admin, DevOps, Developer, QA, QC; `products.go`); Viewer gets 403. Every other refusal is HTTP 409 `{code, message}` (`writeCodedError`), except `draining` (503, `RetryAfter`, as `enqueueCaseAction`).

**Phase A, before any lock (DB reads, then git/gh calls):**

| Code | Check |
|---|---|
| `draining` | `r.caseAuto.draining` is false |
| `not_case_create` | `job_runs.type = 'case_create'` |
| `not_failed` | `status = 'failed'` |
| `gaos_canceled` | `error != gaosCanceledMsg` (`updateJob` refuses to change such a job) |
| `no_spec` | `payload.spec_path` is set. `spec_paths` alone does not count: an update job gets it from the catalog at enqueue |
| `no_run` | a `pw_runs` row with `job_id = <id>` and `source = 'case-create'` exists. Its result may be fail. The **last run** is the row with the highest `run_index` (ties: latest `created_at`); its `expected`/`unexpected`/`skipped` columns are the passed/failed/skipped counts in the body and comment |
| `no_draft_pr` | `payload.draft_pr_url` (else `payload.pr_url`) is set |
| `not_github` | the automation repo's origin is GitHub |
| `write_blocked` | `repoWriteAllowed(repo.ID, RepoOpPush)` and `RepoOpOpenPR` pass |
| `pr_not_open` | `repoPool.PRStatus` says OPEN and its head branch equals `payload.branch` |
| `pr_taken` | no newer `case_create` job of the same product and case records the same PR URL (`payload.pr_url`, `draft_pr_url` or `reuse_pr_url`): a later job adopted it (§3.1) and owns it now |

**Phase B, under `r.caseAuto.mu`** (DB only, no git/gh, so other enqueues are not stalled): re-read the row (`status` still `failed`, `not_failed` otherwise) and `activeCaseJob` (`case_busy`: a queued/running job of the case may share the branch).

**Checked after the worktree is prepared (§4 step 2.2), as a failure, not a 409:** the spec file is among the branch's added or modified files (`BranchAddedFiles` ∪ `BranchModifiedFiles`); otherwise `manual_complete.failed` with "the spec <path> is not on the branch".

The `jobDetail` struct (`GET /api/jobs/{id}`, `router.go`) gains a field `manual_complete` for a `case_create` job: `{allowed, code, message}` from the phase A **DB-only** checks (no git/gh calls on a GET), plus `state`, `by`, `at`, `reason` when the payload has them.

## 4. Flow

`POST /api/jobs/{id}/complete` (body `{}`), a new sub in `handleJobSub` (`job_events.go`), handler in new `job_manual_complete.go`.

1. Role, phase A, then phase B under the lock. Still under the lock:
   * if the job is not in `r.jobs` (a job of an earlier process lives only in the DB, and `updateJob` is a no-op for it), load the row with `scanJobRow` into `r.jobs` under `r.jobs.mu`, as `ResumeCaseApprovals` does;
   * keep the old `error` in `payload.manual_complete.prev_error`, then set `status=running`, `error=""`, `completed_at=NULL`, `payload.manual_complete = {state:"running", by:<username>, at:<RFC3339>}`, persisted with `upsertJobRecordErr` (not the log-only `upsertJobRecord`). On a DB error the in-memory record is restored and the reply is 500: the DB must say `running` before 202, or `activeCaseJob` would let a new job of the case start. A running job makes `activeCaseJob` refuse a new job of the case.
   Release the lock, reply 202 `{job_id}`.
2. Goroutine, context with a 20-minute timeout, `registerJobCancel(id, cancel)` (deferred unregister):
   1. `caseJobFor` rebuilds the `caseauto.Job`; set `Job.ReusePRURL` = the draft URL and `Job.SpecPath = payload.spec_path` (`caseJobFor` takes `spec_paths[0]`, which is empty for a create job).
   2. `poolRepo.Prepare(job)`: `FetchOrigin`, then `ContinueWorktree` because `ReusePRURL` is set (the worktree starts at the fresh `origin/<branch>`; an existing one on that branch is reset to it), node_modules and private files linked. Then compute **once** the branch's file set `BranchAddedFiles` ∪ `BranchModifiedFiles` (against `origin/<base>`, before any rebase) and run the spec-on-branch check of §3 on it. The set is passed to `CompleteManually` (`ManualComplete.BranchFiles`).
   3. `newMachine(...)`, then the new exported `caseauto.(*Machine).CompleteManually(ctx, job, ws, ManualComplete{By, At, LastRun})` (§5). It returns `(url, pushedSHA string, err error)`; `err != nil` means the pull request is not ready.
   4. Success: set `payload.pr_url`, `payload.pushed_sha`, `manual_complete.state="done"`; `finishJob(id, completed, "", result)` where `result` is the job's **existing** result map with `pr_url`, `spec_path` and `manual_complete:true` merged in (so `repairs` stays). `duration_ms` then counts from the original start; accepted, the badge says it was completed by hand.
   5. Failure: `finishJob(id, failed, prev_error, existing result)`; `manual_complete = {state:"failed", reason}`, a `warn` event. A pull request comment with the reason is posted **only** when the failure happened before `CompleteManually` after the worktree exists (the spec-on-branch check; a `Prepare` failure has no worktree for `gh` to run in, so it is reported on the job page only) or when the context ended (20-minute timeout or cancel: "Set Complete dihentikan (timeout/dibatalkan); pull request tetap draft", posted with a fresh 90-second context as `commentFailure` does); `CompleteManually` comments its own failures (§5.3).
3. Events go to step `manual-complete` (new `caseauto.StepManualComplete`), plus `rebase` and `pr` from the reused code. The job page timeline shows them and polls while `running`.

**Restart.** A restart during step 2 leaves a `running` job with push/PR events. `orphanFacts` gains `ManualComplete bool` (payload `manual_complete.state == "running"`). `decideOrphan` checks it **first**, before the `PRURL != ""` (`orphanComplete`) and `PushReached` rules, and returns `orphanFail` with `prev_error` as its message (not the restart message). The resume's fail branch additionally calls `setJobPayload(manual_complete={state:"failed", reason:"backend restarted during Set Complete"})`, since `finishJob(..., nil)` does not touch the payload. Set Complete can be pressed again; `RebaseOnBase` aborts a leftover rebase, and `poolRepo.Prepare` → `RecoverResolve` undoes an unpushed resolve before `reuseWorktree` resets the worktree to `origin/<branch>`.

**Stale state.** `manual_complete.state` can stay `"running"` in the payload when the job is ended by another path: `FailOrphanedJobs` (plain SQL when case jobs cannot resume) or a GAOS cancel (after which `updateJob` freezes the job). `jobDetail` and `historyBuilds` therefore report `state` as `running` only while `status = running`; otherwise a `running` payload state is shown as `interrupted`, and Set Complete is allowed again if the preconditions hold (a GAOS-canceled job stays refused, `gaos_canceled`).

**After Set Complete.** The case's catalog row is still not `automated` (§8), so `create-automation` stays allowed, and `adoptOpenPR` adopts the now-ready pull request and turns it back into a draft (§3.1, `resetReusedPR`), exactly as it does for a normally completed job's open pull request. Accepted: a new job on the case means someone wants to rework it.

## 5. `caseauto.(*Machine).CompleteManually`

New file `caseauto/manual_complete.go`.

### 5.1 Checkpoint state, title, body

* It sets `m.cp = &checkpointer{ws: ws, prURL: url, draft: true}` directly, not through `startCheckpoints`. That avoids the `AutoPR` early return, the "continuing the open pull request of an earlier job" event and `resetReusedPR` (the PR is already a draft).
* Title: `readyTitle(m.draftTitle(job))`.
* Body (rebuilt; there is no PR-body reader and the draft body is the "Work in progress" text): new `manualBody(job, mc)` in Bahasa Indonesia: case code and scenario; "Ditandai **complete secara manual** oleh <by> pada <at>"; spec `<spec_path>`; "Run terakhir di staging: <passed>/<failed>/<skipped> — **tidak lulus**"; "Review hasilnya sebelum merge; tidak ada orang yang me-review perubahan ini sebelumnya"; job URL. Through `m.Redact.Redact` and `maxPRBody`. The v2 `pr_template` (`prbody.go`) is not used: its slots need the lost run state.

### 5.2 Conflict job, no re-run

`finalPR(ctx, job, ws, title, body, cj)` with a `manualConflictJob`:

* `message`: `m.draftTitle(job)` (the squashed commit's message);
* `specPath`: `job.SpecPath`;
* `writable`: the path is in `ManualComplete.BranchFiles`, the set computed after Prepare (§4 step 2.2). It must **not** call `BranchFiler`/`BranchModifier` itself: `writable` runs inside `ResolveRebase` while the squashed rebase is stopped at `origin/<base>`, where a diff against `origin/<base>` is empty and every file would be refused. Anything outside the set gives up before the LLM call;
* `check`: `func([]GeneratedFile, map[string]ConflictFile) error { return nil }` (never nil: `accept` always calls it). Nothing beyond what the session already applies (paths equal the conflicted set, no conflict markers, size; the redaction guard in `askable`). The v1 `Validate` and v2 role rules need the lost state;
* `render`: a stub returning `nil, false, nil` (never nil; the catalog row goes to the LLM like any other file);
* `policy`: returns "";
* `rerun`: nil, with the new field **`noRerun bool` = true**.

Changes in `conflict.go` for `noRerun`:

* `conflictSession.verify` returns nil at once (no run, no event "running … on the branch").
* `resolveConflict` skips `rec.Run` and `s.result.adopt()`, and logs "conflict resolved, not run on staging (Set Complete); force-pushed <branch>".
* `ConflictNote` gains `NoRerun bool`; `String()` then ends "…; the result was not run on staging (completed by hand). That merge was not reviewed by a person." instead of "after the approval, and the spec passed again on the result".
* `conflictJob` gains `giveUp func(job, ws, reason) string`; `finalPR` uses it instead of `conflictComment` when set. The manual `giveUp` closure also sets `commented = true` on the `manualConflictJob`, which `CompleteManually` reads (§5.3). The manual text: "Set Complete tidak bisa menyelesaikan conflict dengan `origin/<base>`: <reason>. Pull request tetap draft dan job tetap failed." plus the manual steps of `conflictComment`.

### 5.3 Result

`finalPR` returns `(url, ready, note, err)` and reports most failures as `ready=false` with `err == nil`. `CompleteManually`:

* `err != nil` → return it (context canceled, PR open failure).
* `!ready` → return an error. If the manual conflict job's `commented` flag is set, `finalPR` already commented (conflict give-up via `giveUp`); otherwise (a rebase error or a `ReadyPR` failure) `CompleteManually` posts one comment: "Set Complete gagal: <reason>. Pull request tetap draft dan job tetap failed. Job: <url>". The reason is the last `warn` event of step `pr` (both the rebase-error and the `ReadyPR` warns use step `pr`, `checkpoint.go`), kept by a small `lastWarn` hook on `m.ev` for this call.
* `ready` → `pushedSHA` from `HeadSHA`; a `HeadSHA` error is a `warn` and `pushed_sha` stays empty (the pull request is ready, so it does not fail the job), then `readySignals(ctx, job, ws, url, runLine)` with a `manual` flag: `readyComment` gets a variant "Test case **<CODE>** ditandai complete secara manual oleh <by>. Spec sudah dibuat; run terakhir di staging tidak lulus (<counts>). Review hasilnya sebelum merge." plus the job URL and the `[READY]` squash note.

`MaxConflictRounds` as configured (default 2; 0 means a conflict gives up at once).

## 6. Dashboard

* `JobView.tsx`: a **Set Complete** button in the PR card of a failed `case_create` job. Enabled when `manual_complete.allowed`; otherwise disabled with `message` as the tooltip. A confirm dialog lists what happens (rebase onto `origin/<base>` + force-push, a conflict fixed by the LLM without a re-run, PR marked ready, job completed). A 409 on POST shows its message (phase A git/gh checks run only there). While `manual_complete.state = "running"` the button shows a spinner and the page polls; `failed` shows `reason`.
* `BuildsTab.tsx`: a "Set Complete" link on a failed build row when `manual_complete_candidate` is true, opening the job page, where the full check, the confirm and the progress live. `historyBuilds` adds `manual_complete_candidate` (a `case_create` job that is `failed`, has `spec_path` and an `EXISTS` `pw_runs` `case-create` row: cheap enough for a list; the other checks run on the job page), `manual_complete_state` and `manual_complete_by`.
* A completed job with `manual_complete.state="done"` shows a "complete manual · <by>" badge next to its status (job page and Builds row).
* `api.ts`: `completeJob(id)`; the job meta type gains `manual_complete`.

## 7. GAOS and history

GAOS reads job status by polling (`gaosJobStatus`); a job it already saw as `failed` and stopped polling will not see the change. Not verified; noted as a limitation, no GAOS change in this design. `historyBuilds` counts the job as completed.

## 8. Out of scope

GitLab origins (`not_github`). A completed job whose pull request stayed a draft (a §3.4 give-up): finish it by hand as its comment says. Re-running the spec during or after Set Complete. Editing the test catalog row (`automated`) for a job that never reached `StepCatalog`: the reviewer adds it, or a later job does. Pushing GAOS a status change.

## 9. Target files

`ai-backend/internal/api/{job_events.go,router.go,history.go,jobs_resume.go,case_automation.go}`, new `ai-backend/internal/api/job_manual_complete.go` + `job_manual_complete_test.go`, `ai-backend/internal/api/jobs_resume_test.go`, `ai-backend/internal/api/README.md`; new `ai-backend/internal/services/caseauto/manual_complete.go` + `manual_complete_test.go`, `ai-backend/internal/services/caseauto/{conflict.go,checkpoint.go,ready_signal.go,README.md}`; `dashboard/src/views/{JobView.tsx,knowledge/api.ts,history/BuildsTab.tsx,history/api.ts}`, new `dashboard/src/views/ManualCompleteCard.tsx`, `dashboard/README.md`; `caseauto/machine.go` (the `onWarn` hook of §5.3); the `/events` answer (`job_events.go`) also carries `manual_complete`, because the job page polls it; `docs/designs/{CASE_MANUAL_COMPLETE.md,SITEMAP.md}`.

## 10. Tests

api: every refusal code (`draining`, wrong type, not failed, `gaos_canceled`, `spec_paths` without `spec_path`, no run row, a run row of source `case-run` only, no draft, `pr_taken`, viewer 403, `case_busy`); a job only in the DB is loaded into `r.jobs` and its status change is persisted; 202 sets `running` with `prev_error`; success finishes `completed` with `pr_url`, `pushed_sha` and the old `repairs` kept; a failure restores `failed` with `prev_error`; `decideOrphan` with `ManualComplete` keeps `prev_error`; `jobDetail` exposes `manual_complete`. caseauto (fake repo/LLM): clean rebase → ready title, manual body, labels, manual comment, `pr_state=ready`, no `resetReusedPR` call; already on base → no push, still ready; conflict resolved in round 1 → no executor call, force-pushed, `NoRerun` note text, no `report` change; give-up → error, draft, exactly one comment (the manual give-up text); a conflicted path outside the branch's files gives up with no LLM call; `ReadyPR` failure → error, draft, one comment; `noRerun=false` keeps today's §3.4 behaviour (existing tests stay green). Revision 3 adds: a conflict resolved on a real git fixture (the branch set taken before the rebase, so `writable` accepts the spec while the rebase is stopped); `job.SpecPath` comes from `payload.spec_path`; the DB write of `running` failing returns 500 and leaves the job `failed`; a payload `running` with `status=failed` reports `interrupted`; a timeout posts one comment; `decideOrphan` with `ManualComplete` and a non-empty `PRURL` still fails.
