package caseauto

import (
	"context"
	"strings"
	"testing"
)

// The API/GraphQL pipeline (docs/api-e2e-pipeline.md of the automation repo): a GQL or API case
// runs contract slice -> contract review -> spec when the manifest has an api block.

const (
	gqlSpecPath   = "tests/api/graphql/sut-backend/logaudit/TC-PATREG-020.spec.ts"
	gqlOps        = "src/api/graphql/sut-backend/logaudit/logaudit.operations.ts"
	gqlSchemas    = "src/api/graphql/sut-backend/logaudit/logaudit.schemas.ts"
	apiManifestV2 = `{
 "version": 1,
 "repos": {"automation": "auto-repo", "standards": "std-repo", "frontend": "fe-repo"},
 "read_roots": [{"repo": "automation", "dir": "."}, {"repo": "frontend", "dir": "src", "branch": "staging"}],
 "read_files": ["standards:.claude/agents/slice.md", "standards:.claude/skills/slice/SKILL.md", "standards:.claude/config/apps.json"],
 "roles": {
  "slice": {"prompt": ["standards:.claude/agents/slice.md"]},
  "reviewer": {"prompt": ["automation:.claude/agents/e2e.md"]},
  "spec": {"prompt": ["automation:.claude/agents/e2e.md"]}
 },
 "always": [{"file": "automation:AGENTS.md", "sections": {"slice": ["## 2b."], "reviewer": ["## 2b."], "spec": ["## 5."]}}],
 "app_map": "standards:.claude/config/apps.json",
 "protected": [],
 "extra_imports": {"page_object": [], "spec": []},
 "pr_template": "",
 "repeat_each": {"web": 3, "api": 1},
 "api": {
  "roles": {
   "slice": {"prompt": ["automation:.claude/agents/contract.md"]},
   "reviewer": {"prompt": ["automation:.claude/agents/e2e.md"]},
   "spec": {"prompt": ["automation:.claude/agents/e2e.md"]}
  },
  "always": [{"file": "automation:docs/api.md", "sections": {"slice": ["## 7."], "reviewer": ["## 8."], "spec": ["## 9."]}}]
 }
}`
)

func gqlRig(t *testing.T, replies []string, results []RunResult) *v2rig {
	r := newV2Rig(t, replies, results)
	writeTree(t, r.repo.dir, map[string]string{
		ManifestPath:                 apiManifestV2,
		".claude/agents/contract.md": "CONTRACT-SLICE-AGENT-PROMPT\n",
		"docs/api.md":                "# API\n## 7. Slice\nAPI-SLICE-SOP\n## 8. Review\nAPI-REVIEW-SOP\n## 9. Spec\nAPI-SPEC-SOP\n",
		"src/api/graphql/sut-backend/user/user.operations.ts": "import { defineOperation } from '@api/core/graphql-client';\nexport const UserGet = defineOperation('userGet', 'query { userGet { status } }');\n",
		"src/api/graphql/sut-backend/user/user.schemas.ts":    "import { z } from 'zod';\nexport const UserGetResult = z.object({ status: z.boolean() });\n",
	})
	return r
}

func gqlJob() Job {
	j := v2Job()
	j.Case.Level = "GQL"
	j.Kind = "fullstack" // the level wins over the GAOS kind
	return j
}

const goodOps = "import { defineOperation } from '@api/core/graphql-client';\nexport const LogAuditList = defineOperation('logAuditList', 'query { logAuditList { status message } }');\n"
const goodSchemas = "import { z } from 'zod';\nexport const LogAuditListResult = z.object({ status: z.boolean(), message: z.string() });\n"

func goodGQLSpec() string {
	return "import { test, expect } from '@playwright/test';\nimport { LogAuditList } from '@api/graphql/sut-backend/logaudit/logaudit.operations';\n" +
		"test('" + code + " the list refuses a ward nurse', async () => {\n  expect(LogAuditList).toBeTruthy();\n});\n"
}

