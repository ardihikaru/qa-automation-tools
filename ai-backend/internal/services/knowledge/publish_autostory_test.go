package knowledge

import (
	"context"
	"strings"
	"testing"
)

func TestAutoStoryGroup(t *testing.T) {
	key, text := autoStoryGroup("SSMON", "Proposed by GAOS for pr:org/repo#12 (task T-1): https://github.com/org/repo/pull/12")
	if key != "gaos:pr:org/repo#12" || text != "Test cases proposed by GAOS for pr:org/repo#12 (task T-1): https://github.com/org/repo/pull/12" {
		t.Fatalf("gaos: %q %q", key, text)
	}
	key, _ = autoStoryGroup("SSMON", "Proposed by GAOS for taskmgr:ABC: https://github.com/o/r/pull/1 https://github.com/o/r/pull/2")
	if key != "gaos:taskmgr:ABC" {
		t.Fatalf("taskmgr key %q", key)
	}
	key, text = autoStoryGroup("SSMON", "written by hand")
	if key != "manual" || !strings.Contains(text, "SSMON") {
		t.Fatalf("manual: %q %q", key, text)
	}
	a, b := AutoStoryCode(3, "SSMON", "manual"), AutoStoryCode(3, "SSMON", "gaos:x")
	if a == b || !LocalCodeRe.MatchString(a) || a != AutoStoryCode(3, "SSMON", "manual") {
		t.Fatalf("codes %q %q", a, b)
	}
}

func TestAttachAutoStoriesMakesStorylessCasesPublishable(t *testing.T) {
	e := newPubEnv(t, "")
	ctx := context.Background()
	gaos := func(code, bundle string) *TestCaseBody {
		c := tcase(code, "", "scenario "+code, "")
		c.ReasonDetail = "Proposed by GAOS for " + bundle + ": https://github.com/o/r/pull/1"
		return c
	}
	for _, c := range []*TestCaseBody{gaos("L-G1-0", "pr:o/r#1"), gaos("L-G1-1", "pr:o/r#1"), gaos("L-G2-0", "pr:o/r#2"),
		tcase("L-M1", "", "manual no story", ""), tcase("L-K1", "US-OUT-01", "has a story", "")} {
		if _, err := e.s.SaveDraft(ctx, e.pid, TypeTestCase, "", "", c); err != nil {
			t.Fatal(err)
		}
	}
	set, err := e.s.CollectDrafts(ctx, e.pid, "OUT")
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Cases) != 1 || len(set.Blockers) != 4 {
		t.Fatalf("before: %+v", set)
	}
	pv, err := e.s.PreviewPublish(ctx, e.pid, "OUT")
	if err != nil {
		t.Fatal(err)
	}
	if pv.Publishable != 5 || len(pv.AutoStories) != 3 {
		t.Fatalf("preview: %+v", pv)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM kb_stories WHERE product_id = ? AND origin = 'local'`, e.pid); n != 0 {
		t.Fatalf("preview wrote %d stories", n)
	}

	got, err := e.s.AttachAutoStories(ctx, e.pid, "OUT", "")
	if err != nil || len(got) != 3 {
		t.Fatalf("attach: %v %+v", err, got)
	}
	if again, err := e.s.AttachAutoStories(ctx, e.pid, "OUT", ""); err != nil || len(again) != 0 {
		t.Fatalf("second attach: %v %+v", err, again)
	}
	set, err = e.s.CollectDrafts(ctx, e.pid, "OUT")
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Stories) != 3 || len(set.Cases) != 5 || len(set.Blockers) != 0 {
		t.Fatalf("after: %+v", set)
	}
	if n := e.count(t, `SELECT COUNT(DISTINCT story_code) FROM kb_test_cases WHERE product_id = ? AND code IN ('L-G1-0','L-G1-1')`, e.pid); n != 1 {
		t.Fatalf("one bundle split into %d stories", n)
	}

	// The rendered result passes the round-trip gate, with the stories unmapped.
	files := map[string][]byte{"docs/modules/A-core.md": []byte(modA), "docs/test-catalog/svc/out.md": []byte(epic)}
	out, err := RenderDrafts(files, RenderRequest{EpicCode: "OUT", Stories: set.Stories, Cases: set.Cases})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(string(out.Content), "(unmapped: ") {
		t.Fatal("auto story not rendered as unmapped")
	}
}
