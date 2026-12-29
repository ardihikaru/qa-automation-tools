package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/auth"
	"github.com/qa-automation/ai-backend/internal/db"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// A Set Complete cut by a restart goes back to failed with the job's own error, before the
// pr_url and push rules (CASE_MANUAL_COMPLETE.md §4, Restart).
func TestDecideOrphanManualComplete(t *testing.T) {
	got := decideOrphan(orphanFacts{Type: "case_create", ManualComplete: true, PrevError: "repair budget spent", PRURL: "https://github.com/o/r/pull/8", PushReached: true})
	if got.Action != orphanFail || got.Message != "repair budget spent" {
		t.Fatalf("got %+v", got)
	}
	// Without a previous error the restart message is used.
	if got := decideOrphan(orphanFacts{Type: "case_create", ManualComplete: true}); got.Action != orphanFail || got.Message != orphanBaseMsg {
		t.Fatalf("got %+v", got)
	}
}

// The view of a job without a database: the state is shown, a stale running record reads as
// interrupted, and the button is not allowed.
func TestManualCompleteViewWithoutDB(t *testing.T) {
	r := NewRouter(nil, nil, nil, nil)
	job := jobRecord{ID: "j1", Type: "case_create", Status: jobStatusFailed, Payload: map[string]interface{}{
		manualCompleteKey: map[string]interface{}{"state": mcRunning, "by": "qa.user", "at": "2026-12-29T09:00:00Z"}}}
	v := r.manualCompleteViewFor(context.Background(), nil, job)
	if v == nil || v.Allowed || v.State != mcInterrupted || v.By != "qa.user" || v.Code != "db_unavailable" {
		t.Fatalf("view %+v", v)
	}
	// A case_run job has no Set Complete.
	if v := r.manualCompleteViewFor(context.Background(), nil, jobRecord{Type: "case_run"}); v != nil {
		t.Fatalf("case_run view %+v", v)
	}
}

// Only POST, and only a role that may verify.
func TestHandleJobCompleteMethodAndRole(t *testing.T) {
	r := NewRouter(nil, nil, nil, nil)
	w := httptest.NewRecorder()
	r.handleJobComplete(w, httptest.NewRequest(http.MethodGet, "/api/jobs/j1/complete", nil), "j1")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	for role, want := range map[string]int{"Viewer": http.StatusForbidden, "": http.StatusForbidden, "QA": http.StatusServiceUnavailable} {
		req := httptest.NewRequest(http.MethodPost, "/api/jobs/j1/complete", nil)
		if role != "" {
			req = req.WithContext(auth.SetUser(req.Context(), &auth.User{Username: "u", Role: role}))
		}
		w := httptest.NewRecorder()
		r.handleJobComplete(w, req, "j1")
		if w.Code != want {
			t.Errorf("role %q: %d, want %d (%s)", role, w.Code, want, w.Body.String())
		}
	}
}

// mergeRecord keeps the old keys and sets the new ones without changing its input.
func TestMergeRecord(t *testing.T) {
	in := map[string]interface{}{"state": mcRunning, "by": "u", "prev_error": "e"}
	out := mergeRecord(in, map[string]interface{}{"state": mcFailed, "reason": "r"})
	if out["state"] != mcFailed || out["by"] != "u" || out["prev_error"] != "e" || out["reason"] != "r" || in["state"] != mcRunning {
		t.Fatalf("out %v in %v", out, in)
	}
}

// ---- DB-backed (QA_TEST_MYSQL_DSN) ----

// mcFixture is a GitHub automation repo, one WEB case and a failed case_create job with a spec, a
// failed run and a draft pull request. It returns the router and the job id.
func mcFixture(t *testing.T) (*Router, *db.DB, string) {
	t.Helper()
	r, addLevelCase := caseFixture(t, "https://github.com/o/mono")
	d := r.getDB()
	addLevelCase("TC-AUTH-001", "WEB", `[]`)
	at := time.Now().UTC().Add(-time.Hour)
	p := `{"product_id":1,"case_code":"TC-AUTH-001","branch":"qa-auto/tc-auth-001-20261229000000","spec_path":"tests/web/auth/TC-AUTH-001.spec.ts","draft_pr_url":"https://github.com/o/mono/pull/3"}`
	must(t, d, `INSERT INTO job_runs (id, type, status, payload, error, created_at, started_at, completed_at) VALUES ('j-mc','case_create','failed',?,'repair budget spent',?,?,?)`, p, at, at, at)
	must(t, d, `INSERT INTO pw_runs (product_id, source, run_ref, job_id, case_code, run_index, started_at, expected, unexpected, skipped) VALUES (1,'case-create','r1','j-mc','TC-AUTH-001',1,?,2,1,0)`, at)
	return r, d, "j-mc"
}

