package caseauto

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The ways a job reaches the writer other than a fresh v2 create: an update (v1), a reused branch,
// and a checkout that disappears.

// v1OnV2Repo lets the v1 machine write into the temp checkout of fakeRepoV2.
type v1OnV2Repo struct{ *fakeRepoV2 }

func (r v1OnV2Repo) WriteFile(_ Workspace, rel string, data []byte) error {
	return os.WriteFile(filepath.Join(r.dir, filepath.FromSlash(rel)), data, 0o644)
}
func (r v1OnV2Repo) Commit(context.Context, Workspace, string, string) error { return nil }

func TestUpdateJobFollowsThePolicy(t *testing.T) {
	const path = "tests/web/sutfe/TC-PATREG-020.spec.ts"
	// The existing spec already breaks two gates: those lines are not the update's.
	old := "import { test } from '@playwright/test';\nimport {\n  env,\n} from '@config/env';\ntest('" + code + " a', async ({ page }) => {\n  const a: any = page;\n  await a.close();\n});\n"
	add := func(l string) string {
		return strings.Replace(old, "  await a.close();\n", "  await a.close();\n"+l, 1)
	}
	r, job := policyRig(t, testPolicy, []string{reply(path, add("  const b: any = 1;\n")), reply(path, add("  await page.title();\n"))}, []RunResult{pass})
	writeTree(t, r.repo.dir, map[string]string{path: old})
	r.m.Repo = v1OnV2Repo{r.repo}
	job.AgentVersion = 1
	job.SpecPath, job.UpdateNote = path, "cover the title"
	if _, err := r.m.Run(context.Background(), job); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	p := r.llm.calls[0][0].Content
	if !strings.Contains(p, "SPEC-BLOCKER-SUMMARY") || !strings.Contains(p, "the coding policy wins") || strings.Contains(p, "PO-BLOCKER-SUMMARY") {
		t.Error("the update prompt does not hold the rules of the spec")
	}
	if len(r.llm.calls) != 2 || !strings.Contains(r.ev.all(), path+":8: uses the type any") {
		t.Errorf("%d calls\n%s", len(r.llm.calls), r.ev.all())
	}
	if rec, _ := r.st.kv["coding_policy"].(PolicyRecord); rec.Rules != 6 || !shaRe.MatchString(rec.SHA) {
		t.Errorf("payload.coding_policy = %+v", r.st.kv["coding_policy"])
	}
	if r.repo.cleaned["policy"] != "policy-repo" {
		t.Error("the policy checkout was not removed")
	}
	if b := strings.Join(r.repo.prBodies, "\n"); !strings.Contains(b, "Coding policy: policy-repo policies/index.json") || !strings.Contains(b, "no independent review against the policy") {
		t.Errorf("the pull request does not say what was checked:\n%s", b)
	}
}

func TestUpdateJobFailsOnAnUnusablePolicy(t *testing.T) {
	const path = "tests/web/sutfe/TC-PATREG-020.spec.ts"
	r, job := policyRig(t, `{"policies":[]}`, nil, nil)
	writeTree(t, r.repo.dir, map[string]string{path: "x\n"})
	r.m.Repo = v1OnV2Repo{r.repo}
	job.AgentVersion = 1
	job.SpecPath, job.UpdateNote = path, "x"
	if _, err := r.m.Run(context.Background(), job); err == nil || !strings.Contains(err.Error(), "no active policy") || len(r.llm.calls) != 0 {
		t.Fatalf("%v, %d calls", err, len(r.llm.calls))
	}
}

// An earlier job's page object on the reused branch may be older than the policy: an audit-only
// slice may not wave it through.
func TestInheritedFilesAreGated(t *testing.T) {
	const left = "src/web/sutfe/left.page.ts"
	fixed := strings.Replace(goodPO, "RegistrationPage", "LeftPage", 1)
	r, job := policyRig(t, testPolicy, []string{
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO, left: fixed}),
		policyReview(StatusApproved), reply(policySpecPath, policyWebSpec("")), policyReview(StatusApproved)}, []RunResult{passedN(3)})
	writeTree(t, r.repo.dir, map[string]string{left: fixed + "export const x: any = 1;\n"})
	const legacy = "src/web/sutfe/legacy.page.ts"
	writeTree(t, r.repo.dir, map[string]string{legacy: "export const y: any = 1;\n"})
	r.m.Repo = &branchRepoV2{fakeRepoV2: r.repo, added: []string{left}, modified: []string{legacy}}
	r.m.AutoPR = true
	job.ReusePRURL = reusedPR
	if _, err := r.m.Run(context.Background(), job); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if !strings.Contains(r.ev.all(), "an earlier job left on this branch break the coding policy") {
		t.Errorf("the inherited file was not judged:\n%s", r.ev.all())
	}
	if strings.Contains(r.ev.all(), legacy+":1:") {
		t.Error("a file the earlier job only modified was judged whole")
	}
}

// A reviewer that can read nothing may still answer APPROVED: the job stops instead.
func TestVanishedCheckoutFailsTheJob(t *testing.T) {
	r, job := policyRig(t, testPolicy, nil, nil)
	v, err := r.m.newV2(job)
	if err != nil {
		t.Fatal(err)
	}
	if v.man, err = ParseManifest([]byte(v2Manifest)); err != nil {
		t.Fatal(err)
	}
	v.checkouts[RepoAutomation] = Checkout{Dir: filepath.Join(t.TempDir(), "gone")}
	r.llm.replies = []string{"NEED: automation:AGENTS.md\n", policyReview(StatusApproved)}
	rc := v.newConv(RoleReviewer, "reviewer-1")
	rc.add("user", "x", "prompt")
	if _, _, err := v.turn(context.Background(), rc, StepReview); err == nil || !strings.Contains(err.Error(), "the automation checkout of this job is gone") {
		t.Fatalf("%v", err)
	}
	if len(r.llm.calls) != 1 {
		t.Errorf("%d calls", len(r.llm.calls))
	}
}

func TestHostFixtureRulesWithPolicy(t *testing.T) {
	v := &v2{}
	if v.hostFixtureRules(specRulesV2) != specRulesV2 {
		t.Error("the rules changed without a policy")
	}
	v.policy = testIndex(t)
	if s := v.hostFixtureRules(specRulesV2); strings.Contains(s, specClientRule) || !strings.Contains(s, specClientPolicy) {
		t.Error("the spec rules still tell the role to construct a client")
	}
	if s := v.hostFixtureRules(apiSliceRules); strings.Contains(s, sliceClientRule) || !strings.Contains(s, sliceClientPolicy) {
		t.Error("the slice rules still call the host fixture not needed")
	}
}
