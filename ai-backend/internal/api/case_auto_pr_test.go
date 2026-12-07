package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

func TestJobBranch(t *testing.T) {
	code := "TC-PATREG-020"
	cases := map[string]string{
		"qa-auto/tc-patreg-020-20261205020405": "qa-auto/tc-patreg-020-20261205020405",
		"qa-auto/tc-patreg-020":                "qa-auto/tc-patreg-020", // a job enqueued before CASE_AUTO_PR
		"":                                     "qa-auto/tc-patreg-020",
		"qa-auto/tc-other-001-1":               "qa-auto/tc-patreg-020", // another case's branch
		"main":                                 "qa-auto/tc-patreg-020",
	}
	for in, want := range cases {
		if got := jobBranch(map[string]interface{}{"branch": in}, code); got != want {
			t.Errorf("jobBranch(%q) = %q, want %q", in, got, want)
		}
	}
}

// CASE_AUTO_PR.md §3.1: a new create job continues the newest still-open pull request of an
// earlier job of the case; merged/closed ones, other cases and mismatched branches are skipped.
func TestAdoptOpenPR(t *testing.T) {
	r, addLevelCase := caseFixture(t, "https://github.com/o/mono")
	if !r.aiService.Configured() {
		t.Skip("the fake AI manager did not count as configured")
	}
	d := r.getDB()
	ctx := context.Background()
	addLevelCase("TC-AUTH-001", "WEB", `[]`)
	old := time.Now().UTC().Add(-time.Hour)
	ins := func(id, code, branch, prKey, url string, at time.Time) {
		p := fmt.Sprintf(`{"product_id":1,"case_code":%q,"branch":%q,%q:%q}`, code, branch, prKey, url)
		must(t, d, `INSERT INTO job_runs (id, type, status, payload, created_at, completed_at) VALUES (?,'case_create','failed',?,?,?)`, id, p, at, at)
	}
	ins("j-open", "TC-AUTH-001", "qa-auto/tc-auth-001-20261201000000", "draft_pr_url", "https://github.com/o/mono/pull/3", old)
	ins("j-merged", "TC-AUTH-001", "qa-auto/tc-auth-001-20261202000000", "pr_url", "https://github.com/o/mono/pull/4", old.Add(time.Minute))
	ins("j-other", "TC-AUTH-002", "qa-auto/tc-auth-002-20261203000000", "draft_pr_url", "https://github.com/o/mono/pull/5", old.Add(2*time.Minute))
	states := map[string]repopool.PRState{
		"https://github.com/o/mono/pull/3": {State: "OPEN", IsDraft: true, HeadRef: "qa-auto/tc-auth-001-20261201000000"},
		"https://github.com/o/mono/pull/4": {State: "MERGED", HeadRef: "qa-auto/tc-auth-001-20261202000000"},
		"https://github.com/o/mono/pull/5": {State: "OPEN", HeadRef: "qa-auto/tc-auth-002-20261203000000"},
	}
	var asked []string
	orig := prStatusOf
	prStatusOf = func(_ *Router, _ context.Context, _, u string) (repopool.PRState, error) {
		asked = append(asked, u)
		return states[u], nil
	}
	t.Cleanup(func() { prStatusOf = orig })

	res := r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-001", Action: "create-automation", TriggeredBy: "u1"})
	if res.Err != nil {
		t.Fatalf("%+v", res.Err)
	}
	rec, err := r.lookupJob(ctx, res.JobID)
	if err != nil || rec == nil {
		t.Fatalf("job: %v", err)
	}
	job, repo, err := r.caseJobFor(ctx, d, res.JobID, rec.Payload)
	if err != nil {
		t.Fatal(err)
	}
	r.adoptOpenPR(ctx, d, res.JobID, &job, repo)
	if job.Branch != "qa-auto/tc-auth-001-20261201000000" || job.ReusePRURL != "https://github.com/o/mono/pull/3" {
		t.Fatalf("job %q %q (asked %v)", job.Branch, job.ReusePRURL, asked)
	}
	for _, u := range asked {
		if strings.HasSuffix(u, "/pull/5") {
			t.Error("another case's pull request was considered")
		}
	}
	rec, _ = r.lookupJob(ctx, res.JobID)
	if rec.Payload["branch"] != job.Branch || rec.Payload["reuse_pr_url"] != job.ReusePRURL {
		t.Fatalf("payload %v", rec.Payload)
	}
	// A resumed job reads the reused pull request back from its payload.
	again, _, err := r.caseJobFor(ctx, d, res.JobID, rec.Payload)
	if err != nil || again.ReusePRURL != job.ReusePRURL || again.Branch != job.Branch {
		t.Fatalf("resume view %+v %v", again, err)
	}

	// Nothing open: the fresh branch stays.
	states["https://github.com/o/mono/pull/3"] = repopool.PRState{State: "CLOSED", HeadRef: "qa-auto/tc-auth-001-20261201000000"}
	fresh := caseauto.Job{ProductID: 1, Branch: "qa-auto/tc-auth-001-20261206000000", Case: caseauto.Case{Code: "TC-AUTH-001"}}
	r.adoptOpenPR(ctx, d, "j-new", &fresh, repo)
	if fresh.Branch != "qa-auto/tc-auth-001-20261206000000" || fresh.ReusePRURL != "" {
		t.Fatalf("closed pull request adopted: %+v", fresh)
	}
}
