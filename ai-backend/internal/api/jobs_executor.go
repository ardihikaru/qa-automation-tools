package api

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/evidence"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// Job type -> playwright-executor run type.
var executorRunTypes = map[string]string{
	"case_run": executor.RunTypeCaseRun, // CASE_AUTOMATION.md
	// CASE_AUTOMATION_AGENT.md §8: static checks; submitted only inside a v2 case_create job
	// (executorRunner.Check), never as a job of its own.
	"case_check": executor.RunTypeCaseCheck,
}

// SetExecutor makes case_run jobs dispatch to playwright-executor. timeout bounds queueing + execution per job.
func (r *Router) SetExecutor(c *executor.Client, timeout time.Duration) {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	r.executor = c
	r.executorTimeout = timeout
}

// SetExecutorEnvPrefix sets the instance prefix of the executor env file name (EXECUTOR_ENV_PREFIX,
// already validated by config.ExecutorConfig.Check). Empty keeps automation-<id>.env.
func (r *Router) SetExecutorEnvPrefix(prefix string) { r.executorEnvPrefix = prefix }

// SetWorkerPool configures multi-VM playwright-executor worker pool dispatching.
func (r *Router) SetWorkerPool(p *executor.Pool) { r.workerPool = p }

// SetEvidenceStore configures local .webm video evidence storage (no MinIO required).
func (r *Router) SetEvidenceStore(s *evidence.Store) { r.evidenceStore = s }

func (r *Router) pickExecutor(ctx context.Context, requireLocal bool) (*executor.PickedWorker, error) {
	if r.workerPool != nil {
		return r.workerPool.Pick(ctx, requireLocal)
	}
	if r.executor != nil {
		return &executor.PickedWorker{
			ID:      executor.EnvDefaultWorkerID,
			Name:    "local-default",
			IsLocal: true,
			Client:  r.executor,
		}, nil
	}
	return nil, executor.ErrNoHealthyWorker
}

func (r *Router) executorForJob(ctx context.Context, job *jobRecord) *executor.Client {
	if r.workerPool != nil && job != nil {
		wid, _ := job.Result["worker_id"].(string)
		if wid == "" {
			wid, _ = job.Payload["worker_id"].(string)
		}
		if wid != "" {
			if c, err := r.workerPool.ClientFor(ctx, wid); err == nil && c != nil {
				return c
			}
		}
	}
	return r.executor
}

func gitReadTokenForURL(repoURL string) string {
	host := repopool.RepoHost(repoURL)
	if host != "" && host != "github.com" {
		if t := os.Getenv(repopool.TokenEnvName(host)); t != "" {
			return t
		}
	}
	return os.Getenv("GH_TOKEN")
}

// FailOrphanedJobs marks jobs left queued/running by a previous backend
// process as failed: their polling goroutine died with that process.
func (r *Router) FailOrphanedJobs(ctx context.Context) {
	db := r.getDB()
	if db == nil {
		return
	}
	// case_run/case_create are left for ResumeOrphanedJobs when the feature is wired;
	// policy_propose (LEARNING_LOOP.md) always goes to ResumeProposals and drafts_publish to
	// ResumeDraftPublishes (knowledge_publish_resume.go).
	skipCase := ""
	if r.canResumeCaseJobs() {
		skipCase = " AND type NOT IN ('case_run', 'case_create')"
	}
	res, err := db.Exec(ctx, `
		UPDATE job_runs
		SET status = 'failed', error = 'backend restarted while the job was in progress', completed_at = UTC_TIMESTAMP()
		WHERE status IN ('queued', 'running') AND type NOT IN ('policy_propose', 'drafts_publish')`+skipCase+`
		AND NOT (type = 'case_create' AND EXISTS (SELECT 1 FROM case_approvals a WHERE a.job_id = job_runs.id AND a.status = 'open'))`)
	if err != nil {
		// case_approvals may not exist yet (migration pending): fall back to the plain statement.
		res, err = db.Exec(ctx, `
		UPDATE job_runs
		SET status = 'failed', error = 'backend restarted while the job was in progress', completed_at = UTC_TIMESTAMP()
		WHERE status IN ('queued', 'running') AND type NOT IN ('policy_propose', 'drafts_publish')`+skipCase)
	}
	if err != nil {
		log.Printf("failed to reconcile orphaned jobs: %v", err)
		return
	}
	if n := res.RowsAffected(); n > 0 {
		log.Printf("marked %d orphaned job(s) as failed", n)
	}
}

