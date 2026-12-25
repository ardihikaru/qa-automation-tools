package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

const (
	gaosFixIdle     = "idle"
	gaosFixRunning  = "running"
	gaosFixResolved = "resolved"
	gaosFixFailed   = "failed"
)

// jobGAOSFixState is persisted in job_runs.payload["gaos_fix"] and returned by
// GET|POST /api/jobs/{id}/gaos-fix so the UI reflects running / resolved / failed states.
type jobGAOSFixState struct {
	Status        string `json:"status"`
	Mode          string `json:"mode,omitempty"`
	GAOSProductID string `json:"gaos_product_id,omitempty"`
	TargetID      string `json:"target_id,omitempty"`
	ReadOnlyURL   string `json:"readonly_url,omitempty"`
	WebURL        string `json:"web_url,omitempty"`
	TriggeredAt   string `json:"triggered_at,omitempty"`
	ResolvedAt    string `json:"resolved_at,omitempty"`
	Answer        string `json:"answer,omitempty"`
	Error         string `json:"error,omitempty"`
	// RetryJobID is the job an answer of "Fixed — ready to retry" started, or the job that was
	// already running for the case then. RetryError is why no job could be started; it is final.
	RetryJobID string `json:"retry_job_id,omitempty"`
	RetryError string `json:"retry_error,omitempty"`
}

type jobGAOSFixBody struct {
	Mode   string `json:"mode"`
	Prompt string `json:"prompt"`
	JobURL string `json:"job_url"`
}

func readGAOSFixState(payload map[string]any) jobGAOSFixState {
	if payload == nil {
		return jobGAOSFixState{Status: gaosFixIdle}
	}
	raw, ok := payload["gaos_fix"]
	if !ok || raw == nil {
		return jobGAOSFixState{Status: gaosFixIdle}
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return jobGAOSFixState{Status: gaosFixIdle}
	}
	var st jobGAOSFixState
	if err := json.Unmarshal(b, &st); err != nil || st.Status == "" {
		return jobGAOSFixState{Status: gaosFixIdle}
	}
	return st
}

func saveGAOSFixState(ctx context.Context, d *db.DB, job *jobRecord, st jobGAOSFixState) error {
	if job.Payload == nil {
		job.Payload = map[string]any{}
	}
	job.Payload["gaos_fix"] = st
	raw, err := json.Marshal(job.Payload)
	if err != nil {
		return err
	}
	_, err = d.Exec(ctx, `UPDATE job_runs SET payload = ? WHERE id = ?`, string(raw), job.ID)
	return err
}

// appendJobEvent adds one event to a job. The column `at` has no default, so it is set here: an
// insert without it is refused by a strict server and the event is lost without a word.
func appendJobEvent(ctx context.Context, d *db.DB, jobID, level, step, msg string) {
	_, _ = d.Exec(ctx,
		"INSERT INTO job_events (job_id, seq, `at`, level, step, message) "+`
		 SELECT ?, COALESCE(MAX(seq), 0) + 1, UTC_TIMESTAMP(3), ?, ?, ?
		 FROM job_events WHERE job_id COLLATE utf8mb4_general_ci = ? COLLATE utf8mb4_general_ci`,
		jobID, level, step, msg, jobID,
	)
}

