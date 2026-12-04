package knowledge

import (
	"context"
	"strings"
	"testing"
	"time"
)

// 2026-12-03 23:30 UTC is 2026-12-04 06:30 WIB: the WIB date differs from the UTC one.
var editNow = time.Date(2026, 12, 3, 23, 30, 0, 0, time.UTC)

func editParse(t *testing.T, files map[string][]byte, r *CatalogEditResult) *Snapshot {
	t.Helper()
	next := map[string][]byte{}
	for k, v := range files {
		next[k] = v
	}
	next[r.File] = r.Content
	s, _, err := testCatalog{}.Parse(next)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func featureOf(s *Snapshot, code string) (Feature, bool) {
	for _, f := range s.Features {
		if f.Code == code {
			return f, true
		}
	}
	return Feature{}, false
}

func TestApplyStatusRuleWIB(t *testing.T) {
	f := FeatureFields{Status: "PROD"}
	ApplyStatusRule(&f, "DEV-DONE", false, editNow)
	if f.StatusAsOf != "2026-12-04" || f.ProdSince != "2026-12" {
		t.Fatalf("to PROD: %+v", f)
	}
	f = FeatureFields{Status: "PROD", StatusAsOf: "2026-01-01", ProdSince: "2025-10"}
	ApplyStatusRule(&f, "PROD", false, editNow)
	if f.StatusAsOf != "2026-01-01" || f.ProdSince != "2025-10" {
		t.Fatalf("unchanged PROD keeps dates: %+v", f)
	}
	ApplyStatusRule(&f, "PROD", true, editNow)
	if f.StatusAsOf != "2026-12-04" {
		t.Fatalf("bump: %+v", f)
	}
	f = FeatureFields{Status: "IN-PROGRESS", StatusAsOf: "2026-01-01", ProdSince: "2025-10"}
	ApplyStatusRule(&f, "PROD", false, editNow)
	if f.StatusAsOf != "" || f.ProdSince != "" {
		t.Fatalf("leaving PROD: %+v", f)
	}
}

func TestCatalogEditFeatureStatus(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	r, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditFeatureStatus, Code: "A01.03", Feature: FeatureFields{Status: "PROD"}, Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	if r.File != "docs/modules/A-core.md" || r.Before["status"] != "DEV-DONE" || r.After["status"] != "PROD" || r.After["status_as_of"] != "2026-12-04" {
		t.Fatalf("result: %+v", r)
	}
	f, _ := featureOf(editParse(t, files, r), "A01.03")
	if f.ReleaseStatus != "PROD" || f.StatusAsOf != "2026-12-04" || f.Name != "Temporary identity for walk-in patients" {
		t.Fatalf("parsed: %+v", f)
	}
	if !strings.Contains(string(r.Content), "🟢 `PROD`") {
		t.Fatal("no emoji")
	}
	// The table is aligned: every row of it has the same display width.
	var widths []int
	for _, l := range strings.Split(string(r.Content), "\n") {
		if strings.HasPrefix(l, `| <a id="f-a01-`) {
			widths = append(widths, strWidth(l))
		}
	}
	for _, w := range widths {
		if w != widths[0] {
			t.Fatalf("rows not aligned: %v", widths)
		}
	}
}

func TestCatalogEditFeatureCreateAndUpdate(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	ff := FeatureFields{Submodule: "Visits", Name: "Print a visit summary", RepoEntry: "clinic-web", Status: "DEV-DONE", Evidence: "GIT:staging"}
	r, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditFeatureCreate, ModuleCode: "A01", Feature: ff, Taken: []string{"A01.09"}, Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != "A01.10" {
		t.Fatalf("code %s (A01.09 is taken)", r.Code)
	}
	snap := editParse(t, files, r)
	f, ok := featureOf(snap, "A01.10")
	if !ok || f.ReleaseStatus != "DEV-DONE" || f.StatusAsOf != "2026-12-04" || !strings.HasPrefix(f.SubmoduleCode, "A01~visits-") {
		t.Fatalf("created: %+v", f)
	}
	files["docs/modules/A-core.md"] = r.Content

	ff.Name = "Print and email a visit summary"
	ff.Notes = "needs SMTP"
	r, err = RenderCatalogEdit(files, CatalogEdit{Kind: EditFeatureUpdate, Code: "A01.10", Feature: ff, Now: editNow.Add(48 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	f, _ = featureOf(editParse(t, files, r), "A01.10")
	if f.Name != "Print and email a visit summary" || f.Notes != "needs SMTP" || f.StatusAsOf != "2026-12-04" {
		t.Fatalf("updated (status unchanged keeps its date): %+v", f)
	}

	ff.Name = "bad | pipe"
	if _, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditFeatureUpdate, Code: "A01.10", Feature: ff, Now: editNow}); !IsGateError(err) {
		t.Fatalf("pipe accepted: %v", err)
	}
}

func TestCatalogEditModulesAndSubmodules(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	r, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditModuleCreate, PartCode: "A", Name: "Telemedicine", Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	snap := editParse(t, files, r)
	found := false
	for _, m := range snap.Modules {
		if m.Code == r.Code && m.Name == "Telemedicine" {
			found = true
		}
	}
	if !found {
		t.Fatalf("module %s not parsed", r.Code)
	}
	files[r.File] = r.Content

	// A first feature in the new module, as a new sub-module.
	r2, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditSubmoduleCreate, ModuleCode: r.Code, Name: "Video Consult",
		Feature: FeatureFields{Name: "Start a video consult", Status: "IN-PROGRESS"}, Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	if r2.EntityType != TypeSubmodule || !strings.HasPrefix(r2.Code, r.Code+"~video-consult-") || r2.After["feature_code"] != r.Code+".01" {
		t.Fatalf("submodule create: %+v", r2)
	}
	files[r2.File] = r2.Content

	r3, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditModuleUpdate, Code: r.Code, Name: "Telehealth", Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	files[r3.File] = r3.Content

	r4, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditSubmoduleUpdate, Code: r2.Code, Name: "Video Visit", Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	snap = editParse(t, files, r4)
	f, _ := featureOf(snap, r.Code+".01")
	if r4.OldCode != r2.Code || f.SubmoduleCode != r4.Code {
		t.Fatalf("rename: %+v feature %+v", r4, f)
	}
	// Renaming "Patient Master" rewrites both spellings (the parser keys sub-modules in lower case).
	var pm string
	for _, s := range snap.Submodules {
		if s.ModuleCode == "A01" && strings.EqualFold(s.Name, "Patient Master") {
			pm = s.Code
		}
	}
	files[r4.File] = r4.Content
	r5, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditSubmoduleUpdate, Code: pm, Name: "Patient Records", Now: editNow})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range editParse(t, files, r5).Features {
		if f.SubmoduleCode == r5.Code {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d features moved, want 3", n)
	}
}

func TestTableFormatIsStable(t *testing.T) {
	lines := []string{
		"| ID | Status | Notes |",
		"| --- | --- | ---: |",
		"| A01.01 | 🟢 `PROD` | x |",
		"| A01.02 | ⚪ `NOT-STARTED` | longer note |",
	}
	tb, err := readTable(lines, 0)
	if err != nil {
		t.Fatal(err)
	}
	once := tb.format()
	tb2, _ := readTable(once, 0)
	if twice := tb2.format(); strings.Join(once, "\n") != strings.Join(twice, "\n") {
		t.Fatalf("not idempotent:\n%s\n%s", strings.Join(once, "\n"), strings.Join(twice, "\n"))
	}
	if once[2] != "| A01.01 | 🟢 `PROD`        |           x |" {
		t.Fatalf("row: %q", once[2])
	}
}

func TestConvertCatalogEditAndStoreOriginals(t *testing.T) {
	e := newPubEnv(t, "claude-haiku-5-5")
	ctx := context.Background()
	e.chat.reply = func(text string, _ int) (string, error) {
		if text == "Cetak ringkasan kunjungan" {
			return jsonReply("id", "Print the visit summary"), nil
		}
		return jsonReply("en", text), nil
	}
	req := &CatalogEditRequest{Kind: EditFeatureUpdate, Code: "A01.01", Lang: LangID,
		Feature: &FeatureFields{Name: "Cetak ringkasan kunjungan", Notes: "GIT:main", Status: "PROD"}}
	orig, err := e.s.ConvertCatalogEdit(ctx, e.pid, req)
	if err != nil {
		t.Fatal(err)
	}
	if req.Feature.Name != "Print the visit summary" || orig["feature.name"] != "Cetak ringkasan kunjungan" || len(orig) != 1 {
		t.Fatalf("converted %+v orig %v", req.Feature, orig)
	}
	row := &CatalogEditRow{Kind: EditFeatureUpdate, EntityType: TypeFeature, EntityCode: "A01.01", Original: orig,
		After: map[string]string{"name": "Print the visit summary"}}
	if err := e.s.StoreEditOriginals(ctx, e.pid, row); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT COUNT(*) FROM kb_translations WHERE product_id = ? AND entity_type = 'feature' AND code = 'A01.01' AND field = 'name' AND lang = 'id' AND state = 'original' AND text = 'Cetak ringkasan kunjungan'`, e.pid); n != 1 {
		t.Fatalf("original stored %d times", n)
	}
	// English typed as English: nothing converted.
	req = &CatalogEditRequest{Kind: EditModuleUpdate, Code: "A01", Name: "Patients", Lang: LangEN}
	if orig, err := e.s.ConvertCatalogEdit(ctx, e.pid, req); err != nil || orig != nil {
		t.Fatalf("en: %v %v", orig, err)
	}
}

func TestCatalogEditConvertsOnlyChangedTextAndPushesBack(t *testing.T) {
	e := newPubEnv(t, "claude-haiku-5-5")
	ctx := context.Background()
	var asked []string
	e.chat.reply = func(text string, n int) (string, error) {
		asked = append(asked, text)
		if text == "catatan uji otomatis dari pengujian end-to-end" {
			if len(asked) == 1 || asked[len(asked)-2] != text {
				return jsonReply("en", text), nil // the live model's mistake: Indonesian taken for English
			}
			return jsonReply("id", "automated test note from end-to-end testing"), nil
		}
		return jsonReply("id", "SHOULD NOT BE CALLED"), nil
	}
	cur, err := e.s.Entity(ctx, e.pid, TypeFeature, "A01.01")
	if err != nil {
		t.Fatal(err)
	}
	name := cur["name"].(string)
	req := &CatalogEditRequest{Kind: EditFeatureUpdate, Code: "A01.01", Lang: LangID,
		Feature: &FeatureFields{Name: name, Notes: "catatan uji otomatis dari pengujian end-to-end", Status: "PROD"}}
	orig, err := e.s.ConvertCatalogEdit(ctx, e.pid, req)
	if err != nil {
		t.Fatal(err)
	}
	if req.Feature.Name != name {
		t.Fatalf("the unchanged name was converted: %q", req.Feature.Name)
	}
	if req.Feature.Notes != "automated test note from end-to-end testing" || orig["feature.notes"] != "catatan uji otomatis dari pengujian end-to-end" || len(orig) != 1 {
		t.Fatalf("notes %q orig %v", req.Feature.Notes, orig)
	}
	if len(asked) != 2 {
		t.Fatalf("model asked %d times (%v), want the notes twice (push-back)", len(asked), asked)
	}
}

func TestSplitRowKeepsEscapedPipesAndShortRowsStayShort(t *testing.T) {
	if got := splitRow(`| a \| b | c\\ | d |`); len(got) != 3 || got[0] != `a \| b` || got[1] != `c\\` {
		t.Fatalf("split %q", got)
	}
	lines := []string{"| A | Bee | C |", "| - | - | - |", "| x | y |"}
	tb, _ := readTable(lines, 0)
	if out := tb.format(); out[2] != "| x   | y   |" {
		t.Fatalf("short row %q", out[2])
	}
}

func TestRenderDraftsAlignsAnAlignedCaseTable(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	file := "docs/test-catalog/clinic-backend/appointments.md"
	req := RenderRequest{EpicCode: "APPT", Cases: []RenderCase{{LocalCode: "L-C1", StoryRef: "US-APPT-01", Scenario: "a | b", Polarity: "+", Level: "API", Priority: "P1", Status: "planned"}}}

	// The fixture's table is hand-written (not aligned): it stays as it is.
	r, err := RenderDrafts(files, req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(r.Content), "| ☐ | TC-APPT-") {
		t.Fatal("an unaligned table was re-aligned")
	}

	// Aligned first (as prettier keeps the real repo), the new row is aligned too.
	lines := strings.Split(string(files[file]), "\n")
	for i := 0; i+1 < len(lines); i++ {
		if caseTableHead.MatchString(lines[i]) && tableSepRe.MatchString(lines[i+1]) {
			tb, _ := readTable(lines, i)
			lines = splice(lines, tb.start, tb.end, tb.format())
			break
		}
	}
	files[file] = []byte(strings.Join(lines, "\n"))
	r, err = RenderDrafts(files, req)
	if err != nil {
		t.Fatal(err)
	}
	var widths []int
	for _, l := range strings.Split(string(r.Content), "\n") {
		if caseRowRe.MatchString(l) || caseTableHead.MatchString(l) {
			widths = append(widths, strWidth(l))
		}
	}
	for _, w := range widths {
		if w != widths[0] {
			t.Fatalf("rows not aligned: %v", widths)
		}
	}
	if !strings.Contains(string(r.Content), `a \| b`) {
		t.Fatal("escaped pipe lost")
	}
}
