package caseauto

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// conflictGit plays the repo side of ResolveRebase: write the merge, verify, push; or restore.
type conflictGit struct {
	conflicts []ConflictFile
	read      func(rel string) string
	write     func(rel, content string)
	rebaseErr error // what RebaseOnBase answers (default ErrRebaseConflict)
	attempts  int
	pushes    int
	message   string
}

func (g *conflictGit) RebaseOnBase(context.Context, Workspace) (bool, error) {
	if g.rebaseErr != nil {
		return false, g.rebaseErr
	}
	return false, fmt.Errorf("%w: origin/main", ErrRebaseConflict)
}

func (g *conflictGit) ResolveRebase(ctx context.Context, _ Workspace, message string, resolve ResolveFunc, verify func(context.Context) error) (bool, error) {
	g.attempts++
	g.message = message
	merged, err := resolve(ctx, g.conflicts)
	if err != nil {
		return false, err
	}
	before := map[string]string{}
	for rel, data := range merged {
		before[rel] = g.read(rel)
		g.write(rel, string(data))
	}
	if err := verify(ctx); err != nil {
		for rel, data := range before {
			g.write(rel, data)
		}
		return false, err
	}
	g.pushes++
	return true, nil
}

func (g *conflictGit) HeadSHA(context.Context, Workspace) (string, error) {
	if g.pushes > 0 {
		return rebasedSHA, nil
	}
	return pushedSHA, nil
}

type conflictRepo struct {
	*draftRepo
	*conflictGit
}

func specConflict() []ConflictFile {
	return []ConflictFile{{Path: specPath, Upstream: []byte(goodSpec("  // base\n")), Job: []byte(goodSpec(""))}}
}

// newConflictRig is a v1 job whose rebase before ready conflicts in its spec.
func newConflictRig(replies []string, results []RunResult) (*rig, *conflictRepo) {
	r, d := newDraftRig(append([]string{reply(specPath, goodSpec(""))}, replies...), append([]RunResult{pass}, results...))
	g := &conflictGit{conflicts: specConflict(), read: func(rel string) string { return r.repo.files[rel] },
		write: func(rel, c string) { r.repo.files[rel] = c }}
	c := &conflictRepo{draftRepo: d, conflictGit: g}
	r.m.Repo = c
	return r, c
}

var merged = goodSpec("  // base and job\n")

func runConflict(t *testing.T, r *rig) {
	t.Helper()
	out, err := r.m.Run(context.Background(), testJob())
	if err != nil || out.PRURL == "" { // a conflict never fails the job
		t.Fatalf("%+v %v\n%s", out, err, r.ev.all())
	}
}

func wantGaveUp(t *testing.T, r *rig, c *conflictRepo, reason string) {
	t.Helper()
	rec, _ := r.st.kv["rebase_conflict"].(conflictRecord)
	if rec.Outcome != "gave_up" || !strings.Contains(rec.Reason, reason) {
		t.Errorf("record %+v, want reason %q", rec, reason)
	}
	if c.pushes != 0 || len(c.readied) != 0 || r.st.kv["pr_state"] != PRStateDraft {
		t.Errorf("pushes %d readied %v pr_state %v", c.pushes, c.readied, r.st.kv["pr_state"])
	}
	if len(c.comments) != 1 || !strings.Contains(c.comments[0], reason) || !strings.Contains(c.comments[0], "git rebase origin/main") {
		t.Errorf("comments %v", c.comments)
	}
	if rep, _ := r.st.kv["report"].(map[string]int); rep["passed"] != 1 || rep["failed"] != 0 {
		t.Errorf("the report of the passing run was replaced: %v", rep)
	}
	if r.repo.files[specPath] != goodSpec("") {
		t.Error("the job's spec was not restored")
	}
	if all := r.ev.all(); !strings.Contains(all, "stays a draft") || strings.Contains(all, "error/") {
		t.Errorf("events:\n%s", all)
	}
}

