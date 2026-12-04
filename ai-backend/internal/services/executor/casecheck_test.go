package executor

import (
	"reflect"
	"testing"
)

func TestCaseCheckParams(t *testing.T) {
	p, err := CaseCheckParams("/pool/x", []string{CheckFormat, CheckTypecheck, CheckLint}, []string{"src/web/a/a.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p["checks"], []string{"typecheck", "lint", "format"}) || p["repo_dir"] != "/pool/x" {
		t.Fatalf("%+v", p)
	}
	if p, err := CaseCheckParams("/pool/x", []string{CheckTypecheck}, nil); err != nil || len(p["files"].([]string)) != 0 {
		t.Fatalf("whole-project typecheck: %v %+v", err, p)
	}
	if _, err := CaseCheckParams("/pool/x", []string{CheckCatalog}, nil); err != nil {
		t.Fatalf("whole-project catalog: %v", err)
	}
	for name, c := range map[string]struct {
		dir    string
		checks []string
		files  []string
	}{
		"relative dir":       {"pool", []string{CheckTypecheck}, nil},
		"no check":           {"/p", nil, nil},
		"unknown check":      {"/p", []string{"test"}, []string{"a.ts"}},
		"lint without files": {"/p", []string{CheckLint}, nil},
		"two whole checks":   {"/p", []string{CheckTypecheck, CheckCatalog}, nil},
		"dotdot":             {"/p", []string{CheckLint}, []string{"../a.ts"}},
		"absolute file":      {"/p", []string{CheckLint}, []string{"/a.ts"}},
		"too many":           {"/p", []string{CheckLint}, []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q", "r", "s", "t", "u"}},
	} {
		if _, err := CaseCheckParams(c.dir, c.checks, c.files); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestParseCheckResult(t *testing.T) {
	r, err := ParseCheckResult(map[string]interface{}{"exit_code": 1.0, "checks": []interface{}{
		map[string]interface{}{"name": "typecheck", "ok": false, "errors": []interface{}{"src/a.ts(3): TS2322 bad"}, "tail": "t"},
	}})
	if err != nil || r.ExitCode != 1 || len(r.Checks) != 1 || r.Checks[0].Errors[0] != "src/a.ts(3): TS2322 bad" || r.Checks[0].OK {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := ParseCheckResult(map[string]interface{}{"exit_code": 0.0}); err == nil {
		t.Fatal("empty result accepted")
	}
}
