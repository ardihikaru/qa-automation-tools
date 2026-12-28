package caseauto

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- v2 fakes: the automation worktree, the standards and frontend checkouts are real temp
// directories (the read protocol reads the disk); everything else is in memory.

const (
	v2App = "sutfe"
	// v2SpecPath sits in the app folder: the web projects only run tests/web/<app>/.
	v2SpecPath = "tests/web/" + v2App + "/TC-PATREG-020.spec.ts"
	mPO        = "src/web/sutfe/registration.page.ts"
	v2LoginPO  = "src/web/sutfe/login.page.ts"
	v2Epic     = "docs/test-catalog/patreg.md"
	v2BaseSHA  = "1111111111111111111111111111111111111111"
	v2PushSHA  = "2222222222222222222222222222222222222222"
	v2Manifest = `{
 "version": 1,
 "repos": {"automation": "auto-repo", "standards": "std-repo", "frontend": "fe-repo"},
 "read_roots": [{"repo": "automation", "dir": "."}, {"repo": "frontend", "dir": "src", "branch": "staging"}],
 "read_files": ["standards:.claude/agents/slice.md", "standards:.claude/skills/slice/SKILL.md", "standards:.claude/config/apps.json"],
 "roles": {
  "slice": {"prompt": ["standards:.claude/agents/slice.md", "standards:.claude/skills/slice/SKILL.md"]},
  "reviewer": {"prompt": ["automation:.claude/agents/e2e.md"]},
  "spec": {"prompt": ["automation:.claude/agents/e2e.md"]}
 },
 "always": [{"file": "automation:AGENTS.md", "sections": {"slice": ["## 2b."], "reviewer": ["## 2b."], "spec": ["## 5."]}}],
 "app_map": "standards:.claude/config/apps.json",
 "protected": [],
 "extra_imports": {"page_object": [], "spec": []},
 "pr_template": "",
 "repeat_each": {"web": 3, "api": 1}
}`
)

func autoFiles() map[string]string {
	return map[string]string{
		ManifestPath:                            v2Manifest,
		"AGENTS.md":                             "# Guide\n## 1. Intro\nintro\n## 2b. Page objects\nPO-RULES-MARKER\n## 5. Specs\nSPEC-RULES-MARKER\n",
		".claude/agents/e2e.md":                 "E2E-ENGINEER-PROMPT\n",
		"src/fixtures/web.fixtures.ts":          "export const test = base.extend<{ cleanup: Cleanup }>({\n  cleanup: async ({}, use) => { await use(new Cleanup()); },\n});\n",
		"tests/web/sutfe/TC-PATREG-001.spec.ts": "import { test } from '@playwright/test';\ntest('TC-PATREG-001 a', async () => {});\n",
		v2LoginPO:                               "import { Page } from '@playwright/test';\nexport class LoginPage {\n  readonly path = '/login';\n  constructor(private readonly page: Page) {}\n}\n",
		v2Epic:                                  "| ☐ | TC-PATREG-020 | planned |\n",
	}
}

type fakeRepoV2 struct {
	t        *testing.T
	mu       sync.Mutex
	dir      string            // the automation worktree (= project dir)
	base     map[string]string // the base commit
	roDirs   map[string]string // key -> checkout dir
	roCalls  []string          // "key@sha"
	cleaned  map[string]string
	writes   []string // "role:path"
	deletes  []string // "role:path"
	catalog  []string
	commits  [][]string
	pushed   bool
	prBodies []string
	prErr    error
}

func newRepoV2(t *testing.T) *fakeRepoV2 {
	dir := t.TempDir()
	files := autoFiles()
	writeTree(t, dir, files)
	std := t.TempDir()
	writeTree(t, std, map[string]string{
		".claude/agents/slice.md":       "SLICE-AGENT-PROMPT\n",
		".claude/skills/slice/SKILL.md": "SLICE-SKILL-PROMPT\n",
		".claude/config/apps.json":      `{"defaults": {"pageObjectDir": "src/web"}, "apps": {"sutfe": {"frontendRepo": "fe"}, "other": {}}}`,
		".claude/agents/not-listed.md":  "not readable\n",
	})
	fe := t.TempDir()
	writeTree(t, fe, map[string]string{"src/pages/Registration.tsx": "export function Registration() { return <button>Check in</button>; }\n"})
	return &fakeRepoV2{t: t, dir: dir, base: files, roDirs: map[string]string{"standards": std, "frontend": fe}, cleaned: map[string]string{}}
}

