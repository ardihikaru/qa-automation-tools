package knowledge

// Catalog editing of synced stories and test cases (docs/designs/KNOWLEDGE_AUTHORING.md): one story
// bullet or one test case row of an epic file (docs/test-catalog/**) rewritten in place, then the
// round-trip gate: the parser must read back exactly the requested entity, every other entity
// unchanged, and no new Problem. The job around it is the catalog_edit job (CATALOG_EDITING.md).

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Story and test case edit kinds.
const (
	EditStoryUpdate    = "story_update"
	EditTestCaseUpdate = "test_case_update"
)

// StoryFields are the hand-written parts of a story bullet.
type StoryFields struct {
	Text         string   `json:"text"`
	FeatureCodes []string `json:"feature_codes"`
}

// CaseFields are the cells of a test case row (the checkbox follows the status).
type CaseFields struct {
	StoryCode      string   `json:"story_code"`
	Scenario       string   `json:"scenario"`
	Polarity       string   `json:"polarity"`
	Level          string   `json:"level"`
	Priority       string   `json:"priority"`
	Status         string   `json:"status"`
	SpecPaths      []string `json:"spec_paths"`
	ReasonCategory string   `json:"reason_category"`
	ReasonDetail   string   `json:"reason_detail"`
}

func (f *StoryFields) validate() error {
	t := strings.TrimSpace(f.Text)
	if t == "" || len(t) > maxText {
		return gatef("story text is required (at most %d bytes)", maxText)
	}
	for _, c := range f.FeatureCodes {
		if !featureRe.MatchString(c) {
			return gatef("feature %q is not a feature code such as A01.02", c)
		}
	}
	return nil
}

func (f *CaseFields) validate() error {
	b := TestCaseBody{Scenario: f.Scenario, Polarity: f.Polarity, Level: f.Level, Priority: f.Priority, Status: f.Status,
		SpecPaths: f.SpecPaths, ReasonCategory: f.ReasonCategory, ReasonDetail: f.ReasonDetail}
	if err := validateCase(&b); err != nil {
		return gatef("%s", err.Error())
	}
	if !storyIDRe.MatchString(f.StoryCode) {
		return gatef("story_code must be a story code such as US-ABC-01")
	}
	if b.Status == "automated" && (f.ReasonCategory != "" || strings.TrimSpace(f.ReasonDetail) != "") {
		return gatef("an automated case has no reason")
	}
	if utf8.RuneCountInString(f.ReasonCategory) > 30 {
		return gatef("reason_category is at most 30 characters")
	}
	return nil
}

func (f StoryFields) asMap() map[string]string {
	return map[string]string{"text": f.Text, "feature_codes": strings.Join(f.FeatureCodes, ", ")}
}

func (f CaseFields) asMap() map[string]string {
	return map[string]string{"story_code": f.StoryCode, "scenario": f.Scenario, "polarity": f.Polarity, "level": f.Level, "priority": f.Priority,
		"status": f.Status, "spec_paths": strings.Join(f.SpecPaths, ", "), "reason_category": f.ReasonCategory, "reason_detail": f.ReasonDetail}
}

// storyMid renders the "(links)" or "(unmapped: …)" part of a story bullet written in file.
func storyMid(file string, codes []string, features map[string]Feature, unmapped string) (string, []string, error) {
	if len(codes) == 0 {
		if unmapped == "" {
			unmapped = unmappedDraftReason
		}
		return "(unmapped: " + unmapped + ")", []string{}, nil
	}
	var links, kept []string
	seen := map[string]bool{}
	for _, fc := range codes {
		if seen[fc] {
			continue
		}
		seen[fc] = true
		f, ok := features[fc]
		if !ok {
			return "", nil, gatef("feature %s is not in the catalog", fc)
		}
		rel, err := filepath.Rel(filepath.Dir(file), f.SourceFile)
		if err != nil {
			return "", nil, gatef("no relative link to %s: %v", f.SourceFile, err)
		}
		anchor := "f-" + strings.ToLower(strings.ReplaceAll(fc, ".", "-"))
		links = append(links, fmt.Sprintf("[%s](%s#%s)", fc, filepath.ToSlash(rel), anchor))
		kept = append(kept, fc)
	}
	return "(" + strings.Join(links, ", ") + ")", kept, nil
}

