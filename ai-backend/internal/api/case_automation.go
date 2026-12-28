package api

// CASE_AUTOMATION.md: run or create the automation of one test case.
//
//	POST /api/products/{id}/knowledge/test-cases/{code}/run               -> 202 {job_id}
//	POST /api/products/{id}/knowledge/test-cases/{code}/create-automation -> 202 {job_id}
//	GET  /api/products/{id}/knowledge/test-cases/{code}/jobs              -> last 10 jobs of the case
//
// case_run goes to playwright-executor and stores its verdict like an uploaded report
// (caseresults, source "case-run") and then triggers the GAOS push. case_create is the
// internal/services/caseauto state machine; the executor is only used to run the spec.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/caseresults"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/services/knowledge"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
	"github.com/qa-automation/ai-backend/internal/services/runhistory"
)

// CaseAutomationConfig wires the feature. PoolHostDir is the repo pool as playwright-executor
// sees it; Secrets are literal values (tokens) that must never reach an event, a log or a prompt.
type CaseAutomationConfig struct {
	PoolHostDir string
	Secrets     []string
}

// caseAuto is the router's state for the feature (zero value = unconfigured).
type caseAuto struct {
	hostPool string
	redact   *caseauto.Redactor
	mu       sync.Mutex  // serialises "is a job active?" + enqueue
	draining atomic.Bool // set at SIGTERM: new case jobs are refused (BeginDrain)
}

// SetCaseAutomation configures run / create-automation. Without PoolHostDir both answer 503.
func (r *Router) SetCaseAutomation(c CaseAutomationConfig) {
	r.caseAuto.hostPool = strings.TrimRight(strings.TrimSpace(c.PoolHostDir), "/")
	r.caseAuto.redact = caseauto.NewRedactor(c.Secrets...)
}

var specPathPrefixes = []string{"tests/web/", "tests/api/rest/", "tests/api/graphql/"}

// runnableSpec reports whether p is a spec the executor will accept (mq and anything else is refused).
func runnableSpec(p string) bool {
	if !strings.HasSuffix(p, ".spec.ts") || path.Clean(p) != p || strings.Contains(p, "..") || len(p) > 300 {
		return false
	}
	for _, pre := range specPathPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

type caseRow struct {
	Scenario  string
	StoryCode string
	Level     string
	SpecPaths []string
}

// levelMobile is a mobile (Android/Appium) case: listed and counted, never run or automated here.
const levelMobile = "MOB"

func (r *Router) loadCase(ctx context.Context, d *db.DB, pid int, code string) (*caseRow, error) {
	var c caseRow
	var scen sql.NullString
	var spec []byte
	var removed bool
	err := d.QueryRow(ctx, `SELECT scenario, COALESCE(story_code, ''), level, spec_paths, removed_at IS NOT NULL FROM kb_test_cases WHERE product_id = ? AND code = ?`,
		pid, code).Scan(&scen, &c.StoryCode, &c.Level, &spec, &removed)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && removed) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.Scenario = scen.String
	_ = json.Unmarshal(spec, &c.SpecPaths)
	return &c, nil
}

type automationRepo struct {
	ID      int
	Name    string // product_repos.name (CASE_AUTOMATION_AGENT.md: manifest repos.automation)
	RepoURL string
	RootDir string // the git checkout (fetch, worktrees, push)
	// SubDir is the automation project inside the checkout (a monorepo; "" = RootDir). Spec paths,
	// the catalog and npm/Playwright are relative to it.
	SubDir        string
	DefaultBranch string
}

// ProjectDir is the automation project's directory in the pool (RootDir joined with SubDir).
func (a *automationRepo) ProjectDir() string { return repopool.ProjectDir(a.RootDir, a.SubDir) }

// errPRNeedsGitHub is the refusal of a flow that opens a pull request on a repo elsewhere.
const errPRNeedsGitHub = "automation PRs need a GitHub repository; this automation repo is on another git host (run still works)"

