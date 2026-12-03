# GAOS_AUTOMATION: GAOS starts a case automation and watches the job

Status: implemented by PR #83. Extended by [GAOS_RELEASE_B.md](GAOS_RELEASE_B.md) (`kind`, `auto_merge`, capabilities, `pushed_sha`). Builds on [CASE_AUTOMATION.md](CASE_AUTOMATION.md) and [GAOS_INBOUND.md](GAOS_INBOUND.md); the consumer-facing text is in [GAOS_COLLABORATION.md](../GAOS_COLLABORATION.md).

## 1. Goal

GAOS holds the `GAOS_INBOUND_TOKEN` bearer credential and no session, so the session-authenticated `create-automation` and `run` routes are out of its reach. Two bearer routes give it the same two actions and a way to watch the job; a third cancels a job GAOS has given up on. They are a thin shim: no automation logic is added.

## 2. Contract

Guard (both routes): bearer `GAOS_INBOUND_TOKEN`, constant-time compare, `503` when the token is unset (closed), `401` for a missing or wrong token, `405` for a wrong method, `503` when the database is unavailable. Neither the token nor a case body is logged.

### `POST /api/v1/gaos/automation`

Body `{"product":"p-6","caseCode":"TC-AUTH-001","mode":"create"|"update"|"run","note":"..."}`. `note` is read only by `update`, where it is required.

| Code | When |
|---|---|
| 202 `{job_id}` | a job was started |
| 200 `{job_id}` | the same work is already active: the same case, or for `caseCode` `*` the same product; the active job's id is returned |
| 404 | unknown or unflagged product (`gaos_integrated` + `gaos_product_id`); unknown or removed case |
| 409 | `create` and the case has a spec; `run` or `update` and it has none (`no_spec`); no automation repo; `*` and no automated case |
| 422 | bad JSON, missing `caseCode`, `mode` not `create`, `update` or `run`, `*` with `create` or `update`; `update` without a `note` of 1 to 2,000 characters (trimmed), or with a `note` the secret screen (`caseauto.Redactor`) would change |
| 503 | executor, repo pool or `REPO_POOL_HOST_DIR` missing, AI missing for `create` or `update`, draining |

`create`, `update` and `run` of one case go through `enqueueCaseAction` and the `caseauto` machine. `update` (action `update-automation`, listed by `GET /api/v1/gaos/capabilities` as `"update"`) is a `case_create` job whose payload also carries `update_note` and the case's existing `spec_paths`: the machine reads the first spec from the worktree, puts it and the note into the first prompt ("This case already has a spec at <path>. Update it ..."), and accepts a reply only at that same path; generation, run, repair, approval, push and pull request are those of `create`, and the commit reads `test(<code>): update ...`. `run` with `*` starts one job of type `gaos_run_all` that runs every live case with a spec, one `case_run` after the other, through the same path, against staging.

### `POST /api/v1/gaos/jobs/{id}/cancel`

No body. `200 {"job_id","status":"failed","error":"canceled by GAOS","canceled":true}` when the job was queued, running or awaiting approval; `404` for an unknown id; `405` for a wrong method.

* Every open approval of the job is answered `rejected` (source GAOS, text `canceled by GAOS`) first, so nothing can be approved afterwards and the Machine, which reads the approval before it commits, never reaches push or the pull request. A late approve finds the row closed (first answer wins) and changes nothing.
* The job's context is canceled and the job is marked `failed` with `error` `canceled by GAOS`. Nothing the job's goroutine does afterwards can change that record.
* A job that already ended is answered as it is: `200 {"job_id","status":<its final status>,"error":<its error>,"canceled":false}`. Canceling twice is therefore harmless.
* A `*` run-all job is marked `failed` at once and stops after the case in flight; the in-flight case's own job is not interrupted.
* The GAOS Inbox item of a canceled approval is not touched here; GAOS already failed its card.

### `GET /api/v1/gaos/jobs/{id}`

`200 {job_id, status, phase, job_type, error, report:{passed,failed,skipped}}`, `404` for an unknown id.

* `status`: `queued`, `running`, `awaiting_approval`, `succeeded`, `failed`. The job page's `completed` is `succeeded` here. `awaiting_approval` is a `running` job whose newest `case_approvals` row is `open`; the answer then also carries `waiting_s`, the approval's age in seconds. Answered, the status is `running` again. A run whose tests fail is still `succeeded`; the failures are in `report`.
* `phase`: the last `job_events` step; for a run-all, `run <case> (n/total)`.
* `job_type`: `create` or `run` (`case_create` and `case_run` and `gaos_run_all` are internal names).
* `error`: empty until the job fails; short, redacted by the job's own path.

## 3. Decisions

1. **The two paths are not added to `auth.IsAuthAllowList`.** That list is exact-match documentation and is never called, and a job id cannot be listed. The real gate is `IsGAOSInboundPath`, which sends the path to `serveGAOSInbound` before `requireAuth`.
2. **Reuse `enqueueCaseAction`.** The shim translates the body and returns; the guards (spec, repo, active job, executor, AI) are the dashboard's, so the two doors cannot diverge.
3. **A duplicate is a 200, not a 409.** GAOS polls and retries; answering with the active job's id makes a retry harmless.
4. **Run-all is a sequential job built on single runs.** Its state is a `job_runs` row of type `gaos_run_all` (no new table). A case that cannot be started counts as `skipped`; a failed case job counts as `failed`; the job itself fails only when nothing can be started (`503`) or after 3 hours. A restart marks a run-all `failed` (`FailOrphanedJobs`); it is not resumed.
5. **GAOS gets no approval gate, but it can see the wait.** A `create` job still waits for a human to approve the spec (dashboard or GAOS Inbox) before the pull request, and the status route reports that wait as `awaiting_approval` (with `waiting_s`) instead of `running`. GAOS treats it as a human wait: it pauses its 40-minute timeout, keeps polling every 15 s and notifies. Any other status keeps the old rules.
6. **Cancel rejects the approval before it stops the job.** Rejecting first closes the only door to push; the context cancel and the `failed` mark follow. `updateJob` refuses any later change to a job whose error is `canceled by GAOS`.

## 4. Target files

`ai-backend/internal/api/gaos_automation.go` (+ test), `gaos_inbound.go` (routing), `jobs_executor.go` (`updateJob` guard), `case_automation.go` and `jobs_executor.go` (register the cancel func), `services/caseauto/caseauto_test.go`, `job_events.go` (shared `jobPhase`, `jobReportCounts`), `ai-backend/internal/api/README.md`, `docs/GAOS_COLLABORATION.md`.
