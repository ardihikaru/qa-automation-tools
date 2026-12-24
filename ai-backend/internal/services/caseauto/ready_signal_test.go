package caseauto

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// labelRepo is draftRepo with PRLabeler (CASE_AUTO_PR.md §3.2).
type labelRepo struct {
	*draftRepo
	readyErr  error
	labelErr  error
	labeled   []string
	assisted  []string
	unlabeled []string
	drafted   []string
	calls     []string // every PR operation, in order
}

func (l *labelRepo) ReadyPR(ctx context.Context, ws Workspace, url, title, body string) error {
	l.calls = append(l.calls, "ready")
	_ = l.draftRepo.ReadyPR(ctx, ws, url, title, body)
	return l.readyErr
}
func (l *labelRepo) CommentPR(ctx context.Context, ws Workspace, url, body string) error {
	l.calls = append(l.calls, "comment")
	return l.draftRepo.CommentPR(ctx, ws, url, body)
}
func (l *labelRepo) LabelPR(_ context.Context, _ Workspace, url, label string) error {
	l.calls = append(l.calls, "label")
	if l.labelErr != nil {
		return l.labelErr
	}
	if label == AssistedLabel { // on every pull request of a job; TestAssistedLabel checks it
		l.calls = l.calls[:len(l.calls)-1]
		l.assisted = append(l.assisted, url)
		return nil
	}
	l.labeled = append(l.labeled, url+"|"+label)
	return nil
}
func (l *labelRepo) UnlabelPR(_ context.Context, _ Workspace, url, label string) error {
	l.calls = append(l.calls, "unlabel")
	l.unlabeled = append(l.unlabeled, url+"|"+label)
	return nil
}
func (l *labelRepo) DraftPR(_ context.Context, _ Workspace, url, title string) error {
	l.calls = append(l.calls, "draft")
	l.drafted = append(l.drafted, url+"|"+title)
	return nil
}

func newLabelRig(replies []string, results []RunResult) (*rig, *labelRepo) {
	r, d := newDraftRig(replies, results)
	l := &labelRepo{draftRepo: d}
	r.m.Repo = l
	return r, l
}

func keyIndex(keys []string, k string) int { return slices.Index(keys, k) }

// A job that passes: pr_state ready, label, comment, all before pr_url.
func TestReadySignalsOnPublish(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	out, err := r.m.Run(context.Background(), testJob())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if r.st.kv["pr_state"] != PRStateReady {
		t.Fatalf("pr_state %v", r.st.kv["pr_state"])
	}
	if len(l.labeled) != 1 || l.labeled[0] != out.PRURL+"|"+ReadyLabel {
		t.Fatalf("labels %v", l.labeled)
	}
	if len(l.comments) != 1 || !strings.Contains(l.comments[0], "Test case **TC-PATREG-020** sudah dibuat") ||
		!strings.Contains(l.comments[0], "Run on staging:") || !strings.Contains(l.comments[0], "hapus prefix `[READY]`") {
		t.Fatalf("comments %v", l.comments)
	}
	if i := slices.Index(l.calls, "ready"); i < 0 || !slices.Equal(l.calls[i:], []string{"ready", "label", "comment"}) {
		t.Fatalf("order %v", l.calls)
	}
	// The orphan rule treats pr_url as completed: the state is written before it.
	keys := r.st.keys
	if s, u := keyIndex(keys, "pr_state"), keyIndex(keys, "pr_url"); s < 0 || u < 0 || s > u {
		t.Fatalf("payload order %v", keys)
	}
	if !strings.Contains(r.ev.all(), "label "+ReadyLabel+" added") {
		t.Errorf("no label event:\n%s", r.ev.all())
	}
}