func TestConflictResolved(t *testing.T) {
	r, c := newConflictRig([]string{reply(specPath, merged)}, []RunResult{{Pass: true, Message: "merged run passed", Passed: 2}})
	fm := &fakeMerger{outcome: AutoMergeOff}
	r.m.AutoMerge = fm
	runConflict(t, r)
	if c.pushes != 1 || len(c.readied) != 1 || r.st.kv["pr_state"] != PRStateReady {
		t.Fatalf("pushes %d readied %v state %v\n%s", c.pushes, c.readied, r.st.kv["pr_state"], r.ev.all())
	}
	for _, want := range []string{"merged run passed (passed 2", "Conflict with origin/main in " + specPath + " resolved by", "not reviewed by a person"} {
		if !strings.Contains(c.readied[0], want) {
			t.Errorf("the body lacks %q:\n%s", want, c.readied[0])
		}
	}
	if len(c.comments) != 1 || !strings.Contains(c.comments[0], "merged run passed (passed 2") {
		t.Errorf("ready comment %v", c.comments)
	}
	rec := r.st.kv["rebase_conflict"].(conflictRecord)
	if rec.Outcome != "resolved" || rec.Rounds != 1 || rec.Run["passed"] != 2 || len(rec.Files) != 1 {
		t.Errorf("record %+v", rec)
	}
	if r.st.kv["report"].(map[string]int)["passed"] != 2 || r.st.kv["pushed_sha"] != rebasedSHA || r.st.kv["spec_content"] != merged {
		t.Errorf("payload %v", r.st.kv)
	}
	if !fm.got.ConflictResolved {
		t.Error("the auto-merge was not told about the merge")
	}
	if !strings.HasPrefix(c.message, "test("+code+"): automate ") {
		t.Errorf("commit message %q", c.message)
	}
	// The model saw both sides, through the job's own conversation.
	last := len(r.llm.calls) - 1
	if msg := r.llm.calls[last][1].Content; !strings.Contains(msg, "// base\n") || !strings.Contains(msg, "no ANCESTOR") {
		t.Errorf("prompt:\n%s", msg)
	}
	if o := r.llm.opts[last]; o.Caller != "qa-case-automation" || o.Conversation == nil || o.Conversation.Ref != "job-1:rebase" {
		t.Errorf("opts %+v", o)
	}
}

func TestConflictRefusedReplyThenResolved(t *testing.T) {
	for name, tc := range map[string]struct{ bad, why string }{
		"marker":     {reply(specPath, goodSpec("<<<<<<< HEAD\n")), "conflict marker"},
		"other file": {reply("tests/web/sut/OTHER.spec.ts", merged), "not a conflicted file"},
		"missing":    {"I cannot do this.", "is missing"},
		"base only":  {reply(specPath, goodSpec("  // base\n")), "the job's test is gone"},
		"v1 rules":   {reply(specPath, strings.Replace(merged, "test('", "test.only('", 1)), "only"},
	} {
		t.Run(name, func(t *testing.T) {
			r, c := newConflictRig([]string{tc.bad, reply(specPath, merged)}, []RunResult{pass})
			runConflict(t, r)
			if c.pushes != 1 || c.attempts != 1 || len(c.readied) != 1 {
				t.Fatalf("pushes %d attempts %d\n%s", c.pushes, c.attempts, r.ev.all())
			}
			call := r.llm.calls[len(r.llm.calls)-1]
			if got := call[len(call)-1].Content; !strings.Contains(got, tc.why) {
				t.Errorf("the refusal %q lacks %q", got, tc.why)
			}
		})
	}
}

func TestConflictFailingRunThenFixed(t *testing.T) {
	r, c := newConflictRig([]string{reply(specPath, goodSpec("  // wrong merge\n")), reply(specPath, merged)}, []RunResult{fail, pass})
	runConflict(t, r)
	if c.attempts != 2 || c.pushes != 1 || r.repo.files[specPath] != merged {
		t.Fatalf("attempts %d pushes %d\n%s", c.attempts, c.pushes, r.ev.all())
	}
	call := r.llm.calls[len(r.llm.calls)-1]
	got := call[len(call)-1].Content
	if !strings.Contains(got, "did not pass") || !strings.Contains(got, "expected 1 got 2") || strings.Contains(got, "topsecretvalue") {
		t.Errorf("feedback %q", got)
	}
}

func TestConflictBudgetSpent(t *testing.T) {
	r, c := newConflictRig([]string{reply(specPath, merged), reply(specPath, merged)}, []RunResult{fail})
	runConflict(t, r)
	wantGaveUp(t, r, c, "did not pass on the merged branch")
	if n := len(r.llm.calls); n != 3 {
		t.Errorf("%d calls, want 1 + 2 rounds", n)
	}
}

