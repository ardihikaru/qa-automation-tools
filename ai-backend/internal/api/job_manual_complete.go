package api

// Set Complete (CASE_MANUAL_COMPLETE.md): a failed case_create build that wrote a spec and has a
// recorded run (a failed one counts) is completed by hand. The branch is rebased onto
// origin/<base> and force-pushed with a lease, a conflict is resolved by the model without a spec
// run, the draft pull request is marked ready, and the job becomes completed.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// Payload key and states of a Set Complete (payload.manual_complete).
const (
	// manualCompleteKey is the payload key of the Set Complete record.
	manualCompleteKey = "manual_complete"
	// mcRunning: Set Complete is in progress.
	mcRunning = "running"
	// mcDone: the job was completed by hand.
	mcDone = "done"
	// mcFailed: the last Set Complete failed; the job stays failed.
	mcFailed = "failed"
	// mcInterrupted is shown (never stored) for a running record of a job that is not running.
	mcInterrupted = "interrupted"
)

// manualCompleteMaxDuration bounds one Set Complete (rebase, LLM conflict rounds, gh calls).
const manualCompleteMaxDuration = 20 * time.Minute

// manualCompleteView is jobDetail.manual_complete: whether Set Complete is allowed now (DB-only
// checks; the git host checks run on POST) and the state of the last one.
type manualCompleteView struct {
	// Allowed is true when every DB-only precondition holds.
	Allowed bool `json:"allowed"`
	// Code is the first failing precondition ("" when allowed).
	Code string `json:"code,omitempty"`
	// Message explains Code to a person.
	Message string `json:"message,omitempty"`
	// State is running, done, failed or interrupted ("" = never pressed).
	State string `json:"state,omitempty"`
	// By is who pressed Set Complete last.
	By string `json:"by,omitempty"`
	// At is when it was pressed (RFC3339).
	At string `json:"at,omitempty"`
	// Reason is why the last Set Complete failed.
	Reason string `json:"reason,omitempty"`
}

// mcRefusal is a refused Set Complete: HTTP status, code and message.
type mcRefusal struct {
	// status is the HTTP status of the refusal.
	status int
	// code is the machine-readable reason.
	code string
	// msg is the human-readable reason.
	msg string
}

// mcConflict returns a 409 refusal.
func mcConflict(code, msg string) *mcRefusal { return &mcRefusal{http.StatusConflict, code, msg} }

// mcFacts is what the preconditions found: the automation repo, the draft URL and the last run.
type mcFacts struct {
	// repo is the product's automation repo.
	repo *automationRepo
	// prURL is the job's draft pull request.
	prURL string
	// lastRun is the counts of the job's last recorded run.
	lastRun caseauto.ManualRun
}

// manualCompleteRecord reads payload.manual_complete (nil when absent).
func manualCompleteRecord(p map[string]interface{}) map[string]interface{} {
	m, _ := p[manualCompleteKey].(map[string]interface{})
	return m
}

// jobPRURL is the job's pull request: draft_pr_url, else pr_url.
func jobPRURL(p map[string]interface{}) string {
	if u := strFromPayload(p, "draft_pr_url"); u != "" {
		return u
	}
	return strFromPayload(p, "pr_url")
}

