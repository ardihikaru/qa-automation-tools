package repopool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func wtGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// automationPool builds a pool with a clone "auto" whose origin is a local bare repo.
func automationPool(t *testing.T) (*Pool, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tmp := t.TempDir()
	origin := filepath.Join(tmp, "origin.git")
	wtGit(t, tmp, "init", "--bare", origin)
	seed := filepath.Join(tmp, "seed")
	wtGit(t, tmp, "clone", origin, seed)
	if err := os.WriteFile(filepath.Join(seed, "AGENTS.md"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtGit(t, seed, "add", ".")
	wtGit(t, seed, "commit", "-m", "init")
	wtGit(t, seed, "branch", "-M", "main")
	wtGit(t, seed, "push", "origin", "main")
	root := filepath.Join(tmp, "pool")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	wtGit(t, root, "clone", origin, "auto")
	return New(root), root
}

func TestAutomationWorktreeLifecycle(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	branch := AutoBranch("TC-AB-001")
	if branch != "qa-auto/tc-ab-001" {
		t.Fatal(branch)
	}
	wt, err := p.AddWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "auto.branches", "qa-auto--tc-ab-001"); wt != want {
		// the pool root may be a symlinked temp dir; compare resolved paths
		a, _ := filepath.EvalSymlinks(wt)
		b, _ := filepath.EvalSymlinks(want)
		if a != b {
			t.Fatalf("wt=%s want %s", wt, want)
		}
	}
	// node_modules link: none in the clone -> nothing; then with one -> relative link.
	if ok, err := p.LinkNodeModules("auto", wt); ok || err != nil {
		t.Fatalf("no node_modules: %v %v", ok, err)
	}
	if err := os.MkdirAll(filepath.Join(root, "auto", "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ok, err := p.LinkNodeModules("auto", wt); !ok || err != nil {
		t.Fatalf("link: %v %v", ok, err)
	}
	target, _ := os.Readlink(filepath.Join(wt, "node_modules"))
	if filepath.IsAbs(target) {
		t.Fatalf("link must be relative: %s", target)
	}
	if _, err := os.Stat(filepath.Join(wt, "node_modules", ".bin")); err != nil {
		t.Fatal("link does not resolve:", err)
	}

	spec := "tests/web/ab/TC-AB-001.spec.ts"
	if err := os.MkdirAll(filepath.Join(wt, "tests/web/ab"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, spec), []byte("test('TC-AB-001 x', async () => {});\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stat, err := p.DiffStat(ctx, wt, []string{spec})
	if err != nil || !strings.Contains(stat, "TC-AB-001.spec.ts") {
		t.Fatalf("stat %q %v", stat, err)
	}
	if err := p.Commit(ctx, wt, "test(TC-AB-001): automate x", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, branch); err != nil {
		t.Fatal(err)
	}
	if out := wtGit(t, filepath.Join(filepath.Dir(root), "origin.git"), "branch", "--list", branch); !strings.Contains(out, "qa-auto/tc-ab-001") {
		t.Fatalf("branch not on origin: %q", out)
	}
	if got, err := p.OpenWorktree("auto", branch); err != nil || got != wt {
		t.Fatalf("open: %q %v", got, err)
	}
	// A second AddWorktree replaces the leftover one.
	if _, err := p.AddWorktree(ctx, "auto", branch, "main"); err != nil {
		t.Fatalf("re-add: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, spec)); err == nil {
		t.Fatal("re-added worktree must start clean from origin/main")
	}
}

func TestAutomationWorktreeRefusals(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	for _, b := range []string{"main", "feature/x", "qa-auto/../x", ""} {
		if _, err := p.AddWorktree(ctx, "auto", b, "main"); err == nil {
			t.Errorf("branch %q accepted", b)
		}
	}
	if _, err := p.AddWorktree(ctx, "auto", "qa-auto/tc-a-001", "nope"); err == nil {
		t.Error("missing base accepted")
	}
	if err := p.Push(ctx, root, "qa-auto/x"); err == nil {
		t.Error("push from a non-worktree accepted")
	}
	if err := p.Commit(ctx, filepath.Join(root, "auto"), "m", []string{"a"}); err == nil {
		t.Error("commit in the main clone accepted")
	}
	wt, err := p.AddWorktree(ctx, "auto", "qa-auto/tc-a-001", "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"../x"}, {"-A"}, {"a b"}, {}, {"/etc/passwd"}} {
		if err := p.Commit(ctx, wt, "m", bad); err == nil {
			t.Errorf("paths %v accepted", bad)
		}
	}
	if _, err := p.OpenPR(ctx, wt, "main", "qa-auto/tc-a-001", "--title", "b"); err == nil {
		t.Error("option-like title accepted")
	}
}

func TestHostPathAndParsePRURL(t *testing.T) {
	p, root := automationPool(t)
	wt, err := p.AddWorktree(context.Background(), "auto", "qa-auto/tc-a-001", "main")
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.HostPath("/srv/repos", wt)
	if err != nil || got != "/srv/repos/auto.branches/qa-auto--tc-a-001" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := p.HostPath("/srv/repos", filepath.Dir(root)); err == nil {
		t.Error("path outside the pool accepted")
	}
	if _, err := p.HostPath("relative", wt); err == nil {
		t.Error("relative host root accepted")
	}
	url, err := ParsePRURL("Creating pull request\nhttps://github.com/o/r/pull/12\n")
	if err != nil || url != "https://github.com/o/r/pull/12" {
		t.Fatalf("%q %v", url, err)
	}
	if _, err := ParsePRURL("nothing"); err == nil {
		t.Error("no URL must be an error")
	}
}

func TestRemoteHeadAndRemoveWorktree(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	want := wtGit(t, filepath.Join(root, "auto"), "rev-parse", "origin/main")
	got, err := p.RemoteHead(ctx, "auto", "main")
	if err != nil || got != want {
		t.Fatalf("RemoteHead = %q %v, want %q", got, err, want)
	}
	if _, err := p.RemoteHead(ctx, "auto", "nope"); err == nil {
		t.Fatal("unknown branch accepted")
	}
	if _, err := p.RemoteHead(ctx, "auto", "--bad"); err == nil {
		t.Fatal("option-like branch accepted")
	}

	branch := "qa-auto/kb-out-202611271200"
	wt, err := p.AddWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := p.RemoveWorktree(ctx, "auto", branch); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(wt); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}
	if out := wtGit(t, filepath.Join(root, "auto"), "branch", "--list", branch); out != "" {
		t.Fatalf("local branch still there: %q", out)
	}
	// Idempotent, and only automation branches.
	if err := p.RemoveWorktree(ctx, "auto", branch); err != nil {
		t.Fatalf("second removal: %v", err)
	}
	if err := p.RemoveWorktree(ctx, "auto", "main"); err == nil {
		t.Fatal("removed a non-automation branch")
	}
}

// ---- GitLab path (GITLAB_MERGE_REQUESTS.md §3) ----

// gitlabWorktree returns a pool worktree whose clone's origin is an https URL on the allowed host
// example.com, plus the path of the local bare repo it was cloned from.
func gitlabWorktree(t *testing.T) (*Pool, string, string) {
	t.Helper()
	p, root := automationPool(t)
	withGitHosts(t, "example.com")
	t.Setenv(WriteTokenEnvName("example.com"), fakeToken)
	resetGateCache(t)
	bare := strings.TrimSpace(wtGit(t, filepath.Join(root, "auto"), "remote", "get-url", "origin"))
	wt, err := p.AddWorktree(context.Background(), "auto", "qa-auto/tc-1", "main")
	if err != nil {
		t.Fatal(err)
	}
	wtGit(t, filepath.Join(root, "auto"), "remote", "set-url", "origin", glTestRepo)
	return p, wt, bare
}

func TestReadWorktreeConfigGrammar(t *testing.T) {
	cfg, err := parseGitConfig([]byte("# c\n; c\n[core]\n\tBare = false ; inline\n\tFlag\n[remote \"or\\\"ig\"]\n\turl = \"a#b\\tc\" # x\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []gitConfigEntry{{"core", "", "bare", "false"}, {"core", "", "flag", "true"}, {"remote", `or"ig`, "url", "a#b\tc"}}
	if len(cfg.entries) != len(want) {
		t.Fatalf("%+v", cfg.entries)
	}
	for i := range want {
		if cfg.entries[i] != want[i] {
			t.Fatalf("%d: %+v", i, cfg.entries[i])
		}
	}
	for _, bad := range []string{"key = v\n", "[core]\nk = a \\\n", "[core\n", "[core]\n9k = v\n", "[core]\nk = \"open\n"} {
		if _, err := parseGitConfig([]byte(bad)); !errors.Is(err, ErrOriginUnsafe) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestOriginURLFromWorktreeFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := originURL(dir); !errors.Is(err, ErrNoOrigin) {
		t.Fatal(err)
	}
	gd := filepath.Join(dir, ".git")
	_ = os.MkdirAll(gd, 0o755)
	_ = os.WriteFile(filepath.Join(gd, "config"), []byte("[remote \"origin\"]\n\turl = https://example.com/g/r.git\n"), 0o644)
	if u, err := originURL(dir); err != nil || u != "https://example.com/g/r.git" {
		t.Fatal(u, err)
	}
	// A linked worktree: .git file with a relative gitdir, and a relative commondir.
	wt := filepath.Join(dir, "wt")
	wgd := filepath.Join(gd, "worktrees", "wt")
	_ = os.MkdirAll(wgd, 0o755)
	_ = os.MkdirAll(wt, 0o755)
	_ = os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: ../.git/worktrees/wt\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wgd, "commondir"), []byte("../..\n"), 0o644)
	if u, err := originURL(wt); err != nil || u != "https://example.com/g/r.git" {
		t.Fatal(u, err)
	}
	_ = os.WriteFile(filepath.Join(wgd, "commondir"), []byte(gd+"\n"), 0o644) // absolute
	if u, err := originURL(wt); err != nil || u != "https://example.com/g/r.git" {
		t.Fatal(u, err)
	}
	for _, cfg := range []string{
		"[remote \"origin\"]\n\turl = a\n\turl = b\n",
		"[remote \"origin\"]\n\turl = a\n[core]\n\tbare = false\n[remote \"origin\"]\n\tfetch = x\n",
	} {
		_ = os.WriteFile(filepath.Join(gd, "config"), []byte(cfg), 0o644)
		_, err := originURL(dir)
		_, _, kerr := originKindOf(dir)
		if !errors.Is(err, ErrOriginUnsafe) && !errors.Is(kerr, ErrOriginUnsafe) {
			t.Errorf("%q: %v / %v", cfg, err, kerr)
		}
	}
}

func TestOriginKindTable(t *testing.T) {
	withGitHosts(t, "example.com")
	dir := t.TempDir()
	gd := filepath.Join(dir, ".git")
	_ = os.MkdirAll(gd, 0o755)
	for url, want := range map[string]originKind{
		"https://github.com/o/r.git":    originGitHub,
		"/tmp/origin.git":               originLocal,
		"https://example.com/g/r.git":   originGitLab,
		"git@example.com:g/r.git":       originRefused,
		"https://other.example.org/g/r": originRefused,
		"https://example.com/onlyone":   originRefused,
	} {
		_ = os.WriteFile(filepath.Join(gd, "config"), []byte("[remote \"origin\"]\n\turl = "+url+"\n"), 0o644)
		if k, _, err := originKindOf(dir); err != nil || k != want {
			t.Errorf("%s: %v %v", url, k, err)
		}
	}
}

func TestRunWriteAllowList(t *testing.T) {
	_, wt, _ := gitlabWorktree(t)
	if err := checkPushConfig(wt); err != nil {
		t.Fatalf("a plain clone must pass: %v", err)
	}
	_, common, _ := gitDirs(wt)
	cfgPath := filepath.Join(common, "config")
	orig, _ := os.ReadFile(cfgPath)
	for _, extra := range []string{
		"[http]\n\tsslVerify = false\n", "[http]\n\tproxy = http://x\n", "[http \"https://example.com/\"]\n\tsslCAInfo = /x\n",
		"[http]\n\tcurloptResolve = x\n", "[url \"https://evil/\"]\n\tinsteadOf = https://example.com/\n",
		"[url \"https://evil/\"]\n\tpushInsteadOf = https://example.com/\n", "[http]\n\textraHeader = X: y\n",
		"[credential]\n\thelper = x\n", "[core]\n\tfsmonitor = x\n", "[core]\n\thooksPath = /x\n",
		"[remote \"origin\"]\n\tpushurl = https://evil/\n", "[include]\n\tpath = x\n",
	} {
		_ = os.WriteFile(cfgPath, append(append([]byte{}, orig...), []byte(extra)...), 0o644)
		if err := checkPushConfig(wt); !errors.Is(err, ErrOriginUnsafe) {
			t.Errorf("%q accepted: %v", extra, err)
		}
	}
	_ = os.WriteFile(cfgPath, append(append([]byte{}, orig...), []byte("[remote \"origin\"]\n\tpushurl = DISABLED\n")...), 0o644)
	if err := checkPushConfig(wt); !errors.Is(err, ErrOriginUnsafe) { // a second origin section
		t.Errorf("a second origin section accepted: %v", err)
	}
	gitDir, _, _ := gitDirs(wt)
	_ = os.WriteFile(cfgPath, orig, 0o644)
	_ = os.WriteFile(filepath.Join(gitDir, "config.worktree"), []byte("[http]\n\tproxy = x\n"), 0o644)
	if err := checkPushConfig(wt); !errors.Is(err, ErrOriginUnsafe) {
		t.Errorf("config.worktree not checked: %v", err)
	}
}

func TestPushRepoTargetIsRepoURL(t *testing.T) {
	p, wt, _ := gitlabWorktree(t)
	var gotURL string
	old := pushWrite
	pushWrite = func(_ context.Context, _, _, pushURL, _, _ string) (string, error) { gotURL = pushURL; return "", nil }
	t.Cleanup(func() { pushWrite = old })
	ctx := context.Background()
	if err := p.PushRepo(ctx, wt, "qa-auto/tc-1", "https://example.com/group/sub/monorepo"); err != nil {
		t.Fatal(err)
	}
	if gotURL != "https://example.com/group/sub/monorepo.git" {
		t.Fatal(gotURL)
	}
	for _, repo := range []string{"", "https://example.com/Group/Other.git", "not a url"} {
		if err := p.PushRepo(ctx, wt, "qa-auto/tc-1", repo); !errors.Is(err, ErrOriginUnsafe) {
			t.Errorf("%q: %v", repo, err)
		}
	}
}

func TestPushRepoRefusesUnparseableRepoURL(t *testing.T) {
	p, wt, _ := gitlabWorktree(t)
	called := false
	old := pushWrite
	pushWrite = func(context.Context, string, string, string, string, string) (string, error) {
		called = true
		return "", nil
	}
	t.Cleanup(func() { pushWrite = old })
	if err := p.PushRepo(context.Background(), wt, "qa-auto/tc-1", "Group/Sub/Monorepo"); !errors.Is(err, ErrOriginUnsafe) || called {
		t.Fatalf("err=%v called=%v (never a GitHub URL from fetchURL)", err, called)
	}
}

func TestPushGitLabNoWriteTokenRunsNoGit(t *testing.T) {
	p, wt, _ := gitlabWorktree(t)
	t.Setenv(WriteTokenEnvName("example.com"), "")
	called := false
	old := pushWrite
	pushWrite = func(context.Context, string, string, string, string, string) (string, error) {
		called = true
		return "", nil
	}
	t.Cleanup(func() { pushWrite = old })
	err := p.PushRepo(context.Background(), wt, "qa-auto/tc-1", glTestRepo)
	if !errors.Is(err, ErrNoWriteToken) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

func TestWriteEnvGitSeesOnlyWriteHelper(t *testing.T) {
	withGitHosts(t, "example.com")
	t.Setenv(WriteTokenEnvName("example.com"), fakeToken)
	t.Setenv(TokenEnvName("example.com"), "read-token-value")
	t.Setenv("GH_TOKEN", "gh-token-value")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(privateGitConfig("example.com")), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "objects"), 0o700)
	_ = os.MkdirAll(filepath.Join(dir, "refs"), 0o700)
	env := writeEnv("example.com", dir)
	out, err := runEnv(context.Background(), dir, env, 10*time.Second, "git", "config", "--get-all", "credential.https://example.com.helper")
	if err != nil {
		t.Fatal(err)
	}
	var helpers []string
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			helpers = append(helpers, l)
		}
	}
	if len(helpers) != 1 || !strings.Contains(helpers[0], WriteTokenEnvName("example.com")) || strings.Contains(helpers[0], TokenEnvName("example.com")+"}") {
		t.Fatalf("helpers %q", out)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C", "GIT_DIR=" + dir} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{"GH_TOKEN", "read-token-value", "GIT_CONFIG_KEY_"} {
		if strings.Contains(joined, bad) {
			t.Errorf("env carries %s", bad)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "config")); strings.Contains(string(b), fakeToken) {
		t.Error("the token is in the config file")
	}
}

func TestRunWritePrivateGitDir(t *testing.T) {
	p, wt, bare := gitlabWorktree(t)
	if err := os.WriteFile(filepath.Join(wt, "spec.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(context.Background(), wt, "test(TC-1): automate x", []string{"spec.ts"}); err != nil {
		t.Fatal(err)
	}
	sha, err := p.HeadSHA(context.Background(), wt)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkPushConfig(wt); err != nil {
		t.Fatal(err)
	}
	// Planted AFTER the check: none of it may be used by the push.
	_, common, _ := gitDirs(wt)
	f, _ := os.OpenFile(filepath.Join(common, "config"), os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("[http \"https://example.com/\"]\n\tsslVerify = false\n[url \"/nonexistent/\"]\n\tinsteadOf = " + bare + "\n[core]\n\thooksPath = /nonexistent\n")
	f.Close()
	before, _ := filepath.Glob(filepath.Join(os.TempDir(), "qa-push-*"))
	if out, err := runWrite(context.Background(), wt, "example.com", bare, sha, "qa-auto/tc-1"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := wtGit(t, bare, "rev-parse", "refs/heads/qa-auto/tc-1"); got != sha {
		t.Fatalf("pushed %s, want %s", got, sha)
	}
	// Same SHA again: a no-op that succeeds (idempotent publish).
	if out, err := runWrite(context.Background(), wt, "example.com", bare, sha, "qa-auto/tc-1"); err != nil {
		t.Fatalf("re-push: %v: %s", err, out)
	}
	after, _ := filepath.Glob(filepath.Join(os.TempDir(), "qa-push-*"))
	if len(after) > len(before) {
		t.Fatal("the private git directory was left behind")
	}
}

func TestRunWriteIgnoresPrePushHook(t *testing.T) {
	p, wt, bare := gitlabWorktree(t)
	_ = os.WriteFile(filepath.Join(wt, "a.ts"), []byte("y"), 0o644)
	if err := p.Commit(context.Background(), wt, "c", []string{"a.ts"}); err != nil {
		t.Fatal(err)
	}
	sha, _ := p.HeadSHA(context.Background(), wt)
	_, common, _ := gitDirs(wt)
	hook := filepath.Join(common, "hooks", "pre-push")
	_ = os.MkdirAll(filepath.Dir(hook), 0o755)
	marker := filepath.Join(t.TempDir(), "ran")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+marker+"\nexit 1\n"), 0o755)
	if out, err := runWrite(context.Background(), wt, "example.com", bare, sha, "qa-auto/tc-1"); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the pre-push hook ran")
	}
}

func TestPushRejectionMapping(t *testing.T) {
	base := errors.New("git failed")
	for out, want := range map[string]error{
		" ! [remote rejected] qa-auto/x -> qa-auto/x (pre-receive hook declined)\nremote: You are not allowed to push code to protected branches": ErrWriteTokenRejected,
		" ! [rejected]        qa-auto/x -> qa-auto/x (fetch first)":                                                                               ErrBranchExists,
		"remote: HTTP Basic: Access denied":                              ErrWriteTokenRejected,
		"fatal: Authentication failed for 'https://example.com/'":        ErrWriteTokenRejected,
		"fatal: unable to access: The requested URL returned error: 403": ErrWriteTokenRejected,
	} {
		if err := pushRejection(out, base, "example.com", "qa-auto/x"); !errors.Is(err, want) {
			t.Errorf("%q: %v", out, err)
		}
	}
	if err := pushRejection(" ! [remote rejected] x (pre-receive hook declined)", base, "h", "b"); err != base {
		t.Errorf("other remote rejections pass through: %v", err)
	}
}

func TestCommitGitLabAppliesGlSafeCommit(t *testing.T) {
	p, wt, _ := gitlabWorktree(t)
	_ = os.WriteFile(filepath.Join(wt, "s.ts"), []byte("1"), 0o644)
	if err := p.Commit(context.Background(), wt, "Closes #1 test", []string{"s.ts"}); err != nil {
		t.Fatal(err)
	}
	if got := wtGit(t, wt, "log", "-1", "--format=%s"); got != "Clos"+zw+"es #1 test" {
		t.Fatalf("%q", got)
	}
	// A GitHub origin is unchanged.
	gp, groot := automationPool(t)
	gwt, err := gp.AddWorktree(context.Background(), "auto", "qa-auto/tc-2", "main")
	if err != nil {
		t.Fatal(err)
	}
	wtGit(t, filepath.Join(groot, "auto"), "remote", "set-url", "origin", "https://github.com/o/r.git")
	_ = os.WriteFile(filepath.Join(gwt, "s.ts"), []byte("1"), 0o644)
	if err := gp.Commit(context.Background(), gwt, "Closes #1 test", []string{"s.ts"}); err != nil {
		t.Fatal(err)
	}
	if got := wtGit(t, gwt, "log", "-1", "--format=%s"); got != "Closes #1 test" {
		t.Fatalf("%q", got)
	}
}

func TestCommitGitLabIdempotent(t *testing.T) {
	p, wt, _ := gitlabWorktree(t)
	_ = os.WriteFile(filepath.Join(wt, "s.ts"), []byte("1"), 0o644)
	ctx := context.Background()
	if err := p.Commit(ctx, wt, "test(TC-1): automate", []string{"s.ts"}); err != nil {
		t.Fatal(err)
	}
	head, _ := p.HeadSHA(ctx, wt)
	if err := p.Commit(ctx, wt, "test(TC-1): automate", []string{"s.ts"}); err != nil {
		t.Fatalf("a retried commit must be a no-op: %v", err)
	}
	if again, _ := p.HeadSHA(ctx, wt); again != head {
		t.Fatal("a second commit was made")
	}
}

func TestPushOpenPRGitHubUnchanged(t *testing.T) {
	p, wt, bare := gitlabWorktree(t)
	_ = bare
	// Back to the local origin: Push goes through run as before, via both entry points.
	_, common, _ := gitDirs(wt)
	_ = common
	wtGit(t, wt, "remote", "set-url", "origin", bare)
	_ = os.WriteFile(filepath.Join(wt, "g.ts"), []byte("g"), 0o644)
	ctx := context.Background()
	if err := p.Commit(ctx, wt, "c", []string{"g.ts"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, "qa-auto/tc-1"); err != nil {
		t.Fatal(err)
	}
	if err := p.PushRepo(ctx, wt, "qa-auto/tc-1", "https://example.com/ignored/for-local"); err != nil {
		t.Fatal(err)
	}
}

// CASE_AUTO_PR.md §3.1: ContinueWorktree keeps the branch's worktree (reset to origin/<branch>)
// or re-creates it from origin/<branch>; the next push is a fast-forward and BranchAddedFiles
// lists what the branch adds. A branch missing on origin is refused.
func TestContinueWorktree(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	branch := AutoJobBranch("TC-AB-002", time.Unix(1_800_000_000, 0))
	if _, err := p.ContinueWorktree(ctx, "auto", branch, "main"); err == nil {
		t.Fatal("a branch missing on origin was continued")
	}
	wt, err := p.AddWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	spec := "tests/web/ab/TC-AB-002.spec.ts"
	write := func(dir, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "tests/web/ab"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, spec), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(wt, "test('TC-AB-002 a', async () => {});\n")
	if err := p.Commit(ctx, wt, "test(TC-AB-002): checkpoint 1", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, branch); err != nil {
		t.Fatal(err)
	}
	// Leftovers of the earlier job: an uncommitted edit and an untracked file.
	write(wt, "dirty\n")
	if err := os.WriteFile(filepath.Join(wt, "stray.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(wt, ".git") // the worktree is kept, not re-created
	before, _ := os.Stat(marker)
	got, err := p.ContinueWorktree(ctx, "auto", branch, "main")
	if err != nil || got != wt {
		t.Fatalf("continue: %q %v", got, err)
	}
	after, _ := os.Stat(marker)
	if before == nil || after == nil || !os.SameFile(before, after) {
		t.Error("the worktree was re-created")
	}
	if b, _ := os.ReadFile(filepath.Join(wt, spec)); string(b) != "test('TC-AB-002 a', async () => {});\n" {
		t.Fatalf("not reset to origin/<branch>: %q", b)
	}
	if _, err := os.Stat(filepath.Join(wt, "stray.txt")); err == nil {
		t.Error("untracked file kept")
	}
	if files, err := p.BranchAddedFiles(ctx, wt, "main"); err != nil || len(files) != 1 || files[0] != spec {
		t.Fatalf("added files %v %v", files, err)
	}
	if files, err := p.BranchModifiedFiles(ctx, wt, "main"); err != nil || len(files) != 0 {
		t.Fatalf("modified files %v %v", files, err)
	}
	// Worktree gone (cleaned up): re-created from origin/<branch>, and a new commit fast-forwards.
	if err := p.RemoveWorktree(ctx, "auto", branch); err != nil {
		t.Fatal(err)
	}
	wt2, err := p.ContinueWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt2, spec)); err != nil {
		t.Fatal("re-created worktree does not hold the branch's commit")
	}
	write(wt2, "test('TC-AB-002 b', async () => {});\n")
	if err := p.Commit(ctx, wt2, "test(TC-AB-002): checkpoint 1", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt2, branch); err != nil {
		t.Fatalf("push onto the continued branch: %v", err)
	}
	if out := wtGit(t, filepath.Join(filepath.Dir(root), "origin.git"), "log", "--oneline", branch); strings.Count(out, "checkpoint 1") != 2 {
		t.Fatalf("origin history %q", out)
	}
}

// A job file deleted in the worktree is committed as a deletion once; the next checkpoint names the
// same path again (gone from disk and index) and must not fail with "pathspec did not match".
func TestCommitDeletedPathTwice(t *testing.T) {
	p, _ := automationPool(t)
	ctx := context.Background()
	wt, err := p.AddWorktree(ctx, "auto", "qa-auto/tc-del-001", "main")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(wt, "a.ts"), []byte("a"), 0o644)
	_ = os.WriteFile(filepath.Join(wt, "b.ts"), []byte("b"), 0o644)
	if err := p.Commit(ctx, wt, "c1", []string{"a.ts", "b.ts"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(wt, "a.ts")); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(wt, "b.ts"), []byte("b2"), 0o644)
	if err := p.Commit(ctx, wt, "c2", []string{"a.ts", "b.ts"}); err != nil {
		t.Fatalf("the deletion must be staged: %v", err)
	}
	if got := wtGit(t, wt, "show", "--name-status", "--format=", "HEAD"); !strings.Contains(got, "D\ta.ts") {
		t.Fatalf("deletion not committed: %q", got)
	}
	_ = os.WriteFile(filepath.Join(wt, "b.ts"), []byte("b3"), 0o644)
	if err := p.Commit(ctx, wt, "c3", []string{"a.ts", "b.ts"}); err != nil {
		t.Fatalf("a path deleted earlier must be skipped: %v", err)
	}
	if _, err := p.DiffStat(ctx, wt, []string{"a.ts", "b.ts"}); err != nil {
		t.Fatalf("DiffStat: %v", err)
	}
	// Only vanished paths: nothing is staged, and the commit reports nothing to commit.
	if err := p.Commit(ctx, wt, "c4", []string{"a.ts"}); err == nil || !strings.Contains(err.Error(), "nothing to commit") {
		t.Fatalf("want nothing to commit, got %v", err)
	}
}

// Regression (job qa-auto/tc-audlog-010): a checkpoint whose files equal HEAD, in a worktree that
// carries the node_modules link, must report "nothing to commit" (not git's "nothing added to
// commit but untracked files present"); the link must never show as untracked; the job branch must
// not track origin/main; and a push after someone else pushed to the pull request's branch must
// fetch that branch and fast-forward onto it instead of being rejected.
func TestCheckpointSyncsWithPRBranch(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	// The clone has node_modules; the worktree gets a symlink to it.
	if err := os.MkdirAll(filepath.Join(root, "auto", "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	branch := AutoJobBranch("TC-AUDLOG-010", time.Unix(1_800_000_000, 0))
	wt, err := p.AddWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := p.LinkNodeModules("auto", wt); !ok || err != nil {
		t.Fatalf("link: %v %v", ok, err)
	}
	// The node_modules link is excluded: the worktree is clean.
	if st := wtGit(t, wt, "status", "--porcelain"); st != "" {
		t.Fatalf("worktree not clean: %q", st)
	}
	// A new job branch has no upstream yet (never origin/main).
	if out, err := exec.Command("git", "-C", wt, "rev-parse", "--abbrev-ref", "@{u}").CombinedOutput(); err == nil {
		t.Fatalf("new branch tracks %q", out)
	}
	spec := "TC-AUDLOG-010.spec.ts"
	if err := os.WriteFile(filepath.Join(wt, spec), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(ctx, wt, "checkpoint 1", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, branch); err != nil {
		t.Fatal(err)
	}
	// After the push the branch tracks its own branch on origin.
	if out := wtGit(t, wt, "rev-parse", "--abbrev-ref", "@{u}"); out != "origin/"+branch {
		t.Fatalf("upstream %q", out)
	}
	// Same bytes again: nothing to commit, recognisable by the checkpoint.
	if err := p.Commit(ctx, wt, "checkpoint 2", []string{spec}); !errors.Is(err, ErrNothingToCommit) {
		t.Fatalf("want ErrNothingToCommit, got %v", err)
	}
	// Someone pushes to the pull request's branch from another clone.
	other := filepath.Join(filepath.Dir(root), "other")
	wtGit(t, filepath.Dir(root), "clone", "-b", branch, filepath.Join(filepath.Dir(root), "origin.git"), other)
	if err := os.WriteFile(filepath.Join(other, "fix.ts"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtGit(t, other, "add", "fix.ts")
	wtGit(t, other, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-m", "manual fix")
	wtGit(t, other, "push", "origin", branch)
	// The job writes another checkpoint and pushes: it must land on top of the manual fix.
	if err := os.WriteFile(filepath.Join(wt, spec), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(ctx, wt, "checkpoint 3", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, branch); err != nil {
		t.Fatalf("push after the PR branch moved: %v", err)
	}
	log := wtGit(t, filepath.Join(filepath.Dir(root), "origin.git"), "log", "--format=%s", branch)
	if !strings.HasPrefix(log, "checkpoint 3\nmanual fix\ncheckpoint 1") {
		t.Fatalf("origin history %q", log)
	}
}

// CASE_AUTO_PR.md §3.3: before ready, the job branch is rebased onto the latest origin/<base> and
// force-pushed with a lease; a branch already on top of the base is left alone; a conflict is
// aborted and leaves origin untouched.
func TestRebaseOnBase(t *testing.T) {
	p, root := automationPool(t)
	ctx := context.Background()
	tmp := filepath.Dir(root)
	originDir := filepath.Join(tmp, "origin.git")
	seed := filepath.Join(tmp, "seed")
	// The job's worktree off origin/main, with one pushed checkpoint.
	if err := p.FetchOrigin(ctx, "auto"); err != nil {
		t.Fatal(err)
	}
	branch := AutoJobBranch("TC-RB-001", time.Unix(1_800_000_000, 0))
	wt, err := p.AddWorktree(ctx, "auto", branch, "main")
	if err != nil {
		t.Fatal(err)
	}
	spec := "TC-RB-001.spec.ts"
	if err := os.WriteFile(filepath.Join(wt, spec), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := p.Commit(ctx, wt, "checkpoint 1", []string{spec}); err != nil {
		t.Fatal(err)
	}
	if err := p.Push(ctx, wt, branch); err != nil {
		t.Fatal(err)
	}
	// Base unchanged: nothing to rewrite.
	if rewrote, err := p.RebaseOnBase(ctx, wt, branch, "main"); err != nil || rewrote {
		t.Fatalf("up to date: rewrote=%v err=%v", rewrote, err)
	}
	// The base moves on origin.
	if err := os.WriteFile(filepath.Join(seed, "base.ts"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtGit(t, seed, "add", "base.ts")
	wtGit(t, seed, "commit", "-m", "base moved")
	wtGit(t, seed, "push", "origin", "main")
	rewrote, err := p.RebaseOnBase(ctx, wt, branch, "main")
	if err != nil || !rewrote {
		t.Fatalf("rebase: rewrote=%v err=%v", rewrote, err)
	}
	// origin's job branch is now checkpoint 1 on top of the moved base.
	if log := wtGit(t, originDir, "log", "--format=%s", branch); !strings.HasPrefix(log, "checkpoint 1\nbase moved\ninit") {
		t.Fatalf("origin history %q", log)
	}
	// A conflicting base change: aborted, error, origin's branch unchanged, worktree clean.
	before := wtGit(t, originDir, "rev-parse", branch)
	wtGit(t, seed, "pull", "-q", "origin", "main")
	if err := os.WriteFile(filepath.Join(seed, spec), []byte("conflict\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wtGit(t, seed, "add", spec)
	wtGit(t, seed, "commit", "-m", "conflicting base")
	wtGit(t, seed, "push", "origin", "main")
	if rewrote, err := p.RebaseOnBase(ctx, wt, branch, "main"); err == nil || rewrote {
		t.Fatalf("conflict: rewrote=%v err=%v", rewrote, err)
	}
	if after := wtGit(t, originDir, "rev-parse", branch); after != before {
		t.Fatalf("origin branch moved on a conflict: %s -> %s", before, after)
	}
	if st := wtGit(t, wt, "status", "--porcelain"); st != "" {
		t.Fatalf("worktree not clean after abort: %q", st)
	}
	// Refusals: a non-job branch and an invalid base.
	if _, err := p.RebaseOnBase(ctx, wt, "main", "main"); err == nil {
		t.Error("non qa-auto branch accepted")
	}
	if _, err := p.RebaseOnBase(ctx, wt, branch, "-x"); err == nil {
		t.Error("invalid base accepted")
	}
}
