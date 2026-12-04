package api

// MONOREPO_AND_GIT_HOSTS.md: sub_dir on product repos, self-hosted git hosts and the MOB level.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/config"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/executor"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

func withGitHosts(t *testing.T, raw string) {
	t.Helper()
	old := repopool.GitHosts()
	hosts, _ := repopool.ParseGitHosts(raw)
	repopool.SetGitHosts(hosts)
	t.Cleanup(func() { repopool.SetGitHosts(old) })
}

func TestValidateRepoSubDir(t *testing.T) {
	good := func() repoBody {
		return repoBody{Name: "main", RepoURL: "https://github.com/o/r", RootDir: "o/r", IsMain: true}
	}
	for in, want := range map[string]string{"": "", "automation": "automation", " /qa/e2e/ ": "qa/e2e"} {
		r := good()
		r.SubDir = in
		if msg := validateRepo(&r); msg != "" || r.SubDir != want {
			t.Errorf("sub_dir %q: %q -> %q", in, msg, r.SubDir)
		}
	}
	for _, in := range []string{"../x", "a/../b", ".hidden", "a//b", "x.branches", "a b", "x.lock", strings.Repeat("a", 201)} {
		r := good()
		r.SubDir = in
		if msg := validateRepo(&r); !strings.HasPrefix(msg, "sub_dir") {
			t.Errorf("sub_dir %q must be rejected with a sub_dir message, got %q", in, msg)
		}
	}
}

func TestPoolRepoSubDirPaths(t *testing.T) {
	p := &poolRepo{repo: &automationRepo{RootDir: "g/mono", SubDir: "automation"}}
	if p.repoPath("tests/web/a.spec.ts") != "automation/tests/web/a.spec.ts" {
		t.Fatal("repoPath")
	}
	if got := p.project(caseauto.Workspace{Dir: "/pool/g/mono.branches/x"}).Dir; got != filepath.FromSlash("/pool/g/mono.branches/x/automation") {
		t.Fatalf("project dir = %q", got)
	}
	flat := &poolRepo{repo: &automationRepo{RootDir: "o/r"}}
	if flat.repoPath("tests/web/a.spec.ts") != "tests/web/a.spec.ts" || flat.project(caseauto.Workspace{Dir: "/w"}).Dir != "/w" {
		t.Fatal("an empty sub_dir must change nothing")
	}
	if (&automationRepo{RootDir: "g/mono", SubDir: "automation"}).ProjectDir() != "g/mono/automation" {
		t.Fatal("ProjectDir")
	}
}

// A product on a self-hosted git host, one repo that is main and automation, the automation
// project in a sub_dir: create, read back, update and the validation errors.
func TestProductsAPI_MonorepoOnGitHost(t *testing.T) {
	r := newDBRouter(t)
	withGitHosts(t, "")
	body := map[string]any{
		"name": "Mono", "staging_url": "https://staging.example.com",
		"repos": []map[string]any{{"name": "monorepo", "repo_url": "https://git.example.com/group/monorepo", "root_dir": "group/monorepo",
			"sub_dir": "automation", "is_main": true, "branches": []string{"main"}, "default_branch": "main"}},
	}
	if code, b := call(t, r, "Admin", http.MethodPost, "/api/products", body); code != http.StatusBadRequest || !strings.Contains(string(b), "repo_url") {
		t.Fatalf("a host outside QA_GIT_HOSTS: %d %s", code, b)
	}
	withGitHosts(t, "git.example.com")
	p := mustCall(t, r, "Admin", http.MethodPost, "/api/products", body, http.StatusCreated)
	repo := find(t, p, "monorepo")
	if repo.SubDir != "automation" || !repo.IsMain || !repo.IsAutomation {
		t.Fatalf("repo = %+v", repo)
	}
	base := "/api/products/" + strconv.Itoa(p.ID) + "/repos/" + strconv.Itoa(repo.ID)
	p = mustCall(t, r, "Admin", http.MethodPut, base, map[string]any{"sub_dir": "/qa/e2e/"}, http.StatusOK)
	if got := find(t, p, "monorepo").SubDir; got != "qa/e2e" {
		t.Fatalf("updated sub_dir = %q", got)
	}
	for _, bad := range []string{"../x", ".x", "x.branches"} {
		if code, b := call(t, r, "Admin", http.MethodPut, base, map[string]any{"sub_dir": bad}); code != http.StatusBadRequest || !strings.Contains(string(b), "sub_dir") {
			t.Errorf("sub_dir %q: %d %s", bad, code, b)
		}
	}
	if code, _ := call(t, r, "Admin", http.MethodPut, base, map[string]any{"sub_dirs": "x"}); code != http.StatusBadRequest {
		t.Errorf("an unknown field must stay a 400, got %d", code)
	}
	// Omitting sub_dir keeps it; "" clears it.
	p = mustCall(t, r, "Admin", http.MethodPut, base, map[string]any{"name": "monorepo"}, http.StatusOK)
	if find(t, p, "monorepo").SubDir != "qa/e2e" {
		t.Fatal("an update without sub_dir must keep it")
	}
	p = mustCall(t, r, "Admin", http.MethodPut, base, map[string]any{"sub_dir": ""}, http.StatusOK)
	if find(t, p, "monorepo").SubDir != "" {
		t.Fatal("sub_dir \"\" must clear it")
	}
	// Bad sub_dir on create, and a repo added later.
	bad := map[string]any{"name": "Other", "staging_url": "https://s.example.com", "repos": []map[string]any{{"name": "m",
		"repo_url": "https://github.com/o/m", "root_dir": "o/m", "sub_dir": "../up", "is_main": true}}}
	if code, b := call(t, r, "Admin", http.MethodPost, "/api/products", bad); code != http.StatusBadRequest || !strings.Contains(string(b), "sub_dir") {
		t.Fatalf("bad create: %d %s", code, b)
	}
	p = mustCall(t, r, "Admin", http.MethodPost, "/api/products/"+strconv.Itoa(p.ID)+"/repos", map[string]any{"name": "sib",
		"repo_url": "https://github.com/o/sib", "root_dir": "o/sib", "sub_dir": "e2e"}, http.StatusCreated)
	if find(t, p, "sib").SubDir != "e2e" {
		t.Fatal("added repo sub_dir")
	}
}