// manualCompleteDBCheck runs the DB-only preconditions of CASE_MANUAL_COMPLETE.md §3 in order and
// returns the first refusal, or the facts the action needs.
func (r *Router) manualCompleteDBCheck(ctx context.Context, d *db.DB, job *jobRecord) (*mcRefusal, *mcFacts) {
	// A restarting server takes no new work.
	if r.caseAuto.draining.Load() {
		return &mcRefusal{http.StatusServiceUnavailable, "draining", "the server is restarting; try again in a moment"}, nil
	}
	// Only a case-creation build can be completed.
	if job.Type != "case_create" {
		return mcConflict("not_case_create", "only a case automation build can be completed by hand"), nil
	}
	// Only a failed one.
	if job.Status != jobStatusFailed {
		return mcConflict("not_failed", "only a failed build can be completed by hand"), nil
	}
	// A job GAOS canceled is frozen (updateJob).
	if job.Error == gaosCanceledMsg {
		return mcConflict("gaos_canceled", "GAOS canceled this build; start a new one"), nil
	}
	// The job must have written a spec (spec_paths alone comes from the catalog at enqueue).
	if strFromPayload(job.Payload, "spec_path") == "" {
		return mcConflict("no_spec", "the build never wrote a spec"), nil
	}
	// The job must have run its spec at least once; a failed run counts.
	f := &mcFacts{}
	err := d.QueryRow(ctx, `SELECT expected, unexpected, skipped FROM pw_runs WHERE job_id = ? AND source = ?
		ORDER BY run_index IS NULL, run_index DESC, created_at DESC LIMIT 1`, job.ID, "case-create").
		Scan(&f.lastRun.Passed, &f.lastRun.Failed, &f.lastRun.Skipped)
	if errors.Is(err, sql.ErrNoRows) {
		return mcConflict("no_run", "the build never ran its spec on staging"), nil
	}
	if err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading the runs failed"}, nil
	}
	// The job must have a draft pull request.
	if f.prURL = jobPRURL(job.Payload); f.prURL == "" || !repopool.IsPullRequestURL(f.prURL) {
		return mcConflict("no_draft_pr", "the build has no draft pull request"), nil
	}
	// The automation repo must be on GitHub.
	pid := intFromPayload(job.Payload, "product_id")
	repo, err := loadAutomationRepo(ctx, d, pid)
	if err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading the automation repo failed"}, nil
	}
	if repo == nil || !repopool.IsGitHub(repo.RepoURL) {
		return mcConflict("not_github", "Set Complete needs a GitHub automation repo"), nil
	}
	f.repo = repo
	// A newer build of the same case that recorded this pull request owns it now (§3.1).
	code := strFromPayload(job.Payload, "case_code")
	var newer int
	if err := d.QueryRow(ctx, `SELECT COUNT(*) FROM job_runs WHERE type = 'case_create' AND id <> ? AND created_at > ?
		AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.case_code')) = ? AND CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED) = ?
		AND ? IN (COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.pr_url')), ''), COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.draft_pr_url')), ''),
		          COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.reuse_pr_url')), ''))`,
		job.ID, job.CreatedAt, code, pid, f.prURL).Scan(&newer); err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading newer builds failed"}, nil
	}
	if newer > 0 {
		return mcConflict("pr_taken", "a newer build of this case continues the same pull request"), nil
	}
	// No queued or running job of the case: it may share the branch.
	if active, err := activeCaseJob(ctx, d, pid, code); err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading active builds failed"}, nil
	} else if active != "" {
		return mcConflict("case_busy", "another build of this case is queued or running"), nil
	}
	return nil, f
}

// manualCompleteViewFor is the jobDetail field of a case_create job (nil for other types).
func (r *Router) manualCompleteViewFor(ctx context.Context, d *db.DB, job jobRecord) *manualCompleteView {
	// Only case-creation builds have the action.
	if job.Type != "case_create" {
		return nil
	}
	v := &manualCompleteView{}
	// The state of the last Set Complete, if any.
	if rec := manualCompleteRecord(job.Payload); rec != nil {
		v.State, _ = rec["state"].(string)
		v.By, _ = rec["by"].(string)
		v.At, _ = rec["at"].(string)
		v.Reason, _ = rec["reason"].(string)
		// A running record of a job another path ended is shown as interrupted.
		if v.State == mcRunning && job.Status != jobStatusRunning {
			v.State = mcInterrupted
		}
	}
	// Without a database nothing can be checked.
	if d == nil {
		v.Code, v.Message = "db_unavailable", "database unavailable"
		return v
	}
	// The DB-only preconditions decide the button.
	if ref, _ := r.manualCompleteDBCheck(ctx, d, &job); ref != nil {
		v.Code, v.Message = ref.code, ref.msg
		return v
	}
	v.Allowed = true
	return v
}

