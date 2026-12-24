package caseauto

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// CASE_AUTO_PR.md: with AutoPR the job never opens an approval or a GAOS Inbox item; it commits,
// pushes and opens the PR as soon as the spec passes, and records an auto-pr answer that the
// auto-merge refuses.
func TestAutoPRSkipsApproval(t *testing.T) {
	r := newRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	r.m.AutoPR = true
	job := testJob()
	job.GaosProductID = "p-6"
	out, err := r.m.Run(context.Background(), job)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if out.PRURL == "" || !r.repo.pushed || r.repo.prs != 1 || len(r.repo.committed) != 1 {
		t.Fatalf("out %+v repo %+v", out, r.repo)
	}
	if len(r.ap.rows) != 0 || len(r.in.created) != 0 {
		t.Fatalf("an approval was opened: rows %v inbox %v", r.ap.rows, r.in.created)
	}
	all := r.ev.all()
	if strings.Contains(all, "/approval:") {
		t.Errorf("approval step ran:\n%s", all)
	}
	if !strings.Contains(all, "approved by auto PR; committing and pushing") {
		t.Errorf("push event lacks the auto PR source:\n%s", all)
	}
}

func TestAutoPRResumeClosesOpenApproval(t *testing.T) {
	r := newRig(nil, nil)
	r.m.AutoPR = true
	r.repo.files[specPath] = goodSpec("")
	r.ap.rows["qa-job-1-pr"] = &Approval{ExternalID: "qa-job-1-pr", Status: ApprovalOpen}
	job := testJob()
	job.SpecPath = specPath
	out, err := r.m.Resume(context.Background(), job)
	if err != nil || out.PRURL == "" {
		t.Fatalf("%+v %v\n%s", out, err, r.ev.all())
	}
	if st := r.ap.rows["qa-job-1-pr"].Status; st != ApprovalApproved {
		t.Fatalf("open approval left %q", st)
	}
	if r.ap.gets["qa-job-1-pr"] != 0 {
		t.Error("resume waited on the approval")
	}
}

func TestV2AutoPRSkipsApproval(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	r.m.AutoPR = true
	r.ap.onGet = nil
	out, err := r.m.Run(context.Background(), v2Job())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if out.PRURL == "" {
		t.Fatalf("%+v", out)
	}
	all := r.ev.all()
	if strings.Contains(all, "/approval:") || len(r.ap.rows) != 0 {
		t.Fatalf("approval ran:\n%s", all)
	}
	for _, want := range []string{"/catalog:", "/push:", "/pr:", "/done:"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %s in\n%s", want, all)
		}
	}
}

func TestReviewNote(t *testing.T) {
	if !strings.Contains(reviewNote(autoApproval("j")), "no person has reviewed it yet") {
		t.Error("auto PR body claims a review")
	}
	if !strings.Contains(reviewNote(&Approval{Source: SourceJobPage}), "reviewed by a human") {
		t.Error("approved PR body lost its review note")
	}
	if strings.HasPrefix(autoApproval("j").Source, "qa-tool:") {
		t.Error("auto PR source would pass the auto-merge gate")
	}
}

// draftRepo is fakeRepo with PRDrafter.
type draftRepo struct {
	*fakeRepo
	drafts   []string
	readied  []string
	comments []string
}

func (d *draftRepo) OpenDraftPR(_ context.Context, _ Workspace, title, body string) (string, error) {
	d.drafts = append(d.drafts, title+"|"+body)
	return "https://github.com/o/r/pull/8", nil
}
func (d *draftRepo) ReadyPR(_ context.Context, _ Workspace, url, title, body string) error {
	d.readied = append(d.readied, url+"|"+title+"|"+body)
	return nil
}
func (d *draftRepo) CommentPR(_ context.Context, _ Workspace, url, body string) error {
	d.comments = append(d.comments, url+"|"+body)
	return nil
}

func newDraftRig(replies []string, results []RunResult) (*rig, *draftRepo) {
	r := newRig(replies, results)
	d := &draftRepo{fakeRepo: r.repo}
	r.m.Repo = d
	r.m.AutoPR = true
	return r, d
}

// Every write is a checkpoint: commit + push; the first opens one draft PR, publish marks it ready.
func TestCheckpointsThroughRepairs(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec("")), reply(specPath, goodSpec("// fixed"))}, []RunResult{fail, pass})
	out, err := r.m.Run(context.Background(), testJob())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(r.repo.committed) != 2 || !strings.HasPrefix(r.repo.committed[0], "test(TC-PATREG-020): checkpoint 1 (generate, round 1)") ||
		!strings.HasPrefix(r.repo.committed[1], "test(TC-PATREG-020): checkpoint 2 (repair, round 2)") {
		t.Fatalf("commits %v", r.repo.committed)
	}
	if len(d.drafts) != 1 || r.repo.prs != 0 {
		t.Fatalf("drafts %d normal PRs %d", len(d.drafts), r.repo.prs)
	}
	if out.PRURL != "https://github.com/o/r/pull/8" || r.st.kv["pr_url"] != out.PRURL || r.st.kv["draft_pr_url"] != out.PRURL {
		t.Fatalf("out %+v state %v", out, r.st.kv)
	}
	if len(d.readied) != 1 || !strings.Contains(d.readied[0], "no person has reviewed it yet") || !strings.Contains(d.readied[0], "automate ") {
		t.Fatalf("ready %v", d.readied)
	}
	all := r.ev.all()
	// The first checkpoint is pushed before the first run.
	if i, j := strings.Index(all, "checkpoint 1 (generate, round 1): committed and pushed"), strings.Index(all, "/run: running"); i < 0 || j < 0 || i > j {
		t.Errorf("checkpoint not before the run:\n%s", all)
	}
	// CASE_AUTO_PR.md §3.2: the ready title and one ready comment.
	if !strings.Contains(d.readied[0], "|[READY] test(TC-PATREG-020): automate ") {
		t.Errorf("ready title %v", d.readied)
	}
	if !strings.Contains(all, "draft pull request opened: https://github.com/o/r/pull/8") || len(d.comments) != 1 || !strings.Contains(d.comments[0], "siap di-review") {
		t.Errorf("events/comments:\n%s\n%v", all, d.comments)
	}
}

