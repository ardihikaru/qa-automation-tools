package repopool

// CASE_AUTO_PR.md §3.4: the job branch conflicts with origin/<base>. ResolveRebase squashes the
// job's commits into one, replays it, hands the conflicted files to the caller, lets the caller
// verify the result and only then force-pushes with a lease. Any error leaves the worktree's
// branch and origin as they were.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// ErrRebaseConflict: the job's commits conflict with origin/<base> (RebaseOnBase). A conflict
	// with commits others pushed to the job branch itself is not this error.
	ErrRebaseConflict = errors.New("the job's commits conflict with the base")
	// ErrConflictUnresolvable: a conflict that is not two text versions of the same file (one side
	// deleted, renamed, a symlink, binary...). A person resolves it.
	ErrConflictUnresolvable = errors.New("the conflict cannot be resolved automatically")
	// ErrConflictJobLost: with the given files nothing of the job is left over the base.
	ErrConflictJobLost = errors.New("the resolution leaves nothing of the job's change")
)

// ConflictFile is one conflicted file, relative to the worktree root.
type ConflictFile struct {
	Path     string
	Base     []byte // the merge base (stage 1); nil when both sides added the file
	Upstream []byte // the new base's version (stage 2)
	Job      []byte // the job's version (stage 3)
}

// ResolveFunc returns the complete merged content of exactly the given files.
type ResolveFunc func(ctx context.Context, files []ConflictFile) (map[string][]byte, error)

const (
	// maxConflictBlob is the largest version of a conflicted file that is read.
	maxConflictBlob = 1 << 20
	// resolveRef marks a worktree whose HEAD is an unfinished ResolveRebase and names the commit to
	// go back to. refs/worktree/ is private to one worktree.
	resolveRef = "refs/worktree/qa-before-resolve"
)

// gitIdentity runs a committing git command without hooks, as the bot.
func gitIdentity(args ...string) []string {
	return append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.editor=true",
		"-c", "user.name=qa-automation", "-c", "user.email=qa-automation@mfardiansyah.id"}, args...)
}