func TestV2GQLContractPath(t *testing.T) {
	r := gqlRig(t, []string{
		sliceReply(StatusReadyForReview, map[string]string{gqlOps: goodOps, gqlSchemas: goodSchemas}),
		reviewReply(StatusApproved, 0),
		reply(gqlSpecPath, goodGQLSpec()),
	}, []RunResult{passedN(1)})
	if _, err := r.m.Run(context.Background(), gqlJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	all := r.ev.all()
	if !strings.Contains(all, "API graphql (contract slice") || !strings.Contains(all, "the API contract layer was approved") {
		t.Fatalf("no contract path:\n%s", all)
	}
	if len(r.llm.calls) != 3 {
		t.Fatalf("calls %d", len(r.llm.calls))
	}
	slice, review, spec := r.llm.calls[0][0].Content, r.llm.calls[1][0].Content, r.llm.calls[2][0].Content
	for _, want := range []string{"CONTRACT SLICE role", "CONTRACT-SLICE-AGENT-PROMPT", "API-SLICE-SOP", "CONTRACT FOLDER: src/api/graphql/", gqlSpecHint} {
		if !strings.Contains(slice, want) {
			t.Errorf("slice prompt lacks %q", want)
		}
	}
	if strings.Contains(slice, "SLICE-AGENT-PROMPT\n") && !strings.Contains(slice, "CONTRACT-SLICE-AGENT-PROMPT") || strings.Contains(slice, "PO-RULES-MARKER") {
		t.Error("slice prompt carries the web pipeline")
	}
	for _, want := range []string{"API CONTRACT REVIEWER", "API-REVIEW-SOP", "CHANGED FILE automation:" + gqlOps} {
		if !strings.Contains(review, want) {
			t.Errorf("review prompt lacks %q", want)
		}
	}
	for _, want := range []string{"APPROVED API CONTRACT LAYER", "API-SPEC-SOP", "SPEC PATH: " + gqlSpecHint} {
		if !strings.Contains(spec, want) {
			t.Errorf("spec prompt lacks %q", want)
		}
	}
	if r.ex.reqs[0].SpecPath != gqlSpecPath || r.ex.reqs[0].RepeatEach != 1 {
		t.Errorf("run %+v", r.ex.reqs[0])
	}
}

func TestV2GQLSpecNeedsContract(t *testing.T) {
	r := gqlRig(t, []string{
		sliceReply(StatusReadyForReview, map[string]string{gqlOps: goodOps}),
		reviewReply(StatusApproved, 0),
		// The spec role may not write the contract layer itself.
		reply(gqlSpecPath, goodGQLSpec()) + "FILE: " + gqlSchemas + "\n```ts\n" + goodSchemas + "```\n",
		specHandoff(StatusNeedsContract, "a schema for logAuditList"),
		sliceReply(StatusReadyForReview, map[string]string{gqlSchemas: goodSchemas}),
		reviewReply(StatusApproved, 0),
		reply(gqlSpecPath, goodGQLSpec()),
	}, []RunResult{passedN(1)})
	if _, err := r.m.Run(context.Background(), gqlJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	all := r.ev.all()
	if !strings.Contains(all, "belongs to the contract slice") || !strings.Contains(all, "needs more of the API contract layer") {
		t.Fatalf("events:\n%s", all)
	}
}

func TestV2APIWithoutManifestAPIRunsSpecOnly(t *testing.T) {
	// The old manifest (no api block): a GQL case runs the spec role alone, in the GraphQL folder.
	r := newV2Rig(t, []string{reply(gqlSpecPath, goodAPISpec())}, []RunResult{passedN(1)})
	if _, err := r.m.Run(context.Background(), gqlJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	if !strings.Contains(r.ev.all(), "spec only") {
		t.Fatalf("events:\n%s", r.ev.all())
	}
}

func TestLaneRules(t *testing.T) {
	for lvl, want := range map[string]string{"WEB": LaneWeb, "e2e": LaneWeb, "API": LaneREST, "GQL": LaneGraphQL, "unit": ""} {
		if got := LaneForLevel(lvl); got != want {
			t.Errorf("LaneForLevel(%s)=%q want %q", lvl, got, want)
		}
	}
	gql := GuardScope{Code: code, Kind: "fullstack", Lane: LaneGraphQL, Contract: true}
	cases := []struct {
		role, rel string
		g         GuardScope
		ok        bool
	}{
		{RoleSlice, gqlOps, gql, true},
		{RoleSlice, "src/data/factories/log.factory.ts", gql, true},
		{RoleSlice, "src/api/graphql/x.ts", gql, false},
		{RoleSlice, "src/api/rest/sut/x.client.ts", gql, false},
		{RoleSlice, "src/api/core/graphql-client.ts", gql, false},
		{RoleSlice, "src/api/graphql/sut-backend/logaudit/logaudit.db.ts", gql, false},
		{RoleSlice, "src/web/sutfe/x.page.ts", gql, false},
		{RoleSpec, gqlSpecPath, gql, true},
		{RoleSpec, "tests/api/graphql/sut-backend/logaudit/helpers.ts", gql, true},
		{RoleSpec, gqlOps, gql, false},
		{RoleSpec, "tests/api/rest/patreg/TC-PATREG-020.spec.ts", gql, false},
		{RoleSpec, "tests/web/sutfe/TC-PATREG-020.spec.ts", gql, false},
		{RoleSpec, apiSpecPath, GuardScope{Code: code, Lane: LaneREST}, true},
		{RoleSpec, gqlSpecPath, GuardScope{Code: code, Kind: "be"}, true},
		{RoleSpec, gqlOps, GuardScope{Code: code, Lane: LaneGraphQL}, true}, // no contract slice: old rights
	}
	for _, c := range cases {
		err := WriteGuard(c.role, c.rel, 10, c.g)
		if (err == nil) != c.ok {
			t.Errorf("WriteGuard(%s, %s, %+v) = %v, want ok=%v", c.role, c.rel, c.g, err, c.ok)
		}
	}
	if !PathRe(code).MatchString(gqlSpecPath) || PathRe(code).MatchString("tests/api/graphql/logaudit/"+code+".spec.ts") {
		t.Error("PathRe: GraphQL specs sit in tests/api/graphql/<endpoint>/<module>/")
	}
}

func TestManifestAPIBlock(t *testing.T) {
	m, err := ParseManifest([]byte(apiManifestV2))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Check([]string{"auto-repo", "std-repo", "fe-repo"}, "auto-repo"); err != nil {
		t.Fatal(err)
	}
	a := m.ForAPI()
	if a.RolePrompts(RoleSlice)[0] != "automation:.claude/agents/contract.md" || a.Always[0].File != "automation:docs/api.md" || a.AppMap == "" {
		t.Errorf("ForAPI %+v", a)
	}
	if m.RolePrompts(RoleSlice)[0] != "standards:.claude/agents/slice.md" {
		t.Error("ForAPI changed the web manifest")
	}
	bad := strings.Replace(apiManifestV2, `"automation:.claude/agents/contract.md"`, `"standards:.claude/agents/not-listed.md"`, 1)
	m2, err := ParseManifest([]byte(bad))
	if err != nil {
		t.Fatal(err)
	}
	if err := m2.Check([]string{"auto-repo", "std-repo", "fe-repo"}, "auto-repo"); err == nil || !strings.Contains(err.Error(), "api.roles.slice") {
		t.Errorf("Check of a bad api block: %v", err)
	}
}