func TestConflictStopsWithoutAnotherRound(t *testing.T) {
	t.Run("environment", func(t *testing.T) {
		r, c := newConflictRig([]string{reply(specPath, merged)}, []RunResult{{Message: "no tests", Tail: "Invalid configuration for TEST_ENV"}})
		runConflict(t, r)
		wantGaveUp(t, r, c, "stopped before any test was collected")
	})
	t.Run("secret", func(t *testing.T) {
		r, c := newConflictRig(nil, nil)
		c.conflicts[0].Upstream = []byte(goodSpec("  // topsecretvalue\n"))
		runConflict(t, r)
		wantGaveUp(t, r, c, "secret-like value")
	})
	t.Run("foreign file", func(t *testing.T) {
		r, c := newConflictRig(nil, nil)
		c.conflicts = append(c.conflicts, ConflictFile{Path: "package.json"})
		runConflict(t, r)
		wantGaveUp(t, r, c, "package.json is not the job's spec")
	})
	t.Run("code fence", func(t *testing.T) {
		r, c := newConflictRig(nil, nil)
		c.conflicts[0].Upstream = []byte(goodSpec("/*\n```\n*/\n"))
		runConflict(t, r)
		wantGaveUp(t, r, c, "code fence")
	})
	t.Run("llm error", func(t *testing.T) {
		r, c := newConflictRig(nil, nil) // the fake has no more replies
		runConflict(t, r)
		wantGaveUp(t, r, c, "the LLM call failed")
	})
}

// §3.3 stays as it was when the feature is off, and for an error that is no conflict with the base.
func TestConflictNotEntered(t *testing.T) {
	for name, set := range map[string]func(*rig, *conflictRepo){
		"off":           func(r *rig, _ *conflictRepo) { r.m.MaxConflictRounds = 0 },
		"branch pushed": func(_ *rig, c *conflictRepo) { c.rebaseErr = errors.New("origin/qa-auto/x has commits that conflict") },
	} {
		t.Run(name, func(t *testing.T) {
			r, c := newConflictRig(nil, nil)
			set(r, c)
			runConflict(t, r)
			if c.attempts != 0 || len(c.readied) != 0 || r.st.kv["pr_state"] != PRStateDraft || r.st.kv["rebase_conflict"] != nil {
				t.Fatalf("attempts %d readied %v payload %v", c.attempts, c.readied, r.st.kv)
			}
			if !strings.Contains(r.ev.all(), "could not be rebased onto origin/main") {
				t.Errorf("events:\n%s", r.ev.all())
			}
		})
	}
}

