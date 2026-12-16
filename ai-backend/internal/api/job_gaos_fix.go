package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

type jobGAOSFixBody struct {
	Mode   string `json:"mode"`
	Prompt string `json:"prompt"`
	JobURL string `json:"job_url"`
}

// handleJobGAOSFix serves POST /api/jobs/{id}/gaos-fix.
// Sends a BLOCKED job to GAOS (either Defect Autofix or GAOS Inbox), mints a read-only
// tokenized GAOS view URL, and records a "gaos_fix" event on the job timeline.
func (r *Router) handleJobGAOSFix(w http.ResponseWriter, req *http.Request, jobID string) {
	if req.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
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

	var blockedMsg sql.NullString
	_ = d.QueryRow(ctx,
		`SELECT message FROM job_events WHERE job_id COLLATE utf8mb4_general_ci = ? COLLATE utf8mb4_general_ci AND step = 'blocked' AND level = 'error' ORDER BY seq DESC LIMIT 1`,
		jobID,
	).Scan(&blockedMsg)
	blockedReason := strings.TrimSpace(blockedMsg.String)
	if blockedReason == "" {
		if strings.Contains(strings.ToLower(job.Error), "blocked") {
			blockedReason = job.Error
		}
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
			writeOpError(w, "trigger GAOS fix", err)
		}
		return
	}

	// Record a gaos_fix timeline event so reloads and /history know the job was sent to GAOS
	// and can surface its read-only GAOS URL.
	msg := fmt.Sprintf("sent blocker to GAOS (%s)", res.Mode)
	if res.ReadOnlyURL != "" {
		msg += " — " + res.ReadOnlyURL
	}
	_, _ = d.Exec(ctx,
		`INSERT INTO job_events (job_id, seq, level, step, message)
		 SELECT ?, COALESCE(MAX(seq), 0) + 1, 'info', 'gaos_fix', ?
		 FROM job_events WHERE job_id COLLATE utf8mb4_general_ci = ? COLLATE utf8mb4_general_ci`,
		jobID, msg, jobID,
	)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":              true,
		"mode":            res.Mode,
		"gaos_product_id": res.GAOSProductID,
		"target_id":       res.TargetID,
		"readonly_url":    res.ReadOnlyURL,
		"web_url":         res.WebURL,
		"applied":         res.Applied,
		"rejected_reason": res.RejectedReason,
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
