package api

import (
	"errors"
	"fmt"
	"testing"

	"github.com/qa-automation/ai-backend/internal/services/caseauto"
	"github.com/qa-automation/ai-backend/internal/services/repopool"
)

// CASE_AUTO_PR.md §3.2: the repo pool's pull request errors reach caseauto as its own sentinels.
func TestPRHostErr(t *testing.T) {
	if prHostErr(nil) != nil {
		t.Fatal("nil became an error")
	}
	if err := prHostErr(fmt.Errorf("%w: gh edit", repopool.ErrEditAfterReady)); !errors.Is(err, caseauto.ErrEditAfterReady) {
		t.Errorf("edit-after-ready lost: %v", err)
	}
	if err := prHostErr(repopool.ErrNotGitHub); !errors.Is(err, caseauto.ErrPRNotSupported) {
		t.Errorf("not-GitHub lost: %v", err)
	}
	other := errors.New("gh: 500")
	if err := prHostErr(other); err != other {
		t.Errorf("other error changed: %v", err)
	}
}
