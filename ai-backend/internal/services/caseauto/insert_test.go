package caseauto

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// INSERT replies (CASE_AUTOMATION_AGENT.md §6.5): a role extends an existing file by sending only
// the lines it adds, so a file over 20 KiB (a large kit) can still grow.

// bigKitPath is a kit of the GraphQL contract folder that is larger than MaxWriteFileBytes.
const bigKitPath = "src/api/graphql/sut-backend/user/user.kit.ts"

// bigKit returns a kit of n numbered exports (each line unique), well over 20 KiB for n = 1200.
func bigKit(n int) string {
	var b strings.Builder
	b.WriteString("import { defineOperation } from '@api/core/graphql-client';\n\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "export const userKitValue%04d = 'value number %04d of the user kit';\n", i, i)
	}
	return b.String()
}

// insertBlock renders one INSERT block with a single AFTER hunk.
func insertBlock(path string, anchor, lines []string) string {
	return "INSERT: " + path + "\n```ts\n<<<<<<< AFTER\n" + strings.Join(anchor, "\n") + "\n=======\n" +
		strings.Join(lines, "\n") + "\n>>>>>>> INSERT\n```\n"
}

func TestParseInsertHunks(t *testing.T) {
	body := "<<<<<<< AFTER\nline a\n=======\nnew 1\nnew 2\n>>>>>>> INSERT\n\n<<<<<<< BEFORE\nline z\n=======\nnew 3\n>>>>>>> INSERT"
	hs, err := ParseInsertHunks("a.ts", body)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs) != 2 || hs[0].Before || !hs[1].Before || len(hs[0].Lines) != 2 || hs[1].Anchor[0] != "line z" {
		t.Fatalf("hunks %+v", hs)
	}
	many := strings.Repeat("<<<<<<< AFTER\nx\n=======\ny\n>>>>>>> INSERT\n", MaxInsertHunks+1)
	longAnchor := "<<<<<<< AFTER\n" + strings.Repeat("x\n", MaxAnchorLines+1) + "=======\ny\n>>>>>>> INSERT"
	for name, bad := range map[string]string{
		"stray text":    "hello\n<<<<<<< AFTER\nx\n=======\ny\n>>>>>>> INSERT",
		"no middle":     "<<<<<<< AFTER\nx\n>>>>>>> INSERT",
		"not closed":    "<<<<<<< AFTER\nx\n=======\ny",
		"blank anchor":  "<<<<<<< AFTER\n   \n=======\ny\n>>>>>>> INSERT",
		"no new line":   "<<<<<<< AFTER\nx\n=======\n>>>>>>> INSERT",
		"no hunk":       "\n\n",
		"too many":      many,
		"long anchor":   longAnchor,
		"nested opener": "<<<<<<< AFTER\nx\n=======\n<<<<<<< AFTER\n>>>>>>> INSERT",
	} {
		if _, err := ParseInsertHunks("a.ts", bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestApplyInserts(t *testing.T) {
	base := "a\nb\nc\nb\nd\n"
	// AFTER a unique anchor, BEFORE another; both match the base, not each other's result.
	got, err := ApplyInserts("f.ts", base, []InsertHunk{
		{Anchor: []string{"c", "b  "}, Lines: []string{"x"}},
		{Before: true, Anchor: []string{"a"}, Lines: []string{"top"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "top\na\nb\nc\nb\nx\nd\n" {
		t.Fatalf("got %q", got)
	}
	if err := OnlyInserted(base, got); err != nil {
		t.Fatalf("not insert-only: %v", err)
	}
	for name, hs := range map[string][]InsertHunk{
		"missing anchor":   {{Anchor: []string{"zzz"}, Lines: []string{"x"}}},
		"ambiguous anchor": {{Anchor: []string{"b"}, Lines: []string{"x"}}},
		"same place":       {{Anchor: []string{"a"}, Lines: []string{"x"}}, {Before: true, Anchor: []string{"b", "c"}, Lines: []string{"y"}}},
	} {
		if _, err := ApplyInserts("f.ts", base, hs); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ApplyInserts("f.ts", strings.Repeat("x", MaxInsertBaseBytes+1), []InsertHunk{{Anchor: []string{"x"}, Lines: []string{"y"}}}); err == nil {
		t.Error("a file over the read cap was extended")
	}
}

func TestParseRoleReplyInsert(t *testing.T) {
	rr, err := ParseRoleReply(RoleSpec, reply(gqlSpecPath, goodGQLSpec())+insertBlock(bigKitPath, []string{"a"}, []string{"b"}), code, "be")
	if err != nil {
		t.Fatal(err)
	}
	if len(rr.Files) != 2 || !rr.Files[1].Insert || rr.Files[1].Resolved || len(rr.Files[1].Hunks) != 1 {
		t.Fatalf("files %+v", rr.Files)
	}
	// A decorated marker is normalised like FILE:.
	if _, err := ParseRoleReply(RoleSpec, reply(gqlSpecPath, goodGQLSpec())+"**INSERT:** `"+bigKitPath+"`\n```ts\n<<<<<<< AFTER\na\n=======\nb\n>>>>>>> INSERT\n```\n", code, "be"); err != nil {
		t.Errorf("decorated INSERT refused: %v", err)
	}
	// FILE: and INSERT: of the same path, and a broken hunk, are refused replies.
	if _, err := ParseRoleReply(RoleSpec, reply(gqlSpecPath, goodGQLSpec())+insertBlock(gqlSpecPath, []string{"a"}, []string{"b"}), code, "be"); err == nil {
		t.Error("FILE: and INSERT: of one path accepted")
	}
	if _, err := ParseRoleReply(RoleSpec, reply(gqlSpecPath, goodGQLSpec())+"INSERT: "+bigKitPath+"\n```ts\nno hunk here\n```\n", code, "be"); err == nil {
		t.Error("an INSERT block without a hunk accepted")
	}
}

// contractWC is the write context of the GraphQL contract slice over base files.
func contractWC(files map[string]string) WriteContext {
	return WriteContext{
		Role:  RoleSlice,
		Guard: GuardScope{Code: code, Kind: "be", Lane: LaneGraphQL, Contract: true},
		Original: func(rel string) ([]byte, bool) {
			c, ok := files[rel]
			return []byte(c), ok
		},
		Created:    map[string]bool{},
		ServedFull: map[string]bool{},
	}
}

// resolved returns an INSERT file of path applied to base.
func resolved(t *testing.T, path, base string, anchor, lines []string) GeneratedFile {
	t.Helper()
	f := GeneratedFile{Path: path, Insert: true, Hunks: []InsertHunk{{Anchor: anchor, Lines: lines}}}
	if err := ResolveInsert(&f, base); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestCheckReplyInsertLargeFile(t *testing.T) {
	kit := bigKit(1200)
	if len(kit) <= MaxWriteFileBytes {
		t.Fatalf("the kit is only %d bytes", len(kit))
	}
	wc := contractWC(map[string]string{bigKitPath: kit})
	anchor := []string{"export const userKitValue0600 = 'value number 0600 of the user kit';"}
	method := []string{"export const userKitBatch = ['a', 'b', 'c'] as const;"}

	// A FILE: rewrite of the large kit is refused as before (read-only past 20 KiB).
	whole := GeneratedFile{Path: bigKitPath, Content: kit + method[0] + "\n"}
	if err := CheckReply([]GeneratedFile{whole}, wc); err == nil {
		t.Fatal("a FILE: rewrite of a file over 20 KiB was accepted")
	}
	// The same addition as an INSERT passes without a full read: only the added bytes count.
	ins := resolved(t, bigKitPath, kit, anchor, method)
	if err := CheckReply([]GeneratedFile{ins}, wc); err != nil {
		t.Fatalf("INSERT refused: %v", err)
	}
	if !strings.Contains(ins.Content, method[0]) || OnlyInserted(kit, ins.Content) != nil || ins.Added != len(method[0])+1 {
		t.Fatalf("resolved %d bytes, added %d", len(ins.Content), ins.Added)
	}

	// An INSERT that adds more than 20 KiB is refused.
	huge := resolved(t, bigKitPath, kit, anchor, []string{"export const big = '" + strings.Repeat("x", MaxWriteFileBytes) + "';"})
	if err := CheckReply([]GeneratedFile{huge}, wc); err == nil {
		t.Error("an INSERT of more than 20 KiB was accepted")
	}
	// The source rules still judge the added lines.
	bad := resolved(t, bigKitPath, kit, anchor, []string{"export const leak = process.env.SECRET;"})
	if err := CheckReply([]GeneratedFile{bad}, wc); err == nil || !strings.Contains(err.Error(), "process.env") {
		t.Errorf("process.env in an INSERT: %v", err)
	}
	// An INSERT that was never applied to its file is refused.
	if err := CheckReply([]GeneratedFile{{Path: bigKitPath, Insert: true, Hunks: ins.Hunks}}, wc); err == nil {
		t.Error("an unresolved INSERT was accepted")
	}
}

func TestCheckReplyInsertScope(t *testing.T) {
	const dbPath = "src/api/graphql/sut-backend/user/user.db.ts"
	const fixture = "src/fixtures/base.fixtures.ts"
	files := map[string]string{dbPath: "export const a = 1;\n", fixture: "export const a = 1;\n", bigKitPath: "export const a = 1;\n"}
	add := []string{"export const b = 2;"}
	// The protected floor still wins: *.db.ts and src/fixtures/** are never extended.
	for _, p := range []string{dbPath, fixture} {
		if err := CheckReply([]GeneratedFile{resolved(t, p, files[p], []string{"export const a = 1;"}, add)}, contractWC(files)); err == nil || !strings.Contains(err.Error(), "protected") {
			t.Errorf("%s: %v", p, err)
		}
	}
	// The spec role of a contract-lane job does not extend the contract layer either.
	wc := contractWC(files)
	wc.Role = RoleSpec
	if err := CheckReply([]GeneratedFile{resolved(t, bigKitPath, files[bigKitPath], []string{"export const a = 1;"}, add)}, wc); err == nil {
		t.Error("the spec role extended the contract layer of a contract-lane job")
	}
	// Without a contract slice the spec role still extends only files this job created: a shared
	// helper existed at prepare and is other specs' code.
	wc.Guard.Contract = false
	if err := CheckReply([]GeneratedFile{resolved(t, bigKitPath, files[bigKitPath], []string{"export const a = 1;"}, add)}, wc); err == nil || !strings.Contains(err.Error(), "only modify files this job created") {
		t.Errorf("spec INSERT into an existing helper: %v", err)
	}
	// A helper this job created may be extended by the spec role, while it stays within 20 KiB.
	const created = "src/api/graphql/sut-backend/user/created.helpers.ts"
	small := "export const a = 1;\n"
	wcNew := wc
	wcNew.Original = func(rel string) ([]byte, bool) { return nil, false }
	if err := CheckReply([]GeneratedFile{resolved(t, created, small, []string{"export const a = 1;"}, add)}, wcNew); err != nil {
		t.Errorf("spec INSERT into a created helper refused: %v", err)
	}
	grow := resolved(t, created, small+strings.Repeat("export const filler = 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx';\n", 400), []string{"export const a = 1;"}, add)
	if err := CheckReply([]GeneratedFile{grow}, wcNew); err == nil {
		t.Error("an INSERT grew a file this job created past 20 KiB")
	}
	if err := WriteGuardInsert(RoleSlice, bigKitPath, 0, GuardScope{Lane: LaneGraphQL, Contract: true}); err == nil {
		t.Error("an INSERT that adds nothing passed the guard")
	}
}

func TestInsertExcerpt(t *testing.T) {
	base := bigKit(100)
	cur, err := ApplyInserts("k.ts", base, []InsertHunk{{Anchor: []string{"export const userKitValue0050 = 'value number 0050 of the user kit';"}, Lines: []string{"export const added = 1;"}}})
	if err != nil {
		t.Fatal(err)
	}
	ex := InsertExcerpt(base, cur, nil)
	// Line 52 is the added one (2 header lines + 50 values); the context sits around it.
	if !strings.Contains(ex, "53+| export const added = 1;") || !strings.Contains(ex, "52 | export const userKitValue0050") || !strings.Contains(ex, "…") {
		t.Fatalf("excerpt:\n%s", ex)
	}
	if strings.Contains(ex, "userKitValue0001") {
		t.Error("the excerpt shows lines far from the insertion")
	}
}

// TestV2GQLContractSliceInsertsIntoLargeKit runs the contract slice extending a kit over 20 KiB
// with INSERT: the kit grows on disk, the reviewer sees the added lines, the job completes.
func TestV2GQLContractSliceInsertsIntoLargeKit(t *testing.T) {
	kit := bigKit(1200)
	anchor := []string{"export const userKitValue1100 = 'value number 1100 of the user kit';"}
	method := "export const userKitBatchMarker = ['first', 'second', 'third'] as const;"
	slice := strings.Replace(sliceReply(StatusReadyForReview, map[string]string{gqlOps: goodOps}),
		`"changed":["`+gqlOps+`"]`, `"changed":["`+gqlOps+`","`+bigKitPath+`"]`, 1)
	slice = insertBlock(bigKitPath, anchor, []string{method}) + slice
	// First an INSERT into a protected *.db.ts file: refused before the file is read, then the
	// valid reply.
	bad := strings.ReplaceAll(slice, bigKitPath, "src/api/graphql/sut-backend/user/user.db.ts")
	r := newV2Rig(t, []string{bad, slice, reviewReply(StatusApproved, 0), reply(gqlSpecPath, goodGQLSpec())}, []RunResult{passedN(1)})
	writeTree(t, r.repo.dir, map[string]string{
		ManifestPath:                 apiManifestV2,
		".claude/agents/contract.md": "CONTRACT-SLICE-AGENT-PROMPT\n",
		"docs/api.md":                "# API\n## 7. Slice\nAPI-SLICE-SOP\n## 8. Review\nAPI-REVIEW-SOP\n## 9. Spec\nAPI-SPEC-SOP\n",
		bigKitPath:                   kit,
	})
	if _, err := r.m.Run(context.Background(), gqlJob()); err != nil {
		t.Fatalf("%v\n%s", err, r.ev.all())
	}
	got, err := os.ReadFile(filepath.Join(r.repo.dir, bigKitPath))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), method) || OnlyInserted(kit, string(got)) != nil || len(got) <= MaxWriteFileBytes {
		t.Fatalf("the kit on disk (%d bytes) was not extended in place", len(got))
	}
	if all := r.ev.all(); !strings.Contains(all, "extending "+bigKitPath) || !strings.Contains(all, "protected: src/api/graphql/sut-backend/user/user.db.ts") {
		t.Fatalf("no insert write event or no protected refusal:\n%s", all)
	}
	review := r.llm.calls[2][0].Content
	if !strings.Contains(review, "CHANGED FILE automation:"+bigKitPath+" (extended with INSERT") || !strings.Contains(review, "+| "+method) {
		t.Errorf("the reviewer does not see the added lines:\n%s", Clip(review, 3000))
	}
}

// TestCheckReplyInsertImportsAndFixture: an INSERT gets the per-kind import allow-list like any
// write (not the host fixture's contract-import allowance), and the host fixture keeps its
// "served in full" condition under INSERT.
func TestCheckReplyInsertImportsAndFixture(t *testing.T) {
	const po = "src/web/sutfe/pages/registration/registration.page.ts"
	base := "import { Page } from '@playwright/test';\nexport class RegistrationPage {}\n"
	wc := WriteContext{Role: RoleSlice, Guard: GuardScope{Code: code, App: "sutfe", Lane: LaneWeb},
		Original: func(rel string) ([]byte, bool) { return []byte(base), rel == po }, Created: map[string]bool{}, ServedFull: map[string]bool{}}
	f := resolved(t, po, base, []string{"export class RegistrationPage {}"}, []string{"import { UserClient } from '@api/graphql/sut-backend/user/user.client';"})
	if err := CheckReply([]GeneratedFile{f}, wc); err == nil {
		t.Error("an INSERT into a page object added a contract import outside its allow-list")
	}

	const fx = "src/fixtures/api.fixtures.ts"
	fbase := "import { test as base } from '@playwright/test';\nexport const test = base.extend({});\n"
	swc := WriteContext{Role: RoleSpec, Guard: GuardScope{Code: code, Kind: "be"},
		Original: func(rel string) ([]byte, bool) { return []byte(fbase), rel == fx }, Created: map[string]bool{}, ServedFull: map[string]bool{}}
	ff := resolved(t, fx, fbase, []string{"import { test as base } from '@playwright/test';"}, []string{"import { UserClient } from '@api/graphql/sut-backend/user/user.client';"})
	if err := CheckReply([]GeneratedFile{ff}, swc); err == nil || !strings.Contains(err.Error(), "served in full") {
		t.Errorf("host fixture extended without a full read: %v", err)
	}
	swc.ServedFull = map[string]bool{fx: true}
	if err := CheckReply([]GeneratedFile{ff}, swc); err != nil {
		t.Errorf("host fixture INSERT after a full read refused: %v", err)
	}
}

// TestApplyInsertsMaskAndLineEndings: the mask marks exactly the inserted lines, even when they
// copy existing lines; the final newline and CRLF endings are kept; an anchor never matches the
// phantom line after the final newline.
func TestApplyInsertsMaskAndLineEndings(t *testing.T) {
	base := "class A {\n  a() {\n  }\n}\n"
	out, mask, err := applyInserts("a.ts", base, []InsertHunk{{Anchor: []string{"  a() {", "  }"}, Lines: []string{"  b() {", "  }"}}})
	if err != nil {
		t.Fatal(err)
	}
	if out != "class A {\n  a() {\n  }\n  b() {\n  }\n}\n" {
		t.Fatalf("out %q", out)
	}
	want := []bool{false, false, false, true, true, false, false}
	if fmt.Sprint(mask) != fmt.Sprint(want) {
		t.Fatalf("mask %v, want %v", mask, want)
	}
	// The excerpt marks the inserted "  }" (line 5), not the original one (line 3).
	ex := InsertExcerpt(base, out, mask)
	if !strings.Contains(ex, "5+|   }") || strings.Contains(ex, "3+|") {
		t.Fatalf("excerpt:\n%s", ex)
	}
	// CRLF stays CRLF, and the final newline stays.
	crlf, _, err := applyInserts("c.ts", "a\r\nb\r\n", []InsertHunk{{Anchor: []string{"a"}, Lines: []string{"x"}}})
	if err != nil || crlf != "a\r\nx\r\nb\r\n" {
		t.Fatalf("crlf %q %v", crlf, err)
	}
	// No final newline: none is added.
	if got, _, _ := applyInserts("n.ts", "a\nb", []InsertHunk{{Anchor: []string{"b"}, Lines: []string{"c"}}}); got != "a\nb\nc" {
		t.Fatalf("no final newline: %q", got)
	}
	// A blank anchor line at the end only matches a real blank line, never the phantom one.
	if _, _, err := applyInserts("p.ts", "a\nb\n", []InsertHunk{{Anchor: []string{"b", ""}, Lines: []string{"c"}}}); err == nil {
		t.Error("an anchor matched the phantom line after the final newline")
	}
	// BEFORE the first line and AFTER the last line in one reply.
	if got, _, _ := applyInserts("e.ts", "a\nb\n", []InsertHunk{{Before: true, Anchor: []string{"a"}, Lines: []string{"0"}}, {Anchor: []string{"b"}, Lines: []string{"z"}}}); got != "0\na\nb\nz\n" {
		t.Fatalf("edges: %q", got)
	}
	// mergeMask carries earlier inserted lines over a later insertion.
	if got := mergeMask([]bool{false, true, false}, []bool{true, false, false, false}); fmt.Sprint(got) != fmt.Sprint([]bool{true, false, true, false}) {
		t.Fatalf("mergeMask %v", got)
	}
}
