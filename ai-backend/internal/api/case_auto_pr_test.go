package api

import "testing"

func TestJobBranch(t *testing.T) {
	code := "TC-PATREG-020"
	cases := map[string]string{
		"qa-auto/tc-patreg-020-20261205020405": "qa-auto/tc-patreg-020-20261205020405",
		"qa-auto/tc-patreg-020":                "qa-auto/tc-patreg-020", // a job enqueued before CASE_AUTO_PR
		"":                                     "qa-auto/tc-patreg-020",
		"qa-auto/tc-other-001-1":               "qa-auto/tc-patreg-020", // another case's branch
		"main":                                 "qa-auto/tc-patreg-020",
	}
	for in, want := range cases {
		if got := jobBranch(map[string]interface{}{"branch": in}, code); got != want {
			t.Errorf("jobBranch(%q) = %q, want %q", in, got, want)
		}
	}
}