// ReadyPR fails outright: the pull request stays a draft and gets no signal.
func TestReadySignalsSkippedWhenStillDraft(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	l.readyErr = errors.New("gh: boom")
	if _, err := r.m.Run(context.Background(), testJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if r.st.kv["pr_state"] != PRStateDraft || len(l.labeled) != 0 || len(l.comments) != 0 {
		t.Fatalf("state %v labels %v comments %v", r.st.kv["pr_state"], l.labeled, l.comments)
	}
	if !strings.Contains(r.ev.all(), "it stays a draft") {
		t.Errorf("no warn:\n%s", r.ev.all())
	}
}

// Ready but the edit failed: still ready, with a warn.
func TestReadySignalsEditAfterReady(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	l.readyErr = errors.Join(ErrEditAfterReady, errors.New("gh edit: boom"))
	if _, err := r.m.Run(context.Background(), testJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if r.st.kv["pr_state"] != PRStateReady || len(l.labeled) != 1 || len(l.comments) != 1 {
		t.Fatalf("state %v labels %v comments %v", r.st.kv["pr_state"], l.labeled, l.comments)
	}
	if !strings.Contains(r.ev.all(), "its title and body could not be updated") {
		t.Errorf("no warn:\n%s", r.ev.all())
	}
}

// Label failures are warnings; an unsupported host is silent; the job still passes.
func TestReadySignalsLabelFailure(t *testing.T) {
	for _, tc := range []struct {
		err  error
		warn bool
	}{{errors.New("gh: 403"), true}, {ErrPRNotSupported, false}} {
		r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
		l.labelErr = tc.err
		if _, err := r.m.Run(context.Background(), testJob()); err != nil {
			t.Fatalf("%v\n%s", err, r.ev.all())
		}
		if got := strings.Contains(r.ev.all(), "label could not be added"); got != tc.warn {
			t.Errorf("%v: warn %v\n%s", tc.err, got, r.ev.all())
		}
		if r.st.kv["pr_state"] != PRStateReady || len(l.comments) != 1 {
			t.Errorf("%v: state %v comments %v", tc.err, r.st.kv["pr_state"], l.comments)
		}
	}
}

// A reused pull request is turned back into a draft and unlabelled before any checkpoint.
func TestReusedPRResetThenReady(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	job := testJob()
	job.ReusePRURL = reusedPR
	if _, err := r.m.Run(context.Background(), job); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(l.drafted) != 1 || !strings.HasPrefix(l.drafted[0], reusedPR+"|test(TC-PATREG-020): automate ") {
		t.Fatalf("drafted %v", l.drafted)
	}
	if len(l.unlabeled) != 1 || l.unlabeled[0] != reusedPR+"|"+ReadyLabel {
		t.Fatalf("unlabeled %v", l.unlabeled)
	}
	if !slices.Equal(l.calls[:2], []string{"draft", "unlabel"}) {
		t.Fatalf("order %v", l.calls)
	}
	if r.st.kv["pr_state"] != PRStateReady || len(l.labeled) != 1 {
		t.Fatalf("state %v labels %v", r.st.kv["pr_state"], l.labeled)
	}
}

// A reused pull request of a job that fails keeps no ready signal.
func TestReusedPRFailureStaysDraft(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{fail, fail})
	r.m.MaxRepairs = 0
	job := testJob()
	job.ReusePRURL = reusedPR
	if _, err := r.m.Run(context.Background(), job); err == nil {
		t.Fatal("expected failure")
	}
	if r.st.kv["pr_state"] != PRStateDraft || len(l.labeled) != 0 || len(l.unlabeled) != 1 || len(l.drafted) != 1 {
		t.Fatalf("state %v labeled %v unlabeled %v drafted %v", r.st.kv["pr_state"], l.labeled, l.unlabeled, l.drafted)
	}
}

func TestReadyTitleOnce(t *testing.T) {
	if got := readyTitle("test(TC-A-001): automate x"); got != "[READY] test(TC-A-001): automate x" {
		t.Fatal(got)
	}
	if got := readyTitle("[READY] test(TC-A-001): automate x"); got != "[READY] test(TC-A-001): automate x" {
		t.Fatal(got)
	}
}

// v2 publish: a repo without PRDrafter/PRLabeler still records the ready state before pr_url.
func TestV2ReadyState(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if r.st.kv["pr_state"] != PRStateReady {
		t.Fatalf("pr_state %v", r.st.kv["pr_state"])
	}
	if s, u := keyIndex(r.st.keys, "pr_state"), keyIndex(r.st.keys, "pr_url"); s < 0 || s > u {
		t.Fatalf("payload order %v", r.st.keys)
	}
}

// The draft carries ai-assisted from the moment it is opened, and the ready pull request still does.
func TestAssistedLabel(t *testing.T) {
	r, l := newLabelRig([]string{reply(specPath, goodSpec(""))}, []RunResult{pass})
	out, err := r.m.Run(context.Background(), testJob())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.assisted, []string{out.PRURL, out.PRURL}) {
		t.Fatalf("%v", l.assisted)
	}
}