// Every DB-only refusal code, in order.
func TestManualCompleteDBCheckRefusals(t *testing.T) {
	r, d, id := mcFixture(t)
	ctx := context.Background()
	load := func() *jobRecord {
		j, err := r.lookupJob(ctx, id)
		if err != nil || j == nil {
			t.Fatalf("job: %v", err)
		}
		return j
	}
	// The fixture passes and finds the last run's counts.
	ref, f := r.manualCompleteDBCheck(ctx, d, load())
	if ref != nil || f.lastRun.Passed != 2 || f.lastRun.Failed != 1 || f.prURL != "https://github.com/o/mono/pull/3" {
		t.Fatalf("ref %+v facts %+v", ref, f)
	}
	cases := []struct {
		name string
		edit func(j *jobRecord)
		code string
	}{
		{"case_run", func(j *jobRecord) { j.Type = "case_run" }, "not_case_create"},
		{"completed", func(j *jobRecord) { j.Status = jobStatusCompleted }, "not_failed"},
		{"gaos canceled", func(j *jobRecord) { j.Error = gaosCanceledMsg }, "gaos_canceled"},
		{"spec_paths only", func(j *jobRecord) {
			delete(j.Payload, "spec_path")
			j.Payload["spec_paths"] = []interface{}{"tests/web/auth/TC-AUTH-001.spec.ts"}
		}, "no_spec"},
		{"no run", func(j *jobRecord) { j.ID = "j-other" }, "no_run"},
		{"no draft", func(j *jobRecord) { delete(j.Payload, "draft_pr_url") }, "no_draft_pr"},
	}
	for _, c := range cases {
		j := load()
		c.edit(j)
		if ref, _ := r.manualCompleteDBCheck(ctx, d, j); ref == nil || ref.code != c.code {
			t.Errorf("%s: got %+v, want %s", c.name, ref, c.code)
		}
	}
	// A run of source case-run only does not count.
	must(t, d, `INSERT INTO pw_runs (product_id, source, run_ref, job_id, case_code, started_at) VALUES (1,'case-run','r2','j-cr','TC-AUTH-001',NOW())`)
	j := load()
	j.ID = "j-cr"
	if ref, _ := r.manualCompleteDBCheck(ctx, d, j); ref == nil || ref.code != "no_run" {
		t.Errorf("case-run row: %+v", ref)
	}
	// A newer job continuing the same pull request owns it.
	must(t, d, `INSERT INTO job_runs (id, type, status, payload, created_at) VALUES ('j-newer','case_create','failed',?,NOW())`,
		`{"product_id":1,"case_code":"TC-AUTH-001","reuse_pr_url":"https://github.com/o/mono/pull/3"}`)
	if ref, _ := r.manualCompleteDBCheck(ctx, d, load()); ref == nil || ref.code != "pr_taken" {
		t.Errorf("newer job: %+v", ref)
	}
	must(t, d, `DELETE FROM job_runs WHERE id = 'j-newer'`)
	// A running job of the case makes it busy.
	must(t, d, `INSERT INTO job_runs (id, type, status, payload, created_at) VALUES ('j-run','case_run','running','{"product_id":1,"case_code":"TC-AUTH-001"}',NOW())`)
	if ref, _ := r.manualCompleteDBCheck(ctx, d, load()); ref == nil || ref.code != "case_busy" {
		t.Errorf("busy: %+v", ref)
	}
	// A draining server refuses first.
	r.caseAuto.draining.Store(true)
	if ref, _ := r.manualCompleteDBCheck(ctx, d, load()); ref == nil || ref.code != "draining" || ref.status != http.StatusServiceUnavailable {
		t.Errorf("draining: %+v", ref)
	}
}

