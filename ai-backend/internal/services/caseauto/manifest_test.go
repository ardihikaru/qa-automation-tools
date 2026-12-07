package caseauto

import (
	"encoding/json"
	"strings"
	"testing"
)

var v2ProductRepos = []string{"qa-automation-repo", "qa-standards-repo", "sut-frontend-repo", "sut-backend-repo"}

func v2ManifestMap() map[string]interface{} {
	return map[string]interface{}{
		"version": 1,
		"repos": map[string]interface{}{
			"automation": "qa-automation-repo",
			"standards":  "qa-standards-repo",
			"frontend":   "sut-frontend-repo",
		},
		"read_roots": []interface{}{
			map[string]interface{}{"repo": "automation", "dir": "."},
			map[string]interface{}{"repo": "frontend", "dir": "src", "branch": "staging"},
		},
		"read_files": []interface{}{
			"standards:.claude/agents/slice.md",
			"standards:.claude/skills/slice/SKILL.md",
			"standards:.claude/config/apps.json",
		},
		"roles": map[string]interface{}{
			"slice":    map[string]interface{}{"prompt": []interface{}{"standards:.claude/agents/slice.md", "standards:.claude/skills/slice/SKILL.md"}},
			"reviewer": map[string]interface{}{"prompt": []interface{}{"automation:.claude/agents/e2e.md"}},
			"spec":     map[string]interface{}{"prompt": []interface{}{"automation:.claude/agents/e2e.md"}},
		},
		"always": []interface{}{
			map[string]interface{}{"file": "automation:AGENTS.md", "sections": map[string]interface{}{"slice": []interface{}{"## 2."}, "spec": []interface{}{"## 5."}}},
			map[string]interface{}{"file": "automation:docs/web-e2e-pipeline.md"},
		},
		"app_map":       "standards:.claude/config/apps.json",
		"protected":     []interface{}{"src/legacy/**"},
		"extra_imports": map[string]interface{}{"page_object": []interface{}{"@web/shared"}, "spec": []interface{}{}},
		"pr_template":   "",
		"repeat_each":   map[string]interface{}{"web": 3, "api": 1},
	}
}