// handleJobGAOSFix serves GET and POST /api/jobs/{id}/gaos-fix.
func (r *Router) handleJobGAOSFix(w http.ResponseWriter, req *http.Request, jobID string) {
	switch req.Method {
	case http.MethodGet:
		r.handleGetJobGAOSFix(w, req, jobID)
	case http.MethodPost:
		r.handleTriggerJobGAOSFix(w, req, jobID)
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (r *Router) handleGetJobGAOSFix(w http.ResponseWriter, req *http.Request, jobID string) {
	d := r.getDB()
	if d == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	ctx := req.Context()
	job, err := r.lookupJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONError(w, http.StatusNotFound, "job not found")
			return
		}
		writeOpError(w, "load job", err)
		return
	}
	if job == nil {
		writeJSONError(w, http.StatusNotFound, "job not found")
		return
	}
	st := readGAOSFixState(job.Payload)
	if st.Mode == gaossync.BlockerModeInbox && blockerAnswerPending(st) && r.gaos != nil && r.gaos.Configured() &&
		st.GAOSProductID != "" && st.TargetID != "" {
		// The webhook settles an answer as it arrives (job_gaos_fix_answer.go); this read is the
		// fallback when the webhook did not get through.
		if item, gerr := r.gaos.GetInboxItem(ctx, st.GAOSProductID, st.TargetID); gerr == nil && item != nil {
			next, changed, _ := r.settleBlockerAnswer(ctx, d, job, st, blockerAnswer{
				Status: item.Status, OptionLabel: item.OptionLabel, Text: item.Text, Source: item.Source})
			if st = next; changed {
				_ = saveGAOSFixState(ctx, d, job, st)
			}
		}
	}
	if st.Status == gaosFixRunning && r.gaos != nil && r.gaos.Configured() {
		changed := false
		switch st.Mode {
		case gaossync.BlockerModeDefect:
			// If a newer job for the same (product_id, case_code) completed cleanly, treat as resolved.
			pid := intFromPayload(job.Payload, "product_id")
			code := strFromPayload(job.Payload, "case_code")
			if pid > 0 && code != "" {
				var newerID string
				qerr := d.QueryRow(ctx,
					`SELECT j.id FROM job_runs j
					 WHERE j.id <> ? AND j.type = ? AND j.status = 'completed'
					   AND j.created_at > ?
					   AND CAST(JSON_EXTRACT(j.payload, '$.product_id') AS UNSIGNED) = ?
					   AND JSON_UNQUOTE(JSON_EXTRACT(j.payload, '$.case_code')) = ?
					 ORDER BY j.created_at DESC LIMIT 1`,
					job.ID, job.Type, job.CreatedAt, pid, code,
				).Scan(&newerID)
				if qerr == nil && newerID != "" {
					st.Status = gaosFixResolved
					st.ResolvedAt = time.Now().UTC().Format(time.RFC3339)
					st.Answer = "Resolved by follow-up job " + newerID
					st.Error = ""
					changed = true
					appendJobEvent(ctx, d, jobID, "info", "gaos_fix", "GAOS fix resolved by "+newerID)
				}
			}
		}
		if changed {
			_ = saveGAOSFixState(ctx, d, job, st)
		}
	}
	writeJSON(w, http.StatusOK, st)
}

