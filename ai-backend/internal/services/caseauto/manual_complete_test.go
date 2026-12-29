package caseauto

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// draftURL is the draft pull request every Set Complete test completes.
const draftURL = "https://github.com/o/r/pull/8"

// cleanGit is a rebaser whose rebase has no conflict; rewrote says whether it pushed.
type cleanGit struct {
	// rewrote is what RebaseOnBase answers.
	rewrote bool
	// err is the error RebaseOnBase answers (nil = success).
	err error
	// calls counts the rebases.
	calls int
}

// RebaseOnBase answers the configured outcome.
func (g *cleanGit) RebaseOnBase(context.Context, Workspace) (bool, error) {
	g.calls++
	return g.rewrote, g.err
}

// HeadSHA answers the rebased head.
func (g *cleanGit) HeadSHA(context.Context, Workspace) (string, error) { return rebasedSHA, nil }

// cleanRepo is a draft repo with a conflict-free rebaser.
type cleanRepo struct {
	*draftRepo
	*cleanGit
}

// failReadyRepo is a clean repo whose ReadyPR fails.
type failReadyRepo struct{ *cleanRepo }

// ReadyPR always fails.
func (f *failReadyRepo) ReadyPR(context.Context, Workspace, string, string, string) error {
	return errors.New("gh refused")
}

// manualJob is testJob with the draft pull request and the spec of a failed job.
func manualJob() Job {
	j := testJob()
	j.ReusePRURL, j.SpecPath = draftURL, specPath
	return j
}

// manualIn is the Set Complete input: the spec is the branch's only file, the last run failed.
func manualIn() ManualComplete {
	return ManualComplete{By: "qa.user", At: time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC),
		LastRun: ManualRun{Passed: 2, Failed: 1}, BranchFiles: []string{specPath}}
}

// newManualRig is a rig whose repo is a draft repo; the caller sets m.Repo.
func newManualRig(replies []string) (*rig, *draftRepo) {
	return newDraftRig(replies, nil)
}

// A clean rebase: ready title, manual body, manual comment, pr_state ready, no draft reset.
func TestCompleteManuallyCleanRebase(t *testing.T) {
	r, d := newManualRig(nil)
	g := &cleanGit{rewrote: true}
	r.m.Repo = &cleanRepo{draftRepo: d, cleanGit: g}
	url, sha, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Dir: "/wt", Branch: "qa-auto/tc-patreg-020", Base: "main"}, manualIn())
	if err != nil || url != draftURL || sha != rebasedSHA {
		t.Fatalf("url %q sha %q err %v\n%s", url, sha, err, r.ev.all())
	}
	if g.calls != 1 || len(d.readied) != 1 {
		t.Fatalf("rebases %d readied %v", g.calls, d.readied)
	}
	// The title carries the ready prefix; the body says it was completed by hand.
	for _, want := range []string{"|" + ReadyTitlePrefix + "test(", "complete secara manual", "qa.user", "2 passed, 1 failed, 0 skipped (tidak lulus)", specPath} {
		if !strings.Contains(d.readied[0], want) {
			t.Errorf("ready call lacks %q: %s", want, d.readied[0])
		}
	}
	if r.st.kv["pr_state"] != PRStateReady {
		t.Errorf("pr_state %v", r.st.kv["pr_state"])
	}
	// Exactly one comment: the manual ready comment.
	if len(d.comments) != 1 || !strings.Contains(d.comments[0], "ditandai complete secara manual oleh qa.user") {
		t.Errorf("comments %v", d.comments)
	}
	// No draft reset event and no LLM call.
	if all := r.ev.all(); strings.Contains(all, "continuing the open pull request") || len(r.llm.calls) != 0 {
		t.Errorf("events:\n%s\nllm calls %d", all, len(r.llm.calls))
	}
}

// Already on the base: nothing pushed, still ready.
func TestCompleteManuallyAlreadyOnBase(t *testing.T) {
	r, d := newManualRig(nil)
	r.m.Repo = &cleanRepo{draftRepo: d, cleanGit: &cleanGit{}}
	if _, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn()); err != nil {
		t.Fatal(err)
	}
	if len(d.readied) != 1 || r.st.kv["pr_state"] != PRStateReady {
		t.Fatalf("readied %v state %v", d.readied, r.st.kv["pr_state"])
	}
}

