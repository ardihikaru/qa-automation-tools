package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// The production adapter offers the conflict resolution (CASE_AUTO_PR.md §3.4).
var _ caseauto.ConflictResolver = (*poolRepo)(nil)

func TestProjectResolve(t *testing.T) {
	ctx := context.Background()
	echo := func(_ context.Context, files []caseauto.ConflictFile) (map[string][]byte, error) {
		out := map[string][]byte{}
		for _, f := range files {
			out[f.Path] = append(append([]byte(f.Path+"|"), f.Upstream...), f.Job...)
		}
		return out, nil
	}
	in := []repopool.ConflictFile{{Path: "automation/tests/a.ts", Upstream: []byte("u"), Job: []byte("j")}}
	sub := (&poolRepo{repo: &automationRepo{SubDir: "automation"}}).repoPath("")
	got, err := projectResolve(sub, echo)(ctx, in)
	if err != nil || string(got["automation/tests/a.ts"]) != "tests/a.ts|uj" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := projectResolve((&poolRepo{}).repoPath(""), echo)(ctx, in); err != nil || string(got["automation/tests/a.ts"]) != "automation/tests/a.ts|uj" {
		t.Fatalf("repo root: %q %v", got, err)
	}
	if _, err := projectResolve(sub, echo)(ctx, []repopool.ConflictFile{{Path: "backend/x.go"}}); !errors.Is(err, caseauto.ErrConflictUnresolvable) {
		t.Fatalf("a file outside the project: %v", err)
	}
}

func TestConflictErr(t *testing.T) {
	for from, to := range map[error]error{
		repopool.ErrRebaseConflict:       caseauto.ErrRebaseConflict,
		repopool.ErrConflictUnresolvable: caseauto.ErrConflictUnresolvable,
		repopool.ErrConflictJobLost:      caseauto.ErrConflictJobLost,
	} {
		if got := conflictErr(fmt.Errorf("x: %w", from)); !errors.Is(got, to) {
			t.Errorf("%v is not %v", got, to)
		}
	}
	if other := errors.New("other"); conflictErr(other) != other || conflictErr(nil) != nil {
		t.Error("an unrelated error changed")
	}
}

func TestSpecAutoMergeRefusesResolvedConflict(t *testing.T) {
	m, gh, _ := goodMerger()
	in := amIn(amJob(), amPR, amSHA)
	in.ConflictResolved = true
	if got := m.AutoMerge(context.Background(), in); got != "refused:conflict-resolved" || len(gh.merged) != 0 {
		t.Fatalf("%q merged %v", got, gh.merged)
	}
}
