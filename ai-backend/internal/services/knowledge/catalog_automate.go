package knowledge

// The catalog step of the case automation v2 (CASE_AUTOMATION_AGENT.md §7.2 catalog): one case
// row of its epic file under docs/test-catalog/ becomes `automated` with the job's spec, in the
// same branch as the spec. It is the test_case_update renderer and round-trip gate
// (KNOWLEDGE_AUTHORING.md), then AlignCaseTable, then the gate again on the aligned content. No
// LLM is involved: a refusal fails the job.

import "strings"

// AlignCaseTable re-aligns the test case table of content the way prettier does when that table
// was aligned in before (the publish renderer's rule); a hand-written table is left as it is.
func AlignCaseTable(before, content string) string { return alignCaseTable(before, content) }

// RenderCaseAutomated rewrites the row of case code in files (the docs tree: project-relative path
// to bytes) as automated with specPaths, the reason cleared and every other cell kept. The result
// passed the round-trip gate twice: on the rendered row and on the re-aligned table.
func RenderCaseAutomated(files map[string][]byte, code string, specPaths []string) (*CatalogEditResult, error) {
	cat := testCatalog{}
	before, probsBefore, err := cat.Parse(files)
	if err != nil {
		return nil, gatef("the catalogue does not parse: %v", err)
	}
	var tc *TestCase
	for i := range before.TestCases {
		if before.TestCases[i].Code == code {
			tc = &before.TestCases[i]
		}
	}
	if tc == nil {
		return nil, gatef("test case %s is not in the catalogue", code)
	}
	if len(specPaths) == 0 {
		return nil, gatef("an automated case needs at least one spec path")
	}
	res, err := renderTestCatalogEdit(files, CatalogEdit{Kind: EditTestCaseUpdate, Code: code, Case: &CaseFields{
		StoryCode: tc.StoryCode, Scenario: tc.Scenario, Polarity: tc.Polarity, Level: tc.Level, Priority: tc.Priority,
		Status: "automated", SpecPaths: specPaths}})
	if err != nil {
		return nil, err
	}
	aligned := AlignCaseTable(string(files[res.File]), string(res.Content))
	if aligned == string(res.Content) {
		return res, nil
	}
	// The gate again, on the aligned content: it must read back exactly as the rendered one, with
	// no catalog problem the original did not have.
	rendered := map[string][]byte{}
	for k, v := range files {
		rendered[k] = v
	}
	rendered[res.File] = res.Content
	want, _, err := cat.Parse(rendered)
	if err != nil {
		return nil, gatef("round trip: the rendered catalog does not parse: %v", err)
	}
	rendered[res.File] = []byte(aligned)
	got, probsAfter, err := cat.Parse(rendered)
	if err != nil {
		return nil, gatef("round trip: the aligned catalog does not parse: %v", err)
	}
	count := func(ps []Problem) map[string]int {
		m := map[string]int{}
		for _, p := range ps {
			m[p.File+"\x00"+p.Msg]++
		}
		return m
	}
	cb, ca := count(probsBefore), count(probsAfter)
	for k, n := range ca {
		if n > cb[k] {
			i := strings.Index(k, "\x00")
			return nil, gatef("round trip: aligning the table adds a catalog problem (%s: %s)", k[:i], k[i+1:])
		}
	}
	nw, ng := normalized(want), normalized(got)
	if len(nw) != len(ng) {
		return nil, gatef("round trip: aligning the table adds or removes entries")
	}
	for k, v := range nw {
		if ng[k] != v {
			return nil, gatef("round trip: aligning the table changes %s", strings.Replace(k, "\x00", " ", 1))
		}
	}
	res.Content = []byte(aligned)
	return res, nil
}
