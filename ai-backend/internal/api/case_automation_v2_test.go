package api

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
	"github.com/qa-automation/ai-backend/internal/testdb"
)

// v2Pool is a pool with clone "auto" of a local bare origin; withManifest commits
// .qa-tool/case-agent.json (under sub when set) on main.
func v2Pool(t *testing.T, withManifest bool, sub string) (*Router, string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	tmp := t.TempDir()
	origin := filepath.Join(tmp, "origin.git")
	lgit(t, tmp, "init", "--bare", origin)
	seed := filepath.Join(tmp, "seed")
	lgit(t, tmp, "clone", origin, seed)
	files := map[string]string{"AGENTS.md": "# AGENTS\n"}
	if withManifest {
		p := caseauto.ManifestPath
		if sub != "" {
			p = sub + "/" + p
		}
		files[p] = `{"version":1}`
	}
	for p, c := range files {
		abs := filepath.Join(seed, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	lgit(t, seed, "add", ".")
	lgit(t, seed, "commit", "-m", "init")
	lgit(t, seed, "branch", "-M", "main")
	lgit(t, seed, "push", "origin", "main")
	root := filepath.Join(tmp, "pool")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	lgit(t, root, "clone", origin, "auto")
	r := NewRouter(nil, nil, nil, nil)
	r.SetRepoPool(repopool.New(root))
	return r, root
}

func TestAgentVersionAtEnqueue(t *testing.T) {
	ctx := context.Background()
	r, _ := v2Pool(t, true, "")
	repo := &automationRepo{RootDir: "auto", DefaultBranch: "main"}
	if v := r.agentVersionFor(ctx, repo, "create-automation"); v != caseauto.AgentVersion2 {
		t.Fatalf("manifest on main: %d", v)
	}
	// An update stays v1; an unknown branch is v1.
	if v := r.agentVersionFor(ctx, repo, "update-automation"); v != 1 {
		t.Fatalf("update: %d", v)
	}
	if v := r.agentVersionFor(ctx, &automationRepo{RootDir: "auto", DefaultBranch: "develop"}, "create-automation"); v != 1 {
		t.Fatalf("unknown branch: %d", v)
	}
	// The manifest of a monorepo's automation project lives under sub_dir.
	if v := r.agentVersionFor(ctx, &automationRepo{RootDir: "auto", SubDir: "e2e", DefaultBranch: "main"}, "create-automation"); v != 1 {
		t.Fatalf("sub_dir without the manifest: %d", v)
	}
	r2, _ := v2Pool(t, true, "e2e")
	if v := r2.agentVersionFor(ctx, &automationRepo{RootDir: "auto", SubDir: "e2e", DefaultBranch: "main"}, "create-automation"); v != caseauto.AgentVersion2 {
		t.Fatalf("sub_dir with the manifest: %d", v)
	}
	r3, _ := v2Pool(t, false, "")
	if v := r3.agentVersionFor(ctx, repo, "create-automation"); v != 1 {
		t.Fatalf("no manifest: %d", v)
	}
	if v := (&Router{}).agentVersionFor(ctx, repo, "create-automation"); v != 1 {
		t.Fatalf("no pool: %d", v)
	}
}

func TestPoolRepoV2AdapterGuards(t *testing.T) {
	wt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wt, "docs", "test-catalog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "docs", "test-catalog", "e.md"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &poolRepo{repo: &automationRepo{}}
	ws := caseauto.Workspace{Dir: wt}
	g := caseauto.GuardScope{Code: "TC-AB-001", App: "sutfe"}
	// Allowed writes.
	for role, rel := range map[string]string{caseauto.RoleSlice: "src/web/sutfe/a.page.ts", caseauto.RoleSpec: "tests/web/sutfe/TC-AB-001.spec.ts"} {
		if err := p.WriteRoleFile(ws, role, g, rel, []byte("export {};\n")); err != nil {
			t.Fatalf("%s %s: %v", role, rel, err)
		}
	}
	// The adapter refuses on its own, whatever the machine decided.
	for _, c := range []struct{ role, rel string }{
		{caseauto.RoleSlice, "src/web/other/a.page.ts"},
		{caseauto.RoleSlice, "tests/web/ab/TC-AB-001.spec.ts"},
		{caseauto.RoleSpec, "playwright.config.ts"},
		{caseauto.RoleSpec, "src/fixtures/web.fixtures.ts"},
		{caseauto.RoleSpec, "src/api/core/users.db.ts"},
		{caseauto.RoleSpec, "docs/test-catalog/e.md"},
		{caseauto.RoleSpec, ".qa-tool/case-agent.json"},
		{caseauto.RoleSpec, "tests/web/ab/TC-AB-002.spec.ts"},
		{caseauto.RoleReviewer, "src/web/sutfe/b.page.ts"},
		{caseauto.RoleSpec, "../outside.ts"},
	} {
		if err := p.WriteRoleFile(ws, c.role, g, c.rel, []byte("x")); err == nil {
			t.Errorf("%s may write %s", c.role, c.rel)
		}
	}
	if err := p.WriteRoleFile(ws, caseauto.RoleSpec, g, "tests/web/ab/big.ts", []byte(strings.Repeat("x", 21<<10))); err == nil {
		t.Error("a file over 20 KiB was written")
	}
	// A symlinked directory inside the worktree is not followed.
	if err := os.Symlink(t.TempDir(), filepath.Join(wt, "src", "web", "sutfe", "link")); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteRoleFile(ws, caseauto.RoleSlice, g, "src/web/sutfe/link/x.ts", []byte("x")); err == nil {
		t.Error("wrote through a symlink")
	}
	// WriteCatalog: only an existing docs/test-catalog/*.md.
	if err := p.WriteCatalog(ws, "docs/test-catalog/e.md", []byte("new")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "docs", "test-catalog", "e.md")); string(b) != "new" {
		t.Fatalf("catalog %q", b)
	}
	for _, rel := range []string{"docs/modules/A-core.md", "docs/test-catalog/../x.md", "src/web/sutfe/a.page.ts", "docs/test-catalog/new.md", "docs/test-catalog/e.ts"} {
		if err := p.WriteCatalog(ws, rel, []byte("x")); err == nil {
			t.Errorf("WriteCatalog accepted %s", rel)
		}
	}
	// v1's WriteFile keeps its runnableSpec rule.
	if err := p.WriteFile(ws, "src/web/sutfe/c.page.ts", []byte("x")); err == nil {
		t.Error("v1 WriteFile wrote a page object")
	}
}

func TestProductQueueBlockingJob(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	ins := func(id, status string, created time.Time, payload string) {
		must(t, d, `INSERT INTO job_runs (id, type, status, payload, created_at) VALUES (?, 'case_create', ?, ?, ?)`, id, status, payload, created)
	}
	ins("job-1", "running", now.Add(-3*time.Minute), `{"product_id":1,"agent_version":2}`)
	ins("job-2", "running", now.Add(-2*time.Minute), `{"product_id":1}`)                     // v1: never blocks
	ins("job-3", "completed", now.Add(-2*time.Minute), `{"product_id":1,"agent_version":2}`) // ended
	ins("job-4", "running", now.Add(-time.Minute), `{"product_id":2,"agent_version":2}`)     // another product
	ins("job-5", "queued", now, `{"product_id":1,"agent_version":2}`)
	q := productQueue{d: d}
	if id, err := q.BlockingJob(ctx, caseauto.Job{ID: "job-5", ProductID: 1}); err != nil || id != "job-1" {
		t.Fatalf("%q %v", id, err)
	}
	if id, err := q.BlockingJob(ctx, caseauto.Job{ID: "job-1", ProductID: 1}); err != nil || id != "" {
		t.Fatalf("the oldest waits for nobody: %q %v", id, err)
	}
}

// TestPoolRepoReadsManifest: the v2 machine reads its manifest through poolRepo.ReadFile, whose
// path pattern refuses a leading dot. The manifest (and only it) must read; other dot-paths, a
// symlinked manifest and writes to .qa-tool stay refused.
func TestPoolRepoReadsManifest(t *testing.T) {
	for _, sub := range []string{"", "e2e"} {
		dir := t.TempDir()
		proj := dir
		if sub != "" {
			proj = filepath.Join(dir, sub)
		}
		mf := filepath.Join(proj, filepath.FromSlash(caseauto.ManifestPath))
		if err := os.MkdirAll(filepath.Dir(mf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(mf, []byte(`{"version":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(proj, ".env"), []byte("SECRET=x"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := &poolRepo{repo: &automationRepo{SubDir: sub}}
		ws := caseauto.Workspace{Dir: dir}
		if b, err := p.ReadFile(ws, caseauto.ManifestPath); err != nil || string(b) != `{"version":1}` {
			t.Fatalf("sub %q: manifest read = %q, %v", sub, b, err)
		}
		if _, err := p.ReadFile(ws, ".env"); err == nil {
			t.Fatalf("sub %q: .env must stay unreadable", sub)
		}
		if _, err := p.ReadFile(ws, ".qa-tool/other.json"); err == nil {
			t.Fatalf("sub %q: only the manifest path is let through", sub)
		}
		if _, err := confined(ws, caseauto.ManifestPath); err == nil {
			t.Fatalf("sub %q: confined (writes) must still refuse the manifest path", sub)
		}
		// A symlinked manifest stays refused.
		if err := os.Remove(mf); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(proj, ".env"), mf); err != nil {
			t.Fatal(err)
		}
		if _, err := p.ReadFile(ws, caseauto.ManifestPath); err == nil {
			t.Fatalf("sub %q: a symlinked manifest must be refused", sub)
		}
	}
}

// TestPoolRepoV2WriteRoleInsert: the adapter writes an INSERT result into a file over 20 KiB only
// when the file is still the base the reply was applied to and the result only adds lines.
func TestPoolRepoV2WriteRoleInsert(t *testing.T) {
	wt := t.TempDir()
	p := &poolRepo{repo: &automationRepo{}}
	ws := caseauto.Workspace{Dir: wt}
	g := caseauto.GuardScope{Code: "TC-AB-001", Kind: "be", Lane: caseauto.LaneGraphQL, Contract: true}
	const rel = "src/api/graphql/sut/user/user.kit.ts"
	base := strings.Repeat("export const a = 1; // filler line of the large kit\n", 600)
	if len(base) <= caseauto.MaxWriteFileBytes {
		t.Fatalf("base is only %d bytes", len(base))
	}
	abs := filepath.Join(wt, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	next := base + "export const b = 2;\n"
	// A changed existing line, or a file that moved on since the INSERT was applied, is refused.
	if err := p.WriteRoleInsert(ws, caseauto.RoleSlice, g, rel, []byte(base), []byte(strings.Replace(next, "a = 1", "a = 9", 1))); err == nil {
		t.Error("a changed line was written")
	}
	if err := p.WriteRoleInsert(ws, caseauto.RoleSlice, g, rel, []byte(base+"x\n"), []byte(next+"x\n")); err == nil {
		t.Error("an INSERT applied to a stale base was written")
	}
	// A protected path is refused whatever it adds.
	if err := p.WriteRoleInsert(ws, caseauto.RoleSlice, g, "src/api/graphql/sut/user/user.db.ts", []byte(base), []byte(next)); err == nil {
		t.Error("a *.db.ts file was extended")
	}
	// A symlink in place of the file is never written through.
	link := filepath.Join(filepath.Dir(abs), "link.kit.ts")
	if err := os.Symlink(abs, link); err != nil {
		t.Fatal(err)
	}
	if err := p.WriteRoleInsert(ws, caseauto.RoleSlice, g, "src/api/graphql/sut/user/link.kit.ts", []byte(base), []byte(next)); err == nil {
		t.Error("an INSERT was written through a symlink")
	}
	// The valid INSERT lands on disk.
	if err := p.WriteRoleInsert(ws, caseauto.RoleSlice, g, rel, []byte(base), []byte(next)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(abs); string(b) != next {
		t.Fatalf("the kit on disk is %d bytes", len(b))
	}
}