// handleJobComplete serves POST /api/jobs/{id}/complete (CASE_MANUAL_COMPLETE.md §4).
func (r *Router) handleJobComplete(w http.ResponseWriter, req *http.Request, jobID string) {
	// Only POST starts a Set Complete.
	if req.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	// Same roles as answering an approval or starting a case action.
	if _, canVerify := productRole(req); !canVerify {
		writeJSONError(w, http.StatusForbidden, "your role cannot complete a build")
		return
	}
	// Set Complete needs the database, the repo pool and the AI service (conflict rounds).
	d := r.getDB()
	if d == nil || r.repoPool == nil || r.aiService == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "case automation is not available")
		return
	}
	// The body carries nothing, but must be valid JSON when present.
	var body struct{}
	if req.ContentLength > 0 && !decodeStrictJSON(w, req, 1<<10, &body) {
		return
	}
	ctx := req.Context()
	// The username recorded on the job and the pull request.
	by := "unknown"
	if u, ok := auth.GetUser(ctx); ok && u.Username != "" {
		by = u.Username
	}
	// Phase A, outside the lock: DB-only checks first.
	job, err := r.lookupJob(ctx, jobID)
	if err != nil {
		writeOpError(w, "load job", err)
		return
	}
	if job == nil {
		writeJSONError(w, http.StatusNotFound, "job not found")
		return
	}
	ref, facts := r.manualCompleteDBCheck(ctx, d, job)
	if ref != nil {
		writeMCRefusal(w, ref)
		return
	}
	// Phase A, git host checks: the write gate, then the pull request on GitHub.
	if ref := r.manualCompleteHostCheck(ctx, d, job, facts); ref != nil {
		writeMCRefusal(w, ref)
		return
	}
	// Phase B, under the enqueue lock: re-check the DB state and mark the job running.
	if ref := r.startManualComplete(ctx, d, jobID, by); ref != nil {
		writeMCRefusal(w, ref)
		return
	}
	// The work runs in the background; the job page follows its events.
	go r.runManualComplete(jobID, by, facts)
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": jobID})
}

// writeMCRefusal writes a refusal (503 with a retry hint for draining).
func writeMCRefusal(w http.ResponseWriter, ref *mcRefusal) {
	// A draining server asks the client to retry.
	if ref.code == "draining" {
		w.Header().Set("Retry-After", "5")
	}
	writeCodedError(w, ref.status, ref.code, ref.msg)
}

// mcWriteAllowed is repoWriteAllowed; tests replace it.
var mcWriteAllowed = repoWriteAllowed

// manualCompleteHostCheck checks the write gate and the pull request's state on GitHub. It runs
// outside r.caseAuto.mu: a gh call there would stall every enqueue.
func (r *Router) manualCompleteHostCheck(ctx context.Context, d *db.DB, job *jobRecord, f *mcFacts) *mcRefusal {
	// The force-push and the ready edit both need the write gate.
	for _, op := range []RepoOp{RepoOpPush, RepoOpOpenPR} {
		if err := mcWriteAllowed(ctx, d, f.repo.ID, op); err != nil {
			return mcConflict("write_blocked", "pushing to the automation repo is not allowed: "+err.Error())
		}
	}
	// The pull request must be open, and its head must be the job's branch.
	st, err := prStatusOf(r, ctx, f.repo.RootDir, f.prURL)
	if err != nil {
		return &mcRefusal{http.StatusBadGateway, "pr_status_failed", "reading the pull request failed: " + r.caseAuto.redact.Redact(err.Error())}
	}
	branch := strFromPayload(job.Payload, "branch")
	if st.State != "OPEN" || st.HeadRef != branch {
		return mcConflict("pr_not_open", fmt.Sprintf("the pull request is %s (head %s), not an open pull request of %s", st.State, st.HeadRef, branch))
	}
	return nil
}

