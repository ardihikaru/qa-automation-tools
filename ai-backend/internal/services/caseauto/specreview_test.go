package caseauto

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// policySpecPath is the case spec in its feature folder, as a job with a policy must write it.
const policySpecPath = "tests/web/" + v2App + "/registration/TC-PATREG-020.spec.ts"

const policySHA = "3333333333333333333333333333333333333333"

// policyRig is a v2 rig whose manifest names a coding policy.
func policyRig(t *testing.T, index string, replies []string, results []RunResult) (*v2rig, Job) {
	r := newV2Rig(t, replies, results)
	man := strings.Replace(v2Manifest, `"frontend": "fe-repo"}`, `"frontend": "fe-repo", "policy": "policy-repo"}`, 1)
	man = strings.Replace(man, `"pr_template": ""`, `"coding_policy": "policy:policies/index.json", "pr_template": ".qa-tool/pr.md"`, 1)
	files := map[string]string{ManifestPath: man, "src/web/sutfe/sutfe.app.ts": "export const app = 1;\n",
		".qa-tool/pr.md": "# {{case_code}}\n{{files}}\n{{evidence}}\n{{policy}}\n{{review}}\n{{reviewer_notes}}\n{{not_verified}}\n{{typo}}\n"}
	writeTree(t, r.repo.dir, files)
	for k, c := range files {
		r.repo.base[k] = c
	}
	dir := t.TempDir()
	if index != "" {
		writeTree(t, dir, map[string]string{"policies/index.json": index})
	}
	r.repo.roDirs["policy"] = dir
	j := v2Job()
	j.ProductRepos = append(j.ProductRepos, "policy-repo")
	return r, j
}

func policyWebSpec(extra string) string {
	return "import { test } from '@fixtures';\nimport { RegistrationPage } from '@web/sutfe/registration.page';\n" +
		"test.describe('sutfe · registration', () => {\ntest('" + code + " check-in writes the registration number', async ({ page }) => {\n  const reg = new RegistrationPage(page);\n  await reg.open();\n  await reg.checkIn();\n" + extra + "});\n});\n"
}

func policyReview(status string, fs ...Finding) string {
	if fs == nil {
		fs = []Finding{}
	}
	j, _ := json.Marshal(map[string]interface{}{"status": status, "findings": fs, "blocked_reason": ""})
	return "REVIEW:\n```json\n" + string(j) + "\n```\n"
}

func sliceApproved() []string {
	return []string{sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), policyReview(StatusApproved)}
}

