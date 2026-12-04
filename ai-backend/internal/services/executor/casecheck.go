package executor

// case_check (CASE_AUTOMATION_AGENT.md §8): static checks of an automation repo worktree on the
// files a case automation job wrote. Params {repo_dir, checks, files}; result
// {exit_code, checks: [{name, ok, errors, tail}]}. The executor validates the params again.

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"
)

// Run types.
const (
	RunTypeCaseRun   = "case_run"
	RunTypeCaseCheck = "case_check"
)

// The case_check checks, in the order the executor runs them.
const (
	CheckTypecheck = "typecheck"
	CheckLint      = "lint"
	CheckFormat    = "format"
	CheckCatalog   = "catalog"
)

// MaxCheckFiles is the most files one case_check takes.
const MaxCheckFiles = 20

var checkOrder = []string{CheckTypecheck, CheckLint, CheckFormat, CheckCatalog}

// CaseCheckParams builds and validates the params of a case_check run: checks is a non-empty
// subset of the four checks (sent in the executor's order), files 0..20 clean repo-relative paths,
// empty only when checks is exactly [typecheck] or [catalog].
func CaseCheckParams(repoDir string, checks, files []string) (map[string]interface{}, error) {
	if repoDir == "" || !strings.HasPrefix(repoDir, "/") {
		return nil, fmt.Errorf("case_check: repo_dir must be absolute")
	}
	want := map[string]bool{}
	for _, c := range checks {
		ok := false
		for _, k := range checkOrder {
			ok = ok || c == k
		}
		if !ok {
			return nil, fmt.Errorf("case_check: unknown check %q", c)
		}
		want[c] = true
	}
	var ordered []string
	for _, k := range checkOrder {
		if want[k] {
			ordered = append(ordered, k)
		}
	}
	if len(ordered) == 0 {
		return nil, fmt.Errorf("case_check: no check")
	}
	if len(files) > MaxCheckFiles {
		return nil, fmt.Errorf("case_check: at most %d files", MaxCheckFiles)
	}
	for _, f := range files {
		if f == "" || strings.HasPrefix(f, "/") || path.Clean(f) != f || strings.Contains(f, "..") {
			return nil, fmt.Errorf("case_check: invalid file %q", f)
		}
	}
	whole := len(ordered) == 1 && (ordered[0] == CheckTypecheck || ordered[0] == CheckCatalog)
	if len(files) == 0 && !whole {
		return nil, fmt.Errorf("case_check: lint and format need at least one file")
	}
	if files == nil {
		files = []string{}
	}
	return map[string]interface{}{"repo_dir": repoDir, "checks": ordered, "files": files}, nil
}

// CheckOutcome is one check of a case_check result.
type CheckOutcome struct {
	Name   string   `json:"name"`
	OK     bool     `json:"ok"`
	Errors []string `json:"errors"`
	Tail   string   `json:"tail"`
}

// CheckResult is a case_check result.
type CheckResult struct {
	ExitCode int            `json:"exit_code"`
	Checks   []CheckOutcome `json:"checks"`
}

// ParseCheckResult reads a case_check run's result.
func ParseCheckResult(result map[string]interface{}) (CheckResult, error) {
	var out CheckResult
	raw, err := json.Marshal(result)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("case_check: unreadable result: %v", err)
	}
	if len(out.Checks) == 0 {
		return out, fmt.Errorf("case_check: the result has no checks")
	}
	return out, nil
}
