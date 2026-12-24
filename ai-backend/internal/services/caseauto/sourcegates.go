package caseauto

// Deterministic source gates that go with the coding policy (CASE_AUTOMATION_AGENT.md §17.4), the
// safe subset of node:crypto, and the process rule for files that already run processes.
//
// A gate judges only the lines a role added or changed, and only what a line-level check can
// decide without guessing; everything else is the reviewer's.

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// maskSource blanks comments and the contents of string and template literals (newlines kept, same
// length), so a word in a comment or a text is not taken for code. Quotes end at the line end.
func maskSource(src string) string {
	b := []byte(src)
	blank := func(i int) {
		if b[i] != '\n' {
			b[i] = ' '
		}
	}
	for i := 0; i < len(b); i++ {
		switch c := b[i]; c {
		case '\'', '"', '`':
			for i++; i < len(b) && b[i] != c; i++ {
				if b[i] == '\n' && c != '`' {
					break
				}
				if b[i] == '\\' && i+1 < len(b) {
					blank(i)
					i++
				}
				blank(i)
			}
		case '/':
			if i+1 >= len(b) {
				break
			}
			switch b[i+1] {
			case '/':
				for ; i < len(b) && b[i] != '\n'; i++ {
					blank(i)
				}
			case '*':
				for start := i; i < len(b); i++ {
					end := i > start+2 && b[i] == '/' && b[i-1] == '*'
					if end {
						blank(i - 1)
						blank(i)
						break
					}
					if !(b[i] == '*' && i > start+1) { // keep "*" readable for the end test
						blank(i)
					}
				}
			}
		}
	}
	return string(b)
}

type gateRow struct {
	id     string // the policy rule it enforces; named in the refusal only when the index has it
	re     *regexp.Regexp
	masked bool   // match the masked line (code only) instead of the raw line
	under  string // "" = every file, else a path prefix
	why    string
}

var policyGates = []gateRow{
	{"AT-201", regexp.MustCompile(`:\s*any\b|\bas\s+any\b|<\s*any\s*>|\bany\s*\[\s*\]|[<,]\s*any\s*[,>]|\|\s*any\b`), true, "", "uses the type any (use unknown and parse it with zod)"},
	{"AT-201", regexp.MustCompile(`(?://|/\*)\s*@ts-(?:ignore|nocheck|expect-error)\b`), false, "", "suppresses the type checker with a @ts- comment"},
	{"AT-702", regexp.MustCompile(`\bz\s*\.\s*any\s*\(`), true, "", "uses z.any() (declare the shape)"},
	{"AT-205", regexp.MustCompile(`\bconsole\s*\.\s*log\s*\(`), true, "", "uses console.log"},
	{"AT-701", regexp.MustCompile(`['"]networkidle['"]`), false, "", "waits for networkidle (wait for the element or response the step needs)"},
	{"AT-306", regexp.MustCompile("\\btag\\s*:\\s*(?:\\[[^\\]]*)?['\"`]@"), false, "tests/", "writes a raw string tag (use the Tag constants of @utils/tags)"},
	{"AT-204", regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s+\w*(?:Variables|Vars|Input|Payload|Request|Params)\b`), true, "src/api/", requestShapeWhy},
	{"AT-204", regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s+\w*(?:Variables|Vars|Input|Payload|Request|Params)\b`), true, "src/data/", requestShapeWhy},
	{"AT-205", regexp.MustCompile(`^\s*import\s+type\s*\{`), true, "", "uses import type { … } (write the type inline: import { type X } from …)"},
	{"AT-302", regexp.MustCompile(`\brequest\s*\.\s*(?:get|post|put|patch|delete|head|fetch)\s*\(|(?:^|[^\w.$])fetch\s*\(`), true, "tests/", "sends a raw HTTP request from a spec (call a method of the API client)"},
	{"AT-305", regexp.MustCompile(`\bdescribe\s*\.\s*serial\b`), true, "tests/", "uses describe.serial (tests are independent)"},
	{"AT-305", regexp.MustCompile(`\bmode\s*:\s*['"\x60]serial['"\x60]`), false, "tests/", "runs its tests in serial mode (tests are independent)"},
	{"AT-503", regexp.MustCompile(`\bdefineOperation\s*[<(]`), true, "tests/", "defines a GraphQL operation in a spec (it belongs in <module>.operations.ts)"},
	{"AT-505", regexp.MustCompile(`\.\s*(?:passthrough|catchall)\s*\(|\blooseObject\s*\(`), true, "src/api/", "loosens a response schema (declare the fields the case asserts)"},
	{"AT-702", regexp.MustCompile(`\bretries\s*:`), true, "tests/", "sets its own retries (fix the cause of a flaky test)"},
	{"AT-306", regexp.MustCompile("\\b(?:test|describe)\\s*\\(\\s*['\"`][^'\"`]*\\s@(?:smoke|regression|destructive|quarantine)\\b"), false, "tests/", "puts a tag in the title (use { tag: [Tag.…] } with the constants of @utils/tags)"},
}

