package repopool

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// withGitHosts sets the QA_GIT_HOSTS allowlist the way the server does at startup and restores
// the previous one when the test ends.
// fakeToken is a placeholder for the credential-helper tests; it is not a credential.
const fakeToken = "not-a-real-token-for-tests"

func withGitHosts(t *testing.T, raw string) {
	t.Helper()
	t.Setenv(EnvGitHosts, raw)
	old := GitHosts()
	hosts, _ := ParseGitHosts(os.Getenv(EnvGitHosts))
	SetGitHosts(hosts)
	t.Cleanup(func() { SetGitHosts(old) })
}

func TestParseGitHostsAndTokenName(t *testing.T) {
	hosts, bad := ParseGitHosts(" Git.Example.com, github.com,, git.example.com, https://x.example.com, h.example.com:8443, a/b, scm.example.org ")
	if strings.Join(hosts, ",") != "git.example.com,scm.example.org" {
		t.Fatalf("hosts = %v", hosts)
	}
	if len(bad) != 3 {
		t.Fatalf("invalid = %v", bad)
	}
	if got := TokenEnvName("git.example.com"); got != "QA_GIT_TOKEN__GIT_EXAMPLE_COM" {
		t.Fatalf("token name = %q", got)
	}
	if got := TokenEnvName("scm-1.example.org"); got != "QA_GIT_TOKEN__SCM_1_EXAMPLE_ORG" {
		t.Fatalf("token name = %q", got)
	}
}

func TestValidateRepoURL_GitHosts(t *testing.T) {
	selfHosted := []string{"https://git.example.com/group/monorepo", "https://git.example.com/group/sub/monorepo.git", "https://GIT.example.com/a_b/c.d-e"}
	withGitHosts(t, "")
	for _, s := range selfHosted {
		if err := ValidateRepoURL(s); err == nil {
			t.Errorf("%q accepted without QA_GIT_HOSTS", s)
		}
		if RepoHost(s) != "" || IsGitHub(s) {
			t.Errorf("%q has a host without QA_GIT_HOSTS", s)
		}
	}
	withGitHosts(t, "git.example.com")
	for _, s := range selfHosted {
		if err := ValidateRepoURL(s); err != nil {
			t.Errorf("%q rejected: %v", s, err)
		}
		if RepoHost(s) != "git.example.com" || IsGitHub(s) {
			t.Errorf("%q host = %q", s, RepoHost(s))
		}
	}
	for _, s := range []string{
		"https://git.example.com/repo",                 // no group
		"http://git.example.com/group/repo",            // not https
		"https://user:tok@git.example.com/group/repo",  // userinfo
		"https://git.example.com:8443/group/repo",      // port
		"https://git.example.com/group/repo?x=1",       // query
		"https://git.example.com/group/repo#frag",      // fragment
		"https://git.example.com/group/../repo",        // dot segment
		"https://git.example.com/group//repo",          // empty segment
		"https://git.example.com/group/-/tree/main",    // a web URL, not a repo
		"https://git.example.com/group/repo/",          // trailing slash
		"https://git.example.com/group/re%2Fpo",        // escapes
		"https://other.example.com/group/repo",         // host not allowed
		"https://git.example.com.evil.test/group/repo", // suffix trick
		"https://git.example.com/a/b/c/d/e/f/g/h/repo", // too deep
		"https://git.example.com/group/repo.git.git",
	} {
		if err := ValidateRepoURL(s); err == nil {
			t.Errorf("%q must be rejected", s)
		}
	}
	// GitHub stays exactly as before.
	if err := ValidateRepoURL("https://github.com/org/repo"); err != nil {
		t.Fatal(err)
	}
	if err := ValidateRepoURL("https://github.com/org/sub/repo"); err == nil {
		t.Fatal("a GitHub URL with three segments must stay rejected")
	}
}