func TestV2PolicyReachesEveryRole(t *testing.T) {
	r, j := policyRig(t, testPolicy, append(sliceApproved(), reply(policySpecPath, policyWebSpec("")), policyReview(StatusApproved)), []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), j); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(r.llm.calls) != 4 {
		t.Fatalf("%d calls: %v", len(r.llm.calls), r.refs())
	}
	for i, want := range []string{"PO-BLOCKER-SUMMARY", "PO-BLOCKER-SUMMARY", "SPEC-BLOCKER-SUMMARY", "SPEC-BLOCKER-SUMMARY"} {
		p := r.llm.calls[i][0].Content
		if !strings.Contains(p, want) || !strings.Contains(p, "EVERYWHERE-SUMMARY") {
			t.Errorf("call %d has no %s", i, want)
		}
		for _, no := range []string{"RETIRED-SUMMARY", "OTHER-REPO-SUMMARY", "GQL-SUMMARY", "hunter2"} {
			if strings.Contains(p, no) {
				t.Errorf("call %d holds %s", i, no)
			}
		}
	}
	if ref := r.refs()[3]; !strings.HasSuffix(ref, ":spec-reviewer-1") {
		t.Errorf("spec review conversation %q", ref)
	}
	if p := r.llm.calls[3][0].Content; !strings.Contains(p, "FILE UNDER REVIEW automation:"+policySpecPath) || !strings.Contains(p, "SPEC-RULES-MARKER") {
		t.Error("the spec reviewer did not get the spec and the spec rules")
	}
	rec := r.st.kv["coding_policy"].(PolicyRecord)
	if rec.Repo != "policy-repo" || rec.Path != "policies/index.json" || !shaRe.MatchString(rec.SHA) || rec.Rules != 6 {
		t.Errorf("%+v", rec)
	}
	body := r.repo.prBodies[0]
	for _, want := range []string{"# " + code, "`" + policySpecPath + "` (baru, spec / helper)", rec.SHA, "Review spec terhadap coding policy: APPROVED", "--repeat-each=3", "TEST_ENV=local"} {
		if !strings.Contains(body, want) {
			t.Errorf("the PR body has no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "{{") || strings.Contains(body, "Lulus 3 kali") {
		t.Errorf("body:\n%s", body)
	}
	if !strings.Contains(r.ev.all(), "unknown slots, left empty: typo") {
		t.Error("an unknown slot was not reported")
	}
}

func TestV2PolicyConfiguredButUnusable(t *testing.T) {
	for name, tc := range map[string]struct{ index, want string }{
		"missing":  {"", "cannot read the coding policy policy:policies/index.json"},
		"empty":    {`{"policies":[]}`, "no active policy"},
		"no scope": {`{"policies":[{"id":"ZZ-1","title":"a","summary":"b","scope":["other-repo/**"]}]}`, "has no rule for"},
	} {
		r, j := policyRig(t, tc.index, nil, nil)
		if _, err := r.m.Run(context.Background(), j); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if len(r.llm.calls) != 0 {
			t.Errorf("%s: the LLM was called", name)
		}
	}
}

func TestV2SpecReviewChangesAreFixedAndReviewedAgain(t *testing.T) {
	r, j := policyRig(t, testPolicy, append(sliceApproved(),
		reply(policySpecPath, policyWebSpec("")),
		policyReview(StatusChangesRequired, Finding{File: policySpecPath, Line: 3, Policy: "ZZ-777", Rule: "no assertion", Fix: "assert the number"}),
		reply(policySpecPath, policyWebSpec("  await reg.open();\n")),
		policyReview(StatusApproved),
		// The run fails: the repaired spec is another content, so it is reviewed again.
		reply(policySpecPath, policyWebSpec("  await reg.checkIn();\n")),
		policyReview(StatusApproved)), []RunResult{flaky(), passedN(3)})
	if _, err := r.m.Run(context.Background(), j); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if n := len(r.llm.calls); n != 8 {
		t.Fatalf("%d calls", n)
	}
	fb := r.llm.calls[4]
	if last := fb[len(fb)-1].Content; !strings.Contains(last, "assert the number") || strings.Contains(last, "ZZ-777") {
		t.Errorf("feedback: %s", last)
	}
	if !strings.Contains(r.llm.calls[5][0].Content, "The previous review of this spec asked for these changes") {
		t.Error("the second review does not know the first one's findings")
	}
	all := r.ev.all()
	if !strings.Contains(all, "removed: ZZ-777") || !strings.Contains(all, PrefixReviewChanges) {
		t.Errorf("events:\n%s", all)
	}
	rec := r.st.kv["spec_review"].(*SpecReviewRecord)
	if rec.Status != StatusApproved || rec.Changes != 1 || rec.Digest == "" {
		t.Errorf("%+v", rec)
	}
}

func TestV2SpecReviewDoesNotConverge(t *testing.T) {
	replies := sliceApproved()
	for i := 0; i < 4; i++ {
		replies = append(replies, reply(policySpecPath, policyWebSpec(strings.Repeat("  await reg.open();\n", i))),
			policyReview(StatusChangesRequired, Finding{File: policySpecPath, Policy: "ZZ-101", Rule: "no assertion", Fix: "assert something real"}))
	}
	r, j := policyRig(t, testPolicy, replies, nil)
	_, err := r.m.Run(context.Background(), j)
	if err == nil || !strings.Contains(err.Error(), "the spec review did not converge: ") || !strings.Contains(err.Error(), "ZZ-101") || !strings.Contains(err.Error(), "assert something real") {
		t.Fatalf("%v", err)
	}
	if len(r.ex.reqs) != 0 || len(r.repo.prBodies) != 0 {
		t.Error("an unapproved spec was run or published")
	}
}

func TestV2PolicyGateRefusesTheReply(t *testing.T) {
	r, j := policyRig(t, testPolicy, append(sliceApproved(),
		reply(policySpecPath, policyWebSpec("  const a: any = 1;\n")), reply(policySpecPath, policyWebSpec("")), policyReview(StatusApproved)), []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), j); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if !strings.Contains(r.ev.all(), "uses the type any") {
		t.Error("the gate did not refuse the reply")
	}
}

// A resumed job accepts the files on disk only when they are the approved ones.
func TestV2ResumeChecksTheSpecReview(t *testing.T) {
	for _, same := range []bool{true, false} {
		var replies []string
		if !same {
			replies = []string{policyReview(StatusApproved)}
		}
		r, j := policyRig(t, testPolicy, replies, nil)
		rj := resumeJob([]JobFile{{Path: mPO, Role: RoleSlice}, {Path: policySpecPath, Role: RoleSpec}})
		rj.ProductRepos = j.ProductRepos
		rj.V2.ReadRoots = append(rj.V2.ReadRoots, ReadRootRecord{Repo: "policy", SHA: policySHA})
		spec := policyWebSpec("")
		writeTree(t, r.repo.dir, map[string]string{mPO: goodPO, policySpecPath: spec})
		digest := "stale"
		if same {
			digest = filesDigest([]string{policySpecPath}, func(string) ([]byte, error) { return []byte(spec), nil })
		}
		rj.V2.SpecReview = &SpecReviewRecord{Status: StatusApproved, Digest: digest}
		if _, err := r.m.Resume(context.Background(), rj); err != nil {
			t.Fatalf("same=%v: %v\n%s", same, err, r.ev.all())
		}
		if want := map[bool]int{true: 0, false: 1}[same]; len(r.llm.calls) != want {
			t.Errorf("same=%v: %d LLM calls, want %d", same, len(r.llm.calls), want)
		}
	}
}

func TestFillTemplateDoesNotExpandValues(t *testing.T) {
	out, unknown := fillTemplate("{{a}} {{ b }} {{c}} {{c}}", map[string]string{"a": "{{b}}", "b": "B"})
	if out != "{{b}} B  " || strings.Join(unknown, ",") != "c" {
		t.Errorf("%q %v", out, unknown)
	}
}

// A web spec goes into its feature folder, and a later reply cannot move it.
func TestCaseSpecPathWithPolicy(t *testing.T) {
	g := GuardScope{Code: code, Lane: LaneWeb, App: v2App}
	check := func(p, at string, ix *PolicyIndex) error {
		return CheckReply([]GeneratedFile{{Path: p, Content: policyWebSpec("")}}, WriteContext{Role: RoleSpec, Guard: g, Policy: ix, SpecPath: at,
			Imports: func(string, string) map[string]bool { return map[string]bool{"@web/sutfe/registration.page": true} }})
	}
	ix := testIndex(t)
	if err := check(policySpecPath, "", ix); err != nil {
		t.Error(err)
	}
	if err := check(v2SpecPath, "", ix); err == nil || !strings.Contains(err.Error(), "feature folder") {
		t.Errorf("a flat web spec: %v", err)
	}
	if err := check(v2SpecPath, "", nil); err != nil {
		t.Errorf("without a policy: %v", err)
	}
	if err := check(policySpecPath, v2SpecPath, ix); err == nil || !strings.Contains(err.Error(), "stays there") {
		t.Errorf("a moved spec: %v", err)
	}
	if err := check(v2SpecPath, v2SpecPath, ix); err != nil {
		t.Errorf("the spec of an earlier job: %v", err)
	}
}