func v2ManifestBytes(t *testing.T, mut func(m map[string]interface{})) []byte {
	t.Helper()
	m := v2ManifestMap()
	if mut != nil {
		mut(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestManifestValid(t *testing.T) {
	m, err := ParseManifest(v2ManifestBytes(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Check(v2ProductRepos, "qa-automation-repo"); err != nil {
		t.Fatalf("valid manifest refused: %v", err)
	}
	if m.RepeatFor(true) != 3 || m.RepeatFor(false) != 1 {
		t.Fatalf("repeat: %d %d", m.RepeatFor(true), m.RepeatFor(false))
	}
	if len(m.ReadFilePaths()) != 3 || m.ReadFilePaths()[0].Repo != "standards" {
		t.Fatalf("read files: %v", m.ReadFilePaths())
	}
	if got := m.ExtraImportsFor(FileKindPageObject); len(got) != 1 {
		t.Fatalf("extra imports: %v", got)
	}
	// Defaults when repeat_each is absent.
	m2, err := ParseManifest(v2ManifestBytes(t, func(m map[string]interface{}) { delete(m, "repeat_each") }))
	if err != nil {
		t.Fatal(err)
	}
	if m2.RepeatFor(true) != DefaultRepeatWeb || m2.RepeatFor(false) != DefaultRepeatAPI {
		t.Fatal("defaults not applied")
	}
}

func TestParseManifestStrict(t *testing.T) {
	cases := map[string][]byte{
		"unknown field": v2ManifestBytes(t, func(m map[string]interface{}) { m["auto_merge"] = true }),
		"unknown role": v2ManifestBytes(t, func(m map[string]interface{}) {
			m["roles"].(map[string]interface{})["boss"] = map[string]interface{}{"prompt": []string{"automation:x.md"}}
		}),
		"unknown root field": v2ManifestBytes(t, func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "automation", "dir": ".", "follow": true}}
		}),
		"version 2":     v2ManifestBytes(t, func(m map[string]interface{}) { m["version"] = 2 }),
		"no version":    v2ManifestBytes(t, func(m map[string]interface{}) { delete(m, "version") }),
		"trailing data": append(v2ManifestBytes(t, nil), []byte(` {}`)...),
		"not json":      []byte(`version: 1`),
	}
	for name, b := range cases {
		if _, err := ParseManifest(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestManifestCheckRefusals(t *testing.T) {
	cases := map[string]func(m map[string]interface{}){
		"repo not of product":       func(m map[string]interface{}) { m["repos"].(map[string]interface{})["frontend"] = "other-repo" },
		"no automation key":         func(m map[string]interface{}) { delete(m["repos"].(map[string]interface{}), "automation") },
		"automation key wrong repo": func(m map[string]interface{}) { m["repos"].(map[string]interface{})["automation"] = "sut-backend-repo" },
		"two keys same repo":        func(m map[string]interface{}) { m["repos"].(map[string]interface{})["fe2"] = "sut-frontend-repo" },
		"bad repo key":              func(m map[string]interface{}) { m["repos"].(map[string]interface{})["Bad Key"] = "sut-backend-repo" },
		"root unknown repo": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "backend", "dir": "."}}
		},
		"root dotdot": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "frontend", "dir": "src/../.."}}
		},
		"root absolute": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "frontend", "dir": "/etc"}}
		},
		"root denied dir": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "frontend", "dir": "node_modules"}}
		},
		"standards read root": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "standards", "dir": "."}}
		},
		"automation root branch": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "automation", "dir": ".", "branch": "dev"}}
		},
		"roots of a repo two branches": func(m map[string]interface{}) {
			m["read_roots"] = []interface{}{map[string]interface{}{"repo": "frontend", "dir": "src", "branch": "a"}, map[string]interface{}{"repo": "frontend", "dir": "public", "branch": "b"}}
		},
		"read file no key":  func(m map[string]interface{}) { m["read_files"] = []interface{}{".claude/agents/slice.md"} },
		"read file dotdot":  func(m map[string]interface{}) { m["read_files"] = []interface{}{"standards:../x.md"} },
		"read file unknown": func(m map[string]interface{}) { m["read_files"] = []interface{}{"backend:x.md"} },
		"read file denied":  func(m map[string]interface{}) { m["read_files"] = []interface{}{"standards:.env"} },
		"role without prompt": func(m map[string]interface{}) {
			m["roles"].(map[string]interface{})["reviewer"] = map[string]interface{}{"prompt": []interface{}{}}
		},
		"role missing": func(m map[string]interface{}) { delete(m["roles"].(map[string]interface{}), "spec") },
		"prompt not readable": func(m map[string]interface{}) {
			m["roles"].(map[string]interface{})["slice"] = map[string]interface{}{"prompt": []interface{}{"standards:.claude/agents/other.md"}}
		},
		"prompt in frontend": func(m map[string]interface{}) {
			m["roles"].(map[string]interface{})["spec"] = map[string]interface{}{"prompt": []interface{}{"frontend:src/README.md"}}
		},
		"always not readable": func(m map[string]interface{}) {
			m["always"] = []interface{}{map[string]interface{}{"file": "standards:README.md"}}
		},
		"always unknown role": func(m map[string]interface{}) {
			m["always"] = []interface{}{map[string]interface{}{"file": "automation:AGENTS.md", "sections": map[string]interface{}{"boss": []interface{}{"## 1."}}}}
		},
		"always bad prefix": func(m map[string]interface{}) {
			m["always"] = []interface{}{map[string]interface{}{"file": "automation:AGENTS.md", "sections": map[string]interface{}{"slice": []interface{}{"2."}}}}
		},
		"app map not readable": func(m map[string]interface{}) { m["app_map"] = "standards:.claude/config/other.json" },
		"extra import denied": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"spec": []interface{}{"@config/env"}}
		},
		"extra import node": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"page_object": []interface{}{"node:fs"}}
		},
		"extra import builtin": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"helper": []interface{}{"child_process"}}
		},
		"extra import creds": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"spec": []interface{}{"@utils/credentials"}}
		},
		"extra import db": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"spec": []interface{}{"@api/patient.db"}}
		},
		"extra import relative": func(m map[string]interface{}) {
			m["extra_imports"] = map[string]interface{}{"spec": []interface{}{"../config/env"}}
		},
		"repeat 0":           func(m map[string]interface{}) { m["repeat_each"] = map[string]interface{}{"web": 0} },
		"repeat 4":           func(m map[string]interface{}) { m["repeat_each"] = map[string]interface{}{"api": 4} },
		"pr template other":  func(m map[string]interface{}) { m["pr_template"] = "frontend:.github/pull_request_template.md" },
		"pr template dotdot": func(m map[string]interface{}) { m["pr_template"] = "../x.md" },
		"bad protected":      func(m map[string]interface{}) { m["protected"] = []interface{}{"../x"} },
	}
	for name, mut := range cases {
		m, err := ParseManifest(v2ManifestBytes(t, mut))
		if err != nil {
			t.Errorf("%s: parse failed early: %v", name, err)
			continue
		}
		if err := m.Check(v2ProductRepos, "qa-automation-repo"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// pr_template as an automation path, plain or qualified, is fine.
	for _, p := range []string{".github/pull_request_template.md", "automation:.github/pull_request_template.md"} {
		m, _ := ParseManifest(v2ManifestBytes(t, func(m map[string]interface{}) { m["pr_template"] = p }))
		if err := m.Check(v2ProductRepos, "qa-automation-repo"); err != nil || m.PRTemplatePath() != ".github/pull_request_template.md" {
			t.Errorf("pr_template %q: %v %q", p, err, m.PRTemplatePath())
		}
	}
	// The automation repo the product names must match.
	m, _ := ParseManifest(v2ManifestBytes(t, nil))
	if err := m.Check(v2ProductRepos, "sut-backend-repo"); err == nil {
		t.Error("automation repo mismatch accepted")
	}
}

func TestParseRepoPath(t *testing.T) {
	good := map[string]RepoPath{
		"automation:AGENTS.md":       {"automation", "AGENTS.md"},
		"standards:a/b/c.md":         {"standards", "a/b/c.md"},
		"frontend:src/x:y.ts":        {"frontend", "src/x:y.ts"},
		"fe-2:src/pages/index.tsx":   {"fe-2", "src/pages/index.tsx"},
		"automation:.claude/a/b.md":  {"automation", ".claude/a/b.md"},
		"automation:docs/x/../y.md":  {},
		"AUTOMATION:x.md":            {},
		":x.md":                      {},
		"automation:":                {},
		"automation:/etc/passwd":     {},
		"automation:a//b.md":         {},
		"automation:a\\b.md":         {},
		"automation:./a.md":          {},
		"automation:a/../../etc.txt": {},
	}
	for in, want := range good {
		got, err := ParseRepoPath(in)
		if want.Repo == "" {
			if err == nil {
				t.Errorf("%q accepted", in)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
}

const v2Agents = "# Guide\n\nintro\n\n## 1. Setup\none\n\n## 2. Rules\ntwo\n### 2.1 Detail\nsub\n```md\n## 9. Not a heading\n```\nafter fence\n## 2b. Pipeline\nbee\n## 3. Other\nthree\n### 5.5 Deep\nfive five\n#### 5.5.1 deeper\nx\n### 5.6 Next\nsix\n# Top\nend\n"

func TestExtractSections(t *testing.T) {
	got, err := ExtractSections(v2Agents, []string{"## 2.", "### 5.5"})
	if err != nil {
		t.Fatal(err)
	}
	want := "## 2. Rules\ntwo\n### 2.1 Detail\nsub\n```md\n## 9. Not a heading\n```\nafter fence\n\n### 5.5 Deep\nfive five\n#### 5.5.1 deeper\nx"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	// "## 2." does not match "## 2b."; a heading inside a fence is never a section start.
	if _, err := ExtractSections(v2Agents, []string{"## 9."}); err == nil {
		t.Fatal("heading inside a fence matched")
	}
	if _, err := ExtractSections(v2Agents, []string{"## 7."}); err == nil || !strings.Contains(err.Error(), "## 7.") {
		t.Fatalf("unmatched prefix: %v", err)
	}
	// A section ends at a heading of a higher level too.
	got, _ = ExtractSections(v2Agents, []string{"### 5.6"})
	if got != "### 5.6 Next\nsix" {
		t.Fatalf("5.6: %q", got)
	}
	// A nested section already served by an earlier prefix is not repeated.
	got, _ = ExtractSections(v2Agents, []string{"## 2.", "### 2.1"})
	if strings.Count(got, "### 2.1 Detail") != 1 {
		t.Fatalf("repeated: %q", got)
	}
	// The last section runs to the end of the file.
	got, _ = ExtractSections(v2Agents, []string{"# Top"})
	if got != "# Top\nend" {
		t.Fatalf("top: %q", got)
	}
}
