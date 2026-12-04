package knowledge

import (
	"strings"
	"testing"
)

const apptFile = "docs/test-catalog/clinic-backend/appointments.md"

func TestRenderStoryUpdate(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	res, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditStoryUpdate, Code: "US-APPT-01",
		Story: &StoryFields{Text: "As a patient I book online.\nNo desk queue.", FeatureCodes: []string{"A02.01"}}})
	if err != nil {
		t.Fatal(err)
	}
	if res.File != apptFile || res.EntityType != TypeStory {
		t.Fatalf("file/type = %s/%s", res.File, res.EntityType)
	}
	if !strings.Contains(string(res.Content), "- **US-APPT-01** ([A02.01](../../modules/A-core.md#f-a02-01)) — As a patient I book online.<br>No desk queue.") {
		t.Fatalf("bullet not rewritten:\n%s", res.Content)
	}
	if res.Before["text"] == res.After["text"] {
		t.Fatal("before/after should differ")
	}

	// Change the feature links.
	res, err = RenderCatalogEdit(files, CatalogEdit{Kind: EditStoryUpdate, Code: "US-APPT-04",
		Story: &StoryFields{Text: "As a nurse I want to change the doctor of an open visit so that the patient is seen today.", FeatureCodes: []string{"A01.07", "A02.02"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Content), "- **US-APPT-04** ([A01.07](../../modules/A-core.md#f-a01-07), [A02.02](../../modules/A-core.md#f-a02-02)) — As a nurse") {
		t.Fatalf("links not rewritten:\n%s", res.Content)
	}

	// Unknown feature and no change are refused.
	if _, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditStoryUpdate, Code: "US-APPT-04", Story: &StoryFields{Text: "x", FeatureCodes: []string{"A09.99"}}}); err == nil {
		t.Fatal("unknown feature accepted")
	}
	if _, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditStoryUpdate, Code: "US-APPT-04",
		Story: &StoryFields{Text: "As a nurse I want to change the doctor of an open visit so that the patient is seen today.", FeatureCodes: []string{"A01.07"}}}); err == nil {
		t.Fatal("a no-op edit was accepted")
	}
}

func TestRenderTestCaseUpdate(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	res, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditTestCaseUpdate, Code: "TC-APPT-002", Case: &CaseFields{
		StoryCode: "US-APPT-02", Scenario: "Given a taken slot | full,\nwhen the patient books it, then it is refused", Polarity: "-", Level: "API", Priority: "P0", Status: "planned"}})
	if err != nil {
		t.Fatal(err)
	}
	want := "| ☐ | TC-APPT-002 | US-APPT-02 | Given a taken slot \\| full,<br>when the patient books it, then it is refused | - | API | P0 | planned | | |"
	if !strings.Contains(string(res.Content), want) {
		t.Fatalf("row not rewritten:\n%s", res.Content)
	}

	// Automated needs a spec; a story of another epic is refused.
	if _, err := RenderCatalogEdit(files, CatalogEdit{Kind: EditTestCaseUpdate, Code: "TC-APPT-002", Case: &CaseFields{
		StoryCode: "US-APPT-01", Scenario: "s", Polarity: "-", Level: "API", Priority: "P1", Status: "automated"}}); err == nil {
		t.Fatal("automated without spec accepted")
	}
	res, err = RenderCatalogEdit(files, CatalogEdit{Kind: EditTestCaseUpdate, Code: "TC-APPT-002", Case: &CaseFields{
		StoryCode: "US-APPT-01", Scenario: "Given a taken slot, when the patient books it, then the booking is refused", Polarity: "-", Level: "API", Priority: "P1",
		Status: "automated", SpecPaths: []string{"tests/api/appointments/taken.spec.ts"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Content), "| ☑ | TC-APPT-002 | US-APPT-01 |") {
		t.Fatal("checkbox not set for automated")
	}
}

func TestCatalogEditRequestValidateStory(t *testing.T) {
	r := CatalogEditRequest{Kind: EditStoryUpdate, Code: "L-ABC", Story: &StoryFields{Text: "x"}}
	if r.Validate() == nil {
		t.Fatal("a draft code must be refused")
	}
	r = CatalogEditRequest{Kind: EditTestCaseUpdate, Code: "TC-APPT-001", Case: &CaseFields{StoryCode: "US-APPT-01", Scenario: "s", Polarity: "+", Level: "API", Priority: "P0", Status: "planned"}}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	if r.EntityType() != TypeTestCase {
		t.Fatal(r.EntityType())
	}
}