func TestConflictCancelledJobFails(t *testing.T) {
	r, c := newConflictRig([]string{reply(specPath, merged)}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	r.m.Repo = &cancelRepo{conflictRepo: c, cancel: cancel}
	if out, err := r.m.Run(ctx, testJob()); err == nil {
		t.Fatalf("a cancelled job completed: %+v", out)
	}
	if r.st.kv["pr_url"] != nil {
		t.Error("pr_url was recorded")
	}
}

type cancelRepo struct {
	*conflictRepo
	cancel func()
}

func (c *cancelRepo) ResolveRebase(ctx context.Context, _ Workspace, _ string, _ ResolveFunc, _ func(context.Context) error) (bool, error) {
	c.cancel()
	return false, ctx.Err()
}

func TestWithNoteKeepsTheNote(t *testing.T) {
	n := &ConflictNote{Base: "main"}
	got := withNote(strings.Repeat("x", maxPRBody+10), n)
	if !strings.HasSuffix(got, n.String()) || len(got) > maxPRBody+10 {
		t.Errorf("%d bytes, end %q", len(got), got[len(got)-80:])
	}
}

type conflictRepoV2 struct {
	*fakeRepoV2
	*conflictGit
	d *draftRepo
}

func (c *conflictRepoV2) HeadSHA(ctx context.Context, ws Workspace) (string, error) {
	return c.fakeRepoV2.HeadSHA(ctx, ws)
}
func (c *conflictRepoV2) OpenDraftPR(ctx context.Context, ws Workspace, a, b string) (string, error) {
	return c.d.OpenDraftPR(ctx, ws, a, b)
}
func (c *conflictRepoV2) ReadyPR(ctx context.Context, ws Workspace, u, a, b string) error {
	return c.d.ReadyPR(ctx, ws, u, a, b)
}
func (c *conflictRepoV2) CommentPR(ctx context.Context, ws Workspace, u, b string) error {
	return c.d.CommentPR(ctx, ws, u, b)
}

func newConflictRigV2(t *testing.T, conflicts []ConflictFile, replies []string, results ...RunResult) (*v2rig, *conflictRepoV2) {
	r := newV2Rig(t, append(webHappyReplies(), replies...), append([]RunResult{passedN(3)}, results...))
	r.m.AutoPR = true
	c := &conflictRepoV2{fakeRepoV2: r.repo, d: &draftRepo{}, conflictGit: &conflictGit{conflicts: conflicts,
		read: func(rel string) string { b, _ := os.ReadFile(filepath.Join(r.repo.dir, rel)); return string(b) },
		write: func(rel, s string) {
			writeTree(t, r.repo.dir, map[string]string{rel: s})
		}}}
	r.m.Repo = c
	return r, c
}

// The catalog row is written again into the base's file: no model call, but the spec still runs.
func TestV2ConflictInCatalogNeedsNoModel(t *testing.T) {
	up := "| ☑ | TC-PATREG-019 | automated |\n| ☐ | TC-PATREG-020 | planned |\n"
	r, c := newConflictRigV2(t, []ConflictFile{{Path: v2Epic, Upstream: []byte(up), Job: []byte("x")}}, nil, passedN(3))
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	got := c.read(v2Epic)
	if c.pushes != 1 || !strings.Contains(got, "☑ | TC-PATREG-019") || !strings.Contains(got, "☑ | "+code+" | automated") {
		t.Fatalf("pushes %d catalog %q\n%s", c.pushes, got, r.ev.all())
	}
	if n := len(r.llm.calls); n != len(webHappyReplies()) {
		t.Errorf("%d model calls", n)
	}
	if len(r.ex.reqs) != 2 || r.ex.reqs[1].RepeatEach != 3 {
		t.Errorf("runs %+v", r.ex.reqs)
	}
	if b := c.d.readied[0]; !strings.Contains(b, "resolved automatically") {
		t.Errorf("body:\n%s", b)
	}
}

// A page object goes through the slice role's rules; a flaky re-run is not a pass.
func TestV2ConflictPageObject(t *testing.T) {
	up := strings.Replace(goodPO, "  async checkIn()", "  async close() {}\n  async checkIn()", 1)
	bad := strings.Replace(up, "  async close() {}", "  async close() { await this.page.waitForTimeout(5); }", 1)
	conflicts := []ConflictFile{{Path: mPO, Base: []byte("export {};\n"), Upstream: []byte(up), Job: []byte(goodPO)}}
	r, c := newConflictRigV2(t, conflicts, []string{reply(mPO, bad), reply(mPO, up)}, passedN(3))
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if c.pushes != 1 || c.read(mPO) != up || !strings.Contains(r.ev.all(), "/rebase: the reply was refused") {
		t.Fatalf("pushes %d\n%s", c.pushes, r.ev.all())
	}
	r, c = newConflictRigV2(t, conflicts, []string{reply(mPO, up), reply(mPO, up)}, flaky())
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v", err)
	}
	if v, _ := r.st.kv["run_verdict"].(*RunVerdict); c.pushes != 0 || v == nil || !v.Pass {
		t.Errorf("a flaky merge was pushed or replaced the verdict: pushes %d verdict %+v", c.pushes, v)
	}
}

// src/fixtures/api.fixtures.ts, changed by two jobs at once: the merge may only add to the base's
// version, wherever the job's own version differs from it.
func TestV2ConflictInsertOnlyFixture(t *testing.T) {
	const fx = "src/fixtures/api.fixtures.ts"
	up := "import { A } from '@api/rest/a/a.client';\nimport { B } from '@api/rest/b/b.client';\nexport const clients = {\n  a: A,\n  b: B,\n};\n"
	job := "import { A } from '@api/rest/a/a.client';\nimport { C } from '@api/rest/c/c.client';\nexport const clients = {\n  a: A,\n  c: C,\n};\n"
	both := "import { A } from '@api/rest/a/a.client';\nimport { B } from '@api/rest/b/b.client';\nimport { C } from '@api/rest/c/c.client';\nexport const clients = {\n  a: A,\n  b: B,\n  c: C,\n};\n"
	conflicts := map[string]ConflictFile{fx: {Path: fx, Upstream: []byte(up), Job: []byte(job)}}
	r := newV2Rig(t, nil, nil)
	v, err := r.m.newV2(apiJob())
	if err != nil {
		t.Fatal(err)
	}
	v.guard = GuardScope{Code: code, Kind: "be", Lane: LaneREST, Contract: true}
	if err := v.checkConflict([]GeneratedFile{{Path: fx, Content: both}}, conflicts); err != nil {
		t.Errorf("both sides kept: %v", err)
	}
	if err := v.checkConflict([]GeneratedFile{{Path: fx, Content: job}}, conflicts); err == nil || !strings.Contains(err.Error(), "insert-only") {
		t.Errorf("the base's client was dropped: %v", err)
	}
	if _, err := v.conflictRole("playwright.config.ts"); err == nil {
		t.Error("a protected file may be merged")
	}
}