func loadAutomationRepo(ctx context.Context, d *db.DB, pid int) (*automationRepo, error) {
	var a automationRepo
	var legacy string
	err := d.QueryRow(ctx, `SELECT r.id, r.name, r.repo_url, r.root_dir, r.sub_dir, p.branch FROM product_repos r JOIN products p ON p.id = r.product_id WHERE r.product_id = ? AND r.is_automation = 1`, pid).Scan(&a.ID, &a.Name, &a.RepoURL, &a.RootDir, &a.SubDir, &legacy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a.DefaultBranch = legacy
	if err := d.QueryRow(ctx, `SELECT branch FROM product_repo_branches WHERE repo_id = ? AND is_default = 1`, a.ID).Scan(&a.DefaultBranch); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if a.DefaultBranch == "" {
		a.DefaultBranch = "main"
	}
	return &a, nil
}

// activeCaseJob returns the id of a queued or running case job for the case, or "".
func activeCaseJob(ctx context.Context, d *db.DB, pid int, code string) (string, error) {
	var id string
	err := d.QueryRow(ctx, `SELECT id FROM job_runs WHERE type IN ('case_run','case_create') AND status IN ('queued','running')
		AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.case_code')) = ? AND CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED) = ? LIMIT 1`, code, pid).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// handleCaseAction serves the three case routes. canVerify is the caller's productRole verdict.
func (r *Router) handleCaseAction(w http.ResponseWriter, req *http.Request, pid int, code, action string, canVerify bool) {
	if !caseauto.CaseCodeRe.MatchString(code) {
		// A local draft (L-…, e.g. a GAOS proposal) exists but has no TC- code yet: say so
		// instead of a misleading "not found". It is run or automated once it is published.
		if action != "jobs" && knowledge.LocalCodeRe.MatchString(code) {
			writeCodedError(w, http.StatusConflict, "draft", "the case is a local draft; publish it first to run or automate it")
			return
		}
		writeJSONError(w, http.StatusNotFound, "not found")
		return
	}
	d := r.getDB()
	if d == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	if action == "jobs" {
		if req.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		r.listCaseJobs(w, req, d, pid, code)
		return
	}
	if req.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !canVerify {
		writeJSONError(w, http.StatusForbidden, "your role cannot run or create automation")
		return
	}
	var recordVideo bool
	if action == "run" && req.Body != nil {
		var body struct {
			RecordVideo bool `json:"record_video"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, req.Body, 4<<10)).Decode(&body)
		recordVideo = body.RecordVideo
	}
	res := r.enqueueCaseAction(req.Context(), d, caseEnqueueIn{
		PID: pid, Code: code, Action: action,
		TriggeredBy: userID(req), TriggeredByName: userDisplayName(req),
		RecordVideo: recordVideo,
	})
	if e := res.Err; e != nil {
		if e.RetryAfter {
			w.Header().Set("Retry-After", "30")
		}
		if res.ActiveJobID != "" {
			writeJSON(w, e.Status, map[string]any{"error": e.Msg, "code": e.Code, "job_id": res.ActiveJobID})
			return
		}
		writeCodedError(w, e.Status, e.Code, e.Msg)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"job_id": res.JobID})
}

// gateErr maps a write-gate error to a refusal (GITLAB_MERGE_REQUESTS.md §5.1): errors.Is in table
// order; the message is the HostError's own text, else the table text; anything else is 500.
func gateErr(err error, repoURL string) *caseErr {
	host := repopool.RepoHost(repoURL)
	msg := err.Error()
	var he *repopool.HostError
	if !errors.As(err, &he) {
		msg = (&repopool.HostError{Kind: err, Host: host}).Error()
	}
	switch {
	case errors.Is(err, repopool.ErrNotGitHub):
		return &caseErr{Status: http.StatusConflict, Code: "not_github", Msg: errPRNeedsGitHub}
	case errors.Is(err, repopool.ErrNoWriteToken):
		return &caseErr{Status: http.StatusConflict, Code: "no_write_token", Msg: msg}
	case errors.Is(err, repopool.ErrWriteTokenRejected):
		return &caseErr{Status: http.StatusConflict, Code: "write_token_rejected", Msg: msg}
	case errors.Is(err, repopool.ErrGitHostRedirected):
		return &caseErr{Status: http.StatusBadGateway, Code: "git_host_redirected", Msg: msg}
	case errors.Is(err, repopool.ErrGitHostUnreachable):
		return &caseErr{Status: http.StatusBadGateway, Code: "git_host_unreachable", Msg: msg}
	}
	log.Printf("write gate: %v", err)
	return &caseErr{Status: http.StatusInternalServerError, Code: "internal", Msg: "internal error"}
}

// caseEnqueueIn is what enqueueCaseAction needs. BatchID is set only by the epic driver
// (EPIC_AUTOMATION.md); it rides in the job's payload from its first write.
type caseEnqueueIn struct {
	PID             int
	Code            string
	Action          string // "run" | "create-automation" | "update-automation"
	TriggeredBy     string
	TriggeredByName string
	RecordVideo     bool
	BatchID         string
	BatchSeq        int
	// GAOS_RELEASE_B.md §3.2: the repository kind GAOS sent, and whether it asked for a pinned
	// auto-merge of the approved spec (only GAOS's route sets either).
	Kind      string
	AutoMerge bool
	// Note is what an update-automation must change in the case's existing spec (only GAOS's
	// route sets it, mode update).
	Note string
}

// caseErr is a refusal, typed so a non-HTTP caller (the epic driver) can act on it.
type caseErr struct {
	Status     int
	Code       string // unconfigured | draining | no_repo | not_found | not_runnable | not_github | no_write_token | write_token_rejected | git_host_redirected | git_host_unreachable | has_spec | no_spec | case_active | batch_not_running | bad_spec | internal
	Msg        string
	RetryAfter bool
}

type caseEnqueue struct {
	JobID       string
	ActiveJobID string // set with Err.Code == "case_active"
	Err         *caseErr
}

func refuse(status int, code, msg string) caseEnqueue {
	return caseEnqueue{Err: &caseErr{Status: status, Code: code, Msg: msg}}
}

// enqueueCaseAction is the one path that starts a case_run or case_create job: the per-case
// buttons and the epic driver both come through here, so their guards cannot diverge.
func (r *Router) enqueueCaseAction(ctx context.Context, d *db.DB, in caseEnqueueIn) caseEnqueue {
	pid, code, action := in.PID, in.Code, in.Action
	if r.caseAuto.draining.Load() {
		out := refuse(http.StatusServiceUnavailable, "draining", "the server is restarting; try again in a moment")
		out.Err.RetryAfter = true
		return out
	}
	if action != "run" && r.aiOff() {
		return refuse(http.StatusServiceUnavailable, codeAIDisabled, ai.ErrDisabled.Error())
	}
	if r.executor == nil || r.repoPool == nil || r.caseAuto.hostPool == "" {
		return refuse(http.StatusServiceUnavailable, "unconfigured", "case automation is not configured (playwright-executor, REPO_POOL_DIR and REPO_POOL_HOST_DIR are needed)")
	}
	if action != "run" && (r.aiService == nil || !r.aiService.Configured()) {
		return refuse(http.StatusServiceUnavailable, "unconfigured", "AI is not configured")
	}
	c, err := r.loadCase(ctx, d, pid, code)
	if err != nil {
		log.Printf("case automation: load case: %v", err)
		return refuse(http.StatusInternalServerError, "internal", "internal error")
	}
	if c == nil {
		return refuse(http.StatusNotFound, "not_found", "not found")
	}
	if c.Level == levelMobile {
		return refuse(http.StatusConflict, "not_runnable", "MOB (mobile) cases are listed only; the executor has no device")
	}
	repo, err := loadAutomationRepo(ctx, d, pid)
	if err != nil {
		log.Printf("case automation: load repo: %v", err)
		return refuse(http.StatusInternalServerError, "internal", "internal error")
	}
	hasSpec := len(c.SpecPaths) > 0
	switch {
	case action == "run" && !hasSpec:
		return refuse(http.StatusConflict, "no_spec", "the case has no automation spec to run")
	case action == "create-automation" && hasSpec:
		return refuse(http.StatusConflict, "has_spec", "the case already has an automation spec")
	case action == "update-automation" && !hasSpec:
		return refuse(http.StatusConflict, "no_spec", "the case has no automation spec to update")
	case repo == nil:
		return refuse(http.StatusConflict, "no_repo", "the product has no automation repo")
	}
	if action != "run" {
		// GITLAB_MERGE_REQUESTS.md §5.2: the write gate (GitHub passes; a GitLab host needs its write token).
		if err := r.gate(ctx, repo.RepoURL, false); err != nil {
			return caseEnqueue{Err: gateErr(err, repo.RepoURL)}
		}
	}
	payload := map[string]interface{}{"product_id": pid, "case_code": code, "triggered_by": in.TriggeredBy}
	if in.TriggeredByName != "" {
		payload["triggered_by_name"] = in.TriggeredByName
	}
	jobType := "case_run"
	if action != "create-automation" {
		for _, p := range c.SpecPaths {
			if !runnableSpec(p) {
				return refuse(http.StatusConflict, "bad_spec", "the case's spec cannot be run here (only tests/web, tests/api/rest and tests/api/graphql specs are supported)")
			}
		}
		if len(c.SpecPaths) > 5 {
			c.SpecPaths = c.SpecPaths[:5]
		}
	}
	if action == "run" {
		// The executor runs npm ci / playwright in the automation project (sub_dir of a monorepo).
		abs, err := r.repoPool.ResolveDir(repo.ProjectDir())
		if err != nil {
			return refuse(http.StatusConflict, "no_repo", "the automation repo is not available in the pool")
		}
		hostDir, err := r.repoPool.HostPath(r.caseAuto.hostPool, abs)
		if err != nil {
			return refuse(http.StatusConflict, "no_repo", "the automation repo is not available in the pool")
		}
		payload["spec_paths"] = c.SpecPaths
		payload["repo_dir"] = hostDir
		payload["repo_url"] = repo.RepoURL
		payload["repo_branch"] = repo.DefaultBranch
		if repo.SubDir != "" {
			payload["sub_dir"] = repo.SubDir
		}
		payload["env_file"] = executorEnvFile(r.executorEnvPrefix, pid)
		if in.RecordVideo {
			payload["record_video"] = true
		}
	} else {
		jobType = "case_create"
		// CASE_AUTOMATION_AGENT.md decision 2: the machine version is decided now, from the
		// automation repo's default branch in the pool; a job without it runs v1.
		payload["agent_version"] = r.agentVersionFor(ctx, repo, action)
		payload["spec_paths"] = []string{}
		// CASE_AUTO_PR.md §3: one branch per job, so a failed job's pushed checkpoints never
		// block the next job of the case.
		payload["branch"] = repopool.AutoJobBranch(code, time.Now())
		payload["pr_url"] = ""
		if action == "update-automation" {
			// The machine rewrites the first existing spec in place (caseJobFor: Job.SpecPath).
			payload["spec_paths"] = c.SpecPaths
			payload["update_note"] = in.Note
		}
	}
	if in.BatchID != "" {
		payload["batch_id"] = in.BatchID
		payload["batch_seq"] = in.BatchSeq
	}
	if in.Kind != "" {
		payload["kind"] = in.Kind
	}
	if action != "run" {
		payload["auto_merge_requested"] = in.AutoMerge
	}
	r.caseAuto.mu.Lock()
	defer r.caseAuto.mu.Unlock()
	if id, err := activeCaseJob(ctx, d, pid, code); err != nil {
		log.Printf("case automation: active check: %v", err)
		return refuse(http.StatusInternalServerError, "internal", "internal error")
	} else if id != "" {
		out := refuse(http.StatusConflict, "case_active", "a job for this case is already active")
		out.ActiveJobID = id
		return out
	}
	if in.BatchID != "" {
		// A cancel holds this mutex while it writes, so after it no job may start.
		var st string
		if err := d.QueryRow(ctx, `SELECT status FROM epic_batches WHERE id = ?`, in.BatchID).Scan(&st); err != nil || st != "running" {
			return refuse(http.StatusConflict, "batch_not_running", "the batch is not running")
		}
	}
	job, err := r.enqueueJobTx(jobType, payload)
	if err != nil {
		log.Printf("case automation: enqueue: %v", err)
		return refuse(http.StatusInternalServerError, "internal", "internal error")
	}
	return caseEnqueue{JobID: job.ID}
}

// executorEnvFile is the executor env file for a product: automation-<id>.env, or
// automation-<prefix>-<id>.env when EXECUTOR_ENV_PREFIX is set, so instances sharing one executor
// (and one EXECUTOR_ENV_DIR) never load each other's file when product ids collide.
func executorEnvFile(prefix string, pid int) string {
	if prefix == "" {
		return fmt.Sprintf("automation-%d.env", pid)
	}
	return fmt.Sprintf("automation-%s-%d.env", prefix, pid)
}

func (r *Router) listCaseJobs(w http.ResponseWriter, req *http.Request, d *db.DB, pid int, code string) {
	limit := 10
	if n, err := strconv.Atoi(req.URL.Query().Get("limit")); err == nil && n > 0 {
		limit = min(n, 50)
	}
	const where = `FROM job_runs WHERE type IN ('case_run','case_create')
		AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.case_code')) = ? AND CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED) = ?`
	// success: completed and verdict not fail; failed: failed, or a verdict of fail. Queued and
	// running jobs are not counted.
	const outcome = `COALESCE(JSON_UNQUOTE(JSON_EXTRACT(result, '$.verdict.result')), '')`
	var success, failed int
	if err := d.QueryRow(req.Context(), `SELECT COALESCE(SUM(status = 'completed' AND `+outcome+` <> 'fail'), 0),
		COALESCE(SUM(status = 'failed' OR `+outcome+` = 'fail'), 0) `+where, code, pid).Scan(&success, &failed); err != nil {
		log.Printf("case automation: job summary: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	rows, err := d.Query(req.Context(), `SELECT id, type, status, COALESCE(error, ''), created_at, started_at, completed_at,
		COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.pr_url')), ''), COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.branch')), ''),
		`+outcome+` `+where+` ORDER BY created_at DESC LIMIT ?`, code, pid, limit)
	if err != nil {
		log.Printf("case automation: list jobs: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	defer rows.Close()
	type item struct {
		ID          string     `json:"id"`
		Type        string     `json:"type"`
		Status      string     `json:"status"`
		Error       string     `json:"error,omitempty"`
		CreatedAt   time.Time  `json:"created_at"`
		StartedAt   *time.Time `json:"started_at,omitempty"`
		CompletedAt *time.Time `json:"completed_at,omitempty"`
		PRURL       string     `json:"pr_url,omitempty"`
		Branch      string     `json:"branch,omitempty"`
		Outcome     string     `json:"outcome,omitempty"` // case_run verdict: pass|fail|skipped|none
	}
	out := []item{}
	for rows.Next() {
		var it item
		var st, ct sql.NullTime
		if err := rows.Scan(&it.ID, &it.Type, &it.Status, &it.Error, &it.CreatedAt, &st, &ct, &it.PRURL, &it.Branch, &it.Outcome); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if st.Valid {
			it.StartedAt = &st.Time
		}
		if ct.Valid {
			it.CompletedAt = &ct.Time
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": out,
		"summary": map[string]int{"total": success + failed, "success": success, "failed": failed}})
}

// ---- case_run ----

// caseRunParamKeys are the payload keys forwarded to the executor for a case_run.
var caseRunParamKeys = []string{"repo_dir", "case_code", "spec_paths", "env_file", "repair", "record_video"}

func caseRunParams(payload map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	for _, k := range caseRunParamKeys {
		if v, ok := payload[k]; ok {
			out[k] = v
		}
	}
	return out
}

func (r *Router) eventStore() *caseauto.EventStore {
	d := r.getDB()
	if d == nil {
		return nil
	}
	return &caseauto.EventStore{DB: d, Redact: r.caseAuto.redact}
}

// addJobEvent writes one event; a missing database or store error is only logged.
func (r *Router) addJobEvent(jobID, level, step, msg string) {
	es := r.eventStore()
	if es == nil {
		return
	}
	if err := es.Add(context.Background(), jobID, level, step, msg); err != nil {
		log.Printf("job %s: event not stored: %v", jobID, err)
	}
}

// forwardExecutorEvents copies the executor's new events of a run into job_events.
func (r *Router) forwardExecutorEvents(jobID string, run *executor.Run) {
	for _, e := range run.Events {
		step := e.Step
		if step == "" {
			step = caseauto.StepRun
		}
		r.addJobEvent(jobID, e.Level, step, e.Message)
	}
}

// finishCaseRun turns a completed case_run result into a stored verdict and the GAOS push.
// A returned error fails the job (no usable report, or no test titled with the code).
func (r *Router) finishCaseRun(ctx context.Context, jobID string, payload, result map[string]interface{}) error {
	code, _ := payload["case_code"].(string)
	pid := intFrom(payload["product_id"])
	spec := ""
	if sp, ok := payload["spec_paths"].([]interface{}); ok && len(sp) > 0 {
		spec, _ = sp[0].(string)
	} else if sp, ok := payload["spec_paths"].([]string); ok && len(sp) > 0 {
		spec = sp[0]
	}
	// NAVIGATION_MAP.md 3.5: the routes the run visited, read and removed before any early return.
	if nav, ok := result["nav"]; ok {
		delete(result, "nav")
		runID, _ := result["executor_run_id"].(string)
		result["nav_count"] = storeNavObservations(ctx, r.getDB(), pid, jobID, runID, nav)
	}
	v := caseauto.VerdictFromResult(result, code, spec, time.Now().UTC())
	raw, _ := json.Marshal(result["report"])
	delete(result, "report") // up to 2 MiB: the verdict and counts are kept, the raw report is not
	result["summary"] = map[string]int{"passed": v.Passed, "failed": v.Failed, "skipped": v.Skipped}
	verdict := map[string]interface{}{"pass": v.Pass, "message": v.Message, "result": v.Result}
	result["verdict"] = verdict
	skipReason := ""
	if v.Result == caseresults.Skipped {
		skipReason = caseauto.Clip(r.caseAuto.redact.Redact(v.SkipReason), 400)
		verdict["message"] = caseauto.Clip(r.caseAuto.redact.Redact(v.Message), 500)
		if skipReason != "" {
			verdict["skip_reason"] = skipReason
			result["skip_reason"] = skipReason
		}
	}
	if v.Report == nil {
		return errors.New(v.Message)
	}
	// RUN_HISTORY.md: every report is logged, skipped cases and a report without this case included.
	execRunID, _ := result["executor_run_id"].(string)
	r.recordRun(ctx, runhistory.RunIn{ProductID: pid, Source: runhistory.SourceCaseRun, RunRef: jobID, JobID: jobID, CaseCode: code, ExecutorRunID: execRunID}, v.Report)
	if _, ok := v.Report.Results[code]; !ok {
		r.addJobEvent(jobID, "error", caseauto.StepDone, v.Message)
		return errors.New(v.Message)
	}
	if d := r.getDB(); d != nil && pid > 0 {
		rep, err := caseresults.Parse(bytes.NewReader(raw), time.Now().UTC())
		if err == nil {
			// A skip is absence of evidence: never stored, so it cannot replace a pass/fail (CASE_RESULTS.md, Skipped runs).
			for c, res := range rep.Results {
				if res == caseresults.Skipped {
					delete(rep.Results, c)
				}
			}
			out, err := caseresults.Save(ctx, d, pid, rep, jobID, "case-run")
			if err != nil {
				log.Printf("job %s: saving the case result: %v", jobID, err)
			} else if defects := r.saveDefects(ctx, pid, rep, jobID); out.Stored > 0 || defects > 0 {
				r.notifyResultsStored(pid) // wired to gaossync.Trigger
			}
		}
	}
	if v.Result == caseresults.Skipped {
		msg := "skipped: " + skipReason
		if skipReason == "" {
			msg = "skipped: the report gives no reason"
		}
		if caseresults.HarnessHint(skipReason) {
			msg += " (hint: the SUT e2e harness prerequisites, e.g. the staging DB credential file, are missing on the executor host; no result was stored)"
		} else {
			msg += " (no result was stored)"
		}
		r.addJobEvent(jobID, "warn", caseauto.StepDone, msg)
		return nil
	}
	level := "info"
	if !v.Pass {
		level = "warn"
	}
	r.addJobEvent(jobID, level, caseauto.StepDone, v.Message)
	return nil
}

func intFrom(v interface{}) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// ---- case_create ----

// finishJob ends a job record.
func (r *Router) finishJob(id string, status jobStatus, errMsg string, result map[string]interface{}) {
	now := time.Now().UTC()
	r.updateJob(id, func(j *jobRecord) {
		j.Status = status
		j.Error = errMsg
		if result != nil {
			j.Result = result
		}
		j.CompletedAt = &now
		if j.StartedAt == nil {
			j.StartedAt = &now
		}
		j.DurationMs = now.Sub(*j.StartedAt).Milliseconds()
	})
}

func (r *Router) markJobRunning(id string) {
	now := time.Now().UTC()
	r.updateJob(id, func(j *jobRecord) {
		j.Status = jobStatusRunning
		if j.StartedAt == nil {
			j.StartedAt = &now
		}
	})
}

// setJobPayload sets one payload key of a job (the caseauto State).
func (r *Router) setJobPayload(id, key string, value interface{}) {
	r.updateJob(id, func(j *jobRecord) {
		if j.Payload == nil {
			j.Payload = map[string]interface{}{}
		}
		j.Payload[key] = value
	})
}

type jobState struct{ r *Router }

func (s jobState) SetPayload(_ context.Context, jobID, key string, value interface{}) {
	s.r.setJobPayload(jobID, key, value)
}

// caseJobFor builds the caseauto job from the database.
func (r *Router) caseJobFor(ctx context.Context, d *db.DB, jobID string, payload map[string]interface{}) (caseauto.Job, *automationRepo, error) {
	pid := intFrom(payload["product_id"])
	code, _ := payload["case_code"].(string)
	var job caseauto.Job
	c, err := r.loadCase(ctx, d, pid, code)
	if err != nil {
		return job, nil, err
	}
	if c == nil {
		return job, nil, errors.New("the case no longer exists")
	}
	repo, err := loadAutomationRepo(ctx, d, pid)
	if err != nil {
		return job, nil, err
	}
	if repo == nil {
		return job, nil, errors.New("the product has no automation repo")
	}
	var name, staging string
	if err := d.QueryRow(ctx, `SELECT name, staging_url FROM products WHERE id = ?`, pid).Scan(&name, &staging); err != nil {
		return job, nil, err
	}
	hosts := []string{}
	if u := parseHost(staging); u != "" {
		hosts = append(hosts, u)
	}
	var storyText sql.NullString
	if c.StoryCode != "" {
		_ = d.QueryRow(ctx, `SELECT text FROM kb_stories WHERE product_id = ? AND code = ?`, pid, c.StoryCode).Scan(&storyText)
	}
	var features []string
	if c.StoryCode != "" {
		if rows, err := d.Query(ctx, `SELECT feature_code FROM kb_story_features WHERE product_id = ? AND story_code = ? ORDER BY feature_code LIMIT 20`, pid, c.StoryCode); err == nil {
			for rows.Next() {
				var f string
				if rows.Scan(&f) == nil {
					features = append(features, f)
				}
			}
			rows.Close()
		}
	}
	job = caseauto.Job{
		ID: jobID, ProductID: pid, ProductName: name, DefaultBranch: repo.DefaultBranch, AllowedHosts: hosts,
		Branch: jobBranch(payload, code),
		Case:   caseauto.Case{Code: code, Scenario: c.Scenario, StoryCode: c.StoryCode, StoryText: storyText.String, Features: features, Level: c.Level},
	}
	job.GaosProductID = r.gaosProductFor(ctx, d, pid)
	job.Kind, _ = payload["kind"].(string)
	if o := r.dashboardOrigin; o != "" && o != "*" {
		job.JobURL = strings.TrimRight(o, "/") + "/jobs/" + jobID
	}
	// spec_paths is []string in the payload of a job this process enqueued, []interface{} once
	// read back from the database.
	switch sp := payload["spec_paths"].(type) {
	case []interface{}:
		if len(sp) > 0 {
			job.SpecPath, _ = sp[0].(string)
		}
	case []string:
		if len(sp) > 0 {
			job.SpecPath = sp[0]
		}
	}
	job.UpdateNote, _ = payload["update_note"].(string)
	if u, _ := payload["reuse_pr_url"].(string); repopool.IsPullRequestURL(u) {
		job.ReusePRURL = u // CASE_AUTO_PR.md §3.1 (a resumed job keeps the pull request it continued)
	}
	// The manifest's repos are checked for the coding policy of a v1 job too (policy_v1.go).
	job.AutomationRepo = repo.Name
	if job.ProductRepos, err = r.productRepoNames(ctx, d, pid); err != nil {
		return job, nil, err
	}
	// CASE_AUTOMATION_AGENT.md: a job enqueued before the field existed has none and runs v1.
	if intFrom(payload["agent_version"]) == caseauto.AgentVersion2 && job.UpdateNote == "" {
		job.AgentVersion = caseauto.AgentVersion2
		job.V2 = caseauto.V2StateFromPayload(payload)
	}
	return job, repo, nil
}

func parseHost(raw string) string {
	raw = strings.TrimSpace(raw)
	i := strings.Index(raw, "://")
	if i < 0 {
		return ""
	}
	h := raw[i+3:]
	if j := strings.IndexAny(h, "/?#"); j >= 0 {
		h = h[:j]
	}
	if j := strings.LastIndex(h, ":"); j >= 0 {
		h = h[:j]
	}
	return strings.ToLower(h)
}

// newMachine wires the caseauto machine to this router's services for one product repo.
func (r *Router) newMachine(d *db.DB, jobID string, pid int, repo *automationRepo) *caseauto.Machine {
	var inbox caseauto.Inbox
	if r.gaos.Configured() {
		inbox = r.gaos
	}
	m := caseauto.NewMachine(
		&poolRepo{r: r, d: d, repo: repo},
		r.aiService,
		&executorRunner{r: r, jobID: jobID, pid: pid, subDir: repo.SubDir},
		&caseauto.ApprovalStore{DB: d},
		&caseauto.EventStore{DB: d, Redact: r.caseAuto.redact},
		jobState{r},
		inbox,
		r.caseAuto.redact,
	)
	if r.repoPool != nil {
		m.AutoMerge = r.newSpecAutoMerger(d, jobID, repo.ID, repo.SubDir) // GAOS_RELEASE_B.md §4
	}
	// CASE_AUTO_PR.md: every create commits, pushes and opens its PR as soon as the spec passes;
	// the PR review replaces the approval card and the GAOS Inbox item.
	m.AutoPR = true
	// CASE_AUTOMATION_AGENT.md (v2 only; v1 never reads them).
	m.Catalog = catalogRenderer{}
	m.Routes = navRoutes{d: d}
	m.Queue = productQueue{d: d}
	return m
}

const caseCreateMaxDuration = 76 * time.Hour // the 72 h approval plus working time

// runCaseCreate is the case_create job body.
func (r *Router) runCaseCreate(id string, payload map[string]interface{}, resume bool) {
	ctx, cancel := context.WithTimeout(context.Background(), caseCreateMaxDuration)
	defer cancel()
	defer registerJobCancel(id, cancel)()
	fail := func(err error, step string) {
		msg := r.caseAuto.redact.Redact(err.Error())
		if !caseauto.IsStepErr(err) {
			r.addJobEvent(id, "error", step, msg)
		}
		r.finishJob(id, jobStatusFailed, caseauto.Clip(msg, 1000), nil)
		log.Printf("job %s (case_create) failed: %s", id, msg)
	}
	d := r.getDB()
	if d == nil || r.aiService == nil || r.repoPool == nil || r.executor == nil {
		fail(errors.New("case automation is not available"), caseauto.StepPrepare)
		return
	}
	r.markJobRunning(id)
	job, repo, err := r.caseJobFor(ctx, d, id, payload)
	if err != nil {
		fail(err, caseauto.StepPrepare)
		return
	}
	if !resume {
		r.adoptOpenPR(ctx, d, id, &job, repo)
	}
	m := r.newMachine(d, id, job.ProductID, repo)
	var out *caseauto.Outcome
	if resume {
		out, err = m.Resume(ctx, job)
	} else {
		out, err = m.Run(ctx, job)
	}
	if err != nil {
		fail(err, caseauto.StepDone)
		return
	}
	r.finishJob(id, jobStatusCompleted, "", map[string]interface{}{"pr_url": out.PRURL, "spec_path": out.SpecPath, "repairs": out.Repairs})
	log.Printf("job %s (case_create) completed: PR opened", id)
}

// prStatusOf is the pool's PRStatus; tests replace it to answer without gh.
var prStatusOf = func(r *Router, ctx context.Context, rootDir, prURL string) (repopool.PRState, error) {
	return r.repoPool.PRStatus(ctx, rootDir, prURL)
}

// adoptOpenPR (CASE_AUTO_PR.md §3.1): when an earlier case_create job of the same case left a
// pull request that is still open, this job continues it: its branch becomes the job's branch
// (the worktree starts at origin/<branch>, or is kept when it is still there) and no new pull
// request is opened. The newest open one of the last five jobs wins; a merged or closed pull
// request, a GitLab repo or any lookup error keeps the fresh branch chosen at enqueue.
func (r *Router) adoptOpenPR(ctx context.Context, d *db.DB, jobID string, job *caseauto.Job, repo *automationRepo) {
	if repo == nil || !repopool.IsGitHub(repo.RepoURL) {
		return
	}
	code := job.Case.Code
	rows, err := d.Query(ctx, `SELECT COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.branch')), ''),
		COALESCE(NULLIF(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.pr_url')), ''), NULLIF(JSON_UNQUOTE(JSON_EXTRACT(payload, '$.draft_pr_url')), ''), '')
		FROM job_runs WHERE type = 'case_create' AND id <> ?
		AND JSON_UNQUOTE(JSON_EXTRACT(payload, '$.case_code')) = ? AND CAST(JSON_EXTRACT(payload, '$.product_id') AS UNSIGNED) = ?
		ORDER BY created_at DESC LIMIT 5`, jobID, code, job.ProductID)
	if err != nil {
		log.Printf("job %s: earlier pull requests: %v", jobID, err)
		return
	}
	type cand struct{ branch, url string }
	var cands []cand
	for rows.Next() {
		var c cand
		if rows.Scan(&c.branch, &c.url) == nil {
			cands = append(cands, c)
		}
	}
	rows.Close()
	seen := map[string]bool{}
	for _, c := range cands {
		if c.url == "" || seen[c.url] || !repopool.IsPullRequestURL(c.url) ||
			!strings.HasPrefix(c.branch, repopool.AutoBranch(code)) || repopool.ValidateBranch(c.branch) != nil {
			continue
		}
		seen[c.url] = true
		st, err := prStatusOf(r, ctx, repo.RootDir, c.url)
		if err != nil {
			log.Printf("job %s: status of %s: %v", jobID, c.url, err)
			continue
		}
		if st.State != "OPEN" || st.HeadRef != c.branch {
			continue
		}
		job.Branch, job.ReusePRURL = c.branch, c.url
		r.setJobPayload(jobID, "branch", c.branch)
		r.setJobPayload(jobID, "reuse_pr_url", c.url)
		return
	}
}

// ResumeCaseApprovals restarts the approval wait of case_create jobs whose approval was open
// when the previous process stopped (FailOrphanedJobs leaves those jobs alone).
func (r *Router) ResumeCaseApprovals(ctx context.Context) {
	d := r.getDB()
	if d == nil || r.caseAuto.hostPool == "" {
		return
	}
	ids, err := (&caseauto.ApprovalStore{DB: d}).OpenForJobs(ctx)
	if err != nil {
		log.Printf("resume case approvals: %v", err)
		return
	}
	for _, id := range ids {
		row := d.QueryRow(ctx, `SELECT id, type, status, payload, result, error, created_at, started_at, completed_at, duration_ms FROM job_runs WHERE id = ?`, id)
		job, err := scanJobRow(row)
		if err != nil || job.Type != "case_create" || job.Status != jobStatusRunning {
			continue
		}
		rec := job
		r.jobs.mu.Lock()
		r.jobs.jobs[id] = &rec
		r.jobs.mu.Unlock()
		log.Printf("resuming the approval of job %s", id)
		go r.runCaseCreate(id, job.Payload, true)
	}
}

// ---- adapters ----

// poolRepo is caseauto.RepoOps over the repo pool. Push and open-PR pass repoWriteAllowed first.
type poolRepo struct {
	r    *Router
	d    *db.DB
	repo *automationRepo
}

func (p *poolRepo) Prepare(ctx context.Context, job caseauto.Job) (caseauto.Workspace, error) {
	pool := p.r.repoPool
	if err := pool.FetchOrigin(ctx, p.repo.RootDir); err != nil {
		return caseauto.Workspace{}, err
	}
	add := pool.AddWorktree
	if job.ReusePRURL != "" {
		add = pool.ContinueWorktree // CASE_AUTO_PR.md §3.1: the branch of the open pull request
	}
	wt, err := add(ctx, p.repo.RootDir, job.Branch, job.DefaultBranch)
	if err != nil {
		return caseauto.Workspace{}, err
	}
	if _, err := pool.LinkNodeModulesSub(p.repo.RootDir, p.repo.SubDir, wt); err != nil {
		return caseauto.Workspace{}, err
	}
	// The worktree is a fresh checkout: link the clone's git-ignored private files (credentials.json)
	// so the role guards of the generated spec see the accounts the Admin configured.
	if _, err := pool.LinkPrivateFilesSub(p.repo.RootDir, p.repo.SubDir, wt); err != nil {
		return caseauto.Workspace{}, err
	}
	return caseauto.Workspace{Dir: wt, Branch: job.Branch, Base: job.DefaultBranch}, nil
}

func (p *poolRepo) Open(ctx context.Context, job caseauto.Job) (caseauto.Workspace, error) {
	wt, err := p.r.repoPool.OpenWorktree(p.repo.RootDir, job.Branch)
	if err != nil {
		return caseauto.Workspace{}, err
	}
	// CASE_AUTO_PR.md §3.4: a restart may have interrupted a conflict resolution.
	if err := p.r.repoPool.RecoverResolve(ctx, wt, job.Branch); err != nil {
		return caseauto.Workspace{}, err
	}
	return caseauto.Workspace{Dir: wt, Branch: job.Branch, Base: job.DefaultBranch}, nil
}

// project is ws narrowed to the automation project (the repo's sub_dir inside the worktree): spec
// and policy paths the machine passes are relative to it. Git operations keep ws itself.
func (p *poolRepo) project(ws caseauto.Workspace) caseauto.Workspace {
	if p.repo == nil || p.repo.SubDir == "" {
		return ws
	}
	ws.Dir = filepath.Join(ws.Dir, filepath.FromSlash(p.repo.SubDir))
	return ws
}

// repoPath turns a project-relative path into a path relative to the worktree root (for git).
func (p *poolRepo) repoPath(rel string) string {
	if p.repo == nil || p.repo.SubDir == "" {
		return rel
	}
	return p.repo.SubDir + "/" + rel
}

var safeRelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// confined resolves rel inside the worktree and refuses symlink escapes.
func confined(ws caseauto.Workspace, rel string) (string, error) {
	if len(rel) > 300 || !safeRelRe.MatchString(rel) || path.Clean(rel) != rel || strings.Contains(rel, "..") {
		return "", errors.New("invalid path")
	}
	return resolveConfined(ws, rel)
}

// resolveConfined is confined without the path pattern: rel must already be a clean relative
// path. Callers other than confined pass a constant (caseauto.ManifestPath).
func resolveConfined(ws caseauto.Workspace, rel string) (string, error) {
	root, err := filepath.EvalSymlinks(ws.Dir)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	probe := abs
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		next := filepath.Dir(probe)
		if next == probe {
			return "", errors.New("path escapes the worktree")
		}
		probe = next
	}
	real, err := filepath.EvalSymlinks(probe)
	if err != nil || (real != root && !strings.HasPrefix(real, root+string(os.PathSeparator))) {
		return "", errors.New("path escapes the worktree")
	}
	return abs, nil
}

// dotDocRe are the Markdown files of a dot-directory a manifest may name as its PR template.
var dotDocRe = regexp.MustCompile(`^\.(?:qa-tool|github)/[A-Za-z0-9][A-Za-z0-9._-]*\.md$`)

func (p *poolRepo) ReadFile(ws caseauto.Workspace, rel string) ([]byte, error) {
	var abs string
	var err error
	if rel == caseauto.ManifestPath || dotDocRe.MatchString(rel) {
		// The v2 manifest and the PR template it names live in a dot-directory, which safeRelRe
		// refuses by its leading dot. Only the manifest and Markdown files directly in .qa-tool/ or
		// .github/ are let through, and only for reading; writes stay on confined.
		abs, err = resolveConfined(p.project(ws), rel)
	} else {
		abs, err = confined(p.project(ws), rel)
	}
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(abs)
	if errors.Is(err, os.ErrNotExist) {
		// Callers tell "missing" apart from "not readable" (an INSERT names a file to create).
		return nil, fmt.Errorf("not a readable regular file: %w", os.ErrNotExist)
	}
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return nil, errors.New("not a readable regular file")
	}
	return os.ReadFile(abs)
}

func (p *poolRepo) ListSpecs(ws caseauto.Workspace) ([]string, error) {
	ws = p.project(ws)
	var out []string
	for _, base := range []string{"tests/web", "tests/api/rest", "tests/api/graphql"} {
		root := filepath.Join(ws.Dir, filepath.FromSlash(base))
		_ = filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if de.IsDir() && de.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if de.Type().IsRegular() && strings.HasSuffix(p, ".spec.ts") && len(out) < 2000 {
				if rel, err := filepath.Rel(ws.Dir, p); err == nil {
					out = append(out, filepath.ToSlash(rel))
				}
			}
			return nil
		})
	}
	return out, nil
}

func (p *poolRepo) WriteFile(ws caseauto.Workspace, rel string, data []byte) error {
	// Re-check the path: only a spec under tests/ is ever written.
	if !runnableSpec(rel) || !strings.Contains(rel, "/") {
		return errors.New("refusing to write outside tests/web, tests/api/rest or tests/api/graphql")
	}
	return writeConfinedFile(p.project(ws), rel, data)
}

// writeConfinedFile writes rel inside ws (created with its directories), never through a symlink.
func writeConfinedFile(ws caseauto.Workspace, rel string, data []byte) error {
	abs, err := confined(ws, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	if _, err := confined(ws, rel); err != nil { // the directory now exists: re-resolve
		return err
	}
	f, err := os.OpenFile(abs, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func (p *poolRepo) DiffStat(ctx context.Context, ws caseauto.Workspace, rel string) (string, error) {
	return p.r.repoPool.DiffStat(ctx, ws.Dir, []string{p.repoPath(rel)})
}

func (p *poolRepo) Commit(ctx context.Context, ws caseauto.Workspace, message, rel string) error {
	// GITLAB_MERGE_REQUESTS.md §5.3: the gate again, uncached, before anything is committed or pushed.
	if !repopool.IsGitHub(p.repo.RepoURL) {
		if err := p.r.gate(ctx, p.repo.RepoURL, true); err != nil {
			return err
		}
	}
	return p.r.repoPool.Commit(ctx, ws.Dir, message, []string{p.repoPath(rel)})
}

func (p *poolRepo) Push(ctx context.Context, ws caseauto.Workspace) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpPush); err != nil {
		return err
	}
	return p.r.repoPool.PushRepo(ctx, ws.Dir, ws.Branch, p.repo.RepoURL)
}

// RebaseOnBase implements caseauto.BaseRebaser (CASE_AUTO_PR.md §3.3): rebase the job branch onto
// origin/<base> and force-push it with a lease. A force-push is a push: RepoOpPush gates it.
func (p *poolRepo) RebaseOnBase(ctx context.Context, ws caseauto.Workspace) (bool, error) {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpPush); err != nil {
		return false, err
	}
	rewrote, err := p.r.repoPool.RebaseOnBase(ctx, ws.Dir, ws.Branch, ws.Base)
	return rewrote, conflictErr(err)
}

// conflictErr maps the pool's conflict errors to the machine's.
func conflictErr(err error) error {
	for _, m := range [][2]error{
		{repopool.ErrRebaseConflict, caseauto.ErrRebaseConflict},
		{repopool.ErrConflictUnresolvable, caseauto.ErrConflictUnresolvable},
		{repopool.ErrConflictJobLost, caseauto.ErrConflictJobLost},
	} {
		if errors.Is(err, m[0]) {
			return fmt.Errorf("%w: %w", m[1], err)
		}
	}
	return err
}

// ResolveRebase implements caseauto.ConflictResolver (CASE_AUTO_PR.md §3.4). The machine's paths
// are relative to the automation project; a conflict outside it is left to a person.
func (p *poolRepo) ResolveRebase(ctx context.Context, ws caseauto.Workspace, message string, resolve caseauto.ResolveFunc, verify func(context.Context) error) (bool, error) {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpPush); err != nil {
		return false, err
	}
	rewrote, err := p.r.repoPool.ResolveRebase(ctx, ws.Dir, ws.Branch, ws.Base, message, projectResolve(p.repoPath(""), resolve), verify)
	return rewrote, conflictErr(err)
}

// projectResolve calls resolve with paths relative to the automation project at prefix ("" = the
// repo root) and answers with paths relative to the repo root.
func projectResolve(prefix string, resolve caseauto.ResolveFunc) repopool.ResolveFunc {
	return func(ctx context.Context, files []repopool.ConflictFile) (map[string][]byte, error) {
		in := make([]caseauto.ConflictFile, 0, len(files))
		for _, f := range files {
			rel, ok := strings.CutPrefix(f.Path, prefix)
			if !ok {
				return nil, fmt.Errorf("%w: %s is outside the automation project", caseauto.ErrConflictUnresolvable, f.Path)
			}
			in = append(in, caseauto.ConflictFile{Path: rel, Base: f.Base, Upstream: f.Upstream, Job: f.Job})
		}
		merged, err := resolve(ctx, in)
		if err != nil {
			return nil, err
		}
		out := make(map[string][]byte, len(merged))
		for rel, data := range merged {
			out[prefix+rel] = data
		}
		return out, nil
	}
}

// HeadSHA implements caseauto.HeadReader (GAOS_RELEASE_B.md §3.3).
func (p *poolRepo) HeadSHA(ctx context.Context, ws caseauto.Workspace) (string, error) {
	return p.r.repoPool.HeadSHA(ctx, ws.Dir)
}

// OpenDraftPR, ReadyPR and CommentPR implement caseauto.PRDrafter (CASE_AUTO_PR.md).
func (p *poolRepo) OpenDraftPR(ctx context.Context, ws caseauto.Workspace, title, body string) (string, error) {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return "", err
	}
	return p.r.repoPool.OpenDraftPRRepo(ctx, ws.Dir, ws.Base, ws.Branch, title, body, p.repo.RepoURL)
}

func (p *poolRepo) ReadyPR(ctx context.Context, ws caseauto.Workspace, prURL, title, body string) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return err
	}
	return prHostErr(p.r.repoPool.ReadyPR(ctx, ws.Dir, prURL, title, body))
}

func (p *poolRepo) CommentPR(ctx context.Context, ws caseauto.Workspace, prURL, body string) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return err
	}
	return prHostErr(p.r.repoPool.CommentPR(ctx, ws.Dir, prURL, body))
}

// LabelPR, UnlabelPR and DraftPR implement caseauto.PRLabeler (CASE_AUTO_PR.md §3.2).
func (p *poolRepo) LabelPR(ctx context.Context, ws caseauto.Workspace, prURL, label string) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return err
	}
	// The ready label gets its colour and description. Any other label belongs to the repository:
	// it is used as it is (GitHub creates a missing one).
	if label == caseauto.ReadyLabel {
		if err := p.r.repoPool.EnsureLabel(ctx, ws.Dir, prURL, label); err != nil {
			return prHostErr(err)
		}
	}
	return prHostErr(p.r.repoPool.LabelPR(ctx, ws.Dir, prURL, label))
}

func (p *poolRepo) UnlabelPR(ctx context.Context, ws caseauto.Workspace, prURL, label string) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return err
	}
	return prHostErr(p.r.repoPool.UnlabelPR(ctx, ws.Dir, prURL, label))
}

func (p *poolRepo) DraftPR(ctx context.Context, ws caseauto.Workspace, prURL, title string) error {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return err
	}
	return prHostErr(p.r.repoPool.DraftPR(ctx, ws.Dir, prURL, title))
}

// prHostErr maps the repo pool's pull request errors to caseauto's: a ready pull request whose
// edit failed, and a git host without the operation (GitLab).
func prHostErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, repopool.ErrEditAfterReady):
		return fmt.Errorf("%w: %v", caseauto.ErrEditAfterReady, err)
	case errors.Is(err, repopool.ErrNotGitHub):
		return fmt.Errorf("%w: %v", caseauto.ErrPRNotSupported, err)
	}
	return err
}

// BranchAddedFiles implements caseauto.BranchFiler: the files the job's branch adds over the
// default branch, relative to the automation project (sub_dir) like every machine path.
func (p *poolRepo) BranchAddedFiles(ctx context.Context, ws caseauto.Workspace) ([]string, error) {
	files, err := p.r.repoPool.BranchAddedFiles(ctx, ws.Dir, ws.Base)
	return p.inProject(files, err)
}

// BranchModifiedFiles implements caseauto.BranchModifier.
func (p *poolRepo) BranchModifiedFiles(ctx context.Context, ws caseauto.Workspace) ([]string, error) {
	files, err := p.r.repoPool.BranchModifiedFiles(ctx, ws.Dir, ws.Base)
	return p.inProject(files, err)
}

// inProject keeps the files of the automation project (sub_dir), relative to it.
func (p *poolRepo) inProject(files []string, err error) ([]string, error) {
	if err != nil || p.repo.SubDir == "" {
		return files, err
	}
	prefix := strings.Trim(p.repo.SubDir, "/") + "/"
	out := []string{}
	for _, f := range files {
		if rel, ok := strings.CutPrefix(f, prefix); ok {
			out = append(out, rel)
		}
	}
	return out, nil
}

// jobBranch is the branch a case_create job recorded at enqueue (payload.branch), or the case's
// branch for a job enqueued before CASE_AUTO_PR.md (its worktree is on that branch).
func jobBranch(payload map[string]interface{}, code string) string {
	b, _ := payload["branch"].(string)
	if strings.HasPrefix(b, repopool.AutoBranch(code)) && repopool.ValidateBranch(b) == nil {
		return b
	}
	return repopool.AutoBranch(code)
}

func (p *poolRepo) OpenPR(ctx context.Context, ws caseauto.Workspace, title, body string) (string, error) {
	if err := repoWriteAllowed(ctx, p.d, p.repo.ID, RepoOpOpenPR); err != nil {
		return "", err
	}
	return p.r.repoPool.OpenPRRepo(ctx, ws.Dir, ws.Base, ws.Branch, title, body, p.repo.RepoURL)
}

// executorRunner is caseauto.Executor over playwright-executor (case_run on the worktree).
type executorRunner struct {
	r      *Router
	jobID  string
	pid    int
	subDir string // the automation project inside the worktree (a monorepo; "" = its root)
}

func (e *executorRunner) RunCase(ctx context.Context, req caseauto.RunRequest, emit func(level, step, msg string)) (caseauto.RunResult, error) {
	dir := req.Workspace.Dir
	if e.subDir != "" {
		dir = filepath.Join(dir, filepath.FromSlash(e.subDir))
	}
	hostDir, err := e.r.repoPool.HostPath(e.r.caseAuto.hostPool, dir)
	if err != nil {
		return caseauto.RunResult{}, err
	}
	params := map[string]interface{}{
		"repo_dir": hostDir, "case_code": req.CaseCode, "spec_paths": []string{req.SpecPath},
		"env_file": executorEnvFile(e.r.executorEnvPrefix, e.pid), "repair": req.Repair,
	}
	if req.RepeatEach > 0 {
		params["repeat_each"] = req.RepeatEach // CASE_AUTOMATION_AGENT.md §8 (v2 only)
	}
	// CONFIGURATION_AND_SECRETS.md 7.1: same as runExecutorJob, so both submit paths send the env.
	e.r.withRunnerEnv(ctx, e.pid, params, func(msg string) { emit("warn", caseauto.StepRun, msg) })
	rctx, cancel := context.WithTimeout(ctx, e.r.executorTimeout)
	defer cancel()
	run, err := e.r.executor.Submit(rctx, executor.SubmitRequest{JobID: e.jobID, Type: "case_run", Params: params})
	if err != nil {
		return caseauto.RunResult{}, err
	}
	final, err := e.r.executor.Wait(rctx, run.ID, 2*time.Second, func(u *executor.Run) {
		for _, ev := range u.Events {
			emit(ev.Level, ev.Step, ev.Message)
		}
	})
	if err != nil {
		return caseauto.RunResult{}, err
	}
	// PLAYWRIGHT_HTML_REPORT.md: the job page opens the report of the latest attempt.
	if final.ReportHTML != nil {
		rh := map[string]interface{}{"executor_run_id": final.ID, "repair": req.Repair}
		for k, v := range final.ReportHTML {
			rh[k] = v
		}
		e.r.setJobPayload(e.jobID, "report_html", rh)
	}
	if final.Status == executor.StatusFailed {
		return caseauto.RunResult{}, fmt.Errorf("playwright-executor: %s", final.Error)
	}
	if nav, ok := final.Result["nav"]; ok {
		storeNavObservations(ctx, e.r.getDB(), e.pid, e.jobID, final.ID, nav)
	}
	v := caseauto.VerdictFromResult(final.Result, req.CaseCode, req.SpecPath, time.Now().UTC())
	if v.Report != nil {
		idx := req.Repair
		e.r.recordRun(ctx, runhistory.RunIn{ProductID: e.pid, Source: runhistory.SourceCaseCreate, RunRef: e.jobID, JobID: e.jobID, CaseCode: req.CaseCode, RunIndex: &idx, ExecutorRunID: final.ID}, v.Report)
	}
	tail, _ := final.Result["tail"].(string)
	return caseauto.RunResult{Pass: v.Pass, Message: v.Message, Tail: tail, Passed: v.Passed, Failed: v.Failed, Skipped: v.Skipped, Report: final.Result}, nil
}

// answerBy names the caller for the event log.
func answerBy(req *http.Request) string {
	if u, ok := auth.GetUser(req.Context()); ok {
		return u.Username
	}
	return ""
}