const requestShapeWhy = "declares a request shape as an interface (use a type alias: type X = { … })"

var (
	lintDisableRe = regexp.MustCompile(`(?://|/\*)\s*eslint-disable(-next-line|-line)?\b([^\n]*)`)
	// policyLintRules are the lint rules that carry a policy rule: a role may never switch one off,
	// because the static check would then pass on code that breaks the policy.
	policyLintRules = regexp.MustCompile(`no-floating-promises|no-misused-promises|no-explicit-any|ban-ts-comment|no-unused-vars|no-restricted-imports|no-restricted-properties|no-console|no-conditional|no-wait-for|no-networkidle|no-force-option|no-focused-test|no-skipped-test|expect-expect|web-first`)
)

// checkLintDisable refuses switching the linter off for a whole file, without naming the rule and
// a reason, or for a rule that carries the policy. raw is one line of source ("" = allowed).
func checkLintDisable(raw string) string {
	m := lintDisableRe.FindStringSubmatch(raw)
	if m == nil {
		return ""
	}
	rules, reason, _ := strings.Cut(strings.TrimSuffix(strings.TrimSpace(m[2]), "*/"), "--")
	switch {
	case m[1] == "":
		return "switches the linter off for the file"
	case strings.TrimSpace(rules) == "" || strings.TrimSpace(reason) == "":
		return "switches the linter off without naming the rule and a reason (-- why)"
	case policyLintRules.MatchString(rules):
		return "switches off a lint rule of the coding policy (fix the code instead)"
	}
	return ""
}

var (
	notNullRe = regexp.MustCompile(`\bexpect\s*\(\s*([\w$]+(?:\.[\w$]+)*)\s*(?:,[^;\n]*)?\)\s*\.\s*not\s*\.\s*toBeNull\s*\(`)
	nonNullRe = regexp.MustCompile(`([\w$]+(?:\.[\w$]+)*)!(?:[.;,)\]\[\s]|$)`)
)

// weakNonNull finds a non-null assertion (x!) whose nearest earlier assertion on x is only
// not.toBeNull(), which undefined passes too. It returns the line indexes and expressions.
func weakNonNull(masked []string) map[int]string {
	out := map[int]string{}
	weak := map[string]bool{} // expression -> its last assertion is not.toBeNull()
	for i, l := range masked {
		for _, m := range nonNullRe.FindAllStringSubmatch(l, -1) {
			if weak[m[1]] {
				out[i] = m[1]
			}
		}
		for e := range weak {
			if strings.Contains(l, "expect("+e+")") || strings.Contains(l, "expect("+e+",") {
				delete(weak, e)
			}
		}
		if m := notNullRe.FindStringSubmatch(l); m != nil {
			weak[m[1]] = true
		}
	}
	return out
}

// aliasDirs maps the source folders of the automation project to their import aliases.
var aliasDirs = []struct{ dir, alias string }{
	{"src/api/", "@api/"}, {"src/web/", "@web/"}, {"src/data/", "@data/"}, {"src/utils/", "@utils/"},
	{"src/fixtures/", "@fixtures"}, {"config/", "@config/"}, {"test-data/", "@test-data/"},
}

// aliasFor is the alias of a relative import of file rel ("" when the target has none).
func aliasFor(rel, spec string) string {
	target := path.Join(path.Dir(rel), spec)
	for _, a := range aliasDirs {
		if rest, ok := strings.CutPrefix(target, a.dir); ok {
			if strings.HasSuffix(a.alias, "/") {
				return a.alias + strings.TrimSuffix(rest, ".ts")
			}
			return a.alias
		}
	}
	return ""
}

var (
	runnerImportRe  = regexp.MustCompile(`import\s+(type\s+)?\{([^}]*)\}\s*from\s*['"]@playwright/test['"]`)
	destructiveRe   = regexp.MustCompile(`\bTag\s*\.\s*destructive\b`)
	testCallRe      = regexp.MustCompile(`\btest\s*\(`)
	describeRe      = regexp.MustCompile(`\btest\s*\.\s*describe\b`)
	destructGuardRe = regexp.MustCompile(`\bskipUnlessDestructiveAllowed\s*\(`)
)

// maxGateRefusals caps how many violations one refusal names.
const maxGateRefusals = 12

// checkPolicyGates applies the gates to the checked lines of one file and names every violation at
// once, so that a role can fix them in one round. ix is the loaded policy.
func checkPolicyGates(rel, content string, checked []bool, existing map[string]bool, ix *PolicyIndex) error {
	if v := policyViolations(rel, content, checked, existing, ix); len(v) > 0 {
		return joinViolations(v)
	}
	return nil
}