// A failure after a checkpoint leaves the draft PR with the reason as a comment.
func TestCheckpointFailureComments(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec(""))}, []RunResult{fail, fail, fail, fail})
	r.m.MaxRepairs = 0
	if _, err := r.m.Run(context.Background(), testJob()); err == nil {
		t.Fatal("expected failure")
	}
	if len(d.drafts) != 1 || len(d.comments) != 1 || !strings.Contains(d.comments[0], "The QA automation job failed") {
		t.Fatalf("drafts %v comments %v", d.drafts, d.comments)
	}
	if strings.Contains(d.comments[0], "topsecretvalue") {
		t.Error("comment not redacted")
	}
	if _, ok := r.st.kv["pr_url"]; ok && r.st.kv["pr_url"] != "" {
		t.Errorf("pr_url set on a failed job: %v", r.st.kv["pr_url"])
	}
}

// An LLM failure before any write pushes nothing and opens no PR.
func TestNoCheckpointBeforeWrite(t *testing.T) {
	r, d := newDraftRig(nil, nil)
	r.llm.err = context.DeadlineExceeded
	if _, err := r.m.Run(context.Background(), testJob()); err == nil {
		t.Fatal("expected failure")
	}
	if r.repo.pushed || len(r.repo.committed) != 0 || len(d.drafts) != 0 || len(d.comments) != 0 {
		t.Fatalf("side effects: %+v drafts %v", r.repo, d.drafts)
	}
}

func TestV2CheckpointsPerWrite(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	r.m.AutoPR = true
	r.ap.onGet = nil
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	// slice write, spec write, catalog write: three checkpoints; publish has nothing new.
	if len(r.repo.commits) != 3 {
		t.Fatalf("commits %v\n%s", r.repo.commits, r.ev.all())
	}
	if last := r.repo.commits[2]; len(last) < 2 || !strings.HasPrefix(last[len(last)-1], "docs/test-catalog/") {
		t.Errorf("catalog checkpoint %v", last)
	}
	if n := len(r.repo.prBodies); n != 1 || !strings.Contains(r.repo.prBodies[0], "Work in progress") {
		t.Fatalf("PRs %d %v", n, r.repo.prBodies)
	}
}

// rebaseRepo is draftRepo with BaseRebaser (CASE_AUTO_PR.md §3.3).
type rebaseRepo struct {
	*draftRepo
	rebases int
	readyAt int // len(readied) when RebaseOnBase ran
	rewrote bool
	err     error
}

func (b *rebaseRepo) RebaseOnBase(_ context.Context, _ Workspace) (bool, error) {
	b.rebases++
	b.readyAt = len(b.readied)
	return b.rewrote, b.err
}

// The branch is rebased onto origin/<base> and force-pushed before the pull request is marked ready.
func TestRebaseBeforeReady(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	b := &rebaseRepo{draftRepo: d, rewrote: true}
	r.m.Repo = b
	if _, err := r.m.Run(context.Background(), testJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if b.rebases != 1 || b.readyAt != 0 || len(d.readied) != 1 {
		t.Fatalf("rebases %d readyAt %d readied %d", b.rebases, b.readyAt, len(d.readied))
	}
	if all := r.ev.all(); !strings.Contains(all, "and force-pushed") {
		t.Errorf("no force-push event:\n%s", all)
	}
	if r.st.kv["pr_state"] == PRStateDraft {
		t.Errorf("pr_state %v", r.st.kv["pr_state"])
	}
}

// A failed rebase (conflict) keeps the pull request a draft: ReadyPR is never called.
func TestRebaseFailureStaysDraft(t *testing.T) {
	r, d := newDraftRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	b := &rebaseRepo{draftRepo: d, err: errors.New("the job's commits conflict with origin/staging")}
	r.m.Repo = b
	_, _ = r.m.Run(context.Background(), testJob())
	if b.rebases != 1 || len(d.readied) != 0 {
		t.Fatalf("rebases %d readied %v", b.rebases, d.readied)
	}
	if r.st.kv["pr_state"] != PRStateDraft {
		t.Errorf("pr_state %v", r.st.kv["pr_state"])
	}
	if all := r.ev.all(); !strings.Contains(all, "stays a draft") {
		t.Errorf("no draft warning:\n%s", all)
	}
}
