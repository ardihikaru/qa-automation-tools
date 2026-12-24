package caseauto

import (
	"fmt"
	"strings"
	"testing"

	"github.com/qa-automation/ai-backend/internal/models"
)

const testPolicy = `{"version":"1.2.3","id_prefix":"ZZ-","policies":[
 {"id":"ZZ-101","title":"Every spec asserts","severity":"blocker","status":"active","scope":["auto-repo/tests/**"],"summary":"SPEC-BLOCKER-SUMMARY","expected_fix":"SPEC-BLOCKER-FIX","examples":{"bad":"value 'hunter2'"}},
 {"id":"ZZ-102","title":"Page objects do not assert","severity":"blocker","status":"active","scope":["auto-repo/src/web/**"],"summary":"PO-BLOCKER-SUMMARY","expected_fix":"PO-FIX"},
 {"id":"ZZ-103","title":"Everywhere","severity":"should-fix","status":"active","scope":["auto-repo"],"summary":"EVERYWHERE-SUMMARY","expected_fix":"x"},
 {"id":"ZZ-104","title":"Retired","severity":"blocker","status":"deprecated","scope":["auto-repo/**"],"summary":"RETIRED-SUMMARY"},
 {"id":"ZZ-105","title":"Another repo","severity":"blocker","status":"active","scope":["other-repo/**"],"summary":"OTHER-REPO-SUMMARY"},
 {"id":"ZZ-106","title":"GraphQL specs","severity":"blocker","status":"active","scope":["auto-repo/tests/api/graphql/**"],"summary":"GQL-SUMMARY"},
 {"id":"ZZ-107","title":"Schemas","severity":"should-fix","status":"active","scope":["auto-repo/src/api/**/*.schemas.ts"],"summary":"SCHEMA-SUMMARY"}
]}`

func testIndex(t *testing.T) *PolicyIndex {
	t.Helper()
	ix, err := ParsePolicyIndex([]byte(testPolicy))
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func ruleIDs(rs []PolicyRule) string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return strings.Join(out, ",")
}

func TestPolicyScopes(t *testing.T) {
	ix := testIndex(t)
	if ix.Has("ZZ-104") || !ix.Has("ZZ-101") || len(ix.Rules) != 6 {
		t.Fatalf("active rules: %s", ruleIDs(ix.Rules))
	}
	for _, tc := range []struct {
		subject string
		g       GuardScope
		want    string
	}{
		{policySubjectSlice, GuardScope{Code: code, Lane: LaneWeb, App: "sutfe"}, "ZZ-102,ZZ-103"},
		{policySubjectSpec, GuardScope{Code: code, Lane: LaneWeb, App: "sutfe"}, "ZZ-101,ZZ-103"},
		{policySubjectSlice, GuardScope{Code: code, Lane: LaneGraphQL, Contract: true}, "ZZ-103,ZZ-107"},
		{policySubjectSpec, GuardScope{Code: code, Lane: LaneGraphQL, Contract: true}, "ZZ-101,ZZ-103,ZZ-106"},
		{policySubjectSpec, GuardScope{Code: code, Lane: LaneREST, Contract: true}, "ZZ-101,ZZ-103"},
		// Without a contract slice the spec role writes the contract files too.
		{policySubjectSpec, GuardScope{Code: code, Lane: LaneREST}, "ZZ-101,ZZ-103,ZZ-107"},
	} {
		if got := ruleIDs(ix.ForPaths("auto-repo", policyPaths(tc.subject, tc.g))); got != tc.want {
			t.Errorf("%s %+v: %s, want %s", tc.subject, tc.g, got, tc.want)
		}
	}
}