func joinViolations(v []string) error {
	more := ""
	if n := len(v) - maxGateRefusals; n > 0 {
		v, more = v[:maxGateRefusals], fmt.Sprintf("; and %d more", n)
	}
	return fmt.Errorf("%s%s", strings.Join(v, "; "), more)
}

func policyViolations(rel, content string, checked []bool, existing map[string]bool, ix *PolicyIndex) []string {
	var out []string
	refuse := func(at, why, id string) {
		if ix.Has(id) {
			why += " [" + id + "]"
		}
		out = append(out, at+": "+why)
	}
	raw := strings.Split(content, "\n")
	masked := strings.Split(maskSource(content), "\n")
	spec := strings.HasPrefix(rel, "tests/")
	weak := weakNonNull(masked)
	for i := range raw {
		if !checked[i] {
			continue
		}
		at := fmt.Sprintf("%s:%d", rel, i+1)
		for _, g := range policyGates {
			l := raw[i]
			if g.masked {
				l = masked[i]
			}
			if strings.HasPrefix(rel, g.under) && g.re.MatchString(l) {
				refuse(at, g.why, g.id)
			}
		}
		if why := checkLintDisable(raw[i]); why != "" {
			refuse(at, why, "")
		}
		if e := weak[i]; e != "" {
			refuse(at, fmt.Sprintf("uses %s! after expect(%s).not.toBeNull(), which undefined passes too (assert toBeTruthy() or toBeDefined() as well)", e, e), "AT-201")
		}
	}
	for _, s := range ImportSpecs(content) {
		up := strings.HasPrefix(s, "../") && strings.HasPrefix(rel, "src/web/")
		if existing[s] || !(up || spec && strings.HasPrefix(s, ".")) {
			continue
		}
		if a := aliasFor(rel, s); a != "" {
			id := "AT-202"
			if up {
				id = "AT-401"
			}
			refuse(rel, fmt.Sprintf("imports %q by a relative path (use %q)", Clip(s, 100), a), id)
		}
	}
	if !spec {
		return out
	}
	for _, m := range runnerImportRe.FindAllStringSubmatchIndex(content, -1) {
		if m[2] >= 0 || !anyLine(content, m[0], m[1], checked) {
			continue
		}
		for _, n := range strings.Split(content[m[4]:m[5]], ",") {
			if n = strings.TrimSpace(n); n == "test" || n == "expect" {
				refuse(rel, "imports "+n+" from @playwright/test (import { test, expect } from '@fixtures')", "AT-301")
			}
		}
	}
	if destructiveRe.MatchString(content) && !destructGuardRe.MatchString(content) {
		refuse(rel, "has a Tag.destructive test without skipUnlessDestructiveAllowed()", "AT-306")
	}
	// Only a whole new spec: a file with a line from before the job is judged on its added lines.
	code := strings.Join(masked, "\n")
	if strings.HasSuffix(rel, ".spec.ts") && allTrue(checked) && testCallRe.MatchString(code) && !describeRe.MatchString(code) {
		refuse(rel, "has no test.describe (group the test: test.describe('<service|app> · <area>', () => { … }))", "AT-303")
	}
	return out
}

// checkInherited applies the gates to the files an earlier job added to the reused branch
// (CASE_AUTO_PR.md §3.1) that role may write and that this job has not written: they end up in the
// same pull request, and may be older than the policy.
func (v *v2) checkInherited(role string, files []GeneratedFile, deleted []string) error {
	if v.policy == nil || len(v.inherited) == 0 {
		return nil
	}
	skip := map[string]bool{}
	for _, f := range files {
		skip[f.Path] = true
	}
	for _, f := range v.files {
		skip[f.Path] = true
	}
	for _, p := range deleted {
		skip[p] = true
	}
	var broken []string
	// SortedPaths leaves out the files it only modified: they also hold lines no job wrote.
	for _, p := range SortedPaths(v.inherited) {
		if skip[p] || insertOnly(role, p, v.guard.Protected) || WriteGuard(role, p, 0, v.guard) != nil {
			continue
		}
		b, err := v.m.Repo.ReadFile(v.ws, p)
		if err != nil {
			continue // removed since
		}
		c := string(b)
		broken = append(broken, policyViolations(p, c, checkedLines(nil, c), nil, v.policy)...)
	}
	if len(broken) == 0 {
		return nil
	}
	return fmt.Errorf("files an earlier job left on this branch break the coding policy; return them corrected too (NEED them first): %w", joinViolations(broken))
}

func allTrue(bs []bool) bool {
	for _, b := range bs {
		if !b {
			return false
		}
	}
	return true
}

