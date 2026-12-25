package repopool

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// conflictRig is a job worktree with two pushed checkpoints whose shared.ts conflicts with main.
type conflictRig struct {
	p                        *Pool
	wt, branch, origin, seed string
	head, tip                string // the worktree's HEAD and origin's branch before the call
}

func put(t *testing.T, dir, rel, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newConflictRig: the base has shared.ts, the job changes it and adds spec.ts, then base changes main.
func newConflictRig(t *testing.T, job func(wt string), base func(seed string)) *conflictRig {
	t.Helper()
	p, root := automationPool(t)
	ctx := context.Background()
	tmp := filepath.Dir(root)
	r := &conflictRig{p: p, origin: filepath.Join(tmp, "origin.git"), seed: filepath.Join(tmp, "seed"),
		branch: AutoJobBranch("TC-RB-002", time.Unix(1_800_000_000, 0))}
	put(t, r.seed, "shared.ts", "one\ntwo\nthree\n")
	r.pushBase(t, "shared file")
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	wt, err := p.AddWorktree(ctx, "auto", r.branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	r.wt = wt
	put(t, wt, "spec.ts", "v1\n")
	wtGit(t, wt, "add", "-A")
	wtGit(t, wt, "commit", "-m", "checkpoint 1")
	job(wt)
	wtGit(t, wt, "add", "-A")
	wtGit(t, wt, "commit", "-m", "checkpoint 2")
	if err := p.Push(ctx, wt, r.branch); err != nil {
		t.Fatal(err)
	}
	base(r.seed)
	r.pushBase(t, "base moved")
	r.head, r.tip = wtGit(t, wt, "rev-parse", "HEAD"), wtGit(t, r.origin, "rev-parse", r.branch)
	return r
}

func (r *conflictRig) pushBase(t *testing.T, msg string) {
	t.Helper()
	wtGit(t, r.seed, "add", "-A")
	wtGit(t, r.seed, "commit", "-m", msg)
	wtGit(t, r.seed, "push", "origin", "main")
}

func bothChange(t *testing.T) *conflictRig {
	return newConflictRig(t, func(wt string) { put(t, wt, "shared.ts", "one\njob\nthree\n") },
		func(seed string) { put(t, seed, "shared.ts", "one\nbase\nthree\n") })
}

func (r *conflictRig) resolve(f ResolveFunc, verify func(context.Context) error) (bool, error) {
	if verify == nil {
		verify = func(context.Context) error { return nil }
	}
	return r.p.ResolveRebase(context.Background(), r.wt, r.branch, "main", "test(TC-RB-002): automate it", f, verify)
}

func answer(files map[string]string) ResolveFunc {
	return func(context.Context, []ConflictFile) (map[string][]byte, error) {
		out := map[string][]byte{}
		for k, v := range files {
			out[k] = []byte(v)
		}
		return out, nil
	}
}

// untouched fails unless the worktree and origin are as before the call.
func (r *conflictRig) untouched(t *testing.T) {
	t.Helper()
	if got := wtGit(t, r.wt, "rev-parse", "HEAD"); got != r.head {
		t.Errorf("HEAD %s, want %s", got, r.head)
	}
	if got := wtGit(t, r.wt, "symbolic-ref", "--short", "HEAD"); got != r.branch {
		t.Errorf("on %q", got)
	}
	if st := wtGit(t, r.wt, "status", "--porcelain"); st != "" {
		t.Errorf("worktree not clean: %q", st)
	}
	if got := wtGit(t, r.origin, "rev-parse", r.branch); got != r.tip {
		t.Errorf("origin moved to %s", got)
	}
	if revParse(context.Background(), r.wt, resolveRef) != "" {
		t.Error("the marker ref was left behind")
	}
}

func TestResolveRebase(t *testing.T) {
	r := bothChange(t)
	if _, err := r.p.RebaseOnBase(context.Background(), r.wt, r.branch, "main"); !errors.Is(err, ErrRebaseConflict) || !strings.Contains(err.Error(), "shared.ts") {
		t.Fatalf("RebaseOnBase: %v", err)
	}
	var got []ConflictFile
	verified := false
	rewrote, err := r.resolve(func(ctx context.Context, files []ConflictFile) (map[string][]byte, error) {
		got = files
		return answer(map[string]string{"shared.ts": "one\nbase\njob\nthree\n"})(ctx, files)
	}, func(context.Context) error {
		verified = true
		// The finished merge is on disk and not on origin yet.
		if b, _ := os.ReadFile(filepath.Join(r.wt, "shared.ts")); string(b) != "one\nbase\njob\nthree\n" {
			t.Errorf("verify saw %q", b)
		}
		if tip := wtGit(t, r.origin, "rev-parse", r.branch); tip != r.tip {
			t.Error("pushed before verify")
		}
		return nil
	})
	if err != nil || !rewrote || !verified {
		t.Fatalf("rewrote=%v verified=%v err=%v", rewrote, verified, err)
	}
	if len(got) != 1 || got[0].Path != "shared.ts" || string(got[0].Base) != "one\ntwo\nthree\n" ||
		string(got[0].Upstream) != "one\nbase\nthree\n" || string(got[0].Job) != "one\njob\nthree\n" {
		t.Fatalf("conflicts %+v", got)
	}
	// One squashed commit on top of the base, on origin.
	if log := wtGit(t, r.origin, "log", "--format=%s", "-2", r.branch); log != "test(TC-RB-002): automate it\nbase moved" {
		t.Fatalf("origin history %q", log)
	}
	if s := wtGit(t, r.origin, "show", r.branch+":spec.ts"); s != "v1" {
		t.Errorf("spec.ts %q", s)
	}
	if a, b := wtGit(t, r.wt, "rev-parse", "HEAD"), wtGit(t, r.origin, "rev-parse", r.branch); a != b {
		t.Errorf("worktree %s, origin %s", a, b)
	}
	// Nothing left to do.
	if rewrote, err := r.resolve(nil, nil); rewrote || err != nil {
		t.Errorf("up to date: %v %v", rewrote, err)
	}
}

func TestResolveRebaseAddAdd(t *testing.T) {
	r := newConflictRig(t, func(wt string) { put(t, wt, "new.ts", "job\n") }, func(seed string) { put(t, seed, "new.ts", "base\n") })
	rewrote, err := r.resolve(func(ctx context.Context, files []ConflictFile) (map[string][]byte, error) {
		if len(files) != 1 || files[0].Base != nil {
			t.Errorf("files %+v", files)
		}
		return answer(map[string]string{"new.ts": "both\n"})(ctx, files)
	}, nil)
	if err != nil || !rewrote {
		t.Fatalf("%v %v", rewrote, err)
	}
}

func TestResolveRebaseUnresolvable(t *testing.T) {
	never := func(context.Context, []ConflictFile) (map[string][]byte, error) {
		t.Error("resolve was called")
		return nil, errors.New("no")
	}
	for name, base := range map[string]func(string){
		"deleted": func(seed string) { _ = os.Remove(filepath.Join(seed, "shared.ts")) },
		"binary":  func(seed string) { put(t, seed, "shared.ts", "one\x00\n") },
		"symlink": func(seed string) {
			_ = os.Remove(filepath.Join(seed, "shared.ts"))
			_ = os.Symlink("AGENTS.md", filepath.Join(seed, "shared.ts"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newConflictRig(t, func(wt string) { put(t, wt, "shared.ts", "one\njob\nthree\n") }, base)
			if _, err := r.resolve(never, nil); !errors.Is(err, ErrConflictUnresolvable) {
				t.Fatalf("err %v", err)
			}
			r.untouched(t)
		})
	}
}

// Every failure puts the worktree back and leaves origin alone.
func TestResolveRebaseRestores(t *testing.T) {
	r := bothChange(t)
	boom := errors.New("boom")
	if _, err := r.resolve(func(context.Context, []ConflictFile) (map[string][]byte, error) { return nil, boom }, nil); !errors.Is(err, boom) {
		t.Fatalf("resolve error: %v", err)
	}
	r.untouched(t)
	good := answer(map[string]string{"shared.ts": "one\nboth\nthree\n"})
	if _, err := r.resolve(good, func(context.Context) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("verify error: %v", err)
	}
	r.untouched(t)
	if _, err := r.resolve(answer(map[string]string{"other.ts": "x"}), nil); err == nil {
		t.Fatal("a file outside the conflict was accepted")
	}
	r.untouched(t)
	// A cancelled job is restored too.
	ctx, cancel := context.WithCancel(context.Background())
	if _, err := r.p.ResolveRebase(ctx, r.wt, r.branch, "main", "m", good, func(context.Context) error { cancel(); return ctx.Err() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	r.untouched(t)
	// Someone pushes to the branch while the result is verified: the lease refuses.
	other := filepath.Join(filepath.Dir(r.seed), "other")
	if _, err := r.resolve(good, func(context.Context) error {
		wtGit(t, filepath.Dir(r.seed), "clone", "-b", r.branch, r.origin, other)
		put(t, other, "fix.ts", "x\n")
		wtGit(t, other, "add", "fix.ts")
		wtGit(t, other, "commit", "-m", "manual fix")
		wtGit(t, other, "push", "origin", r.branch)
		// Another job's fetch of the same clone must not refresh the lease.
		wtGit(t, r.wt, "fetch", "origin")
		return nil
	}); err == nil {
		t.Fatal("overwrote a commit pushed meanwhile")
	}
	r.tip = wtGit(t, other, "rev-parse", "HEAD")
	r.untouched(t)
}

func TestResolveRebaseJobLost(t *testing.T) {
	r := newConflictRig(t, func(wt string) {
		put(t, wt, "shared.ts", "one\njob\nthree\n")
		_ = os.Remove(filepath.Join(wt, "spec.ts"))
	}, func(seed string) { put(t, seed, "shared.ts", "one\nbase\nthree\n") })
	if _, err := r.resolve(answer(map[string]string{"shared.ts": "one\nbase\nthree\n"}), nil); !errors.Is(err, ErrConflictJobLost) {
		t.Fatalf("err %v", err)
	}
	r.untouched(t)
}

func TestResolveRebaseNeedsLease(t *testing.T) {
	r := bothChange(t)
	wtGit(t, r.origin, "update-ref", "-d", "refs/heads/"+r.branch)
	wtGit(t, r.wt, "update-ref", "-d", "refs/remotes/origin/"+r.branch)
	if _, err := r.resolve(answer(nil), nil); err == nil || !strings.Contains(err.Error(), "lease") {
		t.Fatalf("err %v", err)
	}
}

// A crash leaves the rebase stopped, or finished but not verified: reopening the worktree drops it.
func TestRecoverResolve(t *testing.T) {
	ctx := context.Background()
	r := bothChange(t)
	if err := r.p.RecoverResolve(ctx, r.wt, r.branch); err != nil {
		t.Fatal(err)
	}
	r.untouched(t)
	stop := func() {
		wtGit(t, r.wt, "fetch", "origin")
		wtGit(t, r.wt, "update-ref", resolveRef, r.head)
		_, _ = run(ctx, r.wt, []string{r.wt}, time.Minute, "git", gitIdentity("rebase", "refs/remotes/origin/main")...)
	}
	stop()
	if err := r.p.RecoverResolve(ctx, r.wt, r.branch); err != nil {
		t.Fatal(err)
	}
	r.untouched(t)
	stop()
	put(t, r.wt, "shared.ts", "unverified\n")
	wtGit(t, r.wt, "add", "shared.ts")
	if _, err := run(ctx, r.wt, []string{r.wt}, time.Minute, "git", gitIdentity("rebase", "--continue")...); err != nil {
		t.Fatal(err)
	}
	if err := r.p.RecoverResolve(ctx, r.wt, r.branch); err != nil {
		t.Fatal(err)
	}
	r.untouched(t)
	// A rebase left without the marker does not block the next attempt.
	stop()
	wtGit(t, r.wt, "update-ref", "-d", resolveRef)
	if _, err := r.p.RebaseOnBase(ctx, r.wt, r.branch, "main"); !errors.Is(err, ErrRebaseConflict) {
		t.Fatalf("after a leftover rebase: %v", err)
	}
	r.untouched(t)
	// Pushed already: the result stays, only the marker goes.
	wtGit(t, r.wt, "update-ref", resolveRef, r.head+"~1")
	if err := r.p.RecoverResolve(ctx, r.wt, r.branch); err != nil {
		t.Fatal(err)
	}
	r.untouched(t)
}
