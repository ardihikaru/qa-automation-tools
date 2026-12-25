package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

// blockedJob seeds a blocked create-automation job of TC-AUTH-001 that asked its question in the
// GAOS Inbox of p-6.
func blockedJob(t *testing.T, d *db.DB, id string) {
	t.Helper()
	must(t, d, `INSERT INTO job_runs (id, type, status, payload, error) VALUES (?, 'case_create', 'failed', ?, 'the spec role answered BLOCKED: no account')`,
		id, `{"product_id":1,"case_code":"TC-AUTH-001","agent_version":2,"gaos_fix":{"status":"running","mode":"inbox","gaos_product_id":"p-6","target_id":"qa-blocked-`+id+`"}}`)
	must(t, d, `INSERT INTO job_events (job_id, seq, at, level, step, message) VALUES (?, 1, UTC_TIMESTAMP(3), 'error', 'blocked', 'no staging account')`, id)
}

func fixState(t *testing.T, d *db.DB, id string) jobGAOSFixState {
	t.Helper()
	var raw string
	if err := d.QueryRow(context.Background(), `SELECT payload FROM job_runs WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read job %s: %v", id, err)
	}
	var p map[string]any
	_ = json.Unmarshal([]byte(raw), &p)
	return readGAOSFixState(p)
}

func caseCreateJobs(t *testing.T, d *db.DB) int {
	t.Helper()
	var n int
	if err := d.QueryRow(context.Background(), `SELECT COUNT(*) FROM job_runs WHERE type = 'case_create' AND id NOT LIKE 'job-blk-%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func answerBody(ext, status, label, text, source string) string {
	b := map[string]any{"externalId": ext, "productId": "p-6", "status": status, "choice": 1, "optionLabel": label, "text": text, "answeredAt": 1798160000}
	if source != "" {
		b["source"] = json.RawMessage(source)
	}
	raw, _ := json.Marshal(b)
	return string(raw)
}

// The answer "Fixed — ready to retry" to a blocked job's question resolves the job's GAOS fix and
// starts one new automation job, however often GAOS delivers it; any other answer only resolves.
func TestBlockerAnswerStartsOneRetry(t *testing.T) {
	r, d := gaosAutomationFixture(t)
	bearer := "Bearer " + inboundTok
	blockedJob(t, d, "job-blk-1")
	blockedJob(t, d, "job-blk-2")
	blockedJob(t, d, "job-blk-3")

	// Refused: no token, another product, a question the job did not ask, an unknown job.
	if w := inboundCall(r, "POST", gaosInboxAnswerPath, "", answerBody("qa-blocked-job-blk-1", "answered", gaossync.BlockerOptionRetry, "", "")); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d, want 401", w.Code)
	}
	other := strings.Replace(answerBody("qa-blocked-job-blk-1", "answered", gaossync.BlockerOptionRetry, "", ""), `"p-6"`, `"p-7"`, 1)
	for name, body := range map[string]string{
		"another product": other,
		"unknown job":     answerBody("qa-blocked-job-none", "answered", gaossync.BlockerOptionRetry, "", ""),
	} {
		if w := inboundCall(r, "POST", gaosInboxAnswerPath, bearer, body); w.Code != http.StatusNotFound {
			t.Errorf("%s: got %d, want 404 (%s)", name, w.Code, w.Body)
		}
	}
	if st := fixState(t, d, "job-blk-1"); st.Status != gaosFixRunning || st.RetryJobID != "" {
		t.Fatalf("a refused answer changed the job: %+v", st)
	}
	before := caseCreateJobs(t, d)

	// Another option: resolved, and nothing is started.
	w := inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-2", "answered", "Mark case blocked", "", ""))
	if st := fixState(t, d, "job-blk-2"); w.Code != http.StatusOK || st.Status != gaosFixResolved || st.Answer != "Mark case blocked" || st.RetryJobID != "" || st.RetryError != "" {
		t.Fatalf("another option: %d %s, state %+v", w.Code, w.Body, st)
	}
	// Own words: resolved with the words, and nothing is started.
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-3", "answered", "", "role added, try again", ""))
	if st := fixState(t, d, "job-blk-3"); w.Code != http.StatusOK || st.Status != gaosFixResolved || st.Answer != "role added, try again" || st.RetryJobID != "" {
		t.Fatalf("own words: %d %s, state %+v", w.Code, w.Body, st)
	}
	if n := caseCreateJobs(t, d); n != before {
		t.Fatalf("an answer other than the retry option started %d job(s)", n-before)
	}

	// The retry option, answered by link: resolved, one job started, the answerer in the job's events.
	body := answerBody("qa-blocked-job-blk-1", "answered", gaossync.BlockerOptionRetry, "", `{"kind":"link","client":"qa-tools","actor":"Budi"}`)
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, body)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	st := fixState(t, d, "job-blk-1")
	if w.Code != http.StatusOK || out["changed"] != true || st.Status != gaosFixResolved || st.Answer != gaossync.BlockerOptionRetry || st.RetryJobID == "" || out["retry_job_id"] != st.RetryJobID {
		t.Fatalf("the retry option: %d %s, state %+v", w.Code, w.Body, st)
	}
	var typ, payload string
	if err := d.QueryRow(context.Background(), `SELECT type, payload FROM job_runs WHERE id = ?`, st.RetryJobID).Scan(&typ, &payload); err != nil {
		t.Fatalf("the retry job %s is not stored: %v", st.RetryJobID, err)
	}
	var pl map[string]any
	_ = json.Unmarshal([]byte(payload), &pl)
	if typ != "case_create" || pl["case_code"] != "TC-AUTH-001" || pl["triggered_by"] != gaosTriggeredBy || pl["gaos_fix"] != nil {
		t.Errorf("the retry job is %s %s", typ, payload)
	}
	events := jobEventTexts(t, d, "job-blk-1")
	if !strings.Contains(events, "GAOS fix resolved (Fixed — ready to retry) by Budi") || !strings.Contains(events, "started a new automation job: "+st.RetryJobID) {
		t.Errorf("the blocked job's events are:\n%s", events)
	}
	if n := caseCreateJobs(t, d); n != before+1 {
		t.Fatalf("the retry option started %d job(s), want 1", n-before)
	}

	// GAOS delivers again, and the job page reads: still one job, the same one.
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, body)
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || out["changed"] != false || out["retry_job_id"] != st.RetryJobID {
		t.Errorf("a second delivery: %d %s", w.Code, w.Body)
	}
	m := getJSON(t, r, "/api/jobs/job-blk-1/gaos-fix", http.StatusOK)
	if m["status"] != gaosFixResolved || m["retry_job_id"] != st.RetryJobID {
		t.Errorf("the job page reads %+v", m)
	}
	if n := caseCreateJobs(t, d); n != before+1 {
		t.Fatalf("a repeat started %d more job(s)", n-before-1)
	}
}

