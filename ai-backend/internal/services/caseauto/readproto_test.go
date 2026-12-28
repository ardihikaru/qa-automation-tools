package caseauto

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// readRig builds an automation checkout (root "."), a frontend checkout (root "src") and a
// standards checkout (no root; two read_files) in temp dirs.
func readRig(t *testing.T) (*ReadSession, map[string]string) {
	t.Helper()
	auto, fe, std, outside := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	writeTree(t, auto, map[string]string{
		"AGENTS.md":                        "# Agents\nrules\n",
		"src/web/app/login.page.ts":        "export class LoginPage {}\n",
		"src/web/app/big.page.ts":          strings.Repeat("a", 15<<10),
		"src/web/app/huge.page.ts":         strings.Repeat("b", 25<<10),
		"src/data/notes.md":                strings.Repeat("c", 15<<10),
		".env":                             "X=1\n",
		".env.example":                     "X=\n",
		"env/staging.env":                  "X=1\n",
		"env/staging.env.example":          "X=\n",
		"node_modules/lib/index.js":        "x\n",
		"src/utils/credentials.ts":         "export const c = 1\n",
		"src/keys/server.pem":              "x\n",
		"src/config/settings.local.json":   "{}\n",
		"src/holds-key.ts":                 "const k = `-----BEGIN RSA PRIVATE KEY-----`\n",
		"src/holds-pw.ts":                  "const password = 'hunter2hunter2'\n",
		"src/jwt.ts":                       "const t = 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U'\n",
		"src/binary.bin":                   "\xff\xfe\x00bad",
		"src/large.txt":                    strings.Repeat("d", MaxReadFileBytes+1),
		"src/redact.ts":                    "const auth = 'Bearer abcdefghijklmnop'\n",
		"tests/web/app/TC-APP-001.spec.ts": "test('TC-APP-001 x', async () => {})\n",
	})
	writeTree(t, fe, map[string]string{
		"src/pages/login.tsx": "export function Login() { return <form/> }\n",
		"src/pages/home.tsx":  "export function Home() {}\n",
		"package.json":        "{}\n",
	})
	writeTree(t, std, map[string]string{
		".claude/agents/slice.md": "# Slice\n",
		".claude/agents/other.md": "# Other\n",
	})
	writeTree(t, outside, map[string]string{"secret-plan.txt": "outside\n", "plain.txt": "outside plain\n"})
	if err := os.Symlink(filepath.Join(outside, "plain.txt"), filepath.Join(auto, "src", "link.ts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(auto, "src", "linkdir")); err != nil {
		t.Fatal(err)
	}
	cfg := ReadConfig{
		Checkouts: map[string]Checkout{
			"automation": {Dir: auto, SHA: "aaaa111"},
			"frontend":   {Dir: fe, SHA: "ffff222"},
			"standards":  {Dir: std, SHA: "5555333"},
		},
		Roots: []ManifestRoot{{Repo: "automation", Dir: "."}, {Repo: "frontend", Dir: "src"}},
		Files: []RepoPath{{"standards", ".claude/agents/slice.md"}},
		WriteScope: func(rp RepoPath) bool {
			return rp.Repo == "automation" && strings.HasPrefix(rp.Path, "src/web/app/")
		},
		Redact: NewRedactor(),
	}
	return NewReadSession(cfg), map[string]string{"auto": auto, "fe": fe, "std": std, "outside": outside}
}

func need(s string) ReadRequest {
	_, reqs, err := ClassifyReply("NEED: " + s)
	if err != nil || len(reqs) != 1 {
		panic(fmt.Sprintf("need %q: %v", s, err))
	}
	return reqs[0]
}

func TestClassifyReply(t *testing.T) {
	k, reqs, err := ClassifyReply("I need more context.\nNEED: automation:src/web/app/login.page.ts\nLIST: frontend:src/pages\nGREP: frontend:src  export\\s+function (Login|Home)\n")
	if err != nil || k != ReplyRequests || len(reqs) != 3 {
		t.Fatalf("%v %v %v", k, reqs, err)
	}
	if reqs[2].Op != ReadGrep || reqs[2].Target != (RepoPath{"frontend", "src"}) || reqs[2].Pattern != `export\s+function (Login|Home)` {
		t.Fatalf("grep parsed: %+v", reqs[2])
	}
	if reqs[1].Target.Path != "src/pages" {
		t.Fatalf("list: %+v", reqs[1])
	}
	k, reqs, err = ClassifyReply("FILE: src/web/app/a.ts\n```ts\nx\n```\n")
	if err != nil || k != ReplyResult || reqs != nil {
		t.Fatalf("result: %v %v %v", k, reqs, err)
	}
	for _, bad := range []string{
		"NEED: automation:a.ts\nFILE: src/web/app/a.ts\n```ts\nx\n```\n",
		"NEED: automation:a.ts\nHANDOFF:\n```json\n{}\n```\n",
		"NEED: no-repo-path",
		"GREP: frontend:src",
	} {
		if _, _, err := ClassifyReply(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestReadConfinementDenyAndSecrets(t *testing.T) {
	s, _ := readRig(t)
	ans := s.Answer([]ReadRequest{
		need("automation:AGENTS.md"),
		need("automation:../etc/passwd"),
		need("automation:.env"),
		need("automation:.env.example"),
		need("automation:env/staging.env"),
		need("automation:env/staging.env.example"),
		need("automation:node_modules/lib/index.js"),
		need("automation:src/utils/credentials.ts"),
	})
	want := []string{ReadStatusFull, ReadStatusRefused, ReadStatusRefused, ReadStatusFull, ReadStatusRefused, ReadStatusFull, ReadStatusRefused, ReadStatusFull}
	for i, it := range ans.Items {
		if it.Status != want[i] {
			t.Errorf("%s: status %s, want %s (%s)", it.Request, it.Status, want[i], it.Text)
		}
	}
	if !strings.HasPrefix(ans.Text, ReadPreface) {
		t.Fatal("no data preface")
	}
	if !strings.Contains(ans.Text, "# Agents\nrules") {
		t.Fatal("content not served")
	}
	if ans.Items[0].Log != "NEED automation:AGENTS.md (15, full)" {
		t.Fatalf("log: %q", ans.Items[0].Log)
	}
	if ans.Items[0].Stub != "[read automation:AGENTS.md @aaaa111 (15, full)]" {
		t.Fatalf("stub: %q", ans.Items[0].Stub)
	}
	if strings.Contains(ans.Stub, "rules") {
		t.Fatal("stub holds file content")
	}
	if !strings.Contains(ans.Items[2].Stub, "(0, refused)") {
		t.Fatalf("refused stub: %q", ans.Items[2].Stub)
	}

	s.StartTurn()
	ans = s.Answer([]ReadRequest{
		need("automation:src/keys/server.pem"),
		need("automation:src/config/settings.local.json"),
		need("automation:src/holds-key.ts"),
		need("automation:src/holds-pw.ts"),
		need("automation:src/jwt.ts"),
		need("automation:src/binary.bin"),
		need("automation:src/large.txt"),
		need("automation:src/redact.ts"),
	})
	for i, it := range ans.Items[:7] {
		if it.Status != ReadStatusRefused {
			t.Errorf("%d %s served: %s", i, it.Request, it.Text)
		}
	}
	for _, i := range []int{2, 3, 4} {
		if ans.Items[i].Text != RefusedSecret {
			t.Errorf("%s: %q, want the secret refusal", ans.Items[i].Request, ans.Items[i].Text)
		}
	}
	if it := ans.Items[7]; it.Status != ReadStatusFull || strings.Contains(it.Text, "abcdefghijklmnop") {
		t.Fatalf("redaction: %+v", it)
	}

	s.StartTurn()
	ans = s.Answer([]ReadRequest{
		need("automation:src/link.ts"),                 // symlink to a file outside
		need("automation:src/linkdir/plain.txt"),       // through a symlinked dir
		need("frontend:src/pages/login.tsx"),           // inside the frontend root
		need("frontend:package.json"),                  // frontend, outside its root
		need("standards:.claude/agents/slice.md"),      // read_files entry
		need("standards:.claude/agents/other.md"),      // standards, not listed
		need("backend:src/x.ts"),                       // unknown repo
		need("automation:src/web/app/missing.page.ts"), // not found
	})
	want = []string{ReadStatusRefused, ReadStatusRefused, ReadStatusFull, ReadStatusRefused, ReadStatusFull, ReadStatusRefused, ReadStatusRefused, ReadStatusRefused}
	for i, it := range ans.Items {
		if it.Status != want[i] {
			t.Errorf("%s: status %s, want %s (%s)", it.Request, it.Status, want[i], it.Text)
		}
	}
	if !strings.Contains(ans.Items[0].Text, "symlink") {
		t.Fatalf("symlink refusal: %q", ans.Items[0].Text)
	}
	if ans.Items[4].Stub != "[read standards:.claude/agents/slice.md @5555333 (8, full)]" {
		t.Fatalf("standards stub: %q", ans.Items[4].Stub)
	}
}

func TestReadClippingAndServedFull(t *testing.T) {
	s, _ := readRig(t)
	ans := s.Answer([]ReadRequest{
		need("automation:src/web/app/big.page.ts"),  // 15 KiB in write scope: full
		need("automation:src/data/notes.md"),        // 15 KiB outside: clipped at 12
		need("automation:src/web/app/huge.page.ts"), // 25 KiB in scope: clipped (read-only)
		need("automation:src/web/app/login.page.ts"),
	})
	if ans.Items[0].Status != ReadStatusFull || ans.Items[0].Bytes != 15<<10 {
		t.Fatalf("in scope: %s %d", ans.Items[0].Status, ans.Items[0].Bytes)
	}
	if it := ans.Items[1]; it.Status != ReadStatusClipped || !strings.HasSuffix(it.Text, fmt.Sprintf("[clipped at 12 KiB of %d; read on with NEED: automation:src/data/notes.md#L1-1]", 15<<10)) || !strings.HasPrefix(it.Text, strings.Repeat("c", 12<<10)+"\n") {
		t.Fatalf("clip: %s %q", it.Status, it.Text[len(it.Text)-40:])
	}
	if ans.Items[2].Status != ReadStatusClipped {
		t.Fatalf("huge: %s", ans.Items[2].Status)
	}
	full := s.ServedFullPaths()
	if !full["src/web/app/big.page.ts"] || !full["src/web/app/login.page.ts"] || full["src/data/notes.md"] || full["src/web/app/huge.page.ts"] {
		t.Fatalf("servedFull: %v", full)
	}
	// Backend-served reads do not spend the budget but do record servedFull.
	s2, _ := readRig(t)
	txt, isFull, err := s2.ReadForPrompt(RepoPath{"automation", "src/web/app/big.page.ts"}, ReadFullBytes)
	if err != nil || !isFull || len(txt) != 15<<10 || !s2.ServedFull(RepoPath{"automation", "src/web/app/big.page.ts"}) {
		t.Fatalf("ReadForPrompt: %v %v %d", err, isFull, len(txt))
	}
	if _, _, err := s2.ReadForPrompt(RepoPath{"automation", ".env"}, ReadFullBytes); err == nil {
		t.Fatal("ReadForPrompt served a denied file")
	}
	if _, isFull, _ := s2.ReadForPrompt(RepoPath{"automation", "src/web/app/huge.page.ts"}, ReadFullBytes); isFull {
		t.Fatal("huge served full")
	}
}

func TestReadListAndGrep(t *testing.T) {
	s, dirs := readRig(t)
	ans := s.Answer([]ReadRequest{
		{Op: ReadList, Target: RepoPath{"automation", "src"}},
		{Op: ReadList, Target: RepoPath{"automation", "."}},
		{Op: ReadList, Target: RepoPath{"standards", ".claude/agents"}},
		{Op: ReadGrep, Target: RepoPath{"automation", "."}, Pattern: `password|BEGIN|outside|export`},
		{Op: ReadGrep, Target: RepoPath{"automation", "src"}, Pattern: `(`},
	})
	list := ans.Items[0].Text
	for _, want := range []string{"link.ts -> (symlink, not followed)", "linkdir -> (symlink, not followed)", "web/", "holds-pw.ts"} {
		if !strings.Contains(list, want) {
			t.Errorf("LIST misses %q:\n%s", want, list)
		}
	}
	if strings.Contains(ans.Items[1].Text, "node_modules") || strings.Contains(ans.Items[1].Text, ".env\n") || !strings.Contains(ans.Items[1].Text, ".env.example") {
		t.Errorf("LIST root shows denied entries:\n%s", ans.Items[1].Text)
	}
	if ans.Items[2].Status != ReadStatusRefused {
		t.Error("LIST on the standards repo (no root) served")
	}
	grep := ans.Items[3].Text
	if !strings.Contains(grep, "src/web/app/login.page.ts:1: export class LoginPage {}") || !strings.Contains(grep, "src/utils/credentials.ts:1:") {
		t.Errorf("GREP misses a hit:\n%s", grep)
	}
	for _, bad := range []string{"holds-pw", "holds-key", "outside", "node_modules"} {
		if strings.Contains(grep, bad) {
			t.Errorf("GREP leaked %q:\n%s", bad, grep)
		}
	}
	if ans.Items[4].Status != ReadStatusRefused {
		t.Error("invalid RE2 accepted")
	}

	// Caps: > 200 entries, > 50 hits, long lines.
	many := map[string]string{}
	for i := 0; i < 230; i++ {
		many[fmt.Sprintf("src/many/f%03d.ts", i)] = "hit " + strings.Repeat("x", 300) + "\n"
	}
	writeTree(t, dirs["auto"], many)
	s.StartTurn()
	ans = s.Answer([]ReadRequest{
		{Op: ReadList, Target: RepoPath{"automation", "src/many"}},
		{Op: ReadGrep, Target: RepoPath{"automation", "src/many"}, Pattern: `^hit`},
	})
	lines := strings.Split(ans.Items[0].Text, "\n")
	if len(lines) != MaxListEntries+1 || lines[len(lines)-1] != "[truncated]" {
		t.Errorf("LIST cap: %d lines, last %q", len(lines), lines[len(lines)-1])
	}
	hits := strings.Split(ans.Items[1].Text, "\n")
	if len(hits) != MaxGrepHits+1 || hits[len(hits)-1] != "[truncated]" {
		t.Errorf("GREP cap: %d", len(hits))
	}
	if first := hits[0]; len(first) > len("src/many/f000.ts:1: ")+MaxGrepLine {
		t.Errorf("GREP line not clipped: %d", len(first))
	}
}

func TestReadGrepFileCap(t *testing.T) {
	s, dirs := readRig(t)
	many := map[string]string{}
	for i := 0; i < MaxGrepFiles+10; i++ {
		many[fmt.Sprintf("src/walk/d%02d/f%04d.ts", i/500, i)] = "nothing\n"
	}
	writeTree(t, dirs["auto"], many)
	ans := s.Answer([]ReadRequest{{Op: ReadGrep, Target: RepoPath{"automation", "src/walk"}, Pattern: `never-matches`}})
	if !strings.Contains(ans.Items[0].Text, "[truncated]") {
		t.Fatalf("walk cap not marked: %q", ans.Items[0].Text)
	}
}

func TestReadBudgets(t *testing.T) {
	s, _ := readRig(t)
	// > 8 requests in one reply: the extra ones are refused.
	var reqs []ReadRequest
	for i := 0; i < 10; i++ {
		reqs = append(reqs, need("automation:AGENTS.md"))
	}
	ans := s.Answer(reqs)
	if ans.Items[7].Status != ReadStatusFull || ans.Items[8].Status != ReadStatusRefused || ans.Items[9].Status != ReadStatusRefused {
		t.Fatal("more than 8 requests served")
	}
	// Request replies 2..MaxReadReplies are served, the next gets "budget spent", the one after is refused.
	for i := 2; i <= MaxReadReplies; i++ {
		if a := s.Answer([]ReadRequest{need("automation:AGENTS.md")}); a.BudgetSpent || a.Refused {
			t.Fatalf("reply %d not served", i)
		}
	}
	a := s.Answer([]ReadRequest{need("automation:AGENTS.md")})
	if !a.BudgetSpent || a.Text != ReadBudgetSpent || len(a.Items) != 0 {
		t.Fatalf("reply %d: %+v", MaxReadReplies+1, a)
	}
	if a := s.Answer([]ReadRequest{need("automation:AGENTS.md")}); !a.Refused {
		t.Fatalf("reply %d not refused", MaxReadReplies+2)
	}
	// A new turn has a new budget; servedFull survives.
	s.StartTurn()
	if a := s.Answer([]ReadRequest{need("automation:AGENTS.md")}); a.Refused || a.BudgetSpent {
		t.Fatal("new turn still spent")
	}
	if !s.ServedFull(RepoPath{"automation", "AGENTS.md"}) {
		t.Fatal("servedFull lost")
	}

	// 64 KiB served: a request that would pass it is refused, the next reply gets "budget spent".
	s2, dirs := readRig(t)
	big := map[string]string{}
	for i := 0; i < 7; i++ {
		big[fmt.Sprintf("src/web/app/p%d.page.ts", i)] = strings.Repeat("y", 10<<10)
	}
	writeTree(t, dirs["auto"], big)
	var r2 []ReadRequest
	for i := 0; i < 7; i++ {
		r2 = append(r2, need(fmt.Sprintf("automation:src/web/app/p%d.page.ts", i)))
	}
	a = s2.Answer(r2)
	served := 0
	for _, it := range a.Items {
		served += it.Bytes
	}
	if served > MaxReadServedBytes || a.Items[6].Status != ReadStatusRefused || a.Items[5].Status != ReadStatusFull {
		t.Fatalf("64 KiB cap: served %d, statuses %s %s", served, a.Items[5].Status, a.Items[6].Status)
	}
	if !strings.Contains(a.Items[6].Text, "64 KiB") {
		t.Fatalf("refusal text: %q", a.Items[6].Text)
	}
}

func TestDeniedPath(t *testing.T) {
	denied := []string{".git/config", "a/node_modules/x.js", ".env", ".env.local", "env/prod.env", "a/.auth/state.json",
		".runs/x", ".private/name-map.md", "_credentials/x.md", ".npmrc", ".mcp.json", ".claude/settings.local.json",
		"CLAUDE.local.md", "my-secret.ts", "Secrets/x.ts", "id_rsa", "id_ed25519.pub",
		"certs/a.pem", "a.key", "a.crt", "a.p12", "a.pfx", "a.jks"}
	for _, p := range denied {
		if _, d := DeniedPath(p); !d {
			t.Errorf("%s not denied", p)
		}
	}
	allowed := []string{"AGENTS.md", ".env.example", "env/staging.env.example", "src/environment.ts", "credentials.json", "test-data/private/credentials.staging.example.json", "src/utils/credentials.ts", "src/web/app/login.page.ts", "keyboard.ts", ".claude/agents/a.md", "."}
	for _, p := range allowed {
		if why, d := DeniedPath(p); d {
			t.Errorf("%s denied: %s", p, why)
		}
	}
}

func TestLooksSecret(t *testing.T) {
	yes := []string{"-----BEGIN OPENSSH PRIVATE KEY-----", "AKIAABCDEFGHIJKLMNOP", "ghp_" + strings.Repeat("a", 30),
		"github_pat_" + strings.Repeat("b", 30), `apiKey: "abcdefgh12"`, `API_KEY='abcdefgh12'`, `token = "abcdefghij"`,
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N"}
	no := []string{"password: process.env.X", `token = "short"`, "const key = 'abc'", "ghp_short"}
	for _, s := range yes {
		if !LooksSecret(s) {
			t.Errorf("%q not caught", s)
		}
	}
	for _, s := range no {
		if LooksSecret(s) {
			t.Errorf("%q caught", s)
		}
	}
}

func TestParseNeedLineRange(t *testing.T) {
	for in, want := range map[string][2]int{
		"frontend:src/a.tsx":           {0, 0},
		"frontend:src/a.tsx#L390-560":  {390, 560},
		"frontend:src/a.tsx#L390-L560": {390, 560},
		"frontend:src/a.tsx#L7":        {7, 0},
	} {
		r := need(in)
		if r.FromLine != want[0] || r.ToLine != want[1] || r.Target != (RepoPath{"frontend", "src/a.tsx"}) {
			t.Fatalf("%s: %+v", in, r)
		}
		if r.Label() != strings.Replace(in, "-L", "-", 1) {
			t.Fatalf("%s: label %q", in, r.Label())
		}
	}
	for _, bad := range []string{"NEED: frontend:src/a.tsx#L0-5", "NEED: frontend:src/a.tsx#L9-3"} {
		if _, _, err := ClassifyReply(bad); err == nil {
			t.Fatalf("%s: want an error", bad)
		}
	}
	// A range is NEED-only: on LIST the "#L" stays part of the path.
	if _, reqs, _ := ClassifyReply("LIST: frontend:src#L1"); reqs[0].FromLine != 0 || reqs[0].Target.Path != "src#L1" {
		t.Fatalf("LIST: %+v", reqs[0])
	}
}

func TestReadLineRange(t *testing.T) {
	s, dirs := readRig(t)
	var src strings.Builder
	for n := 1; n <= 600; n++ {
		fmt.Fprintf(&src, "  <Button aria-label=\"line %03d\">%s</Button>\n", n, strings.Repeat("x", 10))
	}
	writeTree(t, dirs["fe"], map[string]string{"src/pages/long.tsx": src.String()})

	ans := s.Answer([]ReadRequest{
		need("frontend:src/pages/long.tsx"),          // whole file: clipped, the marker names the next range
		need("frontend:src/pages/long.tsx#L390-392"), // a small range, numbered
		need("frontend:src/pages/long.tsx#L599"),     // to the end
		need("frontend:src/pages/long.tsx#L601-700"), // past the end
		need("frontend:src/pages/long.tsx#L1-600"),   // a range over 12 KiB: clipped
		need("frontend:.env#L1-2"),                   // the deny list still applies
	})
	it := ans.Items[0]
	cut := strings.Count(clipBytes(src.String(), ReadClipBytes), "\n") + 1
	if it.Status != ReadStatusClipped || !strings.HasSuffix(it.Text, fmt.Sprintf("read on with NEED: frontend:src/pages/long.tsx#L%d-600]", cut)) {
		t.Fatalf("whole: %s %q", it.Status, it.Text[len(it.Text)-80:])
	}
	want := "[lines 390-392 of 600]\n390|   <Button aria-label=\"line 390\">xxxxxxxxxx</Button>\n391|   <Button aria-label=\"line 391\">xxxxxxxxxx</Button>\n392|   <Button aria-label=\"line 392\">xxxxxxxxxx</Button>\n"
	if it := ans.Items[1]; it.Status != ReadStatusRange || it.Text != want {
		t.Fatalf("range: %s %q", it.Status, it.Text)
	}
	if it := ans.Items[1]; it.Log != "NEED frontend:src/pages/long.tsx#L390-392 ("+fmt.Sprint(len(want))+", range)" || !strings.HasPrefix(it.Stub, "[read frontend:src/pages/long.tsx#L390-392 @ffff222 ") {
		t.Fatalf("log/stub: %q %q", it.Log, it.Stub)
	}
	if it := ans.Items[2]; !strings.HasPrefix(it.Text, "[lines 599-600 of 600]\n599| ") || !strings.HasSuffix(it.Text, "600|   <Button aria-label=\"line 600\">xxxxxxxxxx</Button>\n") {
		t.Fatalf("to end: %q", it.Text)
	}
	if it := ans.Items[3]; it.Status != ReadStatusRefused || it.Text != "[refused: the file has 600 lines]" {
		t.Fatalf("past end: %s %q", it.Status, it.Text)
	}
	it = ans.Items[4]
	if it.Status != ReadStatusRange || len(it.Text) > ReadClipBytes+200 || !strings.Contains(it.Text, "[clipped at 12 KiB; read on with NEED: frontend:src/pages/long.tsx#L") {
		t.Fatalf("big range: %s %d", it.Status, len(it.Text))
	}
	if !strings.Contains(ans.Text, "=== NEED frontend:src/pages/long.tsx#L390-392 (") {
		t.Fatal("answer header without the range")
	}
	if ans.Items[5].Status != ReadStatusRefused {
		t.Fatalf("deny: %s", ans.Items[5].Status)
	}
	if got := DropReadResultPaths(ans.Text); got[1] != "frontend:src/pages/long.tsx#L390-392" {
		t.Fatalf("dropped paths: %v", got)
	}

	// A range never counts as served in full, even of a write-scope file read whole.
	s2, _ := readRig(t)
	s2.Answer([]ReadRequest{need("automation:src/web/app/login.page.ts#L1-1")})
	if s2.ServedFull(RepoPath{"automation", "src/web/app/login.page.ts"}) {
		t.Fatal("a range was recorded as served in full")
	}
}

// A refused path names the folders that are readable.
func TestReadOutsideRootsNamesTheFolders(t *testing.T) {
	s := NewReadSession(ReadConfig{
		Checkouts: map[string]Checkout{"backend": {Dir: t.TempDir()}, "policy": {Dir: t.TempDir()}},
		Roots:     []ManifestRoot{{Repo: "backend", Dir: "pkg/graph"}, {Repo: "backend", Dir: "internal/service"}},
	})
	for req, want := range map[string]string{
		"LIST: backend:.":      "readable folders of backend: pkg/graph, internal/service",
		"NEED: backend:go.mod": "readable folders of backend: pkg/graph, internal/service",
		"LIST: policy:.":       "no folder of this repo is readable",
	} {
		op, target, _ := strings.Cut(req, ": ")
		repo, p, _ := strings.Cut(target, ":")
		o := ReadList
		if op == "NEED" {
			o = ReadNeed
		}
		s.StartTurn()
		got := s.Answer([]ReadRequest{{Op: o, Target: RepoPath{Repo: repo, Path: p}}})
		if b := got.Text; !strings.Contains(b, want) {
			t.Errorf("%s: %s", req, b)
		}
	}
}