// The git host checks: the write gate, a closed pull request and a head of another branch.
func TestManualCompleteHostCheck(t *testing.T) {
	r, d, id := mcFixture(t)
	ctx := context.Background()
	job, _ := r.lookupJob(ctx, id)
	_, f := r.manualCompleteDBCheck(ctx, d, job)
	orig := prStatusOf
	t.Cleanup(func() { prStatusOf = orig })
	for _, c := range []struct {
		st   repopool.PRState
		want string
	}{
		{repopool.PRState{State: "OPEN", HeadRef: "qa-auto/tc-auth-001-20261229000000"}, ""},
		{repopool.PRState{State: "MERGED", HeadRef: "qa-auto/tc-auth-001-20261229000000"}, "pr_not_open"},
		{repopool.PRState{State: "OPEN", HeadRef: "qa-auto/other"}, "pr_not_open"},
	} {
		st := c.st
		prStatusOf = func(*Router, context.Context, string, string) (repopool.PRState, error) { return st, nil }
		ref := r.manualCompleteHostCheck(ctx, d, job, f)
		if (c.want == "" && ref != nil) || (c.want != "" && (ref == nil || ref.code != c.want)) {
			t.Errorf("%+v: got %+v want %q", c.st, ref, c.want)
		}
	}
	// A blocked write refuses before any gh call.
	origW := mcWriteAllowed
	t.Cleanup(func() { mcWriteAllowed = origW })
	mcWriteAllowed = func(context.Context, *db.DB, int, RepoOp) error { return fmt.Errorf("blocked") }
	if ref := r.manualCompleteHostCheck(ctx, d, job, f); ref == nil || ref.code != "write_blocked" {
		t.Errorf("write gate: %+v", ref)
	}
}

// Phase B loads a DB-only job into memory, keeps the old error and persists running; a second
// press is refused, and a running job of the case keeps the first refused.
func TestStartManualComplete(t *testing.T) {
	r, d, id := mcFixture(t)
	ctx := context.Background()
	if ref := r.startManualComplete(ctx, d, id, "qa.user"); ref != nil {
		t.Fatalf("refused: %+v", ref)
	}
	var status, errMsg, state, prev string
	if err := d.QueryRow(ctx, `SELECT status, COALESCE(error,''), JSON_UNQUOTE(JSON_EXTRACT(payload,'$.manual_complete.state')),
		JSON_UNQUOTE(JSON_EXTRACT(payload,'$.manual_complete.prev_error')) FROM job_runs WHERE id = ?`, id).Scan(&status, &errMsg, &state, &prev); err != nil {
		t.Fatal(err)
	}
	if status != "running" || errMsg != "" || state != mcRunning || prev != "repair budget spent" {
		t.Fatalf("status %q error %q state %q prev %q", status, errMsg, state, prev)
	}
	// The record is in memory, so later updates persist.
	r.jobs.mu.RLock()
	_, inMem := r.jobs.jobs[id]
	r.jobs.mu.RUnlock()
	if !inMem {
		t.Fatal("the job was not loaded into memory")
	}
	// A failure restores failed with the previous error and keeps the result.
	r.finishJob(id, jobStatusFailed, prev, r.jobResultCopy(id))
	if err := d.QueryRow(ctx, `SELECT status, COALESCE(error,'') FROM job_runs WHERE id = ?`, id).Scan(&status, &errMsg); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || errMsg != "repair budget spent" {
		t.Fatalf("after failure: %q %q", status, errMsg)
	}
	// A second press while another job of the case runs is refused.
	must(t, d, `INSERT INTO job_runs (id, type, status, payload, created_at) VALUES ('j-run','case_create','queued','{"product_id":1,"case_code":"TC-AUTH-001"}',NOW())`)
	if ref := r.startManualComplete(ctx, d, id, "qa.user"); ref == nil || ref.code != "case_busy" {
		t.Fatalf("busy: %+v", ref)
	}
}

// The job detail exposes manual_complete for a case_create job.
func TestJobDetailManualComplete(t *testing.T) {
	r, _, id := mcFixture(t)
	w := httptest.NewRecorder()
	r.handleGetJob(w, httptest.NewRequest(http.MethodGet, "/api/jobs/"+id, nil), id)
	if body := w.Body.String(); !strings.Contains(body, `"manual_complete":{"allowed":true}`) {
		t.Fatalf("body %s", body)
	}
}