func sameCodes(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// renderTestCatalogEdit rewrites one story bullet or test case row (story_update, test_case_update).
func renderTestCatalogEdit(files map[string][]byte, e CatalogEdit) (*CatalogEditResult, error) {
	cat := testCatalog{}
	before, probsBefore, err := cat.Parse(files)
	if err != nil {
		return nil, gatef("the catalogue does not parse: %v", err)
	}
	features := map[string]Feature{}
	for _, f := range before.Features {
		features[f.Code] = f
	}
	stories := map[string]Story{}
	for _, s := range before.Stories {
		stories[s.Code] = s
	}
	cases := map[string]TestCase{}
	for _, c := range before.TestCases {
		cases[c.Code] = c
	}

	res := &CatalogEditResult{Code: e.Code}
	var file string
	var line int
	var newLine string
	var want any
	switch e.Kind {
	case EditStoryUpdate:
		s, ok := stories[e.Code]
		if !ok {
			return nil, gatef("story %s is not in the catalogue", e.Code)
		}
		if e.Story == nil {
			return nil, gatef("story fields are required")
		}
		if err := e.Story.validate(); err != nil {
			return nil, err
		}
		file, line = s.SourceFile, s.SourceLine
		res.EntityType = TypeStory
		res.Before = StoryFields{Text: s.Text, FeatureCodes: s.FeatureCodes}.asMap()
		enc, err := EncodeStoryText(e.Story.Text)
		if err != nil || enc == "" {
			return nil, gatef("story %s, field text: cannot be written (%v)", e.Code, err)
		}
		lines := splitLines(files[file])
		sm := storyLineRe.FindStringSubmatch(lines[line-1])
		if sm == nil || sm[1] != e.Code {
			return nil, gatef("story %s is not at %s:%d", e.Code, file, line)
		}
		mid := strings.TrimSpace(sm[2])
		ws := Story{Code: s.Code, EpicCode: s.EpicCode, Text: canonDraftText(e.Story.Text), UnmappedReason: s.UnmappedReason, FeatureCodes: s.FeatureCodes, SourceFile: file}
		if !sameCodes(e.Story.FeatureCodes, s.FeatureCodes) {
			m, kept, err := storyMid(file, e.Story.FeatureCodes, features, s.UnmappedReason)
			if err != nil {
				return nil, err
			}
			mid, ws.FeatureCodes = m, kept
			ws.UnmappedReason = ""
			if len(kept) == 0 {
				ws.UnmappedReason = strings.TrimSpace(unmappedRe.FindStringSubmatch(m)[1])
			}
		}
		newLine = fmt.Sprintf("- **%s** %s — %s", s.Code, mid, enc)
		if mid == "" {
			newLine = fmt.Sprintf("- **%s** — %s", s.Code, enc)
		}
		want = ws
		res.After = StoryFields{Text: ws.Text, FeatureCodes: ws.FeatureCodes}.asMap()
	case EditTestCaseUpdate:
		c, ok := cases[e.Code]
		if !ok {
			return nil, gatef("test case %s is not in the catalogue", e.Code)
		}
		if e.Case == nil {
			return nil, gatef("test case fields are required")
		}
		f := *e.Case
		if err := f.validate(); err != nil {
			return nil, err
		}
		st, ok := stories[f.StoryCode]
		if !ok {
			return nil, gatef("story %s is not in the catalogue", f.StoryCode)
		}
		if st.SourceFile != c.SourceFile {
			return nil, gatef("story %s is in another epic file; a case can only name a story of its own epic", f.StoryCode)
		}
		file, line = c.SourceFile, c.SourceLine
		res.EntityType = TypeTestCase
		res.Before = CaseFields{StoryCode: c.StoryCode, Scenario: c.Scenario, Polarity: c.Polarity, Level: c.Level, Priority: c.Priority, Status: c.Status,
			SpecPaths: c.SpecPaths, ReasonCategory: c.ReasonCategory, ReasonDetail: c.ReasonDetail}.asMap()
		cell := func(field, v string) (string, error) {
			s, err := EncodeCell(v)
			if err != nil {
				return "", gatef("test case %s, field %s: %v", e.Code, field, err)
			}
			return s, nil
		}
		scenario, err := cell("scenario", f.Scenario)
		if err != nil {
			return nil, err
		}
		var specs []string
		wt := TestCase{Code: c.Code, EpicCode: c.EpicCode, StoryCode: f.StoryCode, Scenario: canonDraftText(f.Scenario), Polarity: f.Polarity, Level: f.Level,
			Priority: f.Priority, Status: f.Status, Automated: f.Status == "automated", SpecPaths: []string{}, SourceFile: file}
		for _, p := range f.SpecPaths {
			p = strings.TrimSpace(p)
			if p == "" || strings.Contains(p, "`") {
				return nil, gatef("test case %s, field spec_paths: %q cannot be written as a code span", e.Code, p)
			}
			specs = append(specs, "`"+p+"`")
			wt.SpecPaths = append(wt.SpecPaths, p)
		}
		spec, err := cell("spec_paths", strings.Join(specs, ", "))
		if err != nil {
			return nil, err
		}
		reasonRaw := ""
		if f.ReasonCategory != "" {
			reasonRaw = f.ReasonCategory + ":" + strings.TrimSpace(f.ReasonDetail)
			wt.ReasonCategory = f.ReasonCategory
			wt.ReasonDetail = clipRunes(canonDraftText(f.ReasonDetail), 1000)
		}
		reason, err := cell("reason", reasonRaw)
		if err != nil {
			return nil, err
		}
		box := "☐"
		if wt.Automated {
			box = "☑"
		}
		newLine = catalogRow(box, c.Code, f.StoryCode, scenario, f.Polarity, f.Level, f.Priority, f.Status, spec, reason)
		lines := splitLines(files[file])
		if cl := cells(lines[line-1]); len(cl) != 10 || cl[1] != e.Code {
			return nil, gatef("test case %s is not at %s:%d", e.Code, file, line)
		}
		want = wt
		res.After = CaseFields{StoryCode: wt.StoryCode, Scenario: wt.Scenario, Polarity: wt.Polarity, Level: wt.Level, Priority: wt.Priority, Status: wt.Status,
			SpecPaths: wt.SpecPaths, ReasonCategory: wt.ReasonCategory, ReasonDetail: wt.ReasonDetail}.asMap()
	default:
		return nil, gatef("unknown edit kind %q", e.Kind)
	}

	// Replace the line, keeping the file's line ends.
	raw := string(files[file])
	parts := strings.Split(raw, "\n")
	if line < 1 || line > len(parts) {
		return nil, gatef("%s has no line %d", file, line)
	}
	if strings.HasSuffix(parts[line-1], "\r") {
		newLine += "\r"
	}
	if parts[line-1] == newLine {
		return nil, gatef("nothing changes")
	}
	parts[line-1] = newLine
	content := strings.Join(parts, "\n")
	res.File, res.Content = file, []byte(content)

	after := map[string][]byte{}
	for k, v := range files {
		after[k] = v
	}
	after[file] = res.Content
	snap, probsAfter, err := cat.Parse(after)
	if err != nil {
		return nil, gatef("round trip: the new catalog does not parse: %v", err)
	}
	if err := testCatalogEditGate(before, snap, probsBefore, probsAfter, res.EntityType, e.Code, want); err != nil {
		return nil, err
	}
	return res, nil
}

// testCatalogEditGate: no new Problem, every entity but the edited one unchanged, and the edited one
// reads back as want.
func testCatalogEditGate(before, after *Snapshot, pb, pa []Problem, et, code string, want any) error {
	count := func(ps []Problem) map[string]int {
		m := map[string]int{}
		for _, p := range ps {
			m[p.File+"\x00"+p.Msg]++
		}
		return m
	}
	cb, ca := count(pb), count(pa)
	for k, n := range ca {
		if n > cb[k] {
			i := strings.Index(k, "\x00")
			return gatef("round trip: the edit adds a catalog problem (%s: %s)", k[:i], k[i+1:])
		}
	}
	nb, na := normalized(before), normalized(after)
	target := et + "\x00" + code
	if len(na) != len(nb) {
		return gatef("round trip: the edit adds or removes entries")
	}
	for k, v := range nb {
		if k == target {
			continue
		}
		if na[k] != v {
			return gatef("round trip: %s changed too", strings.Replace(k, "\x00", " ", 1))
		}
	}
	if w := jsonNoLine(want); na[target] != w {
		return gatef("round trip: %s %s does not read back as written (wrote %s, parsed %s)", et, code, w, na[target])
	}
	return nil
}