func TestNormalizeRepo_GitHosts(t *testing.T) {
	withGitHosts(t, "git.example.com")
	for _, s := range []string{"https://git.example.com/Group/Sub/Monorepo.git", "https://git.example.com/group/sub/monorepo", "https://git.example.com/group/sub/monorepo/"} {
		if got := NormalizeRepo(s); got != "git.example.com/group/sub/monorepo" {
			t.Errorf("%q -> %q", s, got)
		}
	}
	// GitHub forms are unchanged.
	if got := NormalizeRepo("https://github.com/Org/Repo.git"); got != "org/repo" {
		t.Fatalf("github -> %q", got)
	}
	// A clone's origin with a token in it still compares equal to the stored URL, without the token.
	if NormalizeRepo("https://oauth2:secret@git.example.com/group/monorepo.git") == "git.example.com/group/monorepo" {
		t.Fatal("userinfo URLs must not normalise to the allowed form")
	}
}

func TestOwnerAllowed_GitHosts(t *testing.T) {
	withGitHosts(t, "git.example.com")
	p := &Pool{AllowedOwners: []string{"acme"}}
	if !p.OwnerAllowed("https://github.com/acme/r") || p.OwnerAllowed("https://github.com/other/r") {
		t.Fatal("GitHub owner allowlist changed")
	}
	if !p.OwnerAllowed("https://git.example.com/group/monorepo") {
		t.Fatal("a repo on an allowed host must pass regardless of AllowedOwners")
	}
	// An owner named like the host on GitHub is not the host.
	if p.OwnerAllowed("https://github.com/git.example.com/r") {
		t.Fatal("GitHub owner spoofing the host")
	}
}

func TestMirrorRemoteAndFetchURL_GitHosts(t *testing.T) {
	withGitHosts(t, "git.example.com")
	if got := mirrorRemote("https://git.example.com/Group/Monorepo"); got != "https://git.example.com/Group/Monorepo.git" {
		t.Fatalf("mirror remote = %q", got)
	}
	if got := mirrorRemote("https://git.example.com/group/sub/monorepo.git"); got != "https://git.example.com/group/sub/monorepo.git" {
		t.Fatalf("mirror remote = %q", got)
	}
	if got := mirrorRemote("https://github.com/Acme/Repo"); got != "https://github.com/acme/repo.git" {
		t.Fatalf("github mirror remote = %q", got)
	}
}

func TestChildEnv_GitHostCredentialHelper(t *testing.T) {
	const secret = "tok-VALUE-never-in-config"
	withGitHosts(t, "")
	t.Setenv("QA_GIT_TOKEN__GIT_EXAMPLE_COM", secret)
	if env := strings.Join(childEnv(), "\n"); strings.Contains(env, secret) || strings.Contains(env, "git.example.com") {
		t.Fatalf("without QA_GIT_HOSTS nothing host-specific may be added: %s", env)
	}

	withGitHosts(t, "git.example.com,scm.example.org")
	t.Setenv("QA_GIT_TOKEN__GIT_EXAMPLE_COM", secret)
	t.Setenv("DB_PASSWORD", "dbsecret")
	env := childEnv("/data/repos/a")
	var helper, passed string
	count := ""
	for _, e := range env {
		switch {
		case strings.HasPrefix(e, "GIT_CONFIG_KEY_") && strings.HasSuffix(e, "=credential.https://git.example.com.helper"):
			idx := strings.TrimSuffix(strings.TrimPrefix(e, "GIT_CONFIG_KEY_"), "=credential.https://git.example.com.helper")
			for _, v := range env {
				if strings.HasPrefix(v, "GIT_CONFIG_VALUE_"+idx+"=") {
					helper = strings.TrimPrefix(v, "GIT_CONFIG_VALUE_"+idx+"=")
				}
			}
		case strings.HasPrefix(e, "QA_GIT_TOKEN__GIT_EXAMPLE_COM="):
			passed = strings.TrimPrefix(e, "QA_GIT_TOKEN__GIT_EXAMPLE_COM=")
		case strings.HasPrefix(e, "GIT_CONFIG_COUNT="):
			count = e
		}
	}
	if passed != secret {
		t.Fatal("the token variable must be passed through to the child")
	}
	if helper == "" || strings.Contains(helper, secret) || !strings.Contains(helper, "$QA_GIT_TOKEN__GIT_EXAMPLE_COM") && !strings.Contains(helper, "${QA_GIT_TOKEN__GIT_EXAMPLE_COM}") {
		t.Fatalf("helper must name the variable, never hold the value: %q", helper)
	}
	if count != "GIT_CONFIG_COUNT=3" { // gh helper, one safe.directory, one host with a token
		t.Fatalf("count = %q (a host without a token gets no helper)", count)
	}
	all := strings.Join(env, "\n")
	if strings.Contains(all, "dbsecret") || strings.Contains(all, "scm.example.org") {
		t.Fatalf("unexpected env: %s", all)
	}
}