func (r *Router) updateJob(id string, mutate func(*jobRecord)) *jobRecord {
	r.jobs.mu.Lock()
	rec := r.jobs.jobs[id]
	if rec == nil {
		r.jobs.mu.Unlock()
		return nil
	}
	if rec.Status == jobStatusFailed && rec.Error == gaosCanceledMsg {
		// GAOS canceled this job: nothing the job's own goroutine does afterwards may change it.
		snapshot := *rec
		r.jobs.mu.Unlock()
		return &snapshot
	}
	mutate(rec)
	snapshot := *rec
	r.jobs.mu.Unlock()
	r.upsertJobRecord(context.Background(), &snapshot)
	return &snapshot
}

// runExecutorJob submits the job to playwright-executor, mirrors its progress
// into the job record, then post-processes the result.
func (r *Router) runExecutorJob(id, jobType string, payload map[string]interface{}) {
	ctx, cancel := context.WithTimeout(context.Background(), r.executorTimeout)
	defer cancel()
	defer registerJobCancel(id, cancel)()

	fail := func(err error) {
		now := time.Now().UTC()
		r.updateJob(id, func(j *jobRecord) {
			j.Status = jobStatusFailed
			j.Error = err.Error()
			j.CompletedAt = &now
			if j.StartedAt != nil {
				j.DurationMs = now.Sub(*j.StartedAt).Milliseconds()
			}
		})
		log.Printf("job %s (%s) failed: %v", id, jobType, err)
	}

	runType, ok := executorRunTypes[jobType]
	if !ok || jobType == "case_check" {
		fail(fmt.Errorf("job type %q is not supported by playwright-executor", jobType))
		return
	}

	picked, err := r.pickExecutor(ctx, false)
	if err != nil {
		fail(err)
		return
	}
	r.updateJob(id, func(j *jobRecord) {
		if j.Payload == nil {
			j.Payload = map[string]interface{}{}
		}
		j.Payload["worker_id"] = picked.ID
		j.Payload["worker_name"] = picked.Name
	})

	params := caseRunParams(payload)
	if !picked.IsLocal {
		// Remote worker: sync automation repo by URL + ref instead of using app-host's local path.
		delete(params, "repo_dir")
		if u, _ := payload["repo_url"].(string); u != "" {
			params["repo_url"] = u
			ref, _ := payload["repo_branch"].(string)
			if ref == "" {
				ref = "main"
			}
			params["repo_ref"] = ref
			if sd, _ := payload["sub_dir"].(string); sd != "" {
				params["sub_dir"] = sd
			}
			if tok := gitReadTokenForURL(u); tok != "" {
				params["git_token"] = tok
			}
		}
	}
	// CONFIGURATION_AND_SECRETS.md 7.1: the stored runner env rides in the executor params only,
	// never in the job payload (job_runs).
	r.withRunnerEnv(ctx, intFrom(payload["product_id"]), params, func(msg string) { r.addJobEvent(id, "warn", caseauto.StepRun, msg) })
	run, err := r.submitOrReattachOn(ctx, picked.Client, picked.ID, picked.Name, id, runType, params)
	if err != nil {
		fail(err)
		return
	}
	log.Printf("job %s (%s) is on worker %s (%s) run %s", id, jobType, picked.Name, picked.ID, run.ID)
	final, err := picked.Client.Wait(ctx, run.ID, 2*time.Second, func(u *executor.Run) {
		r.forwardExecutorEvents(id, u)
		if u.Status != executor.StatusRunning {
			return
		}
		r.jobs.mu.RLock()
		already := r.jobs.jobs[id].Status == jobStatusRunning
		r.jobs.mu.RUnlock()
		if already {
			return
		}
		now := time.Now().UTC()
		r.updateJob(id, func(j *jobRecord) {
			j.Status = jobStatusRunning
			j.StartedAt = &now
			j.Result = map[string]interface{}{
				"executor_run_id": run.ID,
				"worker_id":       picked.ID,
				"worker_name":     picked.Name,
			}
		})
	})
	if err != nil {
		fail(err)
		return
	}

	result := final.Result
	if result == nil {
		result = map[string]interface{}{}
	}
	result["executor_run_id"] = final.ID
	result["worker_id"] = picked.ID
	result["worker_name"] = picked.Name
	// PLAYWRIGHT_HTML_REPORT.md: the report status is on the run record too, so a failed run has it.
	if _, ok := result["report_html"]; !ok && final.ReportHTML != nil {
		result["report_html"] = final.ReportHTML
	}
	// Pull recorded .webm video evidence from the worker into local storage (no MinIO required).
	if recVid, _ := payload["record_video"].(bool); recVid && r.evidenceStore != nil {
		vidMeta := final.Video
		if vidMeta == nil {
			vidMeta, _ = result["video"].(map[string]interface{})
		}
		if avail, _ := vidMeta["available"].(bool); avail {
			r.pullVideoEvidence(ctx, picked.Client, picked.Name, id, final.ID, payload, result)
		}
	}
	if final.Status == executor.StatusFailed {
		r.updateJob(id, func(j *jobRecord) { j.Result = result })
		fail(fmt.Errorf("playwright-executor: %s", final.Error))
		return
	}

	if err := r.finishCaseRun(ctx, id, payload, result); err != nil {
		r.updateJob(id, func(j *jobRecord) { j.Result = result })
		fail(err)
		return
	}

	now := time.Now().UTC()
	r.updateJob(id, func(j *jobRecord) {
		j.Status = jobStatusCompleted
		j.Result = result
		j.CompletedAt = &now
		if j.StartedAt == nil {
			j.StartedAt = &now
		}
		j.DurationMs = now.Sub(*j.StartedAt).Milliseconds()
	})
	log.Printf("job %s (%s) completed via playwright-executor (%s)", id, jobType, picked.Name)
}

