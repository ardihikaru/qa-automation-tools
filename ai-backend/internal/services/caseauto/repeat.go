package caseauto

// RepeatVerdict: the v2 run verdict over `case_run --repeat-each=<n>` (CASE_AUTOMATION_AGENT.md
// §7.2 run). caseresults.Parse merges results per case and counts a skip or a flaky test as a
// pass, and it does not keep per-attempt statuses, so this reads the same Playwright JSON report
// (the executor's case_run result "report", as VerdictFromResult does) with its own small view.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// RepeatOutcome is the verdict of a repeated run.
type RepeatOutcome struct {
	Pass    bool
	Message string
	Tests   int // distinct tests (title, file, line, project) whose title starts with the code
	// Results counts the attempts per status over those tests (passed, failed, skipped, ...).
	Results map[string]int
}

type rvResult struct {
	Status string `json:"status"` // passed | failed | timedOut | skipped | interrupted
}

type rvTest struct {
	ProjectName string     `json:"projectName"`
	ProjectID   string     `json:"projectId"`
	Results     []rvResult `json:"results"`
}

type rvSpec struct {
	Title string   `json:"title"`
	File  string   `json:"file"`
	Line  int      `json:"line"`
	Tests []rvTest `json:"tests"`
}

type rvSuite struct {
	Specs  []rvSpec  `json:"specs"`
	Suites []rvSuite `json:"suites"`
}

type rvReport struct {
	Suites []rvSuite `json:"suites"`
}

// titleHasCode reports whether a test title starts with the case code as a whole token (so
// TC-X-001 does not claim "TC-X-0012 …").
func titleHasCode(title, code string) bool {
	if !strings.HasPrefix(title, code) {
		return false
	}
	rest := title[len(code):]
	if rest == "" {
		return true
	}
	c := rest[0]
	return !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == '_')
}

// RepeatVerdict passes only if the report holds at least one test whose title starts with code
// and every such test has exactly n results, all with status "passed": a skip, a flaky test
// (a failed attempt then a retry), a timeout, an interruption or a missing repeat all fail.
// A test is (spec title, file, line, project): Playwright may list the repeats of one test as
// one entry with n results or as n entries with one result each; both are summed per test.
func RepeatVerdict(report []byte, code string, n int) RepeatOutcome {
	out := RepeatOutcome{Results: map[string]int{}}
	var rep rvReport
	if len(bytes.TrimSpace(report)) == 0 || bytes.Equal(bytes.TrimSpace(report), []byte("null")) {
		out.Message = "the executor returned no report"
		return out
	}
	if err := json.Unmarshal(report, &rep); err != nil {
		out.Message = "the report could not be read: " + Clip(err.Error(), 200)
		return out
	}
	if n < 1 {
		out.Message = "invalid repeat count"
		return out
	}
	counts := map[string][]string{} // test key -> statuses of its attempts
	var walk func(s rvSuite)
	walk = func(s rvSuite) {
		for _, sp := range s.Specs {
			if !titleHasCode(sp.Title, code) {
				continue
			}
			for _, t := range sp.Tests {
				proj := t.ProjectName
				if proj == "" {
					proj = t.ProjectID
				}
				key := fmt.Sprintf("%s\x00%s\x00%d\x00%s", sp.Title, sp.File, sp.Line, proj)
				if _, ok := counts[key]; !ok {
					counts[key] = []string{}
				}
				for _, r := range t.Results {
					counts[key] = append(counts[key], r.Status)
					out.Results[r.Status]++
				}
			}
		}
		for _, c := range s.Suites {
			walk(c)
		}
	}
	for _, s := range rep.Suites {
		walk(s)
	}
	out.Tests = len(counts)
	if out.Tests == 0 {
		out.Message = fmt.Sprintf("no test titled %s in the report", code)
		return out
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		sts := counts[k]
		title := strings.SplitN(k, "\x00", 2)[0]
		if len(sts) != n {
			out.Message = fmt.Sprintf("%q ran %d times, not %d (a retry, a skip or a missing repeat)", Clip(title, 80), len(sts), n)
			return out
		}
		for _, st := range sts {
			if st != "passed" {
				out.Message = fmt.Sprintf("%q had a %s attempt; all %d must pass", Clip(title, 80), st, n)
				return out
			}
		}
	}
	out.Pass = true
	out.Message = fmt.Sprintf("%s passed %d×", code, n)
	return out
}

// RepeatVerdictFromResult applies RepeatVerdict to the executor's case_run result
// {exit_code, passed, failed, skipped, report, tail}.
func RepeatVerdictFromResult(result map[string]interface{}, code string, n int) RepeatOutcome {
	if result["report"] == nil {
		o := RepeatOutcome{Results: map[string]int{}, Message: "the executor returned no report"}
		if tail, _ := result["tail"].(string); tail != "" {
			o.Message += ": " + Clip(tail, 300)
		}
		return o
	}
	raw, err := json.Marshal(result["report"])
	if err != nil {
		return RepeatOutcome{Results: map[string]int{}, Message: "the report could not be read"}
	}
	return RepeatVerdict(raw, code, n)
}