// anyLine reports whether a checked line lies in content[from:to].
func anyLine(content string, from, to int, checked []bool) bool {
	a := strings.Count(content[:from], "\n")
	b := a + strings.Count(content[from:to], "\n")
	for i := a; i <= b && i < len(checked); i++ {
		if checked[i] {
			return true
		}
	}
	return false
}

// matchesChecked reports whether re matches content somewhere that touches a checked line.
func matchesChecked(re *regexp.Regexp, content string, checked []bool) bool {
	for _, m := range re.FindAllStringIndex(content, -1) {
		if anyLine(content, m[0], m[1], checked) {
			return true
		}
	}
	return false
}

// ---- processes in an existing file

var (
	procImportRe = regexp.MustCompile(`import\s+(?:type\s+)?(?:\*\s*as\s+(\w+)|(\w+)|\{([^}]*)\})\s*from\s*['"](?:node:)?child_process['"]`)
	constInitRe  = regexp.MustCompile(`\b(?:const|let|var)\s+(\w+)[^=;\n]*=\s*([^;]*);`)
	identRe      = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
)

// processNames are the names of an existing file that start a process: what it imports from
// child_process and the constants built directly from those (const run = promisify(execFile)).
// Functions that wrap them are not included: calling an existing helper is what every spec of the
// repo already does.
func processNames(masked, raw string) map[string]bool {
	names := map[string]bool{}
	for _, m := range procImportRe.FindAllStringSubmatch(raw, -1) {
		for _, n := range []string{m[1], m[2]} {
			if n != "" {
				names[n] = true
			}
		}
		for _, n := range strings.Split(m[3], ",") {
			f := strings.Fields(strings.TrimPrefix(strings.TrimSpace(n), "type "))
			if len(f) > 0 {
				names[f[len(f)-1]] = true
			}
		}
	}
	if len(names) == 0 {
		return names
	}
	for grew := true; grew; {
		grew = false
		for _, m := range constInitRe.FindAllStringSubmatch(masked, -1) {
			if names[m[1]] || strings.Contains(m[2], "=>") || strings.Contains(m[2], "function") || strings.Contains(m[2], "await") {
				continue
			}
			for _, id := range identRe.FindAllString(m[2], -1) {
				if names[id] {
					names[m[1]], grew = true, true
					break
				}
			}
		}
	}
	return names
}

// checkProcessUse refuses a change of an existing file that adds or alters a process call: a
// checked line that names a process function, or that lies inside the arguments of such a call.
func checkProcessUse(rel, content, old string, checked []bool) error {
	names := processNames(maskSource(old), old)
	if len(names) == 0 {
		return nil
	}
	masked := maskSource(content)
	for _, m := range identRe.FindAllStringIndex(masked, -1) {
		if !names[masked[m[0]:m[1]]] {
			continue
		}
		end := m[1]
		if rest := strings.TrimLeft(masked[end:], " \t\r\n"); strings.HasPrefix(rest, "(") {
			depth := 0
			for i := end; i < len(masked); i++ {
				if masked[i] == '(' {
					depth++
				} else if masked[i] == ')' {
					if depth--; depth == 0 {
						end = i + 1
						break
					}
				}
			}
			if depth != 0 {
				end = len(masked)
			}
		}
		if anyLine(content, m[0], end, checked) {
			return fmt.Errorf("%s:%d: adds or changes a call that runs a process", rel, strings.Count(content[:m[0]], "\n")+1)
		}
	}
	return nil
}

// ---- node:crypto

// safeCryptoNames are the functions of node:crypto a role may import: random values and hashes.
// They reach no file, process, network or credential.
var safeCryptoNames = map[string]bool{"randomUUID": true, "randomInt": true, "randomBytes": true, "createHash": true}

var cryptoImportRe = regexp.MustCompile(`import\s+([^;'"]*?)\s*from\s*['"](?:node:)?crypto['"]`)

// safeCryptoImport reports whether content imports node:crypto only as named imports of
// safeCryptoNames.
func safeCryptoImport(content string) bool {
	all := cryptoImportRe.FindAllStringSubmatch(content, -1)
	n := 0
	for _, s := range ImportSpecs(content) {
		if s == "node:crypto" || s == "crypto" {
			n++
		}
	}
	if n == 0 || len(all) != n {
		return false // imported in a form this does not read
	}
	for _, m := range all {
		c := strings.TrimSpace(m[1])
		if !strings.HasPrefix(c, "{") || !strings.HasSuffix(c, "}") {
			return false
		}
		for _, name := range strings.Split(strings.Trim(c, "{}"), ",") {
			f := strings.Fields(name)
			if len(f) == 0 {
				continue
			}
			if !safeCryptoNames[f[0]] {
				return false
			}
		}
	}
	return true
}