func (r *Router) pullVideoEvidence(ctx context.Context, client *executor.Client, workerName, jobID, execRunID string, payload, result map[string]interface{}) {
	resp, err := client.VideoFile(ctx, http.MethodGet, execRunID, "")
	if err != nil {
		log.Printf("job %s: pull video evidence from %s: %v", jobID, workerName, err)
		r.addJobEvent(jobID, "warn", caseauto.StepDone, "could not download video evidence from worker")
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		log.Printf("job %s: worker %s returned HTTP %d for video evidence", jobID, workerName, resp.StatusCode)
		return
	}
	pid := intFrom(payload["product_id"])
	code, _ := payload["case_code"].(string)
	rec, err := r.evidenceStore.Save(ctx, evidence.SaveInput{
		ProductID:   pid,
		CaseCode:    code,
		JobID:       jobID,
		WorkerName:  workerName,
		ContentType: resp.Header.Get("Content-Type"),
	}, resp.Body)
	if err != nil {
		log.Printf("job %s: save video evidence: %v", jobID, err)
		r.addJobEvent(jobID, "warn", caseauto.StepDone, "could not save video evidence locally")
		return
	}
	result["evidence"] = map[string]interface{}{
		"id":           rec.ID,
		"size_bytes":   rec.SizeBytes,
		"play_url":     rec.PlayURL,
		"download_url": rec.DownloadURL,
		"expires_at":   rec.ExpiresAt,
	}
	r.addJobEvent(jobID, "info", caseauto.StepDone, fmt.Sprintf("video evidence saved (%d KB, kept max 3 latest / 7 days)", max(1, rec.SizeBytes/1024)))
}
