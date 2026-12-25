package api

// The answer to a blocked job's question in the GAOS Inbox.
//
// A blocked job's question is asked by POST /api/jobs/{id}/gaos-fix (mode inbox) under the
// external id "qa-blocked-<job id>". Its answer reaches this server two ways: GAOS pushes it to
// POST /api/v1/gaos/inbox-answer, and the job page reads it from GAOS while it waits. Both come
// through settleBlockerAnswer, so they cannot disagree:
//
//   - the job's gaos_fix state becomes resolved (or failed, when the question expired);
//   - the answer "Fixed — ready to retry" starts one new create-automation job for the case.
//
// GAOS delivers at least once and the two ways can race, so the retry is started at most once:
// the job it started (or the job already running for the case) is kept in retry_job_id, and a
// refusal that will not go away is kept in retry_error. A refusal that will go away (the server
// is restarting) keeps neither, so the next delivery or the next read tries again.

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

const blockerExternalPrefix = "qa-blocked-"

// blockerExternalRe is the external id of a blocked job's question. It cannot match an approval's
// id (inboxExternalRe), which ends in "-pr" and digits, unless the job id itself does; a blocked
// job's id never does.
var blockerExternalRe = regexp.MustCompile(`^qa-blocked-[A-Za-z0-9_-]{1,69}$`)

// blockerAnswer is the part of GAOS's answer this needs, from the push or from a read.
type blockerAnswer struct {
	Status      string
	OptionLabel string
	Text        string
	Source      json.RawMessage
}

// blockerAnswerPending says whether an answer could still change the state: the question is still
// waiting, or it was answered with the retry option and no job was started or refused for good.
func blockerAnswerPending(st jobGAOSFixState) bool {
	if st.Status == gaosFixRunning {
		return true
	}
	return st.Status == gaosFixResolved && st.Answer == gaossync.BlockerOptionRetry && st.RetryJobID == "" && st.RetryError == ""
}

// settleBlockerAnswer applies an answer to the job's gaos_fix state and returns the new state and
// whether it changed. again is true when the retry could not be started for a reason that passes.
// The caller saves the state.
func (r *Router) settleBlockerAnswer(ctx context.Context, d *db.DB, job *jobRecord, st jobGAOSFixState, a blockerAnswer) (out jobGAOSFixState, changed, again bool) {
	switch a.Status {
	case gaossync.InboxExpired:
		if st.Status != gaosFixRunning {
			return st, false, false
		}
		st.Status, st.Error = gaosFixFailed, "GAOS Inbox item expired"
		appendJobEvent(ctx, d, job.ID, "warn", "gaos_fix", "GAOS Inbox item expired; you can re-trigger")
		return st, true, false
	case gaossync.InboxAnswered:
	default:
		return st, false, false
	}
	actor := caseauto.ActorFromDetail(a.Source)
	if st.Status == gaosFixRunning {
		st.Status, st.Error = gaosFixResolved, ""
		st.ResolvedAt = time.Now().UTC().Format(time.RFC3339)
		st.Answer = strings.TrimSpace(a.OptionLabel)
		if st.Answer == "" {
			st.Answer = caseauto.Clip(strings.TrimSpace(a.Text), 300)
		}
		msg := "GAOS fix resolved"
		if st.Answer != "" {
			msg += " (" + st.Answer + ")"
		}
		if actor != "" {
			msg += " by " + actor
		}
		appendJobEvent(ctx, d, job.ID, "info", "gaos_fix", msg)
		changed = true
	}
	if !blockerAnswerPending(st) || st.Answer != gaossync.BlockerOptionRetry {
		return st, changed, false
	}
	pid, code := intFromPayload(job.Payload, "product_id"), strFromPayload(job.Payload, "case_code")
	if job.Type != "case_create" || pid <= 0 || code == "" {
		st.RetryError = "this job is not a case automation, so there is nothing to start again"
		appendJobEvent(ctx, d, job.ID, "warn", "gaos_fix", "no retry started: "+st.RetryError)
		return st, true, false
	}
	auto, _ := job.Payload["auto_merge_requested"].(bool)
	res := r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: pid, Code: code, Action: "create-automation",
		TriggeredBy: gaosTriggeredBy, Kind: strFromPayload(job.Payload, "kind"), AutoMerge: auto})
	switch e := res.Err; {
	case e == nil:
		st.RetryJobID = res.JobID
		appendJobEvent(ctx, d, job.ID, "info", "gaos_fix", "the answer started a new automation job: "+res.JobID)
	case e.Code == "case_active" && res.ActiveJobID != "":
		st.RetryJobID = res.ActiveJobID
		appendJobEvent(ctx, d, job.ID, "info", "gaos_fix", "a job for this case is already running: "+res.ActiveJobID)
	case e.RetryAfter || e.Code == "draining":
		return st, changed, true
	default:
		st.RetryError = caseauto.Clip(e.Code+": "+e.Msg, 300)
		appendJobEvent(ctx, d, job.ID, "warn", "gaos_fix", "no retry started ("+st.RetryError+"); start the job again by hand")
	}
	return st, true, false
}

// gaosBlockerAnswer serves POST /api/v1/gaos/inbox-answer for a blocked job's question.
func (r *Router) gaosBlockerAnswer(w http.ResponseWriter, req *http.Request, body inboxAnswerBody) {
	ctx := req.Context()
	d := r.getDB()
	if d == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	job, err := r.lookupJob(ctx, strings.TrimPrefix(body.ExternalID, blockerExternalPrefix))
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// The question must be the one this job asked, on the GAOS product it asked it on.
	var st jobGAOSFixState
	if job != nil {
		st = readGAOSFixState(job.Payload)
	}
	if job == nil || st.Mode != gaossync.BlockerModeInbox || st.TargetID != body.ExternalID || st.GAOSProductID == "" || st.GAOSProductID != body.ProductID {
		writeJSONError(w, http.StatusNotFound, "unknown question")
		return
	}
	next, changed, again := r.settleBlockerAnswer(ctx, d, job, st, blockerAnswer{
		Status: body.Status, OptionLabel: body.OptionLabel, Text: body.Text, Source: body.Source})
	if changed {
		if err := saveGAOSFixState(ctx, d, job, next); err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal error")
			return
		}
	}
	if again { // GAOS delivers again later
		w.Header().Set("Retry-After", "30")
		writeJSONError(w, http.StatusServiceUnavailable, "the server is restarting; send the answer again")
		return
	}
	out := map[string]any{"ok": true, "changed": changed, "status": next.Status}
	if next.RetryJobID != "" {
		out["retry_job_id"] = next.RetryJobID
	}
	if next.RetryError != "" {
		out["retry_error"] = next.RetryError
	}
	writeJSON(w, http.StatusOK, out)
}
