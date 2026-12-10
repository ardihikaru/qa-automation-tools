package repopool

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAutoJobBranch(t *testing.T) {
	b := AutoJobBranch("TC-PATREG-020", time.Date(2026, 12, 5, 9, 4, 5, 0, time.FixedZone("WIB", 7*3600)))
	if b != "qa-auto/tc-patreg-020-20261205020405" {
		t.Fatalf("got %q", b)
	}
	if err := validAutoBranch(b); err != nil {
		t.Fatal(err)
	}
}

func TestPRTargetRefusesBadURLs(t *testing.T) {
	p := &Pool{}
	for _, u := range []string{"", "https://evil.example/o/r/pull/1", "https://github.com/o/r/pull/1 --admin", "--repo=x"} {
		if err := p.ReadyPR(context.Background(), t.TempDir(), u, "t", "b"); err == nil {
			t.Errorf("ReadyPR accepted %q", u)
		}
		if err := p.CommentPR(context.Background(), t.TempDir(), u, "b"); err == nil {
			t.Errorf("CommentPR accepted %q", u)
		}
	}
}

// CASE_AUTO_PR.md §3.2: the ready-signal operations refuse bad URLs and labels before running gh.
func TestReadySignalOpsRefuseBadInput(t *testing.T) {
	p := &Pool{}
	ctx := context.Background()
	for _, u := range []string{"", "https://evil.example/o/r/pull/1", "https://github.com/o/r/pull/1 --admin", "--repo=x"} {
		if err := p.EnsureLabel(ctx, t.TempDir(), u, "qa-auto:ready"); err == nil {
			t.Errorf("EnsureLabel accepted %q", u)
		}
		if err := p.UnlabelPR(ctx, t.TempDir(), u, "qa-auto:ready"); err == nil {
			t.Errorf("UnlabelPR accepted %q", u)
		}
		if err := p.DraftPR(ctx, t.TempDir(), u, "t"); err == nil {
			t.Errorf("DraftPR accepted %q", u)
		}
	}
	if !labelRe.MatchString("qa-auto:ready") {
		t.Error("the ready label is refused")
	}
	for _, bad := range []string{"", "--add", "a\nb", strings.Repeat("a", 51)} {
		if labelRe.MatchString(bad) {
			t.Errorf("label %q accepted", bad)
		}
	}
}
