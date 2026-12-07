package caseauto

import (
	"encoding/json"
	"strings"
	"testing"
)

// pwReportJSON builds a Playwright JSON report: specs maps a title to its tests' result statuses
// (one inner slice per tests[] entry).
func pwReportJSON(specs map[string][][]string) []byte {
	var sp []map[string]interface{}
	for title, tests := range specs {
		var ts []map[string]interface{}
		for _, rs := range tests {
			var results []map[string]interface{}
			for _, s := range rs {
				results = append(results, map[string]interface{}{"status": s})
			}
			ts = append(ts, map[string]interface{}{"projectName": "chromium", "results": results})
		}
		sp = append(sp, map[string]interface{}{"title": title, "file": "tests/web/login/TC-APP-001.spec.ts", "line": 4, "tests": ts})
	}
	b, _ := json.Marshal(map[string]interface{}{"suites": []interface{}{map[string]interface{}{"suites": []interface{}{map[string]interface{}{"specs": sp}}}}})
	return b
}

func TestRepeatVerdict(t *testing.T) {
	p3 := []string{"passed", "passed", "passed"}
	cases := []struct {
		name  string
		specs map[string][][]string
		n     int
		pass  bool
		msg   string
	}{
		{"three passes in one entry", map[string][][]string{"TC-APP-001 logs in": {p3}}, 3, true, "passed 3×"},
		{"three entries of one result", map[string][][]string{"TC-APP-001 logs in": {{"passed"}, {"passed"}, {"passed"}}}, 3, true, ""},
		{"two tests both green", map[string][][]string{"TC-APP-001 a": {p3}, "TC-APP-001 b": {p3}}, 3, true, ""},
		{"single run api", map[string][][]string{"TC-APP-001 a": {{"passed"}}}, 1, true, ""},
		{"skip", map[string][][]string{"TC-APP-001 a": {{"skipped", "skipped", "skipped"}}}, 3, false, "skipped"},
		{"flaky retry", map[string][][]string{"TC-APP-001 a": {{"failed", "passed", "passed", "passed"}}}, 3, false, "ran 4 times"},
		{"missing repeat", map[string][][]string{"TC-APP-001 a": {{"passed", "passed"}}}, 3, false, "ran 2 times"},
		{"timeout", map[string][][]string{"TC-APP-001 a": {{"passed", "timedOut", "passed"}}}, 3, false, "timedOut"},
		{"one of two tests fails", map[string][][]string{"TC-APP-001 a": {p3}, "TC-APP-001 b": {{"passed", "failed", "passed"}}}, 3, false, "failed"},
		{"no test with code", map[string][][]string{"TC-APP-002 a": {p3}}, 3, false, "no test titled"},
		{"longer code not claimed", map[string][][]string{"TC-APP-0012 a": {p3}}, 3, false, "no test titled"},
		{"other case ignored", map[string][][]string{"TC-APP-001 a": {p3}, "TC-APP-002 b": {{"failed"}}}, 3, true, ""},
		{"code mid-title not counted", map[string][][]string{"setup for TC-APP-001": {{"failed"}}, "TC-APP-001 a": {p3}}, 3, true, ""},
	}
	for _, c := range cases {
		got := RepeatVerdict(pwReportJSON(c.specs), "TC-APP-001", c.n)
		if got.Pass != c.pass || !strings.Contains(got.Message, c.msg) {
			t.Errorf("%s: pass=%v msg=%q", c.name, got.Pass, got.Message)
		}
	}
	if got := RepeatVerdict(nil, "TC-APP-001", 3); got.Pass || !strings.Contains(got.Message, "no report") {
		t.Errorf("nil report: %+v", got)
	}
	if got := RepeatVerdict([]byte(`{`), "TC-APP-001", 3); got.Pass {
		t.Error("broken report passed")
	}
	// From the executor's case_run result, as VerdictFromResult reads it.
	var rep interface{}
	_ = json.Unmarshal(pwReportJSON(map[string][][]string{"TC-APP-001 a": {{"passed", "passed", "passed"}}}), &rep)
	if got := RepeatVerdictFromResult(map[string]interface{}{"exit_code": 0.0, "report": rep}, "TC-APP-001", 3); !got.Pass || got.Tests != 1 || got.Results["passed"] != 3 {
		t.Errorf("from result: %+v", got)
	}
	if got := RepeatVerdictFromResult(map[string]interface{}{"tail": "boom"}, "TC-APP-001", 3); got.Pass || !strings.Contains(got.Message, "boom") {
		t.Errorf("no report: %+v", got)
	}
}