// startManualComplete is phase B (CASE_MANUAL_COMPLETE.md §4 step 1): under r.caseAuto.mu it
// re-reads the job, refuses a busy case, loads a DB-only job into r.jobs, and persists running.
func (r *Router) startManualComplete(ctx context.Context, d *db.DB, jobID, by string) *mcRefusal {
	r.caseAuto.mu.Lock()
	defer r.caseAuto.mu.Unlock()
	// Re-read from the database: the in-memory record may be missing or stale.
	cur, err := scanJobRow(d.QueryRow(ctx, `SELECT id, type, status, payload, result, error, created_at, started_at, completed_at, duration_ms FROM job_runs WHERE id = ?`, jobID))
	if err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading the job failed"}
	}
	if cur.Status != jobStatusFailed {
		return mcConflict("not_failed", "only a failed build can be completed by hand")
	}
	// Another job of the case may have started since phase A.
	if active, err := activeCaseJob(ctx, d, intFromPayload(cur.Payload, "product_id"), strFromPayload(cur.Payload, "case_code")); err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "reading active builds failed"}
	} else if active != "" {
		return mcConflict("case_busy", "another build of this case is queued or running")
	}
	// The running record, with the old error kept for a failure.
	next := cur
	next.Payload = clonePayload(cur.Payload)
	next.Payload[manualCompleteKey] = map[string]interface{}{"state": mcRunning, "by": by, "at": time.Now().UTC().Format(time.RFC3339), "prev_error": cur.Error}
	next.Status, next.Error, next.CompletedAt = jobStatusRunning, "", nil
	// The DB must say running before 202, or activeCaseJob would let a new job start.
	if err := r.upsertJobRecordErr(ctx, &next); err != nil {
		return &mcRefusal{http.StatusInternalServerError, "db_error", "marking the build running failed"}
	}
	// Only then does the in-memory record change (updateJob ignores a job that is not in r.jobs).
	r.jobs.mu.Lock()
	r.jobs.jobs[jobID] = &next
	r.jobs.mu.Unlock()
	return nil
}

// clonePayload is a shallow copy of a payload map.
func clonePayload(p map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(p)+1)
	for k, v := range p {
		out[k] = v
	}
	return out
}

