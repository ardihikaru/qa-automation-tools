package caseauto

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reusedPR = "https://github.com/o/r/pull/5"

// CASE_AUTO_PR.md §3.1: a job that continues an earlier job's open pull request pushes its
// checkpoints onto it, opens no new pull request and publishes by editing it.
func TestReuseOpenPRNoNewPR(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	job := testJob()
	job.ReusePRURL = reusedPR
	out, err := r.m.Run(context.Background(), job)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(d.drafts) != 0 || r.repo.prs != 0 {
		t.Fatalf("a new pull request was opened: drafts %v PRs %d", d.drafts, r.repo.prs)
	}
	if !r.repo.pushed || len(r.repo.committed) != 1 {
		t.Fatalf("checkpoint not pushed: %+v", r.repo)
	}
	if out.PRURL != reusedPR || r.st.kv["pr_url"] != reusedPR || r.st.kv["draft_pr_url"] != reusedPR {
		t.Fatalf("out %+v state %v", out, r.st.kv)
	}
	if len(d.readied) != 1 || !strings.HasPrefix(d.readied[0], reusedPR+"|") {
		t.Fatalf("the reused pull request was not refreshed: %v", d.readied)
	}
	if !strings.Contains(r.ev.all(), "continuing the open pull request of an earlier job: "+reusedPR) {
		t.Errorf("no reuse event:\n%s", r.ev.all())
	}
}

// A failed job that continued a pull request comments the reason there.
func TestReuseOpenPRFailureComments(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec(""))}, []RunResult{fail, fail})
	r.m.MaxRepairs = 0
	job := testJob()
	job.ReusePRURL = reusedPR
	if _, err := r.m.Run(context.Background(), job); err == nil {
		t.Fatal("expected failure")
	}
	if len(d.drafts) != 0 || len(d.comments) != 1 || !strings.HasPrefix(d.comments[0], reusedPR+"|") {
		t.Fatalf("drafts %v comments %v", d.drafts, d.comments)
	}
}

// branchRepoV2 is fakeRepoV2 with BranchFiler: the reused branch already adds the earlier spec.
type branchRepoV2 struct {
	*fakeRepoV2
	added, modified []string
}

func (b *branchRepoV2) BranchAddedFiles(context.Context, Workspace) ([]string, error) {
	return b.added, nil
}

func (b *branchRepoV2) BranchModifiedFiles(context.Context, Workspace) ([]string, error) {
	return b.modified, nil
}

// The pull request body also lists what the earlier job left on the branch, once.
func TestPRBodyListsFilesOfTheEarlierJob(t *testing.T) {
	r := newV2Rig(t, nil, nil)
	r.m.Repo = &branchRepoV2{fakeRepoV2: r.repo, added: []string{v2SpecPath, "src/web/sutfe/a.page.ts"}, modified: []string{"src/web/sutfe/sutfe.app.ts", "docs/c.md"}}
	job := v2Job()
	job.ReusePRURL = reusedPR
	v := &v2{m: r.m, job: job, orig: map[string]origEntry{}, created: map[string]bool{}, epicFile: "docs/c.md",
		files: []JobFile{{Path: v2SpecPath, Role: RoleSpec}}}
	if err := v.adoptBranchFiles(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := v.slots(nil)["files"]
	for _, want := range []string{"`src/web/sutfe/a.page.ts` (baru, dari job sebelumnya", "`src/web/sutfe/sutfe.app.ts` (diubah, dari job sebelumnya"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing:\n%s", want, got)
		}
	}
	if strings.Count(got, v2SpecPath) != 1 || strings.Count(got, "docs/c.md") != 1 {
		t.Errorf("a file is listed twice:\n%s", got)
	}
	if v.created["src/web/sutfe/sutfe.app.ts"] {
		t.Error("a modified file became the job's own")
	}
}

// v2: the earlier job's spec is on the reused branch; the spec role may rewrite it (without the
// adoption it would be refused as an existing file the job did not create).
func TestV2ReuseOpenPRRewritesEarlierSpec(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	r.m.AutoPR = true
	r.ap.onGet = nil
	abs := filepath.Join(r.repo.dir, filepath.FromSlash(v2SpecPath))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(goodWebSpec()+"// earlier job\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.m.Repo = &branchRepoV2{fakeRepoV2: r.repo, added: []string{v2SpecPath}}
	job := v2Job()
	job.ReusePRURL = reusedPR
	out, err := r.m.Run(context.Background(), job)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if out.PRURL != reusedPR || len(r.repo.prBodies) != 0 {
		t.Fatalf("out %+v new PR bodies %v", out, r.repo.prBodies)
	}
	if !strings.Contains(r.ev.all(), "the reused branch already adds 1 file(s)") {
		t.Errorf("no adoption event:\n%s", r.ev.all())
	}
}