// The helper really answers git's "get" with the token from the environment, and nothing else.
func TestCredentialHelperRuns(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	script := strings.TrimPrefix(credentialHelper("git.example.com", TokenEnvName("git.example.com")), "!")
	run := func(op string) string {
		cmd := exec.Command("sh", "-c", script+` "$@"`, "helper", op)
		cmd.Env = []string{"QA_GIT_TOKEN__GIT_EXAMPLE_COM=" + fakeToken}
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		return string(out)
	}
	if got := run("get"); got != "username=oauth2\n"+"pass"+"word="+fakeToken+"\n" {
		t.Fatalf("get = %q", got)
	}
	if got := run("store"); got != "" {
		t.Fatalf("store = %q", got)
	}
}

// End to end against a local "self-hosted" origin: ReadTree fetches through mirrorRemote, and the
// monorepo layout (automation/docs/...) is returned with repo-relative paths.
func TestReadTree_GitHostMonorepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	withGitHosts(t, "git.example.com")
	src := t.TempDir()
	gitT(t, src, "init", "-q", "-b", "main")
	for rel, body := range map[string]string{"automation/docs/a.md": "# A\n", "src/main.go": "package main\n", "docs/root.md": "root\n"} {
		p := filepath.Join(src, rel)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitT(t, src, "add", "-A")
	gitT(t, src, "commit", "-q", "-m", "one")
	var asked string
	old := mirrorRemote
	mirrorRemote = func(u string) string { asked = fetchURL(u); return src }
	t.Cleanup(func() { mirrorRemote = old })

	p := New(t.TempDir())
	_, files, err := p.ReadTree(context.Background(), 3, "https://git.example.com/group/monorepo", "main",
		func(s string) bool { return strings.HasPrefix(s, "automation/") }, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if asked != "https://git.example.com/group/monorepo.git" {
		t.Fatalf("fetch URL = %q", asked)
	}
	if len(files) != 1 || string(files["automation/docs/a.md"]) != "# A\n" {
		t.Fatalf("files = %v", files)
	}
	// Not an allowed host: refused before any git runs.
	withGitHosts(t, "")
	if _, _, err := p.ReadTree(context.Background(), 3, "https://git.example.com/group/monorepo", "main", nil, 1<<20); err == nil {
		t.Fatal("a host outside QA_GIT_HOSTS must be refused")
	}
}

func TestSubDirValidationAndProjectDir(t *testing.T) {
	for _, s := range []string{"", "automation", "qa/e2e", "a.b_c-d"} {
		if err := ValidateSubDir(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"/abs", "../x", "a/../b", ".hidden", "a//b", "x.branches", "a b", "x.lock"} {
		err := ValidateSubDir(s)
		var ie *InputError
		if err == nil || !errors.As(err, &ie) || !strings.HasPrefix(ie.Msg, "sub_dir") {
			t.Errorf("%q: want a sub_dir input error, got %v", s, err)
		}
	}
	if ProjectDir("o/r", "") != "o/r" || ProjectDir("o/r", "automation") != "o/r/automation" {
		t.Fatal("ProjectDir")
	}
}

func TestVerifyRepoSub_PlaywrightInSubDir(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "o", "r")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := New(root)
	// No config anywhere: fails at the root and in the missing sub_dir.
	if rep := p.VerifyRepoSub(context.Background(), "https://github.com/o/r", "o/r", "automation", true); rep.OK {
		t.Fatal("missing sub_dir must fail")
	}
	if err := os.MkdirAll(filepath.Join(repo, "automation", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "automation", "playwright.config.ts"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep := p.VerifyRepoSub(context.Background(), "https://github.com/o/r", "o/r", "automation", true)
	var pw Check
	for _, c := range rep.Checks {
		if c.Name == "playwright" {
			pw = c
		}
	}
	if !pw.OK || pw.Detail != "found automation/playwright.config.ts" {
		t.Fatalf("playwright check = %+v", pw)
	}
	if rep := p.VerifyRepoSub(context.Background(), "https://github.com/o/r", "o/r", "../x", true); rep.OK || rep.Checks[0].Name != "sub_dir" {
		t.Fatalf("bad sub_dir = %+v", rep)
	}
}

func TestOpenPRRefusesNonGitHubOrigin(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	p, _ := automationPool(t)
	wt, err := p.AddWorktree(context.Background(), "auto", "qa-auto/tc-a-002", "main")
	if err != nil {
		t.Fatal(err)
	}
	// An origin on another host: refused before gh is started.
	gitT(t, wt, "remote", "set-url", "origin", "https://git.example.com/group/monorepo.git")
	if _, err := p.OpenPR(context.Background(), wt, "main", "qa-auto/tc-a-002", "title", "body"); !errors.Is(err, ErrNotGitHub) {
		t.Fatalf("want ErrNotGitHub, got %v", err)
	}
	// GITLAB_MERGE_REQUESTS.md: on an allowed host the GitLab path runs. Without a write token it is
	// ErrNoWriteToken; without the product repo URL (the old OpenPR entry point) ErrOriginUnsafe.
	withGitHosts(t, "git.example.com")
	resetGateCache(t)
	t.Setenv(WriteTokenEnvName("git.example.com"), "")
	if _, err := p.OpenPRRepo(context.Background(), wt, "main", "qa-auto/tc-a-002", "title", "body", "https://git.example.com/group/monorepo"); !errors.Is(err, ErrNoWriteToken) {
		t.Fatalf("want ErrNoWriteToken, got %v", err)
	}
	if _, err := p.OpenPR(context.Background(), wt, "main", "qa-auto/tc-a-002", "title", "body"); !errors.Is(err, ErrOriginUnsafe) {
		t.Fatalf("want ErrOriginUnsafe, got %v", err)
	}
	// An ssh/scp origin on the allowed host is still refused.
	gitT(t, wt, "remote", "set-url", "origin", "git@git.example.com:group/monorepo.git")
	if _, err := p.OpenPRRepo(context.Background(), wt, "main", "qa-auto/tc-a-002", "title", "body", "https://git.example.com/group/monorepo"); !errors.Is(err, ErrNotGitHub) {
		t.Fatalf("want ErrNotGitHub, got %v", err)
	}
	for remote, off := range map[string]bool{
		"https://github.com/o/r.git": false, "git@github.com:o/r.git": false, "/tmp/origin.git": false, "../origin.git": false,
		"https://git.example.com/g/r.git": true, "git@git.example.com:g/r.git": true, "ssh://git@git.example.com/g/r": true,
	} {
		if remoteOffGitHub(remote) != off {
			t.Errorf("remoteOffGitHub(%q) = %v", remote, !off)
		}
	}
}