// caseFixture is a configured router (fake executor, repo pool, AI) with one automation repo whose
// project sits in sub_dir "automation" of the clone at pool/auto-dir.
func caseFixture(t *testing.T, repoURL string) (*Router, func(code, level, specs string)) {
	t.Helper()
	r, d := epicFixture(t)
	exec := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(exec.Close)
	r.SetExecutor(executor.New(executor.Config{URL: exec.URL, Token: "t"}), time.Minute)
	pool := t.TempDir()
	if err := os.MkdirAll(filepath.Join(pool, "auto-dir", "automation"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.SetRepoPool(repopool.New(pool))
	r.SetCaseAutomation(CaseAutomationConfig{PoolHostDir: "/pool"})
	r.aiService = ai.NewFromConfig(config.AIConfig{Provider: "ai-manager", ManagerURL: "http://127.0.0.1:1", ManagerLoginID: "x", ManagerSecretKey: "y", ManagerProvider: "claude-v3"})
	must(t, d, `INSERT INTO product_repos (product_id, name, repo_url, root_dir, sub_dir, is_main, is_automation) VALUES (1,'auto',?,'auto-dir','automation',1,1)`, repoURL)
	return r, func(code, level, specs string) {
		must(t, d, `INSERT INTO kb_test_cases (product_id, code, epic_code, status, level, priority, spec_paths, content_hash) VALUES (1,?,'AUTH','planned',?,'P0',?,?)`,
			code, level, specs, hash64)
	}
}

func TestCaseRunUsesSubDirAndRefusesMOB(t *testing.T) {
	withGitHosts(t, "git.example.com")
	r, addLevelCase := caseFixture(t, "https://git.example.com/group/monorepo")
	d := r.getDB()
	ctx := context.Background()
	addLevelCase("TC-AUTH-001", "WEB", `["tests/web/auth/TC-AUTH-001.spec.ts"]`)
	addLevelCase("TC-AUTH-002", "MOB", `["tests/mobile/TC-AUTH-002.spec.ts"]`)
	addLevelCase("TC-AUTH-003", "WEB", `[]`)

	res := r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-001", Action: "run", TriggeredBy: "u1"})
	if res.Err != nil {
		t.Fatalf("run refused: %+v", res.Err)
	}
	job, err := r.lookupJob(ctx, res.JobID)
	if err != nil || job == nil {
		t.Fatalf("job: %v", err)
	}
	if got := job.Payload["repo_dir"]; got != "/pool/auto-dir/automation" {
		t.Fatalf("repo_dir = %v (the executor must run in the sub_dir)", got)
	}

	// MOB: refused before the spec-path check, for run and create alike.
	for _, action := range []string{"run", "create-automation"} {
		res = r.enqueueCaseAction(ctx, d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-002", Action: action, TriggeredBy: "u1"})
		if res.Err == nil || res.Err.Status != http.StatusConflict || res.Err.Code != "not_runnable" || !strings.Contains(res.Err.Msg, "MOB") {
			t.Fatalf("%s of a MOB case: %+v", action, res.Err)
		}
	}
}

// GITLAB_MERGE_REQUESTS.md §6: create-automation on an allowed GitLab host without its write token
// is a clean 409 no_write_token, in the job layer and over HTTP (extracted from the test above).
func TestCaseCreateOnNonGitHubNeedsWriteToken(t *testing.T) {
	withGitHosts(t, "git.example.com")
	t.Setenv("QA_GIT_WRITE_TOKEN__GIT_EXAMPLE_COM", "")
	r, addLevelCase := caseFixture(t, "https://git.example.com/group/monorepo")
	d := r.getDB()
	addLevelCase("TC-AUTH-003", "WEB", `[]`)
	if !r.aiService.Configured() {
		t.Skip("the fake AI manager did not count as configured")
	}
	res := r.enqueueCaseAction(context.Background(), d, caseEnqueueIn{PID: 1, Code: "TC-AUTH-003", Action: "create-automation", TriggeredBy: "u1"})
	if res.Err == nil || res.Err.Status != http.StatusConflict || res.Err.Code != "no_write_token" || !strings.Contains(res.Err.Msg, "QA_GIT_WRITE_TOKEN__GIT_EXAMPLE_COM") {
		t.Fatalf("create-automation without a write token: %+v", res.Err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.handleCaseAction(rec, req, 1, "TC-AUTH-003", "create-automation", true)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"code":"no_write_token"`) || !strings.Contains(rec.Body.String(), "QA_GIT_WRITE_TOKEN__GIT_EXAMPLE_COM") {
		t.Fatalf("HTTP: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCaseCreateOnGitHubWithSubDirIsAccepted(t *testing.T) {
	r, addLevelCase := caseFixture(t, "https://github.com/o/mono")
	if !r.aiService.Configured() {
		t.Skip("the fake AI manager did not count as configured")
	}
	addLevelCase("TC-AUTH-001", "WEB", `[]`)
	res := r.enqueueCaseAction(context.Background(), r.getDB(), caseEnqueueIn{PID: 1, Code: "TC-AUTH-001", Action: "create-automation", TriggeredBy: "u1"})
	if res.Err != nil {
		t.Fatalf("a GitHub monorepo may create automation: %+v", res.Err)
	}
}
