package caseauto

import (
	"errors"
	"strings"
	"testing"
)

const v2Code = "TC-APP-001"
const v2Spec = "tests/web/app/TC-APP-001.spec.ts"

func fileBlock(p, content string) string {
	return "FILE: " + p + "\n```ts\n" + strings.TrimRight(content, "\n") + "\n```\n"
}

func jsonBlock(marker, js string) string {
	return marker + ":\n```json\n" + js + "\n```\n"
}

func TestParseRoleReplySlice(t *testing.T) {
	po := "export class LoginPage {}\n"
	ok := "Done.\n" + fileBlock("src/web/app/login.page.ts", po) + fileBlock("src/web/app/app.app.ts", "export {}\n") +
		jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"app","route":"/login","frontend_sources":["src/pages/login.tsx"],"changed":["src/web/app/app.app.ts","src/web/app/login.page.ts"],"coverage":[{"case":"TC-APP-001","interaction":"login","page_object":"LoginPage","available":true}],"assumptions":[],"blocked_reason":""}`)
	r, err := ParseRoleReply(RoleSlice, ok, v2Code, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 2 || r.Files[0].Content != po || r.Handoff == nil || r.Handoff.Coverage[0].PageObject != "LoginPage" {
		t.Fatalf("parsed: %+v", r)
	}
	// Audit-only: no files, READY_FOR_REVIEW, changed empty.
	if _, err := ParseRoleReply(RoleSlice, jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"app","route":"/login","changed":[]}`), v2Code, ""); err != nil {
		t.Fatalf("audit-only: %v", err)
	}
	bad := map[string]string{
		"no handoff":         fileBlock("src/web/app/a.ts", "x"),
		"two handoffs":       jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`) + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`),
		"changed mismatch":   fileBlock("src/web/app/a.ts", "x") + jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"app","route":"/","changed":["src/web/app/b.ts"]}`),
		"changed missing":    fileBlock("src/web/app/a.ts", "x") + jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"app","route":"/"}`),
		"unknown field":      jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"app","route":"/","changed":[],"extra":1}`),
		"bad status":         jsonBlock("HANDOFF", `{"status":"DONE","app":"app","route":"/"}`),
		"blocked no reason":  jsonBlock("HANDOFF", `{"status":"BLOCKED"}`),
		"blocked with files": fileBlock("src/web/app/a.ts", "x") + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x","changed":["src/web/app/a.ts"]}`),
		"not json":           jsonBlock("HANDOFF", `status: READY`),
		"trailing json":      jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"} {}`),
		"file without block": "FILE: src/web/app/a.ts\n" + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`),
		"unclosed block":     "FILE: src/web/app/a.ts\n```ts\nx\n",
		"duplicate file":     fileBlock("src/web/app/a.ts", "x") + fileBlock("src/web/app/a.ts", "y") + jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","app":"a","route":"/","changed":["src/web/app/a.ts"]}`),
		"review block":       jsonBlock("REVIEW", `{"status":"APPROVED","findings":[]}`),
	}
	for name, reply := range bad {
		if _, err := ParseRoleReply(RoleSlice, reply, v2Code, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseRoleReplyReviewer(t *testing.T) {
	r, err := ParseRoleReply(RoleReviewer, "Looks fine.\n"+jsonBlock("REVIEW", `{"status":"APPROVED","findings":[],"blocked_reason":""}`), v2Code, "")
	if err != nil || r.Review.Status != StatusApproved {
		t.Fatalf("%v %+v", err, r)
	}
	r, err = ParseRoleReply(RoleReviewer, jsonBlock("REVIEW", `{"status":"CHANGES_REQUIRED","findings":[{"file":"src/web/app/a.ts","line":3,"rule":"5.5","fix":"use getByRole"}]}`), v2Code, "")
	if err != nil || len(r.Review.Findings) != 1 || r.Review.Findings[0].Line != 3 {
		t.Fatalf("%v %+v", err, r)
	}
	bad := map[string]string{
		"changes no findings": jsonBlock("REVIEW", `{"status":"CHANGES_REQUIRED","findings":[]}`),
		"with a file":         fileBlock("src/web/app/a.ts", "x") + jsonBlock("REVIEW", `{"status":"APPROVED","findings":[]}`),
		"two reviews":         jsonBlock("REVIEW", `{"status":"APPROVED"}`) + jsonBlock("REVIEW", `{"status":"APPROVED"}`),
		"handoff":             jsonBlock("HANDOFF", `{"status":"APPROVED"}`),
		"blocked no reason":   jsonBlock("REVIEW", `{"status":"BLOCKED","findings":[]}`),
		"unknown field":       jsonBlock("REVIEW", `{"status":"APPROVED","score":5}`),
		"bad status":          jsonBlock("REVIEW", `{"status":"LGTM"}`),
		"nothing":             "All good!",
	}
	for name, reply := range bad {
		if _, err := ParseRoleReply(RoleReviewer, reply, v2Code, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestParseRoleReplySpec(t *testing.T) {
	r, err := ParseRoleReply(RoleSpec, fileBlock(v2Spec, "x")+fileBlock("tests/web/app/helpers.ts", "y"), v2Code, "")
	if err != nil || len(r.Files) != 2 || r.SpecFile(v2Code).Path != v2Spec {
		t.Fatalf("%v %+v", err, r)
	}
	for _, h := range []string{`{"status":"NEEDS_PAGE_OBJECT","reason":"no locator for the save button"}`, `{"status":"BLOCKED","blocked_reason":"application defect"}`} {
		r, err := ParseRoleReply(RoleSpec, jsonBlock("HANDOFF", h), v2Code, "")
		if err != nil || r.SpecHandoff == nil {
			t.Fatalf("%s: %v", h, err)
		}
	}
	bad := map[string]string{
		"no spec":          fileBlock("tests/web/app/helpers.ts", "y"),
		"two specs":        fileBlock(v2Spec, "x") + fileBlock("tests/api/rest/login/TC-APP-001.spec.ts", "y"),
		"files + handoff":  fileBlock(v2Spec, "x") + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`),
		"needs no reason":  jsonBlock("HANDOFF", `{"status":"NEEDS_PAGE_OBJECT"}`),
		"wrong status":     jsonBlock("HANDOFF", `{"status":"READY_FOR_REVIEW","reason":"x"}`),
		"mixed fields":     jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x","reason":"y"}`),
		"slice fields":     jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x","app":"a"}`),
		"empty":            "nothing to say",
		"review":           jsonBlock("REVIEW", `{"status":"APPROVED"}`),
		"two handoffs":     jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`) + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`),
		"spec other case":  fileBlock("tests/web/app/TC-APP-002.spec.ts", "x"),
		"spec bad module":  fileBlock("tests/web/Login/TC-APP-001.spec.ts", "x"),
		"spec wrong place": fileBlock("src/TC-APP-001.spec.ts", "x"),
	}
	for name, reply := range bad {
		if _, err := ParseRoleReply(RoleSpec, reply, v2Code, ""); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestWriteGuardTable(t *testing.T) {
	g := GuardScope{Code: v2Code, App: "app", Protected: []string{"src/web/app/legacy/**"}}
	allowed := map[string][]string{
		RoleSlice: {"src/web/app/login.page.ts", "src/web/app/app.app.ts", "src/web/app/forms/a.ts"},
		RoleSpec: {v2Spec, "tests/web/app/helpers/data.ts", "tests/api/rest/login/client.ts", "src/data/patient.ts",
			"src/data/x/y.ts", "src/api/patient/patient.client.ts", "tests/api/rest/login/TC-APP-001.spec.ts"},
	}
	refused := map[string][]string{
		RoleSlice: {"src/web/other/login.page.ts", "src/web/app/login.page.js", "tests/web/app/a.ts", "src/data/x.ts",
			"src/web/app/legacy/old.ts", "src/web/app/../other/a.ts", "/src/web/app/a.ts", "src/web/app/x.db.ts"},
		RoleSpec: {"tests/web/app/TC-APP-002.spec.ts", "tests/web/app/other.spec.ts", "tests/web/app/x.test.ts",
			"src/api/core/http.ts", "src/api/patient/patient.db.ts", "src/api/client.ts", "src/web/app/login.page.ts",
			"src/fixtures/web.fixtures.ts", "config/env.ts", "playwright.config.ts", "tests/graphql/x/a.ts",
			"tests/web/a.ts", ".qa-tool/x.ts", "docs/x.ts", "scripts/x.ts", "src/data/secretData.ts",
			// a feature folder is not an app: the web projects only run tests/web/<app>/
			"tests/web/admin/TC-APP-001.spec.ts", "tests/web/admin/helpers.ts", "tests/web/other/TC-APP-001.spec.ts"},
		RoleReviewer: {"src/web/app/login.page.ts"},
	}
	for role, ps := range allowed {
		for _, p := range ps {
			if err := WriteGuard(role, p, 100, g); err != nil {
				t.Errorf("%s %s refused: %v", role, p, err)
			}
		}
	}
	for role, ps := range refused {
		for _, p := range ps {
			if err := WriteGuard(role, p, 100, g); err == nil {
				t.Errorf("%s %s allowed", role, p)
			}
		}
	}
	if err := WriteGuard(RoleSlice, "src/web/app/a.ts", MaxWriteFileBytes+1, g); err == nil {
		t.Error("over 20 KiB allowed")
	}
	if err := WriteGuard(RoleSlice, "src/web/app/a.ts", 10, GuardScope{Code: v2Code}); err == nil {
		t.Error("slice without an app allowed")
	}
	// The GAOS kind narrows the spec folder like v1.
	if err := WriteGuard(RoleSpec, v2Spec, 10, GuardScope{Code: v2Code, Kind: "be"}); err == nil {
		t.Error("web spec allowed for a backend-only repo")
	}
	if err := WriteGuard(RoleSpec, "tests/api/rest/login/h.ts", 10, GuardScope{Code: v2Code, Kind: "fullstack"}); err == nil {
		t.Error("api helper allowed for a fullstack case")
	}
	if err := WriteGuard(RoleSlice, "src/web/app/a.ts", 10, g); err != nil {
		t.Fatal(err)
	}
	if err := WriteGuard(RoleSpec, "tests/web/app/a.ts", 10, g); err != nil {
		t.Fatal(err)
	}
	// A case spec outside the app folder names the path that would run.
	if err := WriteGuard(RoleSpec, "tests/web/admin/TC-APP-001.spec.ts", 10, g); err == nil || !strings.Contains(err.Error(), "tests/web/app/<feature>/TC-APP-001.spec.ts") {
		t.Errorf("spec in a feature folder: %v", err)
	}
	if isCaseSpec("tests/web/admin/TC-APP-001.spec.ts", g) || !isCaseSpec(v2Spec, g) {
		t.Error("isCaseSpec must accept only the app folder")
	}
	if !strings.Contains(WriteGuard(RoleSpec, "package.json", 10, g).Error(), "protected: package.json") {
		t.Error("protected refusal text")
	}
}

func TestProtectedFloor(t *testing.T) {
	yes := []string{"playwright.config.ts", "config/env.ts", "config/a/b.json", "src/fixtures/web.fixtures.ts", "src/api/core/http.ts",
		"src/api/x/patient.db.ts", "a/b/c.db.ts", ".github/workflows/ci.yml", ".claude/rules/learned-x.md", ".qa-tool/case-agent.json",
		"docs/test-catalog/epic.md", "env/staging.env", "mobile/a.ts", "scripts/x.mjs", "eslint.config.mjs", "tsconfig.json",
		"tsconfig.build.json", "package.json", "sub/package.json", "package-lock.json", "bun.lock", ".gitignore", ".prettierrc",
		".prettierrc.json", ".prettierignore", "AGENTS.md", "CLAUDE.md"}
	no := []string{"src/web/app/a.ts", "tests/web/x/a.ts", "src/data/a.ts", "src/config.ts", "src/api/x/core.ts", "src/api/x/a.dbx.ts"}
	for _, p := range yes {
		if !IsProtected(p, nil) {
			t.Errorf("%s not protected", p)
		}
	}
	for _, p := range no {
		if IsProtected(p, nil) {
			t.Errorf("%s protected", p)
		}
	}
	if !IsProtected("src/data/seed/a.ts", []string{"src/data/seed/**"}) || IsProtected("src/data/a.ts", []string{"src/data/seed/**"}) {
		t.Error("manifest protected not applied")
	}
}

// v2WC is a write context over a fake prepare state.
func v2WC(role string, original map[string]string) WriteContext {
	return WriteContext{
		Role:  role,
		Guard: GuardScope{Code: v2Code, App: "app"},
		Original: func(rel string) ([]byte, bool) {
			s, ok := original[rel]
			return []byte(s), ok
		},
		Created:    map[string]bool{},
		ServedFull: map[string]bool{},
		Imports: func(kind, rel string) map[string]bool {
			switch kind {
			case FileKindPageObject:
				return map[string]bool{"@web/base": true}
			case FileKindSpec:
				return map[string]bool{"@api/patient.client": true}
			}
			return nil
		},
		Validate: ValidateOptions{AllowedHosts: []string{"staging.example.test"}},
	}
}

const v2PO = "import { Page, expect } from '@playwright/test';\nimport { BasePage } from '@web/base';\n\nexport class LoginPage extends BasePage {\n  constructor(readonly page: Page) { super(page); }\n\n  async expectLoaded(): Promise<void> {\n    await expect(this.page.getByRole('heading', { name: 'Login' })).toBeVisible();\n  }\n\n  async save(): Promise<void> {\n    await this.page.getByRole('button', { name: 'Save' }).click();\n  }\n}\n"

const v2SpecSrc = "import { test, expect } from '@fixtures';\nimport { LoginPage } from '../../../src/web/app/login.page';\n\ntest('TC-APP-001 logs in', async ({ page }) => {\n  const login = new LoginPage(page);\n  await login.expectLoaded();\n  await login.save();\n});\n"

func TestCheckReplyWriteRules(t *testing.T) {
	// New page object and new spec: fine.
	if err := CheckReply([]GeneratedFile{{Path: "src/web/app/login.page.ts", Content: v2PO}}, v2WC(RoleSlice, nil)); err != nil {
		t.Fatalf("slice new file: %v", err)
	}
	if err := CheckReply([]GeneratedFile{{Path: v2Spec, Content: v2SpecSrc}}, v2WC(RoleSpec, nil)); err != nil {
		t.Fatalf("spec new file: %v", err)
	}
	// Modify an existing page object: needs servedFull.
	orig := map[string]string{"src/web/app/login.page.ts": v2PO, "src/web/app/huge.page.ts": strings.Repeat("// x\n", 5000), "tests/web/app/helpers.ts": "export const a = 1;\n"}
	mod := strings.Replace(v2PO, "'Save'", "'Save draft'", 1)
	wc := v2WC(RoleSlice, orig)
	if err := CheckReply([]GeneratedFile{{Path: "src/web/app/login.page.ts", Content: mod}}, wc); err == nil || !strings.Contains(err.Error(), "NEED it") {
		t.Fatalf("blind rewrite accepted: %v", err)
	}
	wc.ServedFull["src/web/app/login.page.ts"] = true
	if err := CheckReply([]GeneratedFile{{Path: "src/web/app/login.page.ts", Content: mod}}, wc); err != nil {
		t.Fatalf("served modify refused: %v", err)
	}
	// An existing file over 20 KiB is read-only, even when served.
	wc.ServedFull["src/web/app/huge.page.ts"] = true
	if err := CheckReply([]GeneratedFile{{Path: "src/web/app/huge.page.ts", Content: "export {}\n"}}, wc); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("huge modify: %v", err)
	}
	// The spec role modifies only files this job created.
	sw := v2WC(RoleSpec, orig)
	sw.ServedFull["tests/web/app/helpers.ts"] = true
	if err := CheckReply([]GeneratedFile{{Path: "tests/web/app/helpers.ts", Content: "export const a = 2;\n"}}, sw); err == nil || !strings.Contains(err.Error(), "only modify files this job created") {
		t.Fatalf("spec modify of existing: %v", err)
	}
	sw.Created["tests/web/app/helpers.ts"] = true
	if err := CheckReply([]GeneratedFile{{Path: "tests/web/app/helpers.ts", Content: "export const a = 2;\n"}}, sw); err != nil {
		t.Fatalf("spec modify of own file: %v", err)
	}
	// Reply limits: ≤ 6 files, ≤ 60 KiB total, ≤ 20 KiB each, UTF-8, .ts.
	var seven []GeneratedFile
	for i := 0; i < 7; i++ {
		seven = append(seven, GeneratedFile{Path: "src/web/app/p" + string(rune('a'+i)) + ".ts", Content: "export {}\n"})
	}
	if err := CheckReply(seven, v2WC(RoleSlice, nil)); err == nil {
		t.Error("7 files accepted")
	}
	var big []GeneratedFile
	for i := 0; i < 4; i++ {
		big = append(big, GeneratedFile{Path: "src/web/app/b" + string(rune('a'+i)) + ".ts", Content: "export {};\n" + strings.Repeat("// padding\n", 1700)})
	}
	if err := CheckReply(big, v2WC(RoleSlice, nil)); err == nil || !strings.Contains(err.Error(), "60 KiB") {
		t.Errorf("over 60 KiB accepted: %v", err)
	}
	for name, f := range map[string]GeneratedFile{
		"not utf8": {Path: "src/web/app/a.ts", Content: "export const a = '\xff';\n"},
		"empty":    {Path: "src/web/app/a.ts", Content: "\n"},
		"too big":  {Path: "src/web/app/a.ts", Content: strings.Repeat("x", MaxWriteFileBytes+1)},
		"not ts":   {Path: "src/web/app/a.tsx", Content: "export {}\n"},
	} {
		if err := CheckReply([]GeneratedFile{f}, v2WC(RoleSlice, nil)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// The case spec also passes v1's Validate (titles start with the code).
	badTitle := strings.Replace(v2SpecSrc, "'TC-APP-001 logs in'", "'logs in'", 1)
	if err := CheckReply([]GeneratedFile{{Path: v2Spec, Content: badTitle}}, v2WC(RoleSpec, nil)); err == nil {
		t.Error("spec without the code in its title accepted")
	}
}

func TestCheckImports(t *testing.T) {
	allowPO := map[string]bool{"@web/base": true}
	ok := []struct{ rel, src, kind string }{
		{"src/web/app/a.ts", "import { BasePage } from '@web/base';\nimport { x } from './x';\n", FileKindPageObject},
		{"tests/web/m/TC-APP-001.spec.ts", "import { test } from '@fixtures';\nimport { t } from '@config/targets';\n", FileKindSpec},
		{"src/data/a.ts", "import { test } from '@playwright/test';\nimport { y } from '../data/y';\n", FileKindHelper},
	}
	for _, c := range ok {
		if err := CheckImports(c.rel, c.src, c.kind, allowPO, nil); err != nil {
			t.Errorf("%s: %v", c.rel, err)
		}
	}
	// The deny floor wins, even over an allow-list that names the module.
	denyAll := map[string]bool{"fs": true, "@config/env": true, "@utils/credentials": true, "node:path": true, "@api/patient.db": true}
	bad := []struct{ rel, src string }{
		{"src/web/app/a.ts", "import fs from 'fs';\n"},
		{"src/web/app/a.ts", "import { join } from 'node:path';\n"},
		{"src/web/app/a.ts", "import * as cp from 'child_process';\n"},
		{"src/web/app/a.ts", "import { readFile } from 'fs/promises';\n"},
		{"tests/web/m/x.ts", "import { env } from '@config/env';\n"},
		{"tests/web/m/x.ts", "import { creds } from '@utils/credentials';\n"},
		{"tests/web/m/x.ts", "import { q } from '@api/patient.db';\n"},
		// Relative imports are resolved: these land in config/env.ts, a credentials file and a DB helper.
		{"tests/web/m/x.ts", "import { env } from '../../../config/env';\n"},
		{"src/web/app/a.ts", "import { env } from '../../../config/env.ts';\n"},
		{"src/web/app/a.ts", "import { c } from '../../utils/credentials';\n"},
		{"src/api/x/a.ts", "import { q } from './patient.db';\n"},
		{"src/web/app/a.ts", "import { x } from '../../../../outside';\n"},
		{"src/web/app/a.ts", "import { y } from 'lodash';\n"},
		{"src/web/app/a.ts", "import { test } from '@fixtures';\n"}, // @fixtures is for specs only
	}
	for _, c := range bad {
		if err := CheckImports(c.rel, c.src, FileKindOf(c.rel), denyAll, nil); err == nil {
			t.Errorf("%s %q accepted", c.rel, c.src)
		}
	}
	// AllowedImportsFrom drops relative and denied imports of existing files.
	got := AllowedImportsFrom("import a from '@web/base';\nimport b from './b';\nimport fs from 'fs';\nimport { e } from '@config/env';\n")
	if len(got) != 1 || !got["@web/base"] {
		t.Fatalf("AllowedImportsFrom: %v", got)
	}
}

func TestCheckSourceRows(t *testing.T) {
	hosts := []string{"staging.example.test"}
	cases := []struct {
		name, rel, src string
		ok             bool
	}{
		{"po ok", "src/web/app/a.ts", v2PO, true},
		{"process.env", "src/data/a.ts", "export const u = process.env.USER_NAME;\n", false},
		{"skip", "tests/web/m/x.ts", "test.skip('x', async () => {});\n", false},
		{"waitForTimeout", "src/web/app/a.ts", "await this.page.waitForTimeout(500);\n", false},
		{"setTimeout", "src/data/a.ts", "setTimeout(() => {}, 10);\n", false},
		{"force", "src/web/app/a.ts", "await btn.click({ force: true });\n", false},
		{"v1 forbidden", "src/data/a.ts", "eval('1');\n", false},
		{"dynamic import", "src/data/a.ts", "const m = await import('x');\n", false},
		{"foreign host", "src/data/a.ts", "const u = 'https://evil.example.org/x';\n", false},
		{"staging host", "src/data/a.ts", "const u = 'https://staging.example.test/x';\n", true},
		{"web spec locator", "tests/web/m/x.ts", "await page.locator('#a').click();\n", false},
		{"web spec getBy", "tests/web/m/x.ts", "await page.getByRole('button').click();\n", false},
		{"web spec $", "tests/web/m/x.ts", "await page.$('a');\n", false},
		{"web spec request", "tests/web/m/x.ts", "await request.post('/x');\n", false},
		{"api spec request ok", "tests/api/rest/m/x.ts", "await request.post('/x');\n", true},
		{"create without cleanup", "tests/api/rest/m/x.ts", "const p = await patientClient.createPatient({});\n", false},
		{"factory without cleanup", "tests/api/rest/m/x.ts", "const p = patientFactory.build();\n", false},
		{"create with cleanup", "tests/api/rest/m/x.ts", "const p = await api.create({});\ncleanup.add(() => api.remove(p.id));\n", true},
		{"po expect outside", "src/web/app/a.ts", "class A {\n  async save() {\n    await expect(this.btn).toBeVisible();\n  }\n}\n", false},
		{"po expect in arrow expectLoaded", "src/web/app/a.ts", "class A {\n  expectLoaded = async () => {\n    await expect(this.h).toBeVisible();\n  };\n}\n", true},
		{"po expect after expectLoaded", "src/web/app/a.ts", "class A {\n  async expectLoaded() {\n    const s = '}';\n    await expect(this.h).toBeVisible();\n  }\n  async other() {\n    await expect(this.h).toBeHidden();\n  }\n}\n", false},
		{"po xpath", "src/web/app/a.ts", "this.page.locator('xpath=//div');\n", false},
		{"po slashes", "src/web/app/a.ts", "this.page.locator('//div[@id=1]');\n", false},
		{"po nth no why", "src/web/app/a.ts", "this.rows.nth(2);\n", false},
		{"po first no why", "src/web/app/a.ts", "this.rows.first();\n", false},
		{"po nth why same", "src/web/app/a.ts", "this.rows.nth(2); // why: the table has no row ids\n", true},
		{"po last why prev", "src/web/app/a.ts", "// why: newest entry is last\nthis.rows.last();\n", true},
	}
	for _, c := range cases {
		err := CheckSource(c.rel, c.src, nil, hosts)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestCheckSourceChangedLinesOnly(t *testing.T) {
	// An existing page object with old violations: untouched lines are not re-checked.
	old := "class A {\n  async save() {\n    await expect(this.btn).toBeVisible();\n    await this.rows.first().click();\n  }\n}\n"
	added := strings.Replace(old, "  }\n}\n", "  }\n  async open() {\n    await this.page.goto('/a');\n  }\n}\n", 1)
	if err := CheckSource("src/web/app/a.ts", added, &old, nil); err != nil {
		t.Fatalf("untouched old violations re-checked: %v", err)
	}
	// The same file checked whole (new) fails.
	if err := CheckSource("src/web/app/a.ts", added, nil, nil); err == nil {
		t.Fatal("whole-file check passed")
	}
	// A changed line is checked.
	changed := strings.Replace(old, "this.rows.first().click()", "this.rows.last().click()", 1)
	if err := CheckSource("src/web/app/a.ts", changed, &old, nil); err == nil || !strings.Contains(err.Error(), ":4:") {
		t.Fatalf("changed line not checked: %v", err)
	}
	// An added copy of an existing violating line counts as added.
	dup := strings.Replace(old, "    await expect(this.btn).toBeVisible();\n", "    await expect(this.btn).toBeVisible();\n    await expect(this.btn).toBeVisible();\n", 1)
	if err := CheckSource("src/web/app/a.ts", dup, &old, nil); err == nil {
		t.Fatal("duplicated violating line not checked")
	}
	// The v1 forbidden patterns judge the changed lines too: an old eval does not refuse the
	// write, a new one does.
	oldEval := "eval('x');\n"
	if err := CheckSource("src/web/app/a.ts", oldEval+"export {};\n", &oldEval, nil); err != nil {
		t.Fatalf("an old forbidden pattern refused an unrelated change: %v", err)
	}
	if err := CheckSource("src/web/app/a.ts", oldEval+"eval('y');\n", &oldEval, nil); err == nil {
		t.Fatal("a new forbidden pattern in an existing file was accepted")
	}
	got := ChangedLines("a\nb\nb\nc", "b\na\nb\nd\nb")
	want := []bool{false, false, false, true, true}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("ChangedLines: %v", got)
		}
	}
}

// A registry such as sut-frontend.app.ts already imports @config/env and the credential helpers.
// The role must be able to write it back with its own edit; it still may not add a new denied import.
func TestCheckReplyKeepsExistingDeniedImports(t *testing.T) {
	const reg = "src/web/app/app.ts"
	old := "import type { Page } from '@playwright/test';\nimport { env } from '@config/env';\nimport { roleCredentials } from '@utils/credentials';\nimport { BasePage } from '@web/base';\n\nexport class App {\n  constructor(readonly page: Page) {}\n}\n"
	wc := v2WC(RoleSlice, map[string]string{reg: old})
	wc.ServedFull[reg] = true

	// Same imports plus a new page object and its registry line: accepted.
	next := strings.Replace(old, "import { BasePage } from '@web/base';\n", "import { BasePage } from '@web/base';\nimport { OrderPage } from './order.page';\n", 1)
	next = strings.Replace(next, "  constructor(readonly page: Page) {}\n", "  readonly orderPage = new OrderPage(this.page);\n  constructor(readonly page: Page) {}\n", 1)
	if err := CheckReply([]GeneratedFile{{Path: reg, Content: next}}, wc); err != nil {
		t.Fatalf("keeping the existing env/credentials imports was refused: %v", err)
	}
	// Dropping a denied import is fine too.
	dropped := strings.Replace(old, "import { env } from '@config/env';\n", "", 1)
	if err := CheckReply([]GeneratedFile{{Path: reg, Content: dropped}}, wc); err != nil {
		t.Fatalf("dropping an existing import was refused: %v", err)
	}
	// A NEW denied import in the same file is still refused.
	for _, add := range []string{"import fs from 'fs';\n", "import { c } from '@utils/credentials-extra';\n", "import { e } from '../../../config/env.ts';\n"} {
		bad := strings.Replace(old, "import { BasePage }", add+"import { BasePage }", 1)
		if err := CheckReply([]GeneratedFile{{Path: reg, Content: bad}}, wc); err == nil {
			t.Errorf("added import %q accepted", add)
		}
	}
	// A brand-new file gets no such allowance.
	if err := CheckReply([]GeneratedFile{{Path: "src/web/app/new.page.ts", Content: old}}, v2WC(RoleSlice, nil)); err == nil {
		t.Error("new file importing @config/env accepted")
	}
}

// TestCheckReplySplitRequired covers the mandatory split of oversize files.
func TestCheckReplySplitRequired(t *testing.T) {
	// A file of n bytes that otherwise passes the source checks.
	file := func(n int) []GeneratedFile {
		c := "export const a = 1;\n//" + strings.Repeat("x", n)
		return []GeneratedFile{{Path: "src/web/app/a.ts", Content: c[:n]}}
	}
	wc := v2WC(RoleSlice, nil)
	// Over 20 KiB asks for a split.
	if err := CheckReply(file(MaxWriteFileBytes+1), wc); !errors.Is(err, ErrSplitRequired) {
		t.Fatalf("over 20 KiB: got %v", err)
	}
	// Between 10 and 20 KiB is fine before a split is required.
	if err := CheckReply(file(MaxSplitChunkBytes+1), wc); err != nil {
		t.Fatalf("before split: %v", err)
	}
	// Afterwards every file is limited to 10 KiB.
	wc.SplitRequired = true
	if err := CheckReply(file(MaxSplitChunkBytes+1), wc); !errors.Is(err, ErrSplitRequired) {
		t.Fatalf("after split: got %v", err)
	}
	if err := CheckReply(file(MaxSplitChunkBytes), wc); err != nil {
		t.Fatalf("10 KiB chunk: %v", err)
	}
}
