package api

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/executor"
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

	params := caseRunParams(payload)
	// CONFIGURATION_AND_SECRETS.md 7.1: the stored runner env rides in the executor params only,
	// never in the job payload (job_runs).
	r.withRunnerEnv(ctx, intFrom(payload["product_id"]), params, func(msg string) { r.addJobEvent(id, "warn", caseauto.StepRun, msg) })
	run, err := r.submitOrReattach(ctx, id, runType, params)
	if err != nil {
		fail(err)
		return
	}
	log.Printf("job %s (%s) is on playwright-executor run %s", id, jobType, run.ID)
	final, err := r.executor.Wait(ctx, run.ID, 2*time.Second, func(u *executor.Run) {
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
			j.Result = map[string]interface{}{"executor_run_id": run.ID}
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
	// PLAYWRIGHT_HTML_REPORT.md: the report status is on the run record too, so a failed run has it.
	if _, ok := result["report_html"]; !ok && final.ReportHTML != nil {
		result["report_html"] = final.ReportHTML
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
	log.Printf("job %s (%s) completed via playwright-executor", id, jobType)
}
