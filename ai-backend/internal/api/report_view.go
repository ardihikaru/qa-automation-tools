package api

// PLAYWRIGHT_HTML_REPORT.md: GET /api/jobs/{id}/report/{path...} serves the Playwright HTML report
// of a job's executor run. The report lives on the executor (EXECUTOR_REPORT_DIR); the backend
// streams it over the executor bearer. The route sits behind the normal cookie auth, like
// GET /api/jobs/{id}, and is served from the dashboard origin (the minimal design: no sandbox,
// no capability URL), so its responses carry a CSP that keeps the report from loading anything
// from, or sending anything to, another origin.

import (
	"context"
	stdsql "database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
)

// reportCSP: the Playwright report is a single page with inline scripts and styles, images and
// videos under data/, and attachments it opens as data:/blob: URLs.
const reportCSP = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: blob:; media-src 'self' data: blob:; font-src 'self' data:; connect-src 'self' data: blob:; " +
	"worker-src 'self' blob:; frame-src 'self' data: blob:; object-src 'none'; base-uri 'none'; form-action 'none'; " +
	"frame-ancestors 'self'"

var executorRunIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,80}$`)

// reportResponseHeaders are the executor response headers passed to the browser.
var reportResponseHeaders = []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified", "ETag"}

// jobReportHTML is the job's report status for the job page: {available, bytes?, reason?,
// executor_run_id}, from the payload (case_create: the latest attempt) else the result
// (case_run). nil when the job has none (no executor run yet, or an executor without reports).
func jobReportHTML(job *jobRecord) map[string]interface{} {
	if rh, ok := job.Payload["report_html"].(map[string]interface{}); ok {
		if id, _ := rh["executor_run_id"].(string); id != "" {
			return rh
		}
	}
	rh, ok := job.Result["report_html"].(map[string]interface{})
	if !ok {
		return nil
	}
	id, _ := job.Result["executor_run_id"].(string)
	if id == "" {
		return nil
	}
	out := map[string]interface{}{"executor_run_id": id}
	for k, v := range rh {
		out[k] = v
	}
	return out
}

// cleanReportPath checks a report-relative path: slash-separated, no empty, "." or ".."
// segment, no backslash or NUL. The executor enforces the same and confines by realpath.
func cleanReportPath(p string) (string, bool) {
	if p == "" || strings.ContainsAny(p, "\\\x00") || len(p) > 512 {
		return "", false
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." {
			return "", false
		}
	}
	return p, true
}

// jobOwnsExecutorRun reports whether pw_runs holds a report of job jobID from executor run runID.
func (r *Router) jobOwnsExecutorRun(ctx context.Context, jobID, runID string) (bool, error) {
	d := r.getDB()
	if d == nil {
		return false, nil
	}
	var one int
	err := d.QueryRow(ctx, `SELECT 1 FROM pw_runs WHERE job_id = ? AND executor_run_id = ? LIMIT 1`, jobID, runID).Scan(&one)
	if errors.Is(err, stdsql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func reportUnavailable(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintln(w, msg)
}

// handleJobReport serves /api/jobs/{id}/report/{path} (runID "": the job's latest executor run)
// and /api/jobs/{id}/reports/{runID}/{path} (one executor run of the job, from the Runs tab).
func (r *Router) handleJobReport(w http.ResponseWriter, req *http.Request, jobID, runID, rel string) {
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	path, ok := cleanReportPath(rel)
	if !ok {
		reportUnavailable(w, http.StatusNotFound, "Not found.")
		return
	}
	if r.executor == nil && r.workerPool == nil {
		reportUnavailable(w, http.StatusServiceUnavailable, "Reports are not available: playwright-executor is not configured.")
		return
	}
	job, err := r.lookupJob(req.Context(), jobID)
	if err != nil {
		log.Printf("job report %s: %v", jobID, err)
		reportUnavailable(w, http.StatusInternalServerError, "The job could not be read.")
		return
	}
	if job == nil {
		reportUnavailable(w, http.StatusNotFound, "Job not found.")
		return
	}
	execClient := r.executorForJob(req.Context(), job)
	if execClient == nil {
		reportUnavailable(w, http.StatusServiceUnavailable, "Reports are not available: playwright-executor worker is not configured.")
		return
	}
	rh := jobReportHTML(job)
	latest := ""
	if rh != nil {
		latest, _ = rh["executor_run_id"].(string)
	}
	switch {
	case runID != "" && !executorRunIDRe.MatchString(runID):
		reportUnavailable(w, http.StatusNotFound, "Not found.")
		return
	case runID != "" && runID != latest:
		// An earlier attempt: it must be a run of this job (pw_runs), so a job id cannot open
		// another job's report. Its report status was not kept; the executor's 404 says expired.
		owned, err := r.jobOwnsExecutorRun(req.Context(), jobID, runID)
		if err != nil {
			log.Printf("job report %s: %v", jobID, err)
			reportUnavailable(w, http.StatusInternalServerError, "The run history could not be read.")
			return
		}
		if !owned {
			reportUnavailable(w, http.StatusNotFound, "This run does not belong to this job.")
			return
		}
	default:
		if rh == nil {
			reportUnavailable(w, http.StatusNotFound, "This job has no test report.")
			return
		}
		if avail, _ := rh["available"].(bool); !avail {
			reason, _ := rh["reason"].(string)
			if reason == "" {
				reason = "unknown"
			}
			reportUnavailable(w, http.StatusNotFound, "No HTML report for this run: "+reason+".")
			return
		}
		runID = latest
		if !executorRunIDRe.MatchString(runID) {
			reportUnavailable(w, http.StatusNotFound, "This job has no test report.")
			return
		}
	}

	resp, err := execClient.ReportFile(req.Context(), req.Method, runID, path, req.Header.Get("Range"))
	if err != nil {
		log.Printf("job report %s: %v", jobID, err)
		reportUnavailable(w, http.StatusBadGateway, "playwright-executor is unreachable.")
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent, http.StatusRequestedRangeNotSatisfiable:
	case http.StatusNotFound:
		if path == "index.html" {
			reportUnavailable(w, http.StatusNotFound, "The report has expired or was removed (reports are kept for a limited time).")
		} else {
			reportUnavailable(w, http.StatusNotFound, "Not found.")
		}
		return
	default:
		log.Printf("job report %s: executor answered HTTP %d", jobID, resp.StatusCode)
		reportUnavailable(w, http.StatusBadGateway, "playwright-executor could not serve the report.")
		return
	}
	h := w.Header()
	for _, k := range reportResponseHeaders {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("Content-Security-Policy", reportCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, max-age=300")
	w.WriteHeader(resp.StatusCode)
	if req.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, resp.Body)
}