func revParse(ctx context.Context, wt, rev string) string {
	out, err := run(ctx, wt, []string{wt}, 10*time.Second, "git", "rev-parse", "--verify", "--quiet", rev)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// abortLeftoverRebase aborts a rebase that is in progress in wt (a crash leaves one behind).
func abortLeftoverRebase(ctx context.Context, wt string) error {
	for _, dir := range []string{"rebase-merge", "rebase-apply"} {
		p, err := run(ctx, wt, []string{wt}, 10*time.Second, "git", "rev-parse", "--path-format=absolute", "--git-path", dir)
		if err != nil {
			return err
		}
		if _, err := os.Stat(strings.TrimSpace(p)); err == nil {
			if _, err := run(ctx, wt, []string{wt}, 30*time.Second, "git", "rebase", "--abort"); err != nil {
				return fmt.Errorf("aborting a leftover rebase failed: %w", err)
			}
		}
	}
	return nil
}

// conflictPaths lists the unmerged paths of wt.
func conflictPaths(ctx context.Context, wt string) ([]string, error) {
	out, err := runBytes(ctx, wt, []string{wt}, nil, nil, 20*time.Second, maxConflictBlob, "git", "diff", "--name-only", "--diff-filter=U", "-z")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// readConflicts reads the versions of every conflicted file; ErrConflictUnresolvable unless each
// is a regular text file on both sides.
func readConflicts(ctx context.Context, wt string, paths []string) ([]ConflictFile, error) {
	sd := []string{wt}
	out, err := runBytes(ctx, wt, sd, nil, nil, 20*time.Second, maxConflictBlob, "git", "ls-files", "-u", "-z")
	if err != nil {
		return nil, err
	}
	stages := map[string]map[string]string{} // path -> stage -> blob
	bad := map[string]bool{}
	for _, l := range strings.Split(string(out), "\x00") {
		meta, path, ok := strings.Cut(l, "\t")
		f := strings.Fields(meta) // <mode> <blob> <stage>
		if !ok || len(f) != 3 {
			continue
		}
		if stages[path] == nil {
			stages[path] = map[string]string{}
		}
		stages[path][f[2]] = f[1]
		if !strings.HasPrefix(f[0], "100") {
			bad[path] = true // a symlink or a submodule
		}
	}
	read := func(blob string) ([]byte, bool) {
		b, err := runBytes(ctx, wt, sd, nil, nil, 20*time.Second, maxConflictBlob, "git", "cat-file", "blob", blob)
		return b, err == nil && utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
	}
	var files []ConflictFile
	var refused []string
	for _, p := range paths {
		st := stages[p]
		c := ConflictFile{Path: p}
		ok := !bad[p] && st["2"] != "" && st["3"] != ""
		if ok {
			var a, b bool
			c.Upstream, a = read(st["2"])
			c.Job, b = read(st["3"])
			ok = a && b
		}
		if ok && st["1"] != "" {
			c.Base, ok = read(st["1"])
		}
		if !ok {
			refused = append(refused, p)
			continue
		}
		files = append(files, c)
	}
	if len(refused) > 0 {
		return nil, fmt.Errorf("%w: %s is deleted, renamed or not plain text on one side", ErrConflictUnresolvable, strings.Join(refused, ", "))
	}
	return files, nil
}

// writeResolved overwrites a conflicted file of the worktree, never through a symlink.
func writeResolved(wt, rel string, data []byte) error {
	root, err := filepath.EvalSymlinks(wt)
	if err != nil {
		return err
	}
	abs := filepath.Join(root, filepath.FromSlash(rel))
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return err
	}
	if dir != filepath.Dir(abs) {
		return inputErr("a conflicted file is behind a symlink")
	}
	if fi, err := os.Lstat(abs); err != nil || !fi.Mode().IsRegular() {
		return inputErr("a conflicted file is not a regular file")
	}
	return os.WriteFile(abs, data, 0o644) // the mode of an existing file is kept
}

// ResolveRebase rebases the job branch onto the latest origin/<base> as one commit with message.
// On a conflict resolve gets the conflicted files and returns their merged content; verify then
// sees the finished, unpushed result in wt, and only when it returns nil is the branch
// force-pushed with a lease. resolve is not called when the squashed commit applies cleanly. It
// reports whether the branch was rewritten; false with no error means it already holds the base.
// On any error (also from the callbacks, returned wrapped) wt is back on the commit it was on and
// origin is untouched. GitHub and local origins only. WRITE-CLASS: the caller must have passed
// repoWriteAllowed(RepoOpPush).
func (p *Pool) ResolveRebase(ctx context.Context, wt, branch, base, message string, resolve ResolveFunc, verify func(ctx context.Context) error) (rewrote bool, err error) {
	if err := validAutoBranch(branch); err != nil {
		return false, err
	}
	if err := ValidateBranch(base); err != nil {
		return false, err
	}
	if err := p.checkWorktree(wt); err != nil {
		return false, err
	}
	if strings.TrimSpace(message) == "" || len(message) > 500 {
		return false, inputErr("invalid commit message")
	}
	kind, host, err := originKindOf(wt)
	if err != nil {
		return false, wrapHost(err, host, branch, 0)
	}
	if kind == originRefused || kind == originGitLab {
		return false, ErrNotGitHub
	}
	sd := []string{wt}
	git := func(timeout time.Duration, args ...string) error {
		_, err := run(ctx, wt, sd, timeout, "git", args...)
		return err
	}
	if err := abortLeftoverRebase(ctx, wt); err != nil {
		return false, err
	}
	if err := syncWithOrigin(ctx, wt, branch); err != nil {
		return false, err
	}
	if err := git(90*time.Second, "fetch", "origin", "+refs/heads/"+base+":refs/remotes/origin/"+base); err != nil {
		return false, fmt.Errorf("fetching origin/%s failed: %w", base, err)
	}
	// Commits from here on: other jobs fetch into the same clone while verify runs.
	target := revParse(ctx, wt, "refs/remotes/origin/"+base)
	preHEAD := revParse(ctx, wt, "HEAD")
	lease := revParse(ctx, wt, "refs/remotes/origin/"+branch)
	if target == "" || preHEAD == "" {
		return false, errors.New("the worktree or its base could not be read")
	}
	if lease == "" {
		return false, fmt.Errorf("origin has no %s: refusing to push it without a lease", branch)
	}
	if git(10*time.Second, "merge-base", "--is-ancestor", target, "HEAD") == nil {
		return false, nil
	}
	from, err := run(ctx, wt, sd, 10*time.Second, "git", "merge-base", target, "HEAD")
	if err != nil {
		return false, fmt.Errorf("the branch shares no history with origin/%s: %w", base, err)
	}
	if err := git(10*time.Second, "update-ref", resolveRef, preHEAD); err != nil {
		return false, err
	}
	defer func() {
		// Also after a cancelled job: never leave an unverified merge in the worktree.
		c := context.WithoutCancel(ctx)
		if err != nil {
			rewrote = false
			if rerr := restoreResolve(c, wt, preHEAD); rerr != nil {
				err = fmt.Errorf("%w (and the worktree could not be restored: %v)", err, rerr)
				return // the ref stays: RecoverResolve tries again
			}
		}
		_, _ = run(c, wt, sd, 10*time.Second, "git", "update-ref", "-d", resolveRef)
	}()

	// One commit, so there is one conflict to resolve and not one per checkpoint.
	if err := git(20*time.Second, "reset", "--soft", strings.TrimSpace(from)); err != nil {
		return false, err
	}
	if err := git(30*time.Second, gitIdentity("commit", "--no-verify", "-m", message)...); err != nil {
		return false, err
	}
	if rerr := git(60*time.Second, gitIdentity("rebase", target)...); rerr != nil {
		paths, err := conflictPaths(ctx, wt)
		if err != nil {
			return false, err
		}
		if len(paths) == 0 {
			return false, fmt.Errorf("the rebase onto origin/%s failed: %w", base, rerr)
		}
		if err := resolveConflicts(ctx, wt, paths, resolve); err != nil {
			return false, err
		}
	}
	if err := verify(ctx); err != nil {
		return false, err
	}
	if err := git(120*time.Second, "push", "--force-with-lease=refs/heads/"+branch+":"+lease,
		"origin", "refs/heads/"+branch+":refs/heads/"+branch); err != nil {
		return false, fmt.Errorf("force-pushing %s after the conflict was resolved failed: %w", branch, err)
	}
	return true, nil
}

// resolveConflicts takes the stopped rebase of wt to its end with the caller's merged files.
func resolveConflicts(ctx context.Context, wt string, paths []string, resolve ResolveFunc) error {
	sd := []string{wt}
	files, err := readConflicts(ctx, wt, paths)
	if err != nil {
		return err
	}
	merged, err := resolve(ctx, files)
	if err != nil {
		return err
	}
	if len(merged) != len(files) {
		return errors.New("the resolution must hold exactly the conflicted files")
	}
	for _, f := range files {
		data, ok := merged[f.Path]
		if !ok {
			return errors.New("the resolution must hold exactly the conflicted files")
		}
		if err := writeResolved(wt, f.Path, data); err != nil {
			return err
		}
	}
	if _, err := run(ctx, wt, sd, 20*time.Second, "git", append([]string{"add", "--"}, paths...)...); err != nil {
		return err
	}
	if _, err := run(ctx, wt, sd, 20*time.Second, "git", "diff", "--cached", "--quiet", "HEAD"); err == nil {
		return ErrConflictJobLost
	}
	if _, err := run(ctx, wt, sd, 60*time.Second, "git", gitIdentity("rebase", "--continue")...); err != nil {
		return fmt.Errorf("continuing the rebase failed: %w", err)
	}
	return nil
}

func restoreResolve(ctx context.Context, wt, head string) error {
	if err := abortLeftoverRebase(ctx, wt); err != nil {
		return err
	}
	_, err := run(ctx, wt, []string{wt}, 30*time.Second, "git", "reset", "--hard", head)
	return err
}

// RecoverResolve undoes a ResolveRebase that a crash interrupted: a merge nobody verified must not
// be read, committed or pushed by the resumed job. A result that was pushed already is kept. A
// worktree without such a leftover is not touched.
func (p *Pool) RecoverResolve(ctx context.Context, wt, branch string) error {
	if err := p.checkWorktree(wt); err != nil {
		return err
	}
	head := revParse(ctx, wt, resolveRef)
	if head == "" {
		return nil
	}
	if err := abortLeftoverRebase(ctx, wt); err != nil {
		return err
	}
	if h := revParse(ctx, wt, "HEAD"); h == "" || h != revParse(ctx, wt, "refs/remotes/origin/"+branch) {
		if err := restoreResolve(ctx, wt, head); err != nil {
			return err
		}
	}
	_, err := run(ctx, wt, []string{wt}, 10*time.Second, "git", "update-ref", "-d", resolveRef)
	return err
}
