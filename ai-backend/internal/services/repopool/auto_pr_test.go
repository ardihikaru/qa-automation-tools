package repopool

import (
	"context"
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