// A job for the case is already running when the answer arrives: that job is the retry. A refusal
// that will not pass is kept and not tried again. An expired question fails the fix.
func TestBlockerAnswerWithoutANewJob(t *testing.T) {
	r, d := gaosAutomationFixture(t)
	bearer := "Bearer " + inboundTok
	blockedJob(t, d, "job-blk-1")
	blockedJob(t, d, "job-blk-2")
	blockedJob(t, d, "job-blk-3")
	blockedJob(t, d, "job-blk-4")

	first := inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-1", "answered", gaossync.BlockerOptionRetry, "", ""))
	running := fixState(t, d, "job-blk-1").RetryJobID
	if first.Code != http.StatusOK || running == "" {
		t.Fatalf("the first retry: %d %s", first.Code, first.Body)
	}
	w := inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-2", "answered", gaossync.BlockerOptionRetry, "", ""))
	if st := fixState(t, d, "job-blk-2"); w.Code != http.StatusOK || st.Status != gaosFixResolved || (st.RetryJobID == "" && st.RetryError == "") {
		t.Fatalf("a second blocked job of the same case: %d %s, state %+v", w.Code, w.Body, st)
	}

	// The case is gone: the refusal is kept, and a repeat does not try again.
	must(t, d, `UPDATE job_runs SET payload = JSON_SET(payload, '$.case_code', 'TC-GONE-001') WHERE id = 'job-blk-3'`)
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-3", "answered", gaossync.BlockerOptionRetry, "", ""))
	st := fixState(t, d, "job-blk-3")
	if w.Code != http.StatusOK || st.Status != gaosFixResolved || st.RetryJobID != "" || !strings.HasPrefix(st.RetryError, "not_found") {
		t.Fatalf("a case that is gone: %d %s, state %+v", w.Code, w.Body, st)
	}
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-3", "answered", gaossync.BlockerOptionRetry, "", ""))
	if again := fixState(t, d, "job-blk-3"); w.Code != http.StatusOK || again != st || !strings.Contains(w.Body.String(), `"changed":false`) {
		t.Errorf("a repeat after a refusal: %d %s, state %+v", w.Code, w.Body, again)
	}

	// Expired: the fix fails and can be triggered again; a late answer after that changes nothing.
	w = inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-blocked-job-blk-4", "expired", "", "", ""))
	if st := fixState(t, d, "job-blk-4"); w.Code != http.StatusOK || st.Status != gaosFixFailed || st.RetryJobID != "" {
		t.Fatalf("expired: %d %s, state %+v", w.Code, w.Body, st)
	}

	// An approval's id still takes the approval path (unknown approval here), not this one.
	if w := inboundCall(r, "POST", gaosInboxAnswerPath, bearer, answerBody("qa-job-1-pr1", "answered", "Approve", "", "")); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "unknown approval") {
		t.Errorf("an approval id: %d %s", w.Code, w.Body)
	}
}

func TestBlockerExternalIDs(t *testing.T) {
	for id, want := range map[string]bool{
		"qa-blocked-job-1798152965901133737": true, "qa-blocked-job_a-B9": true,
		"qa-blocked-": false, "qa-blocked-job 1": false, "qa-job-1-pr1": false, "blocked-job-1": false,
		"qa-blocked-" + strings.Repeat("a", 70): false,
	} {
		if got := blockerExternalRe.MatchString(id); got != want {
			t.Errorf("%q: matched %v, want %v", id, got, want)
		}
	}
}
