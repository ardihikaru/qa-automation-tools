package knowledge

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/qa-automation/ai-backend/internal/testdb"
)

// keepingRepo is a TreeReader over a fixed file map that applies keep, like repopool.ReadTree.
type keepingRepo struct {
	sha   string
	files map[string]string
}

func (k *keepingRepo) read(_ context.Context, _ int, _, _ string, keep func(string) bool, _ int64) (string, map[string][]byte, error) {
	out := map[string][]byte{}
	for p, b := range k.files {
		if keep == nil || keep(p) {
			out[p] = []byte(b)
		}
	}
	return k.sha, out, nil
}

func subdirKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestSubDirReader(t *testing.T) {
	repo := &keepingRepo{sha: "abc", files: map[string]string{
		"automation/docs/modules/A-core.md":       modA,
		"automation/docs/test-catalog/svc/out.md": epic,
		"automation/.claude/agents/x.md":          "---\nname: x\n---\n",
		"automation/src/app.ts":                   "no",
		"docs/modules/root-only.md":               "root catalog is not the project's",
		"automation-other/docs/modules/A-core.md": "a sibling with the same prefix",
		"automation": "a file named like the dir",
		"automation/node_modules/x/docs/AGENTS.md": "dependency",
	}}
	_, files, err := SubDirReader(repo.read, "automation")(context.Background(), 1, "u", "main", KeepForSync, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(subdirKeys(files), ",")
	want := ".claude/agents/x.md,docs/modules/A-core.md,docs/test-catalog/svc/out.md"
	if got != want {
		t.Fatalf("keys = %s\nwant  %s", got, want)
	}
	if string(files["docs/modules/A-core.md"]) != modA {
		t.Fatal("content")
	}
	// The same catalog parses the same as in a repo of its own.
	snapSub, probsSub, err := mustFormat(t).Parse(files)
	if err != nil {
		t.Fatal(err)
	}
	_, flat, _ := repo.read(context.Background(), 0, "", "", nil, 0)
	own := map[string][]byte{"docs/modules/A-core.md": flat["automation/docs/modules/A-core.md"], "docs/test-catalog/svc/out.md": flat["automation/docs/test-catalog/svc/out.md"]}
	snapOwn, probsOwn, err := mustFormat(t).Parse(own)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapSub.TestCases) != len(snapOwn.TestCases) || len(snapSub.Features) != len(snapOwn.Features) || len(probsSub) != len(probsOwn) || len(snapSub.TestCases) != 2 {
		t.Fatalf("sub_dir parse differs: %d/%d cases, %d/%d features", len(snapSub.TestCases), len(snapOwn.TestCases), len(snapSub.Features), len(snapOwn.Features))
	}

	// Empty sub_dir: the reader is unchanged.
	_, all, _ := SubDirReader(repo.read, "")(context.Background(), 1, "u", "main", nil, 1<<20)
	if len(all) != len(repo.files) {
		t.Fatalf("empty sub_dir changed the read: %d", len(all))
	}
}

func mustFormat(t *testing.T) Format {
	t.Helper()
	f, ok := Lookup(TestCatalogFormatName)
	if !ok {
		t.Fatal("format not registered")
	}
	return f
}

func TestLevelsIncludeMOB(t *testing.T) {
	if !contains(Levels, "MOB") || !contains(Enums()["level"], "MOB") {
		t.Fatal("MOB must be a level")
	}
	f := mustFormat(t)
	if f.Version() < 5 {
		t.Fatal("the parser version must move with the MOB level so stored catalogs re-parse")
	}
	mob := "# Out\n- **US-OUT-01** (A01.01) — search\n" +
		"| ☐ | TC-OUT-001 | US-OUT-01 | G1 | + | MOB | P0 | planned | | |\n"
	snap, probs, err := f.Parse(map[string][]byte{"docs/modules/A-core.md": []byte(modA), "docs/test-catalog/svc/out.md": []byte(mob)})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range probs {
		if strings.Contains(p.Msg, "level") {
			t.Fatalf("MOB reported as a problem: %+v", p)
		}
	}
	if len(snap.TestCases) != 1 || snap.TestCases[0].Level != "MOB" {
		t.Fatalf("cases = %+v", snap.TestCases)
	}
}

// A product whose automation project sits in a monorepo's sub_dir syncs the same catalog, and a
// changed sub_dir is never a skipped "unchanged commit".
func TestSyncWithSubDir(t *testing.T) {
	d := testdb.New(t)
	ctx := context.Background()
	pid := setupProduct(t, d, TestCatalogFormatName)
	if _, err := d.Exec(ctx, `UPDATE product_repos SET sub_dir = 'automation' WHERE product_id = ?`, pid); err != nil {
		t.Fatal(err)
	}
	repo := &keepingRepo{sha: "2222222222222222222222222222222222222222", files: map[string]string{
		"automation/docs/modules/A-core.md":       modA,
		"automation/docs/test-catalog/svc/out.md": epic,
		"docs/modules/A-core.md":                  "# Not the catalog\n",
	}}
	s := &Syncer{DB: d, ReadTree: repo.read, syncTimeout: time.Minute, aiTimeout: time.Minute}
	id, err := s.Start(ctx, pid, TriggerManual, "")
	if err != nil {
		t.Fatal(err)
	}
	r := waitSync(t, d, id)
	if r.status != "succeeded" || r.counts.TestCases != 2 || r.counts.Automated != 1 {
		t.Fatalf("sub_dir sync: %+v", r)
	}
	var file, sub string
	if err := d.QueryRow(ctx, `SELECT source_file FROM kb_test_cases WHERE product_id = ? AND code = 'TC-OUT-001'`, pid).Scan(&file); err != nil {
		t.Fatal(err)
	}
	if file != "docs/test-catalog/svc/out.md" {
		t.Fatalf("source_file = %q (must be relative to the automation project)", file)
	}
	if err := d.QueryRow(ctx, `SELECT sub_dir FROM kb_syncs WHERE id = ?`, id).Scan(&sub); err != nil || sub != "automation" {
		t.Fatalf("kb_syncs.sub_dir = %q, %v", sub, err)
	}
	// Same commit on a schedule: skipped. Same commit after sub_dir changed: re-read, not skipped.
	id, _ = s.Start(ctx, pid, TriggerSchedule, "")
	if r = waitSync(t, d, id); r.status != "skipped" {
		t.Fatalf("schedule: %+v", r)
	}
	repo.files["qa/docs/modules/A-core.md"] = modA
	repo.files["qa/docs/test-catalog/svc/out.md"] = epic
	if _, err := d.Exec(ctx, `UPDATE product_repos SET sub_dir = 'qa' WHERE product_id = ?`, pid); err != nil {
		t.Fatal(err)
	}
	id, _ = s.Start(ctx, pid, TriggerSchedule, "")
	if r = waitSync(t, d, id); r.status != "succeeded" {
		t.Fatalf("a changed sub_dir must re-read: %+v", r)
	}
}