func (f *fakeRepoV2) Prepare(context.Context, Job) (Workspace, error) {
	return Workspace{Dir: f.dir, Branch: "qa-auto/tc-patreg-020", Base: "main"}, nil
}
func (f *fakeRepoV2) Open(context.Context, Job) (Workspace, error) {
	return Workspace{Dir: f.dir, Branch: "qa-auto/tc-patreg-020", Base: "main"}, nil
}
func (f *fakeRepoV2) ReadFile(_ Workspace, rel string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(f.dir, filepath.FromSlash(rel)))
	if err != nil {
		return nil, errors.New("missing")
	}
	return b, nil
}
func (f *fakeRepoV2) ListSpecs(Workspace) ([]string, error) {
	var out []string
	_ = filepath.WalkDir(filepath.Join(f.dir, "tests"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, ".spec.ts") {
			rel, _ := filepath.Rel(f.dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out, nil
}
func (f *fakeRepoV2) ReadLearned(Workspace) ([]LearnedFile, error) { return nil, nil }
func (f *fakeRepoV2) WriteFile(Workspace, string, []byte) error {
	return errors.New("v1 write in a v2 job")
}
func (f *fakeRepoV2) DiffStat(context.Context, Workspace, string) (string, error) { return "", nil }
func (f *fakeRepoV2) Commit(context.Context, Workspace, string, string) error {
	return errors.New("v1 commit in a v2 job")
}
func (f *fakeRepoV2) Push(context.Context, Workspace) error { f.pushed = true; return nil }
func (f *fakeRepoV2) OpenPR(_ context.Context, _ Workspace, title, body string) (string, error) {
	if f.prErr != nil {
		return "", f.prErr
	}
	f.prBodies = append(f.prBodies, body)
	return "https://github.com/o/r/pull/9", nil
}
func (f *fakeRepoV2) HeadSHA(context.Context, Workspace) (string, error) {
	if f.pushed {
		return v2PushSHA, nil
	}
	return v2BaseSHA, nil
}
func (f *fakeRepoV2) ProjectDir(ws Workspace) string { return ws.Dir }
func (f *fakeRepoV2) PrepareReadOnly(_ context.Context, _ Job, key, name, branch, sha string) (ReadOnlyCheckout, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.roCalls = append(f.roCalls, key+"@"+sha)
	if sha == "" {
		sha = strings.Repeat(fmt.Sprint(len(key)%10), 40)
	}
	return ReadOnlyCheckout{Dir: f.roDirs[key], SHA: sha, Branch: branch}, nil
}
func (f *fakeRepoV2) CleanupReadOnly(_ context.Context, _ Job, repos map[string]string) {
	for k, v := range repos {
		f.cleaned[k] = v
	}
}
func (f *fakeRepoV2) WriteRoleFile(_ Workspace, role string, g GuardScope, rel string, data []byte) error {
	if err := WriteGuard(role, rel, len(data), g); err != nil {
		return err
	}
	f.writes = append(f.writes, role+":"+rel)
	writeTree(f.t, f.dir, map[string]string{rel: string(data)})
	return nil
}
func (f *fakeRepoV2) WriteRoleInsert(_ Workspace, role string, g GuardScope, rel string, base, data []byte) error {
	if err := WriteGuardInsert(role, rel, len(data)-len(base), g); err != nil {
		return err
	}
	if err := OnlyInserted(string(base), string(data)); err != nil {
		return err
	}
	f.writes = append(f.writes, role+":"+rel)
	writeTree(f.t, f.dir, map[string]string{rel: string(data)})
	return nil
}
func (f *fakeRepoV2) DeleteRoleFile(_ Workspace, role string, g GuardScope, rel string) error {
	if err := WriteGuard(role, rel, 0, g); err != nil {
		return err
	}
	f.deletes = append(f.deletes, role+":"+rel)
	return os.Remove(filepath.Join(f.dir, filepath.FromSlash(rel)))
}
func (f *fakeRepoV2) WriteCatalog(_ Workspace, epic string, data []byte) error {
	f.catalog = append(f.catalog, epic)
	writeTree(f.t, f.dir, map[string]string{epic: string(data)})
	return nil
}
func (f *fakeRepoV2) ReadDocs(Workspace) (map[string][]byte, error) {
	b, err := os.ReadFile(filepath.Join(f.dir, v2Epic))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{v2Epic: b}, nil
}
func (f *fakeRepoV2) ReadAt(_ Workspace, sha, rel string) ([]byte, error) {
	if sha != v2BaseSHA {
		return nil, errors.New("unknown commit")
	}
	if c, ok := f.base[rel]; ok {
		return []byte(c), nil
	}
	return nil, errors.New("not at base")
}
func (f *fakeRepoV2) DiffStatFiles(_ context.Context, _ Workspace, rels []string) (string, error) {
	return fmt.Sprintf(" %d files changed", len(rels)), nil
}
func (f *fakeRepoV2) CommitFiles(_ context.Context, _ Workspace, _ string, rels []string) error {
	f.commits = append(f.commits, append([]string(nil), rels...))
	return nil
}

type checkCall struct {
	checks, files []string
}

type fakeExecV2 struct {
	*fakeExec
	mu     sync.Mutex
	checks []checkCall
	// check answers a case_check; nil = all green.
	check func(n int, checks, files []string) CheckResult
}

func (e *fakeExecV2) Check(_ context.Context, _ Workspace, checks, files []string, emit func(level, step, msg string)) (CheckResult, error) {
	e.mu.Lock()
	e.checks = append(e.checks, checkCall{append([]string(nil), checks...), append([]string(nil), files...)})
	n := len(e.checks)
	e.mu.Unlock()
	if e.check != nil {
		return e.check(n, checks, files), nil
	}
	out := CheckResult{}
	for _, c := range checks {
		out.Checks = append(out.Checks, CheckOutcome{Name: c, OK: true})
	}
	return out, nil
}

type fakeCatalog struct {
	calls []string // the epic file's content each call saw
	err   error
}

func (c *fakeCatalog) RenderAutomated(files map[string][]byte, code string, specPaths []string) (string, []byte, error) {
	c.calls = append(c.calls, string(files[v2Epic]))
	if c.err != nil {
		return "", nil, c.err
	}
	return v2Epic, []byte(strings.Replace(string(files[v2Epic]), "☐ | "+code+" | planned", "☑ | "+code+" | automated | `"+specPaths[0]+"`", 1)), nil
}

type fakeRoutes struct{ routes []CaseRoute }

func (r fakeRoutes) CaseRoutes(context.Context, Job) ([]CaseRoute, error) { return r.routes, nil }

type fakeQueue struct {
	answers []string // one per call; the last repeats
	calls   int
}

func (q *fakeQueue) BlockingJob(context.Context, Job) (string, error) {
	q.calls++
	if len(q.answers) == 0 {
		return "", nil
	}
	a := q.answers[0]
	if len(q.answers) > 1 {
		q.answers = q.answers[1:]
	}
	return a, nil
}

type v2rig struct {
	m    *Machine
	repo *fakeRepoV2
	llm  *fakeLLM
	ex   *fakeExecV2
	ap   *fakeApprovals
	ev   *fakeEvents
	st   *fakeState
	cat  *fakeCatalog
	now  time.Time
}

func newV2Rig(t *testing.T, replies []string, results []RunResult) *v2rig {
	r := &v2rig{repo: newRepoV2(t), llm: &fakeLLM{replies: replies}, ex: &fakeExecV2{fakeExec: &fakeExec{results: results}},
		ap: newApprovals(), ev: &fakeEvents{}, st: &fakeState{}, cat: &fakeCatalog{}, now: time.Unix(1_700_000_000, 0)}
	r.m = NewMachine(r.repo, r.llm, r.ex, r.ap, r.ev, r.st, nil, NewRedactor("topsecretvalue"))
	r.m.Catalog = r.cat
	r.m.Routes = fakeRoutes{routes: []CaseRoute{{App: v2App, Path: "/login", PageObjects: []string{"LoginPage"}}}}
	r.m.Now = func() time.Time { return r.now }
	r.m.Sleep = func(ctx context.Context, d time.Duration) error { r.now = r.now.Add(d); return ctx.Err() }
	r.ap.onGet = approveAfter(2, ApprovalApproved, "dashboard", "ok")
	return r
}

func v2Job() Job {
	j := testJob()
	j.AgentVersion = AgentVersion2
	j.Case.Level = "WEB"
	j.ProductRepos = []string{"auto-repo", "std-repo", "fe-repo"}
	j.AutomationRepo = "auto-repo"
	return j
}

func apiJob() Job {
	j := v2Job()
	j.Case.Level = "API"
	return j
}

const goodPO = "import { Page } from '@playwright/test';\nexport class RegistrationPage {\n  readonly path = '/registration';\n  constructor(private readonly page: Page) {}\n  async open() {\n    await this.page.goto(this.path);\n  }\n  async checkIn() {\n    await this.page.getByRole('button', { name: 'Check in' }).click();\n  }\n}\n"

func goodWebSpec() string {
	return "import { test } from '@playwright/test';\nimport { RegistrationPage } from '../../../src/web/sutfe/registration.page';\n" +
		"test('" + code + " check-in writes the registration number', async ({ page }) => {\n  const reg = new RegistrationPage(page);\n  await reg.open();\n  await reg.checkIn();\n});\n"
}

func goodAPISpec() string {
	return "import { test, expect } from '@playwright/test';\n" +
		"test('" + code + " the status answers', async ({ request }) => {\n  expect(request).toBeTruthy();\n});\n"
}

const apiSpecPath = "tests/api/rest/patreg/TC-PATREG-020.spec.ts"

func sliceReply(status string, files map[string]string) string {
	var b strings.Builder
	var changed []string
	for p := range files {
		changed = append(changed, p)
	}
	sort.Strings(changed)
	for _, p := range changed {
		b.WriteString("FILE: " + p + "\n```ts\n" + strings.TrimRight(files[p], "\n") + "\n```\n")
	}
	h := map[string]interface{}{"status": status, "app": v2App, "route": "/registration", "frontend_sources": []string{"frontend:src/pages/Registration.tsx"},
		"changed": changed, "coverage": []interface{}{}, "assumptions": []string{"none"}, "blocked_reason": ""}
	if status == StatusBlocked {
		h["blocked_reason"] = "protected: playwright.config.ts: needs a project"
		h["changed"] = []string{}
	}
	if changed == nil {
		h["changed"] = []string{}
	}
	j, _ := json.Marshal(h)
	b.WriteString("HANDOFF:\n```json\n" + string(j) + "\n```\n")
	return b.String()
}

func reviewReply(status string, findings int) string {
	rv := map[string]interface{}{"status": status, "findings": []interface{}{}, "blocked_reason": ""}
	var fs []interface{}
	for i := 0; i < findings; i++ {
		fs = append(fs, map[string]interface{}{"file": mPO, "line": i + 1, "rule": "naming", "fix": fmt.Sprintf("rename method %d", i)})
	}
	if fs != nil {
		rv["findings"] = fs
	}
	if status == StatusBlocked {
		rv["blocked_reason"] = "the route does not exist on staging"
	}
	j, _ := json.Marshal(rv)
	return "REVIEW:\n```json\n" + string(j) + "\n```\n"
}

func specHandoff(status, text string) string {
	h := map[string]string{"status": status}
	if status == StatusBlocked {
		h["blocked_reason"] = text
	} else {
		h["reason"] = text
	}
	j, _ := json.Marshal(h)
	return "HANDOFF:\n```json\n" + string(j) + "\n```\n"
}

func passedN(n int) RunResult {
	var rs []string
	for i := 0; i < n; i++ {
		rs = append(rs, "passed")
	}
	var rep map[string]interface{}
	_ = json.Unmarshal(pwReportJSON(map[string][][]string{code + " check-in": {rs}}), &rep)
	return RunResult{Pass: true, Message: "ok", Passed: n, Report: map[string]interface{}{"report": rep}}
}

func flaky() RunResult {
	var rep map[string]interface{}
	_ = json.Unmarshal(pwReportJSON(map[string][][]string{code + " check-in": {{"passed", "failed", "passed"}}}), &rep)
	return RunResult{Message: "flaky", Tail: "Error: expected 1 got 2", Report: map[string]interface{}{"report": rep}}
}

func webHappyReplies() []string {
	return []string{
		"Let me read the page first.\nNEED: frontend:src/pages/Registration.tsx\n",
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		reviewReply(StatusApproved, 0),
		reply(v2SpecPath, goodWebSpec()),
	}
}

func (r *v2rig) refs() []string {
	var out []string
	for _, o := range r.llm.opts {
		out = append(out, o.Conversation.Ref)
	}
	return out
}

func lastEvent(ev *fakeEvents) string {
	ev.mu.Lock()
	defer ev.mu.Unlock()
	return ev.list[len(ev.list)-1]
}

// ---- tests ----

func TestV2WebHappyPath(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	out, err := r.m.Run(context.Background(), v2Job())
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if out.PRURL != "https://github.com/o/r/pull/9" || out.SpecPath != v2SpecPath {
		t.Fatalf("%+v", out)
	}
	// Steps in order.
	all := r.ev.all()
	last := -1
	for _, step := range []string{"/prepare:", "/context:", "/slice:", "/write:", "/check:", "/review:", "/generate:", "/run:", "/catalog:", "/approval:", "/push:", "/pr:", "/done:"} {
		i := strings.Index(all, step)
		if i < 0 || i < last {
			t.Fatalf("step %s missing or out of order in\n%s", step, all)
		}
		last = i
	}
	for _, want := range []string{"NEED frontend:src/pages/Registration.tsx (", "the spec passed", "waiting for approval of 3 file(s)"} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	// Conversations: one per role, the reviewer's its own.
	refs := r.refs()
	want := []string{"job-1:slice", "job-1:slice", "job-1:reviewer-1", "job-1:spec"}
	if strings.Join(refs, ",") != strings.Join(want, ",") {
		t.Fatalf("refs %v", refs)
	}
	if r.llm.opts[2].Conversation.Title != code+" · reviewer" || r.llm.opts[0].Conversation.Title != code+" · slice" {
		t.Errorf("titles %q %q", r.llm.opts[0].Conversation.Title, r.llm.opts[2].Conversation.Title)
	}
	// The read result: the model got the file, the stored conversation only the stub.
	second := r.llm.calls[1]
	rr := second[len(second)-1]
	if rr.Kind != MessageKindReadResult || !strings.Contains(rr.Content, "Check in") || !strings.HasPrefix(rr.Stored, "[read frontend:src/pages/Registration.tsx @") || strings.Contains(rr.Stored, "Check in") {
		t.Fatalf("read result %+v", rr)
	}
	if second[len(second)-2].Kind != "read_request" {
		t.Errorf("request kind %q", second[len(second)-2].Kind)
	}
	if k := r.llm.opts[1].ReplyKind("HANDOFF:\n```json\n{}\n```"); k != "handoff" {
		t.Errorf("reply kind %q", k)
	}
	// Prompt assembly order: role prompt files, then always sections, then the rest.
	first := r.llm.calls[0][0].Content
	order := []string{"SLICE-AGENT-PROMPT", "SLICE-SKILL-PROMPT", "PO-RULES-MARKER", "You are the SLICE role", "EXISTING PAGE OBJECT automation:" + v2LoginPO}
	at := -1
	for _, s := range order {
		i := strings.Index(first, s)
		if i < 0 || i < at {
			t.Fatalf("%q missing or out of order in the slice prompt:\n%s", s, first)
		}
		at = i
	}
	if strings.Contains(first, "SPEC-RULES-MARKER") || strings.Contains(first, "E2E-ENGINEER-PROMPT") {
		t.Error("the slice prompt carries another role's parts")
	}
	rev := r.llm.calls[2][0].Content
	for _, s := range []string{"E2E-ENGINEER-PROMPT", "PO-RULES-MARKER", "CHANGED FILE automation:" + mPO, "FRONTEND SOURCE frontend:src/pages/Registration.tsx", "SLICE HANDOFF"} {
		if !strings.Contains(rev, s) {
			t.Errorf("reviewer prompt lacks %q", s)
		}
	}
	spec := r.llm.calls[3][0].Content
	for _, s := range []string{"E2E-ENGINEER-PROMPT", "SPEC-RULES-MARKER", "APPROVED PAGE OBJECTS", "class RegistrationPage", "REVIEWER'S VERDICT"} {
		if !strings.Contains(spec, s) {
			t.Errorf("spec prompt lacks %q", s)
		}
	}
	if strings.Contains(spec, "process.env.NAME") {
		t.Error("the v2 spec prompt carries v1's process.env line")
	}
	// Executor: the typecheck baseline first, then checks; the run with repeat_each 3.
	if c := r.ex.checks[0]; strings.Join(c.checks, ",") != "typecheck" || len(c.files) != 0 {
		t.Fatalf("baseline %+v", c)
	}
	if len(r.ex.reqs) != 1 || r.ex.reqs[0].RepeatEach != 3 || r.ex.reqs[0].SpecPath != v2SpecPath {
		t.Fatalf("runs %+v", r.ex.reqs)
	}
	var catCheck bool
	for _, c := range r.ex.checks {
		if strings.Join(c.checks, ",") == "catalog,format" && len(c.files) == 1 && c.files[0] == v2Epic {
			catCheck = true
		}
	}
	if !catCheck {
		t.Errorf("no catalog check: %+v", r.ex.checks)
	}
	// Commit: exactly the files and the epic file; PR body evidence; no auto-merge.
	if len(r.repo.commits) != 1 || strings.Join(r.repo.commits[0], ",") != mPO+","+v2SpecPath+","+v2Epic {
		t.Fatalf("commits %v", r.repo.commits)
	}
	body := r.repo.prBodies[0]
	for _, s := range []string{"TEST_ENV: staging", "--repeat-each=3", "residue: not verified by the QA tools", "passed 3×", "slice files: " + mPO, "review: APPROVED"} {
		if !strings.Contains(body, s) {
			t.Errorf("PR body lacks %q:\n%s", s, body)
		}
	}
	kv := r.st.kv
	if kv["auto_merge"] != AutoMergeRefusedMultiFile || kv["pr_url"] != out.PRURL || kv["pushed_sha"] != v2PushSHA || kv["epic_file"] != v2Epic {
		t.Errorf("payload %+v", kv)
	}
	files := kv["files"].([]JobFile)
	if len(files) != 2 || files[0] != (JobFile{Path: mPO, Role: RoleSlice}) || files[1] != (JobFile{Path: v2SpecPath, Role: RoleSpec}) {
		t.Errorf("files %+v", files)
	}
	card := kv["approval_card"].(ApprovalCard)
	if card.Passed != "passed 3×" || card.Review.Status != StatusApproved || card.Handoff.App != v2App || len(card.FilesByRole[RoleSlice]) != 1 {
		t.Errorf("card %+v", card)
	}
	if c := kv["counters"].(Counters); c.LLMCalls != 4 {
		t.Errorf("counters %+v", c)
	}
	if srcs := kv["agent_sources"].([]AgentSource); len(srcs) < 5 || srcs[0].Path != ManifestPath || srcs[0].SHA != v2BaseSHA {
		t.Errorf("sources %+v", srcs)
	}
	if roots := kv["read_roots"].([]ReadRootRecord); len(roots) != 3 || roots[2].Repo != "standards" {
		t.Errorf("roots %+v", roots)
	}
	if r.repo.cleaned["frontend"] != "fe-repo" || r.repo.cleaned["standards"] != "std-repo" {
		t.Errorf("read-only checkouts not removed: %v", r.repo.cleaned)
	}
	if !strings.Contains(r.repo.writes[0], "slice:"+mPO) {
		t.Errorf("writes %v", r.repo.writes)
	}
}

func TestV2AuditOnlyAndAPIPath(t *testing.T) {
	r := newV2Rig(t, []string{sliceReply(StatusReadyForReview, nil), reviewReply(StatusApproved, 0), reply(v2SpecPath, goodWebSpec())}, []RunResult{passedN(3)})
	// The spec uses the existing login page object only.
	r.llm.replies[2] = reply(v2SpecPath, "import { test } from '@playwright/test';\nimport { LoginPage } from '../../../src/web/sutfe/login.page';\n"+
		"test('"+code+" a', async ({ page }) => {\n  new LoginPage(page);\n});\n")
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if !strings.Contains(r.ev.all(), "audit only") {
		t.Error("no audit-only event")
	}
	// No check after an audit-only slice: baseline, spec check, catalog baseline, catalog check.
	if len(r.ex.checks) != 4 {
		t.Errorf("checks %+v", r.ex.checks)
	}

	a := newV2Rig(t, []string{reply(apiSpecPath, goodAPISpec())}, []RunResult{passedN(1)})
	if _, err := a.m.Run(context.Background(), apiJob()); err != nil {
		t.Fatalf("%v\n%s", err, a.ev.all())
	}
	if strings.Contains(a.ev.all(), "/slice:") || strings.Contains(a.ev.all(), "/review:") || a.ex.reqs[0].RepeatEach != 1 {
		t.Fatalf("API path ran web steps or wrong repeat:\n%s", a.ev.all())
	}
}

func TestV2ChangesRequiredTwiceThenPass(t *testing.T) {
	po2 := strings.Replace(goodPO, "checkIn", "checkInPatient", 1)
	r := newV2Rig(t, []string{
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		reviewReply(StatusChangesRequired, 1),
		sliceReply(StatusReadyForReview, map[string]string{mPO: po2}),
		reviewReply(StatusChangesRequired, 2),
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		reviewReply(StatusApproved, 0),
		reply(v2SpecPath, goodWebSpec()),
	}, []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	refs := strings.Join(r.refs(), ",")
	if !strings.Contains(refs, "job-1:reviewer-1") || !strings.Contains(refs, "job-1:reviewer-3") {
		t.Errorf("refs %s", refs)
	}
	// The findings went back to the slice conversation, and each review is a new conversation.
	sl := r.llm.calls[2]
	if fb := sl[len(sl)-1]; fb.Kind != "feedback" || !strings.Contains(fb.Content, "rename method 0") {
		t.Errorf("feedback %+v", fb)
	}
	if len(r.llm.calls[3]) != 1 {
		t.Errorf("the second review carried %d messages", len(r.llm.calls[3]))
	}
	if !strings.Contains(r.ev.all(), "warn/review: "+PrefixReviewChanges+"- "+mPO+":1 [naming] rename method 0") {
		t.Errorf("no learning event:\n%s", r.ev.all())
	}
	if c := r.st.kv["counters"].(Counters); c.ReviewChanges != 2 {
		t.Errorf("counters %+v", c)
	}
	if rv := r.st.kv["review"].(*ReviewRecord); rv.Status != StatusApproved || rv.Changes != 2 {
		t.Errorf("review %+v", rv)
	}
}

func TestV2ChangesRequiredThreeTimesFails(t *testing.T) {
	var replies []string
	for i := 0; i < 3; i++ {
		replies = append(replies, sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), reviewReply(StatusChangesRequired, 1))
	}
	r := newV2Rig(t, replies, []RunResult{passedN(3)})
	_, err := r.m.Run(context.Background(), v2Job())
	if err == nil || err.Error() != "review did not converge" {
		t.Fatalf("%v", err)
	}
	if r.repo.pushed || len(r.ex.reqs) != 0 {
		t.Error("ran or pushed after a failed review")
	}
}

func TestV2BlockedFromEachRole(t *testing.T) {
	for name, replies := range map[string][]string{
		"slice":    {sliceReply(StatusBlocked, nil)},
		"reviewer": {sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), reviewReply(StatusBlocked, 0)},
		"spec":     {sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), reviewReply(StatusApproved, 0), specHandoff(StatusBlocked, "the save button throws: application defect")},
	} {
		r := newV2Rig(t, replies, []RunResult{passedN(3)})
		_, err := r.m.Run(context.Background(), v2Job())
		if err == nil || !IsStepErr(err) || !strings.Contains(err.Error(), "the "+name+" role answered BLOCKED") {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if l := lastEvent(r.ev); !strings.HasPrefix(l, "error/blocked: ") {
			t.Errorf("%s: last event %q", name, l)
		}
		if r.repo.pushed {
			t.Errorf("%s: pushed", name)
		}
	}
}

func TestV2NeedsPageObject(t *testing.T) {
	npo := specHandoff(StatusNeedsPageObject, "no method to read the registration number")
	po2 := strings.Replace(goodPO, "  async checkIn() {", "  async number() {\n    return this.page.getByTestId('reg-no').textContent();\n  }\n  async checkIn() {", 1)
	round := []string{npo, sliceReply(StatusReadyForReview, map[string]string{mPO: po2}), reviewReply(StatusApproved, 0)}
	base := []string{sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), reviewReply(StatusApproved, 0)}

	// Twice, then the spec.
	replies := append(append(append([]string{}, base...), round...), round...)
	replies = append(replies, reply(v2SpecPath, goodWebSpec()))
	r := newV2Rig(t, replies, []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	c := r.st.kv["counters"].(Counters)
	if c.PORequests != 2 || c.SpecRepairs != 2 {
		t.Errorf("counters %+v", c)
	}
	// The reason reached the slice conversation, the approved page objects the spec conversation.
	if sl := r.llm.calls[3]; !strings.Contains(sl[len(sl)-1].Content, "no method to read the registration number") || r.llm.opts[3].Conversation.Ref != "job-1:slice" {
		t.Errorf("slice feedback %q", sl[len(sl)-1].Content)
	}
	if sp := r.llm.calls[5]; !strings.Contains(sp[len(sp)-1].Content, "reg-no") || r.llm.opts[5].Conversation.Ref != "job-1:spec" {
		t.Errorf("spec feedback %q", sp[len(sp)-1].Content)
	}

	// Three times: page object requested too often.
	replies = append(append(append(append([]string{}, base...), round...), round...), npo)
	r = newV2Rig(t, replies, []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || err.Error() != "page object requested too often" {
		t.Fatalf("%v", err)
	}
}

func TestV2CheckRouting(t *testing.T) {
	r := newV2Rig(t, []string{
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}),
		reviewReply(StatusApproved, 0),
		reply(v2SpecPath, goodWebSpec()),
		reply(v2SpecPath, goodWebSpec()),
	}, []RunResult{passedN(3)})
	r.ex.check = func(n int, checks, files []string) CheckResult {
		out := CheckResult{}
		for _, c := range checks {
			o := CheckOutcome{Name: c, OK: true}
			if c == "typecheck" {
				// An error the untouched worktree already has (other line number later): never new.
				line := 3
				if n > 1 {
					line = 7
				}
				o.OK, o.Errors = false, []string{fmt.Sprintf("src/old.ts(%d): TS2304 Cannot find name 'x'", line)}
				switch n {
				case 2: // after the first slice files
					o.Errors = append(o.Errors, mPO+"(4): TS2339 Property 'goto' does not exist")
				case 5: // after the first spec files (2: slice, 3: slice again, 4: spec)
				}
			}
			if c == "lint" && n == 4 {
				o.OK, o.Errors = false, []string{v2SpecPath + "(2): no-unused-vars 'x' is unused"}
			}
			out.Checks = append(out.Checks, o)
		}
		return out
	}
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	// The slice error went to the slice conversation, the spec error to the spec conversation.
	if sl := r.llm.calls[1]; !strings.Contains(sl[len(sl)-1].Content, "TS2339 Property 'goto'") || strings.Contains(sl[len(sl)-1].Content, "src/old.ts") || r.llm.opts[1].Conversation.Ref != "job-1:slice" {
		t.Errorf("slice got %q", sl[len(sl)-1].Content)
	}
	if sp := r.llm.calls[4]; !strings.Contains(sp[len(sp)-1].Content, "no-unused-vars") || r.llm.opts[4].Conversation.Ref != "job-1:spec" {
		t.Errorf("spec got %q", sp[len(sp)-1].Content)
	}
	if b := r.st.kv["check_baseline"].(CheckBaseline); len(b.Typecheck) != 1 || b.Typecheck[0] != "src/old.ts: TS2304 Cannot find name 'x'" {
		t.Errorf("baseline %+v", b)
	}
	if c := r.st.kv["counters"].(Counters); c.SpecRepairs != 1 {
		t.Errorf("counters %+v", c)
	}
	if !strings.Contains(r.ev.all(), "warn/check: "+PrefixCheckErrors) {
		t.Error("no check learning event")
	}
}

func TestV2LintBaselineOfModifiedFile(t *testing.T) {
	// The slice modifies the existing login page object: it must have been served in full (it is,
	// as a page object of the route), and lint+format run on it unchanged first.
	po := strings.Replace(autoFiles()[v2LoginPO], "}\n}\n", "}\n  async open() {\n    await this.page.goto(this.path);\n  }\n}\n", 1)
	r := newV2Rig(t, []string{
		"HANDOFF:\n```json\n" + `{"status":"READY_FOR_REVIEW","app":"sutfe","route":"/login","frontend_sources":[],"changed":["` + v2LoginPO + `"],"coverage":[],"assumptions":[],"blocked_reason":""}` + "\n```\n" +
			"FILE: " + v2LoginPO + "\n```ts\n" + po + "```\n",
		reviewReply(StatusApproved, 0),
		reply(v2SpecPath, goodWebSpec()),
	}, []RunResult{passedN(3)})
	// HANDOFF before FILE is still one valid reply? Put the file first to be safe.
	r.llm.replies[0] = "FILE: " + v2LoginPO + "\n```ts\n" + po + "```\n" +
		"HANDOFF:\n```json\n" + `{"status":"READY_FOR_REVIEW","app":"sutfe","route":"/login","frontend_sources":[],"changed":["` + v2LoginPO + `"],"coverage":[],"assumptions":[],"blocked_reason":""}` + "\n```\n"
	r.llm.replies[2] = reply(v2SpecPath, "import { test } from '@playwright/test';\nimport { LoginPage } from '../../../src/web/sutfe/login.page';\n"+
		"test('"+code+" a', async ({ page }) => {\n  await new LoginPage(page).open();\n});\n")
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if c := r.ex.checks[1]; strings.Join(c.checks, ",") != "lint,format" || len(c.files) != 1 || c.files[0] != v2LoginPO {
		t.Fatalf("lint baseline %+v (all %+v)", c, r.ex.checks)
	}
	if b := r.st.kv["check_baseline"].(CheckBaseline); b.Files[v2LoginPO] == nil {
		t.Errorf("baseline %+v", b)
	}
}

func TestV2RefusedRepliesAndSliceFixes(t *testing.T) {
	bad := sliceReply(StatusReadyForReview, map[string]string{"src/web/other/x.page.ts": goodPO})
	r := newV2Rig(t, []string{bad, bad, bad, bad}, []RunResult{passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || err.Error() != "slice could not produce a valid page object" {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(r.ev.all(), "warn/slice: the reply was refused: ") {
		t.Errorf("events\n%s", r.ev.all())
	}
	if len(r.repo.writes) != 0 {
		t.Errorf("a refused file reached the disk: %v", r.repo.writes)
	}
	// A spec reply that rewrites another role's file is refused; 4 refusals end the round.
	sp := reply(v2SpecPath, goodWebSpec()) // fine
	badSpec := "FILE: " + v2SpecPath + "\n```ts\n" + goodWebSpec() + "```\nFILE: " + v2LoginPO + "\n```ts\nexport class X {}\n```\n"
	r = newV2Rig(t, []string{sliceReply(StatusReadyForReview, nil), reviewReply(StatusApproved, 0), badSpec, badSpec, badSpec, badSpec, sp}, []RunResult{passedN(3)})
	_, err := r.m.Run(context.Background(), v2Job())
	if err == nil || !strings.HasPrefix(err.Error(), "the spec still fails after 3 repairs: invalid reply: ") {
		t.Fatalf("%v", err)
	}
}

func TestV2RunRepeatAndEnvFailure(t *testing.T) {
	r := newV2Rig(t, append(webHappyReplies(), reply(v2SpecPath, goodWebSpec())), []RunResult{flaky(), passedN(3)})
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if !strings.Contains(r.ev.all(), "warn/run: the spec did not pass: ") || len(r.ex.reqs) != 2 {
		t.Errorf("flaky run accepted:\n%s", r.ev.all())
	}
	env := RunResult{Tail: "Error: Invalid configuration for TEST_ENV=staging"}
	r = newV2Rig(t, webHappyReplies(), []RunResult{env})
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || !strings.Contains(err.Error(), "before any test was collected") {
		t.Fatalf("%v", err)
	}
}

func TestV2CatalogRefusal(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	r.cat.err = errors.New("round trip: TC-PATREG-020 changed too")
	_, err := r.m.Run(context.Background(), v2Job())
	if err == nil || !strings.Contains(err.Error(), "the catalog row could not be written") || !strings.HasPrefix(lastEvent(r.ev), "error/catalog: ") {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	// A failing catalog check fails the job too.
	r = newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	r.ex.check = func(n int, checks, files []string) CheckResult {
		out := CheckResult{}
		for _, c := range checks {
			o := CheckOutcome{Name: c, OK: true}
			if c == "catalog" {
				o.OK, o.Tail = false, "catalog: TC-PATREG-020 row has 9 cells"
			}
			out.Checks = append(out.Checks, o)
		}
		return out
	}
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || !strings.Contains(err.Error(), "the catalog check failed: catalog: failed: catalog: TC-PATREG-020 row has 9 cells") {
		t.Fatalf("%v", err)
	}
}

func TestV2ChangeRoundRerunsCatalog(t *testing.T) {
	replies := append(webHappyReplies(), reply(v2SpecPath, strings.Replace(goodWebSpec(), "check-in writes", "check-in stores", 1)))
	r := newV2Rig(t, replies, []RunResult{passedN(3)})
	r.ap.onGet = func(a *fakeApprovals, ext string, n int) {
		if n != 2 {
			return
		}
		if ext == "qa-job-1-pr" {
			a.Answer(context.Background(), ext, ApprovalChanges, "dashboard", "name it stores")
		} else {
			a.Answer(context.Background(), ext, ApprovalApproved, "dashboard", "")
		}
	}
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if len(r.cat.calls) != 2 || r.cat.calls[0] != autoFiles()[v2Epic] || r.cat.calls[1] != autoFiles()[v2Epic] {
		t.Fatalf("catalog calls %q", r.cat.calls)
	}
	if fb := r.llm.calls[4]; !strings.Contains(fb[len(fb)-1].Content, "name it stores") || r.llm.opts[4].Conversation.Ref != "job-1:spec" {
		t.Errorf("changes went to %s: %q", r.llm.opts[4].Conversation.Ref, fb[len(fb)-1].Content)
	}
	if c := r.st.kv["counters"].(Counters); c.ChangeRounds != 1 {
		t.Errorf("counters %+v", c)
	}
}

func resumeJob(files []JobFile) Job {
	j := v2Job()
	j.V2 = &V2State{Files: files, BaseSHA: v2BaseSHA, EpicFile: v2Epic, RepeatEach: 3,
		ReadRoots: []ReadRootRecord{{Repo: "automation", SHA: v2BaseSHA}, {Repo: "frontend", SHA: strings.Repeat("a", 40)}, {Repo: "standards", SHA: strings.Repeat("b", 40)}},
		Review:    &ReviewRecord{Status: StatusApproved}, RunVerdict: &RunVerdict{Pass: true, RepeatEach: 3, Tests: 1}}
	return j
}

func TestV2ResumeWithFiles(t *testing.T) {
	r := newV2Rig(t, nil, nil)
	writeTree(t, r.repo.dir, map[string]string{mPO: goodPO, v2SpecPath: goodWebSpec()})
	job := resumeJob([]JobFile{{Path: mPO, Role: RoleSlice}, {Path: v2SpecPath, Role: RoleSpec}})
	out, err := r.m.Resume(context.Background(), job)
	if err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if out.PRURL == "" || len(r.repo.commits) != 1 || strings.Join(r.repo.commits[0], ",") != mPO+","+v2SpecPath+","+v2Epic {
		t.Fatalf("%+v %v", out, r.repo.commits)
	}
	sort.Strings(r.repo.roCalls)
	if strings.Join(r.repo.roCalls, ",") != "frontend@"+strings.Repeat("a", 40)+",standards@"+strings.Repeat("b", 40) {
		t.Errorf("read-only checkouts %v", r.repo.roCalls)
	}
	if len(r.llm.calls) != 0 || len(r.ex.checks) != 0 {
		t.Error("a resume called the LLM or the executor")
	}
	if !strings.Contains(r.repo.prBodies[0], "passed 3×") {
		t.Errorf("body %s", r.repo.prBodies[0])
	}

	// A spec-role entry naming a file that existed at prepare, or a file that is gone, refuses.
	for name, files := range map[string][]JobFile{
		"spec modifies an existing file": {{Path: v2LoginPO, Role: RoleSpec}, {Path: v2SpecPath, Role: RoleSpec}},
		"file gone":                      {{Path: mPO, Role: RoleSlice}, {Path: "tests/web/sutfe/gone.ts", Role: RoleSpec}, {Path: v2SpecPath, Role: RoleSpec}},
		"protected":                      {{Path: "playwright.config.ts", Role: RoleSpec}},
	} {
		r := newV2Rig(t, nil, nil)
		writeTree(t, r.repo.dir, map[string]string{mPO: goodPO, v2SpecPath: goodWebSpec(), "playwright.config.ts": "x"})
		_, err := r.m.Resume(context.Background(), resumeJob(files))
		if err == nil || !strings.HasPrefix(err.Error(), "cannot resume: ") {
			t.Errorf("%s: %v", name, err)
		}
		if r.repo.pushed {
			t.Errorf("%s: pushed", name)
		}
	}
}

func TestV2ProductWait(t *testing.T) {
	r := newV2Rig(t, webHappyReplies(), []RunResult{passedN(3)})
	q := &fakeQueue{answers: []string{"job-0", "job-0", "job-0", ""}}
	r.m.Queue = q
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	all := r.ev.all()
	if strings.Count(all, "waiting for job job-0 of this product") != 1 || q.calls != 4 || !strings.HasPrefix(r.ev.list[0], "info/prepare: waiting for job job-0") {
		t.Errorf("calls %d\n%s", q.calls, all)
	}
	if !strings.Contains(all, "job job-0 of this product has ended") {
		t.Error("no end event")
	}

	r = newV2Rig(t, nil, nil)
	r.m.Queue = &fakeQueue{answers: []string{"job-0"}}
	start := r.now
	_, err := r.m.Run(context.Background(), v2Job())
	if err == nil || err.Error() != "waited too long for job job-0" {
		t.Fatalf("%v", err)
	}
	if d := r.now.Sub(start); d < 72*time.Hour || d > 72*time.Hour+time.Minute {
		t.Errorf("waited %s", d)
	}
	if r.repo.pushed || len(r.repo.roCalls) != 0 {
		t.Error("worked while waiting")
	}
}

func TestV2ManifestRemovedAndInvalid(t *testing.T) {
	r := newV2Rig(t, nil, nil)
	if err := os.Remove(filepath.Join(r.repo.dir, ManifestPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || !strings.HasPrefix(err.Error(), "manifest removed or unreadable: ") || !strings.HasPrefix(lastEvent(r.ev), "error/context: ") {
		t.Fatalf("%v", err)
	}
	if len(r.llm.calls) != 0 {
		t.Error("fell back to v1")
	}
	// A manifest naming a repo the product does not have fails at context.
	r = newV2Rig(t, nil, nil)
	job := v2Job()
	job.ProductRepos = []string{"auto-repo", "std-repo"}
	if _, err := r.m.Run(context.Background(), job); err == nil || !strings.Contains(err.Error(), "is not a repo of this product") {
		t.Fatalf("%v", err)
	}
	// A section prefix that matches no heading fails at context.
	r = newV2Rig(t, nil, nil)
	writeTree(t, r.repo.dir, map[string]string{"AGENTS.md": "# Guide\n## 2b. Page objects\nx\n"})
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || !strings.Contains(err.Error(), `no heading starts with "## 5."`) {
		t.Fatalf("%v", err)
	}
	// A role prompt over 64 KiB.
	r = newV2Rig(t, nil, nil)
	writeTree(t, r.repo.dir, map[string]string{".claude/agents/e2e.md": strings.Repeat("x", 23<<10)})
	writeTree(t, r.repo.dir, map[string]string{ManifestPath: strings.Replace(v2Manifest, `"spec": {"prompt": ["automation:.claude/agents/e2e.md"]}`,
		`"spec": {"prompt": ["automation:.claude/agents/e2e.md", "automation:.claude/agents/e2e.md", "automation:.claude/agents/e2e.md"]}`, 1)})
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || err.Error() != "role prompt too large (spec)" {
		t.Fatalf("%v", err)
	}
}

func TestV2NoAppAndV1Adapters(t *testing.T) {
	r := newV2Rig(t, nil, nil)
	r.m.Routes = fakeRoutes{}
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || err.Error() != "the case's route has no app in the app map" {
		t.Fatalf("%v", err)
	}
	// A v1-only adapter cannot run a v2 job.
	v1 := newRig(nil, nil)
	if _, err := v1.m.Run(context.Background(), v2Job()); err == nil || !strings.Contains(err.Error(), "cannot run agent_version 2 jobs") {
		t.Fatalf("%v", err)
	}
	// agent_version 0/1 runs v1 even with a v2-capable adapter... (covered by the v1 tests).
}

func TestV2BudgetsAndCallCap(t *testing.T) {
	// llm_calls: 50 calls at most.
	var replies []string
	for i := 0; i < 50; i++ {
		replies = append(replies, "NEED: automation:AGENTS.md\n")
	}
	r := newV2Rig(t, replies, nil)
	_, err := r.m.Run(context.Background(), v2Job())
	// Read budget: 8 request replies, then "budget spent", then a refused reply (slice_fixes).
	if err == nil || err.Error() != "slice could not produce a valid page object" {
		t.Fatalf("%v", err)
	}
	if !strings.Contains(r.ev.all(), "read budget spent") {
		t.Errorf("events\n%s", r.ev.all())
	}
	c := Counters{LLMCalls: 49}
	if e := c.Inc(CounterLLMCalls, ""); e != nil {
		t.Fatal(e)
	}
	if e := c.Inc(CounterLLMCalls, ""); e == nil || e.Error() != "llm call budget spent" {
		t.Fatal(e)
	}
	// The per-call cap drops the oldest read results; a prompt that still does not fit fails.
	r = newV2Rig(t, []string{"NEED: frontend:src/pages/Registration.tsx\n", sliceReply(StatusBlocked, nil)}, nil)
	r.m.MaxCall = 1 << 10
	if _, err := r.m.Run(context.Background(), v2Job()); err == nil || err.Error() != "prompt too large" {
		t.Fatalf("%v", err)
	}
}

func TestV2StateFromPayload(t *testing.T) {
	raw := `{"agent_version":2,"files":[{"path":"a.ts","role":"slice"}],"read_roots":[{"repo":"frontend","name":"fe","branch":"staging","sha":"abc"}],
	 "counters":{"llm_calls":5,"review_changes":1},"check_baseline":{"typecheck":["x: TS1 y"],"files":{"a.ts":[]}},"epic_file":"docs/test-catalog/e.md",
	 "base_sha":"` + v2BaseSHA + `","review":{"status":"APPROVED","changes":1,"findings_count":0},"handoffs":"not a list","repeat_each":3}`
	var p map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatal(err)
	}
	st := V2StateFromPayload(p)
	if len(st.Files) != 1 || st.Files[0].Role != RoleSlice || st.ReadRoots[0].SHA != "abc" || st.Counters.LLMCalls != 5 || st.CheckBaseline.Typecheck[0] != "x: TS1 y" ||
		st.EpicFile == "" || st.BaseSHA != v2BaseSHA || st.Review.Changes != 1 || st.RepeatEach != 3 || st.Handoffs != nil {
		t.Fatalf("%+v", st)
	}
}

func TestErrorKeys(t *testing.T) {
	keys := errorKeys(CheckResult{Checks: []CheckOutcome{
		{Name: "typecheck", Errors: []string{"src/a.ts(12): TS2322 Type 'x'", "tsconfig.json(0): TS5083 bad"}},
		{Name: "lint", OK: false, Tail: "boom\n\n"},
		{Name: "format", OK: true},
	}})
	want := []string{"src/a.ts: TS2322 Type 'x'", "tsconfig.json: TS5083 bad", "lint: failed: boom"}
	if strings.Join(keys, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", keys)
	}
}

// An audit-only handoff whose page objects the navigation map does not know still reaches the
// reviewer with their source (coverage by class and by path) and the app registry; unrelated
// page objects stay out, and the reviewer prompt spells out the read protocol.
func TestV2ReviewerGetsHandoffPageObjects(t *testing.T) {
	slice := strings.Replace(sliceReply(StatusReadyForReview, nil), `"coverage":[]`,
		`"coverage":[{"case":"`+code+`","interaction":"open","page_object":"OrderPage.goto","available":true},`+
			`{"case":"`+code+`","interaction":"list","page_object":"automation:src/web/sutfe/list.page.ts","available":true}]`, 1)
	r := newV2Rig(t, []string{slice, reviewReply(StatusApproved, 0), reply(v2SpecPath, goodWebSpec())}, []RunResult{passedN(3)})
	r.llm.replies[2] = reply(v2SpecPath, "import { test } from '@playwright/test';\nimport { LoginPage } from '../../../src/web/sutfe/login.page';\n"+
		"test('"+code+" a', async ({ page }) => {\n  new LoginPage(page);\n});\n")
	writeTree(t, r.repo.dir, map[string]string{
		"src/web/sutfe/order.page.ts":     "export class OrderPage {}\n",
		"src/web/sutfe/list.page.ts":      "export class ListPage {}\n",
		"src/web/sutfe/sutfe.app.ts":      "export class SutfeApp {}\n",
		"src/web/sutfe/unrelated.page.ts": "export class UnrelatedPage {}\n",
	})
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	rev := r.llm.calls[1][0].Content
	for _, s := range []string{
		"PAGE OBJECT OF THE HANDOFF automation:src/web/sutfe/order.page.ts (full)",
		"PAGE OBJECT OF THE HANDOFF automation:src/web/sutfe/list.page.ts (full)",
		"PAGE OBJECT OF THE HANDOFF automation:src/web/sutfe/sutfe.app.ts (full)",
		`"NEED: automation:src/web/<app>/<file>.page.ts"`,
	} {
		if !strings.Contains(rev, s) {
			t.Errorf("reviewer prompt lacks %q", s)
		}
	}
	if strings.Contains(rev, "unrelated.page.ts") {
		t.Error("the reviewer prompt carries an unrelated page object")
	}
}

// sliceDeleteReply is an audit-only slice reply whose HANDOFF deletes paths.
func sliceDeleteReply(paths ...string) string {
	d, _ := json.Marshal(paths)
	return strings.Replace(sliceReply(StatusReadyForReview, nil), `"changed":[]`, `"changed":[],"deleted":`+string(d), 1)
}

// A duplicate page object the reviewer asks to remove: the slice deletes it through its HANDOFF,
// the deletion is committed with the job's files and shows on the approval card; a deletion of
// an imported file is refused back to the slice.
func TestV2SliceDeletesDuplicatePageObject(t *testing.T) {
	const dup = "src/web/sutfe/dup.page.ts"
	const used = "src/web/sutfe/used.page.ts"
	r := newV2Rig(t, []string{
		sliceReply(StatusReadyForReview, nil),
		reviewReply(StatusChangesRequired, 1),
		sliceDeleteReply(used), // refused: imported
		sliceDeleteReply(dup),
		reviewReply(StatusApproved, 0),
		reply(v2SpecPath, goodWebSpec()),
	}, []RunResult{passedN(3)})
	r.llm.replies[5] = reply(v2SpecPath, "import { test } from '@playwright/test';\nimport { LoginPage } from '../../../src/web/sutfe/login.page';\n"+
		"test('"+code+" a', async ({ page }) => {\n  new LoginPage(page);\n});\n")
	extra := map[string]string{
		dup:                          "export class DupPage {}\n",
		used:                         "export class UsedPage {}\n",
		"src/web/sutfe/sutfe.app.ts": "import { UsedPage } from './used.page';\nexport const app = { UsedPage };\n",
	}
	writeTree(t, r.repo.dir, extra)
	for k, c := range extra {
		r.repo.base[k] = c
	}
	if _, err := r.m.Run(context.Background(), v2Job()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	all := r.ev.all()
	if !strings.Contains(all, "cannot delete "+used+": imported by src/web/sutfe/sutfe.app.ts") {
		t.Errorf("no refusal of the imported file in\n%s", all)
	}
	if strings.Join(r.repo.deletes, ",") != "slice:"+dup {
		t.Fatalf("deletes %v", r.repo.deletes)
	}
	if _, err := os.Stat(filepath.Join(r.repo.dir, dup)); !os.IsNotExist(err) {
		t.Errorf("%s still on disk", dup)
	}
	if c := r.repo.commits[len(r.repo.commits)-1]; !strings.Contains(strings.Join(c, ","), dup) {
		t.Errorf("the deletion is not committed: %v", c)
	}
	card := r.st.kv["approval_card"].(ApprovalCard)
	if card.Handoff == nil || strings.Join(card.Handoff.Deleted, ",") != dup {
		t.Errorf("card %+v", card.Handoff)
	}
	if !strings.Contains(r.llm.calls[1][0].Content, "Scope: judge only") {
		t.Error("the reviewer prompt lacks the scope rule")
	}
}

func TestParseSliceDeleted(t *testing.T) {
	ok := sliceDeleteReply("src/web/sutfe/a.page.ts")
	rr, err := ParseRoleReply(RoleSlice, ok, code, "")
	if err != nil || strings.Join(rr.Handoff.Deleted, ",") != "src/web/sutfe/a.page.ts" {
		t.Fatalf("%v %+v", err, rr)
	}
	twice := sliceDeleteReply("src/web/sutfe/a.page.ts", "src/web/sutfe/a.page.ts")
	if _, err := ParseRoleReply(RoleSlice, twice, code, ""); err == nil {
		t.Error("a path deleted twice was accepted")
	}
	both := strings.Replace(sliceReply(StatusReadyForReview, map[string]string{mPO: goodPO}), `"coverage"`, `"deleted":["`+mPO+`"],"coverage"`, 1)
	if _, err := ParseRoleReply(RoleSlice, both, code, ""); err == nil || !strings.Contains(err.Error(), "both a FILE") {
		t.Errorf("FILE and deleted: %v", err)
	}
	blocked := strings.Replace(sliceReply(StatusBlocked, nil), `"coverage"`, `"deleted":["src/web/sutfe/a.page.ts"],"coverage"`, 1)
	if _, err := ParseRoleReply(RoleSlice, blocked, code, ""); err == nil {
		t.Error("a BLOCKED handoff with deletions was accepted")
	}
}
