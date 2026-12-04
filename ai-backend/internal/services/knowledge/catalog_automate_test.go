package knowledge

import (
	"strings"
	"testing"
)

func TestRenderCaseAutomated(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	res, err := RenderCaseAutomated(files, "TC-APPT-002", []string{"tests/api/rest/appt/TC-APPT-002.spec.ts"})
	if err != nil {
		t.Fatal(err)
	}
	want := "| ☑ | TC-APPT-002 | US-APPT-01 | Given a taken slot, when the patient books it, then the booking is refused | - | API | P1 | automated | `tests/api/rest/appt/TC-APPT-002.spec.ts` | |"
	if res.File != apptFile || !strings.Contains(string(res.Content), want) {
		t.Fatalf("%s:\n%s", res.File, res.Content)
	}
	// A manual-only case loses its reason.
	res, err = RenderCaseAutomated(files, "TC-APPT-006", []string{"tests/api/rest/appt/TC-APPT-006.spec.ts"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(res.Content), "| P2 | automated | `tests/api/rest/appt/TC-APPT-006.spec.ts` | |") {
		t.Fatalf("reason kept:\n%s", res.Content)
	}
	// Refusals: unknown case, no spec, nothing changes.
	if _, err := RenderCaseAutomated(files, "TC-APPT-999", []string{"x.spec.ts"}); err == nil || !IsGateError(err) {
		t.Fatalf("unknown case: %v", err)
	}
	if _, err := RenderCaseAutomated(files, "TC-APPT-002", nil); err == nil {
		t.Fatal("no spec accepted")
	}
	if _, err := RenderCaseAutomated(files, "TC-APPT-001", []string{"tests/api/appointments/book.spec.ts"}); err == nil {
		t.Fatal("a no-op was accepted")
	}
}

func TestRenderCaseAutomatedRealigns(t *testing.T) {
	files := loadFixture(t, "testdata/sample-catalog")
	// Make the table prettier-aligned first, then automate one row: the result stays aligned.
	text := string(files[apptFile])
	aligned := AlignCaseTable("", text)
	if aligned != text {
		t.Fatal("AlignCaseTable must leave a file alone when the table was not aligned before")
	}
	lines := strings.Split(text, "\n")
	at := -1
	for i := 0; i+1 < len(lines); i++ {
		if caseTableHead.MatchString(lines[i]) && tableSepRe.MatchString(lines[i+1]) {
			at = i
			break
		}
	}
	if at < 0 {
		t.Fatal("no case table in the fixture")
	}
	tb, err := readTable(lines, at)
	if err != nil {
		t.Fatal(err)
	}
	lines = splice(lines, tb.start, tb.end, tb.format())
	files[apptFile] = []byte(strings.Join(lines, "\n"))
	res, err := RenderCaseAutomated(files, "TC-APPT-002", []string{"tests/api/rest/appt/TC-APPT-002.spec.ts"})
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Split(string(res.Content), "\n")
	tb2, err := readTable(out, at)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(tb2.format(), "\n") != strings.Join(out[tb2.start:tb2.end], "\n") {
		t.Fatalf("not aligned:\n%s", strings.Join(out[tb2.start:tb2.end], "\n"))
	}
}