// A conflict resolved on round 1: no executor run, force-pushed, the no-rerun note in the body.
func TestCompleteManuallyConflictResolvedWithoutRun(t *testing.T) {
	r, d := newManualRig([]string{reply(specPath, merged)})
	r.repo.files[specPath] = goodSpec("")
	g := &conflictGit{conflicts: specConflict(), read: func(rel string) string { return r.repo.files[rel] },
		write: func(rel, c string) { r.repo.files[rel] = c }}
	r.m.Repo = &conflictRepo{draftRepo: d, conflictGit: g}
	_, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(r.ex.reqs) != 0 || g.pushes != 1 || len(d.readied) != 1 {
		t.Fatalf("runs %d pushes %d readied %v", len(r.ex.reqs), g.pushes, d.readied)
	}
	if !strings.Contains(d.readied[0], "not run on staging (completed by hand)") {
		t.Errorf("body lacks the no-rerun note: %s", d.readied[0])
	}
	if _, ok := r.st.kv["report"]; ok {
		t.Error("the report was changed without a run")
	}
	rec, _ := r.st.kv["rebase_conflict"].(conflictRecord)
	if rec.Outcome != "resolved" || rec.Run != nil {
		t.Errorf("record %+v", rec)
	}
	// The squashed commit carries the final title.
	if !strings.HasPrefix(g.message, "test(") {
		t.Errorf("squash message %q", g.message)
	}
}

// Give-up: an error, the draft stays, exactly one comment (the manual give-up text).
func TestCompleteManuallyConflictGiveUp(t *testing.T) {
	r, d := newManualRig([]string{"no files here", "still nothing"})
	r.repo.files[specPath] = goodSpec("")
	g := &conflictGit{conflicts: specConflict(), read: func(rel string) string { return r.repo.files[rel] },
		write: func(rel, c string) { r.repo.files[rel] = c }}
	r.m.Repo = &conflictRepo{draftRepo: d, conflictGit: g}
	_, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn())
	if err == nil {
		t.Fatal("a give-up must fail Set Complete")
	}
	if len(d.readied) != 0 || r.st.kv["pr_state"] != PRStateDraft || g.pushes != 0 {
		t.Fatalf("readied %v state %v pushes %d", d.readied, r.st.kv["pr_state"], g.pushes)
	}
	if len(d.comments) != 1 || !strings.Contains(d.comments[0], "Set Complete tidak bisa menyelesaikan conflict") {
		t.Errorf("comments %v", d.comments)
	}
}

// A conflicted file outside the branch's files gives up with no LLM call.
func TestCompleteManuallyForeignConflictNoLLM(t *testing.T) {
	r, d := newManualRig([]string{reply(specPath, merged)})
	g := &conflictGit{conflicts: []ConflictFile{{Path: "src/pages/other.page.ts", Upstream: []byte("a\n"), Job: []byte("b\n")}},
		read: func(rel string) string { return r.repo.files[rel] }, write: func(rel, c string) { r.repo.files[rel] = c }}
	r.m.Repo = &conflictRepo{draftRepo: d, conflictGit: g}
	if _, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn()); err == nil {
		t.Fatal("want an error")
	}
	if len(r.llm.calls) != 0 {
		t.Errorf("LLM called %d times", len(r.llm.calls))
	}
	if len(d.comments) != 1 || !strings.Contains(d.comments[0], "not a file of the job's branch") {
		t.Errorf("comments %v", d.comments)
	}
}

// A ReadyPR failure: an error, the draft stays, one comment with the reason.
func TestCompleteManuallyReadyFails(t *testing.T) {
	r, d := newManualRig(nil)
	r.m.Repo = &failReadyRepo{&cleanRepo{draftRepo: d, cleanGit: &cleanGit{rewrote: true}}}
	_, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn())
	if err == nil || !strings.Contains(err.Error(), "could not be marked ready") {
		t.Fatalf("err %v", err)
	}
	if r.st.kv["pr_state"] != PRStateDraft {
		t.Errorf("pr_state %v", r.st.kv["pr_state"])
	}
	if len(d.comments) != 1 || !strings.Contains(d.comments[0], "Set Complete gagal") {
		t.Errorf("comments %v", d.comments)
	}
}

// A rebase error that is not a conflict: an error and one comment.
func TestCompleteManuallyRebaseError(t *testing.T) {
	r, d := newManualRig(nil)
	r.m.Repo = &cleanRepo{draftRepo: d, cleanGit: &cleanGit{err: errors.New("fetch failed")}}
	if _, _, err := r.m.CompleteManually(context.Background(), manualJob(), Workspace{Base: "main"}, manualIn()); err == nil || !strings.Contains(err.Error(), "fetch failed") {
		t.Fatalf("err %v", err)
	}
	if len(d.readied) != 0 || len(d.comments) != 1 {
		t.Errorf("readied %v comments %v", d.readied, d.comments)
	}
}

// No draft pull request: refused before any git call.
func TestCompleteManuallyNeedsDraft(t *testing.T) {
	r, d := newManualRig(nil)
	g := &cleanGit{}
	r.m.Repo = &cleanRepo{draftRepo: d, cleanGit: g}
	j := manualJob()
	j.ReusePRURL = ""
	if _, _, err := r.m.CompleteManually(context.Background(), j, Workspace{}, manualIn()); err == nil || g.calls != 0 {
		t.Fatalf("err %v rebases %d", err, g.calls)
	}
}