func (r *Router) handleTriggerJobGAOSFix(w http.ResponseWriter, req *http.Request, jobID string) {
	if u, ok := auth.GetUser(req.Context()); ok && u.Role == "Viewer" {
		writeJSONError(w, http.StatusForbidden, "viewers cannot trigger GAOS fixes")
		return
	}
	d := r.getDB()
	if d == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	if r.gaos == nil || !r.gaos.Configured() {
		writeJSONError(w, http.StatusServiceUnavailable, "GAOS is not configured on this server")
		return
	}

	var body jobGAOSFixBody
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(body.Mode))
	if mode == "" {
		mode = gaossync.BlockerModeInbox
	}
	if mode != gaossync.BlockerModeDefect && mode != gaossync.BlockerModeInbox {
		writeJSONError(w, http.StatusBadRequest, "mode must be defect or inbox")
		return
	}

	ctx := req.Context()
	job, err := r.lookupJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			writeJSONError(w, http.StatusNotFound, "job not found")
			return
		}
		writeOpError(w, "load job", err)
		return
	}

	cur := readGAOSFixState(job.Payload)
	if cur.Status == gaosFixRunning {
		writeJSONError(w, http.StatusConflict, "a GAOS fix is already running for this job")
		return
	}
	if cur.Status == gaosFixResolved {
		writeJSONError(w, http.StatusConflict, "this job's GAOS fix is already resolved")
		return
	}

	var blockedMsg sql.NullString
	_ = d.QueryRow(ctx,
		`SELECT message FROM job_events WHERE job_id COLLATE utf8mb4_general_ci = ? COLLATE utf8mb4_general_ci AND step = 'blocked' AND level = 'error' ORDER BY seq DESC LIMIT 1`,
		jobID,
	).Scan(&blockedMsg)
	blockedReason := strings.TrimSpace(blockedMsg.String)
	if blockedReason == "" && strings.Contains(strings.ToLower(job.Error), "blocked") {
		blockedReason = job.Error
	}
	if blockedReason == "" {
		writeJSONError(w, http.StatusConflict, "job is not in a blocked state")
		return
	}

	productID := intFromPayload(job.Payload, "product_id")
	caseCode := strFromPayload(job.Payload, "case_code")
	branch := strFromPayload(job.Payload, "branch")
	prURL := strFromPayload(job.Payload, "pr_url")
	if prURL == "" {
		prURL = strFromPayload(job.Payload, "draft_pr_url")
	}
	specPath := strFromPayload(job.Payload, "spec_path")
	if specPath == "" {
		if sp, ok := job.Payload["spec_paths"].([]any); ok && len(sp) > 0 {
			if s, ok := sp[0].(string); ok {
				specPath = s
			}
		}
	}
	if specPath == "" {
		if files, ok := job.Payload["files"].([]any); ok {
			for _, f := range files {
				if fm, ok := f.(map[string]any); ok {
					if p, _ := fm["path"].(string); strings.HasSuffix(p, ".spec.ts") {
						specPath = p
						break
					}
				}
			}
		}
	}

	level := "GQL"
	if productID > 0 && caseCode != "" {
		var dbLevel sql.NullString
		_ = d.QueryRow(ctx, `SELECT level FROM kb_test_cases WHERE product_id = ? AND code = ? LIMIT 1`, productID, caseCode).Scan(&dbLevel)
		if strings.TrimSpace(dbLevel.String) != "" {
			level = strings.TrimSpace(dbLevel.String)
		}
	}

	nowStr := time.Now().UTC().Format(time.RFC3339)
	res, err := r.gaos.TriggerBlockerFix(ctx, productID, gaossync.BlockerFixInput{
		Mode:          mode,
		JobID:         jobID,
		CaseCode:      caseCode,
		Level:         level,
		SpecPath:      specPath,
		BlockedReason: blockedReason,
		Prompt:        body.Prompt,
		Branch:        branch,
		PRURL:         prURL,
		JobURL:        body.JobURL,
	})
	if err != nil {
		switch {
		case errors.Is(err, gaossync.ErrNotConfigured):
			writeJSONError(w, http.StatusServiceUnavailable, "GAOS is not configured")
		case errors.Is(err, gaossync.ErrNotIntegrated):
			writeJSONError(w, http.StatusConflict, "product is not linked to GAOS")
		default:
			failed := jobGAOSFixState{
				Status:      gaosFixFailed,
				Mode:        mode,
				TriggeredAt: nowStr,
				Error:       err.Error(),
			}
			_ = saveGAOSFixState(ctx, d, job, failed)
			appendJobEvent(ctx, d, jobID, "warn", "gaos_fix", "failed to trigger GAOS fix ("+mode+"): "+err.Error())
			var gf *gaossync.Failure
			if errors.As(err, &gf) {
				writeJSONError(w, http.StatusBadGateway, gf.Error())
				return
			}
			writeOpError(w, "trigger GAOS fix", err)
		}
		return
	}

	st := jobGAOSFixState{
		Status:        gaosFixRunning,
		Mode:          res.Mode,
		GAOSProductID: res.GAOSProductID,
		TargetID:      res.TargetID,
		ReadOnlyURL:   res.ReadOnlyURL,
		WebURL:        res.WebURL,
		TriggeredAt:   nowStr,
	}
	if res.RejectedReason != "" {
		st.Status = gaosFixFailed
		st.Error = "GAOS rejected defect: " + res.RejectedReason
	}
	_ = saveGAOSFixState(ctx, d, job, st)

	msg := fmt.Sprintf("sent blocker to GAOS (%s)", res.Mode)
	if st.Status == gaosFixFailed {
		msg = fmt.Sprintf("GAOS rejected blocker (%s): %s", res.Mode, res.RejectedReason)
	}
	if res.ReadOnlyURL != "" {
		msg += " — " + res.ReadOnlyURL
	}
	lvl := "info"
	if st.Status == gaosFixFailed {
		lvl = "warn"
	}
	appendJobEvent(ctx, d, jobID, lvl, "gaos_fix", msg)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              st.Status != gaosFixFailed,
		"status":          st.Status,
		"mode":            res.Mode,
		"gaos_product_id": res.GAOSProductID,
		"target_id":       res.TargetID,
		"readonly_url":    res.ReadOnlyURL,
		"web_url":         res.WebURL,
		"applied":         res.Applied,
		"rejected_reason": res.RejectedReason,
		"error":           st.Error,
		"gaos_fix":        st,
	})
}

func intFromPayload(p map[string]any, key string) int {
	if p == nil {
		return 0
	}
	switch v := p[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	}
	return 0
}

func strFromPayload(p map[string]any, key string) string {
	if p == nil {
		return ""
	}
	if s, ok := p[key].(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}