// runManualComplete is the background part of Set Complete (CASE_MANUAL_COMPLETE.md §4 step 2).
func (r *Router) runManualComplete(id, by string, f *mcFacts) {
	// One bounded context; a GAOS cancel can stop it like any job.
	ctx, cancel := context.WithTimeout(context.Background(), manualCompleteMaxDuration)
	defer cancel()
	defer registerJobCancel(id, cancel)()
	// The record of the running Set Complete (by, at, prev_error).
	payload := r.jobPayloadCopy(id)
	rec := manualCompleteRecord(payload)
	prevErr, _ := rec["prev_error"].(string)
	// fail restores the failed job, records the reason and, when asked, comments on the PR.
	fail := func(reason string, comment func(string)) {
		reason = caseauto.Clip(r.caseAuto.redact.Redact(reason), 900)
		r.addJobEvent(id, "warn", caseauto.StepManualComplete, "Set Complete failed: "+reason)
		r.setJobPayload(id, manualCompleteKey, mergeRecord(rec, map[string]interface{}{"state": mcFailed, "reason": reason}))
		if comment != nil {
			comment(reason)
		}
		r.finishJob(id, jobStatusFailed, prevErr, r.jobResultCopy(id))
		log.Printf("job %s: Set Complete failed: %s", id, reason)
	}
	d := r.getDB()
	if d == nil {
		fail("the database is unavailable", nil)
		return
	}
	// Rebuild the job; the draft continues, and the spec is the one the job wrote.
	job, repo, err := r.caseJobFor(ctx, d, id, payload)
	if err != nil {
		fail(err.Error(), nil)
		return
	}
	job.ReusePRURL = f.prURL
	job.SpecPath = strFromPayload(payload, "spec_path")
	pr := &poolRepo{r: r, d: d, repo: repo}
	// commentPR posts one failure comment with a fresh context (ctx may have ended).
	commentPR := func(ws caseauto.Workspace) func(string) {
		return func(reason string) {
			cctx, ccancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer ccancel()
			text := fmt.Sprintf("Set Complete gagal: %s\n\nPull request tetap draft dan job tetap failed. Job: %s", reason, job.JobURL)
			if err := pr.CommentPR(cctx, ws, f.prURL, r.caseAuto.redact.Redact(text)); err != nil {
				log.Printf("job %s: Set Complete comment: %v", id, err)
			}
		}
	}
	r.addJobEvent(id, "info", caseauto.StepManualComplete, "Set Complete by "+by+": preparing the worktree of "+job.Branch)
	// Fetch origin and continue the branch of the draft (ContinueWorktree, RecoverResolve).
	ws, err := pr.Prepare(ctx, job)
	if err != nil {
		// No worktree, so no pull request comment (gh runs inside a pool worktree).
		fail("preparing the worktree failed: "+err.Error(), nil)
		return
	}
	// The branch's files, taken once before the rebase.
	added, err := pr.BranchAddedFiles(ctx, ws)
	if err != nil {
		fail("listing the branch's files failed: "+err.Error(), commentPR(ws))
		return
	}
	modified, err := pr.BranchModifiedFiles(ctx, ws)
	if err != nil {
		fail("listing the branch's files failed: "+err.Error(), commentPR(ws))
		return
	}
	files := append(added, modified...)
	// The spec the job wrote must be on the branch.
	if !slices.Contains(files, job.SpecPath) {
		fail("the spec "+job.SpecPath+" is not on the branch", commentPR(ws))
		return
	}
	// Rebase, resolve, force-push and mark ready.
	m := r.newMachine(d, id, job.ProductID, repo)
	at := time.Now().UTC()
	if s, _ := rec["at"].(string); s != "" {
		if t, perr := time.Parse(time.RFC3339, s); perr == nil {
			at = t
		}
	}
	url, sha, err := m.CompleteManually(ctx, job, ws, caseauto.ManualComplete{By: by, At: at, LastRun: f.lastRun, BranchFiles: files})
	if err != nil {
		// A timeout or cancel posts its own comment; CompleteManually commented the rest.
		if ctx.Err() != nil {
			fail("Set Complete dihentikan (timeout/dibatalkan): "+err.Error(), commentPR(ws))
			return
		}
		fail(err.Error(), nil)
		return
	}
	// Success: the job is completed with the pull request.
	r.setJobPayload(id, "pr_url", url)
	if sha != "" {
		r.setJobPayload(id, "pushed_sha", sha)
	}
	r.setJobPayload(id, manualCompleteKey, mergeRecord(rec, map[string]interface{}{"state": mcDone}))
	result := r.jobResultCopy(id)
	result["pr_url"], result["spec_path"], result[manualCompleteKey] = url, job.SpecPath, true
	r.finishJob(id, jobStatusCompleted, "", result)
	log.Printf("job %s: completed by hand by %s: %s", id, by, url)
}

// mergeRecord copies rec and sets the keys of upd.
func mergeRecord(rec, upd map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(rec)+len(upd))
	for k, v := range rec {
		out[k] = v
	}
	for k, v := range upd {
		out[k] = v
	}
	return out
}

// jobResultCopy is a copy of the job's result map (never nil), so an update keeps the old keys.
func (r *Router) jobResultCopy(id string) map[string]interface{} {
	r.jobs.mu.RLock()
	defer r.jobs.mu.RUnlock()
	out := map[string]interface{}{}
	if j := r.jobs.jobs[id]; j != nil {
		for k, v := range j.Result {
			out[k] = v
		}
	}
	return out
}