func TestParsePolicyIndexRefusals(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"not json":  {"# policies", "not a policy index"},
		"empty":     {`{"policies":[]}`, "no active policy"},
		"all off":   {`{"policies":[{"id":"ZZ-1","title":"a","summary":"b","status":"draft"}]}`, "no active policy"},
		"bad id":    {`{"policies":[{"id":"ZZ1","title":"a","summary":"b"}]}`, "invalid id"},
		"duplicate": {`{"policies":[{"id":"ZZ-1","title":"a","summary":"b"},{"id":"ZZ-1","title":"a","summary":"b"}]}`, "twice"},
		"no text":   {`{"policies":[{"id":"ZZ-1","title":"a","summary":" "}]}`, "no summary"},
		"secret":    {`{"policies":[{"id":"ZZ-1","title":"a","summary":"use pass` + `word: 'Xk29dkLmPq83'"}]}`, "secret"},
	} {
		if _, err := ParsePolicyIndex([]byte(tc.in)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRenderPolicyNeverCutsABlocker(t *testing.T) {
	var rules []PolicyRule
	for i := 0; i < 10; i++ {
		sev := "should-fix"
		if i%2 == 0 {
			sev = "blocker"
		}
		rules = append(rules, PolicyRule{ID: fmt.Sprintf("ZZ-%d", i), Title: fmt.Sprintf("title-%d", i), Severity: sev, Summary: fmt.Sprintf("summary-%d ", i) + strings.Repeat("s", 400), ExpectedFix: fmt.Sprintf("fix-%d", i)})
	}
	full, short, err := RenderPolicy(rules, "repo@abc", 100000)
	if err != nil || len(short) != 0 || !strings.Contains(full, "repo@abc") || !strings.Contains(full, "never widen") {
		t.Fatalf("%v %v", short, err)
	}
	text, short, err := RenderPolicy(rules, "repo@abc", len(full)-700)
	if err != nil || len(short) != 2 || len(text) > len(full)-700 {
		t.Fatalf("%v %v %d", short, err, len(text))
	}
	for i := 0; i < 10; i++ {
		if !strings.Contains(text, fmt.Sprintf("title-%d", i)) {
			t.Errorf("the title of rule %d is gone", i)
		}
		if i%2 == 0 && (!strings.Contains(text, fmt.Sprintf("summary-%d ", i)) || !strings.Contains(text, fmt.Sprintf("fix-%d", i))) {
			t.Errorf("blocker %d was cut", i)
		}
	}
	if _, _, err := RenderPolicy(rules, "repo@abc", 2000); err == nil || !strings.Contains(err.Error(), "blocker") {
		t.Fatalf("blockers that do not fit: %v", err)
	}
}

func TestCheckFindings(t *testing.T) {
	ix := testIndex(t)
	fs := []Finding{
		{Rule: "asserts", Policy: "ZZ-101", Fix: "a"},
		{Rule: "made up", Policy: "ZZ-999", Fix: "see ZZ-998 and ZZ-102"},
		{Rule: "ZZ-103 everywhere", Fix: "b"},
		{Rule: "a real bug", Fix: "c"},
		{Rule: "retired", Policy: "ZZ-104", Fix: "d"},
	}
	unknown := ix.CheckFindings(fs)
	if strings.Join(unknown, ",") != "ZZ-999,ZZ-998,ZZ-104" {
		t.Errorf("unknown %v", unknown)
	}
	if fs[0].Policy != "ZZ-101" || fs[1].Policy != "" || fs[1].Fix != "see (unknown policy id) and ZZ-102" ||
		fs[2].Policy != "ZZ-103" || fs[3].Policy != "" || fs[4].Policy != "" || len(fs) != 5 {
		t.Errorf("%+v", fs)
	}
	var none *PolicyIndex
	one := []Finding{{Policy: "ZZ-101", Rule: "r", Fix: "f"}}
	if none.CheckFindings(one); one[0].Policy != "" {
		t.Error("an id was kept without an index")
	}
}

func TestPolicyGates(t *testing.T) {
	ix, err := ParsePolicyIndex([]byte(`{"policies":[{"id":"AT-201","title":"types","summary":"s"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	const spec = "tests/api/rest/a/TC-ABC-001.spec.ts"
	all := func(src string) []bool { return checkedLines(nil, src) }
	for _, tc := range []struct{ rel, src, want string }{
		{spec, "const a: any = 1;", "[AT-201]"},
		{spec, "const a = b as any;", "type any"},
		{spec, "const a: Record<string, any> = {};", "type any"},
		{spec, "// @ts-ignore\nfoo();", "@ts-"},
		{spec, "console.log(a);", "console.log"},
		{"src/api/rest/a/a.schemas.ts", "const s = z.any();", "z.any()"},
		{spec, "await page.waitForLoadState('networkidle');", "networkidle"},
		{spec, "test('TC-ABC-001 a', { tag: ['@smoke'] }, async () => {});", "raw string tag"},
		{spec, "test('TC-ABC-001 a @smoke', async () => {});", "tag in the title"},
		{spec, "import { a } from '../../../../src/api/rest/a/a.client';", `use "@api/rest/a/a.client"`},
		{spec, "import { test } from '@playwright/test';", "@fixtures"},
		{spec, "test('TC-ABC-001 a', { tag: [Tag.destructive] }, async () => {});", "skipUnlessDestructiveAllowed"},
		{spec, "import type { Page } from '@playwright/test';", "import { type X }"},
		{"src/api/rest/a/a.client.ts", "export interface CreateThingVariables {", "type alias"},
		{"src/data/factories/a.factory.ts", "interface ThingPayload {", "type alias"},
		{spec, "const r = await request.get(url);", "raw HTTP request"},
		{spec, "const r = await page.request.post(url);", "raw HTTP request"},
		{spec, "const r = await fetch(url);", "raw HTTP request"},
		{spec, "test.describe.serial('a', () => {});", "describe.serial"},
		{spec, "test.describe.configure({ mode: 'serial' });", "serial mode"},
		{spec, "test.describe.configure({ retries: 2 });", "retries"},
		{spec, "const Op = defineOperation<A, B>('x', `query x { y }`);", "GraphQL operation in a spec"},
		{"src/api/rest/a/a.schemas.ts", "const s = z.object({}).passthrough();", "loosens"},
		{"src/web/app/pages/a/a.page.ts", "import { T } from '../../components/t.component';", `use "@web/app/components/t.component"`},
		{spec, "/* eslint-disable */", "linter off for the file"},
		{spec, "// eslint-disable-next-line", "without naming the rule"},
		{spec, "// eslint-disable-next-line playwright/no-nth-methods", "without naming the rule and a reason"},
		{spec, "foo(); // eslint-disable-line @typescript-eslint/no-floating-promises -- fine here", "lint rule of the coding policy"},
		{spec, "expect(result.data, result.message).not.toBeNull();\nconst d = result.data!;", "result.data!"},
		{spec, "import {\n  a,\n  b,\n} from '../../../../src/api/rest/a/a.client';", `use "@api/rest/a/a.client"`},
		// No false refusals.
		{spec, "// eslint-disable-next-line playwright/no-nth-methods -- the earlier toasts stay on screen", ""},
		{spec, "expect(result.data).not.toBeNull();\nexpect(result.data).toBeDefined();\nconst d = result.data!;", ""},
		{spec, "expect(a.data).not.toBeNull();\nconst d = b.data!;\nif (a.data != null) {}", ""},
		{spec, "const c = new ThingClient(request); await prefetch(a); await client.fetch(b); // fetch(x)", ""},
		{"src/api/rest/a/a.client.ts", "export interface ThingResult<TData> {\n// interface ThingInput\nawait this.request.get(url);", ""},
		{"src/web/app/pages/a/a.page.ts", "import { T } from './t.component';", ""},
		{spec, "// any reader: any of them\nconst s = 'x: any'; // see @ts-ignore docs", ""},
		{spec, "const re = /a/.exec(b); expect(anything).toBe(company);", ""},
		{spec, "import { type Page } from '@playwright/test';\nimport { type APIRequestContext } from '@playwright/test';", ""},
		{spec, "import { helper } from './helper';", ""},
		{spec, "test('TC-ABC-001 a', { tag: [Tag.destructive] }, async () => { skipUnlessDestructiveAllowed(); });", "test.describe"},
		{spec, "test('TC-ABC-001 a', async () => {}); // test.describe", "test.describe"},
		{spec, "test.describe('a · b', () => {\n  test('TC-ABC-001 a', { tag: [Tag.destructive] }, async () => { skipUnlessDestructiveAllowed(); });\n});", ""},
		{"src/api/rest/a/a.client.ts", "import { b } from '../../core/b';", ""},
	} {
		err := checkPolicyGates(tc.rel, tc.src, all(tc.src), nil, ix)
		if (tc.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%q: %v, want %q", tc.src, err, tc.want)
		}
		// An id that the loaded policy does not hold is never shown.
		if err != nil && strings.Contains(err.Error(), "[AT-") && !strings.Contains(err.Error(), "[AT-201]") {
			t.Errorf("%q cites an unknown id: %v", tc.src, err)
		}
	}
	old := "const a: any = 1;\n"
	now := old + "const b = 2;\n"
	if err := checkPolicyGates(spec, now, checkedLines(&old, now), nil, ix); err != nil {
		t.Errorf("an untouched line was judged: %v", err)
	}
	old = "test('TC-ABC-001 a', async () => {});\n"
	now = old + "test('TC-ABC-001 b', async () => {});\n"
	if err := checkPolicyGates(spec, now, checkedLines(&old, now), nil, ix); err != nil {
		t.Errorf("an existing spec without a describe was refused: %v", err)
	}
}

func TestExistingFileThatRunsProcesses(t *testing.T) {
	old := "import { execFile } from 'node:child_process';\nimport { promisify } from 'node:util';\n\nconst run = promisify(execFile);\n\nexport async function query(sql: string) {\n  return run('docker', [\n    'exec',\n    sql,\n  ]);\n}\n\nexport const names = {\n  a: 1,\n};\n"
	ok := func(now string) error { return CheckSource("src/data/x/harness.ts", now, &old, nil) }
	if err := ok(strings.Replace(old, "  a: 1,\n", "  a: 1,\n  b: 2,\n", 1)); err != nil {
		t.Errorf("an unrelated addition was refused: %v", err)
	}
	if err := ok(old + "export const all = () => query('select 1');\n"); err != nil {
		t.Errorf("a call of the existing helper was refused: %v", err)
	}
	for name, now := range map[string]string{
		"a new call":            old + "export const bad = () => run('sh', []);\n",
		"changed arguments":     strings.Replace(old, "    'exec',\n", "    'exec', '-u', 'root',\n", 1),
		"a new alias":           old + "const go = run;\n",
		"a new direct call":     old + "export const bad = () => execFile('sh');\n",
		"a new child_process":   old + "import * as cp from 'child_process';\n",
		"a new spawn elsewhere": old + "spawnSync('sh');\n",
	} {
		if err := ok(now); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	clean := "export const a = 1;\n"
	if err := CheckSource("src/data/x.ts", clean+"import { exec } from 'child_process';\n", &clean, nil); err == nil {
		t.Error("child_process was added to a clean file")
	}
}

func TestNodeCryptoImport(t *testing.T) {
	for src, ok := range map[string]bool{
		"import { randomUUID } from 'node:crypto';":                                                 true,
		"import { createHash, randomBytes as rb } from 'crypto';":                                   true,
		"import { createSign } from 'node:crypto';":                                                 false,
		"import { randomUUID, privateDecrypt } from 'node:crypto';":                                 false,
		"import crypto from 'node:crypto';":                                                         false,
		"import * as c from 'node:crypto';":                                                         false,
		"import { randomUUID } from 'node:crypto';\nimport c from 'crypto';":                        false,
		"export { createSign } from 'node:crypto';":                                                 false,
		"import { randomUUID } from 'node:crypto';\nimport { readFileSync } from 'node:fs';":        false,
		"import { randomUUID } from 'node:crypto';\nimport { execFile } from 'node:child_process';": false,
	} {
		if err := CheckImports("src/data/factories/a.factory.ts", src, FileKindHelper, nil, nil); (err == nil) != ok {
			t.Errorf("%q: %v", src, err)
		}
	}
}

func TestSharedAliasKeepsTheDenyFloor(t *testing.T) {
	for rel, want := range map[string]string{
		"src/api/core/graphql-body.ts": "@api/core/graphql-body",
		"src/web/sutfe/a.page.ts":      "@web/sutfe/a.page",
		"src/utils/unique.ts":          "@utils/unique",
		"src/utils/credentials.ts":     "",
		"src/utils/credential-file.ts": "",
		"src/api/rest/a/a.db.ts":       "",
		"config/env.ts":                "",
		"docs/x.md":                    "",
	} {
		if got := sharedAlias(rel); got != want {
			t.Errorf("%s: %q, want %q", rel, got, want)
		}
	}
	for src, unsafe := range map[string]bool{
		"import { execFile } from 'node:child_process';": true, "import fs from 'fs';": true, "const a = process.env.X;": true,
		"import { env } from '@config/env';": true, "import { q } from './a.db';": true, "import mysql from 'mysql2/promise';": true,
		"import { c } from './credentials';": true, "import { z } from 'zod';\nexport const a = 1;": false,
	} {
		if unsafeModuleRe.MatchString(src) != unsafe {
			t.Errorf("%q: unsafe=%v", src, !unsafe)
		}
	}
}

func TestFitMessagesDropsSupersededReplies(t *testing.T) {
	file := func(p, body string) string { return "FILE: " + p + "\n```ts\n" + body + "\n```\n" }
	a1, a2, a3 := strings.Repeat("1", 300), strings.Repeat("2", 300), strings.Repeat("3", 300)
	msgs := []models.Message{
		{Role: "user", Kind: "prompt", Content: strings.Repeat("p", 200)},
		{Role: "assistant", Kind: "reply", Content: file("a.ts", a1) + file("b.ts", "B-ONLY")},
		{Role: "user", Kind: "refusal", Content: "Your reply was refused: first " + strings.Repeat("x", 100)},
		{Role: "assistant", Kind: "reply", Content: file("a.ts", a2)},
		{Role: "user", Kind: "refusal", Content: "Your reply was refused: second " + strings.Repeat("x", 100)},
		{Role: "assistant", Kind: "reply", Content: file("a.ts", a3)},
		{Role: "user", Kind: "run_result", Content: "LATEST FEEDBACK " + strings.Repeat("y", 100)},
	}
	total := MessagesSize(msgs)
	out, dropped, err := FitMessages(msgs, total-100)
	if err != nil || len(dropped) != 1 || strings.Contains(out[1].Content, a1) || !strings.Contains(out[1].Content, "B-ONLY") || out[3].Content != msgs[3].Content {
		t.Fatalf("%v %v\n%s", err, dropped, out[1].Content)
	}
	if !strings.Contains(msgs[1].Content, a1) {
		t.Fatal("the input was changed")
	}
	out, _, err = FitMessages(msgs, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if MessagesSize(out) > 1000 || out[0].Content != msgs[0].Content || out[5].Content != msgs[5].Content || out[6].Content != msgs[6].Content {
		t.Fatalf("the prompt, the latest files or the latest feedback was cut: %+v", out)
	}
	if _, _, err := FitMessages(msgs, 500); err != ErrPromptTooLarge {
		t.Fatalf("%v", err)
	}
}

func TestGatesReportEveryViolationOnce(t *testing.T) {
	wc := WriteContext{Role: RoleSlice, Guard: GuardScope{Code: code, Kind: "be", Lane: LaneGraphQL, Contract: true}, Policy: testIndex(t)}
	files := []GeneratedFile{
		{Path: "src/api/graphql/sut/a/a.operations.ts", Content: "import type { A } from './a.schemas';\nexport interface AVariables {\n  id: string;\n}\n"},
		{Path: "src/api/graphql/sut/a/a.schemas.ts", Content: "import { z } from 'zod';\nexport const A = z.object({ a: z.any() });\nexport type A = z.infer<typeof A>;\n"},
	}
	wc.Imports = func(string, string) map[string]bool { return map[string]bool{"zod": true} }
	err := CheckReply(files, wc)
	if err == nil {
		t.Fatal("accepted")
	}
	for _, want := range []string{"a.operations.ts:1: uses import type", "a.operations.ts:2: declares a request shape", "a.schemas.ts:2: uses z.any()"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in %v", want, err)
		}
	}
	// The same lines in a file from before the job are not this job's.
	old := files[0].Content
	wc.Original = func(rel string) ([]byte, bool) { return []byte(old), rel == files[0].Path }
	wc.ServedFull = map[string]bool{files[0].Path: true}
	if err := CheckReply([]GeneratedFile{{Path: files[0].Path, Content: old + "export const b = 1;\n"}}, wc); err != nil {
		t.Errorf("an existing violation was judged: %v", err)
	}
}

func TestImportSpecsAcrossLines(t *testing.T) {
	src := "import 'side';\nimport a, { b } from 'one';\nimport * as c from \"two\";\nimport {\n  type D, // it's } used\n  e,\n} from 'three';\nexport {\n  f,\n} from 'four';\nexport * from 'five';\nexport const g = { h: 1 };\nconst s = Array.from('no');\nimport{i}from'six';\nexport const j = 'no';\n"
	got := map[string]bool{}
	for _, s := range ImportSpecs(src) {
		got[s] = true
	}
	for _, want := range []string{"side", "one", "two", "three", "four", "five", "six"} {
		if !got[want] {
			t.Errorf("%s was not read: %v", want, got)
		}
	}
	if len(got) != 7 {
		t.Errorf("%v", got)
	}
	// The deny floor holds for an import that Prettier broke over lines.
	if err := CheckImports("src/data/a.ts", "import {\n  env,\n  isLocal,\n} from '@config/env';\n", FileKindHelper, nil, nil); err == nil {
		t.Error("a multi-line import of the env configuration was accepted")
	}
}
