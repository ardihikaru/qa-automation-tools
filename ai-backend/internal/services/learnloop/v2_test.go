package learnloop

import (
	"strings"
	"testing"
	"time"
)

// The v2 machine's reviewer findings and new check errors, fixed later in the job, become a
// repair finding with the same fingerprinting as v1's failures.
func TestRepairCandidatesV2Prefixes(t *testing.T) {
	at := time.Unix(1_700_000_000, 0)
	evs := []EventRow{
		{JobID: "j", ProductID: 3, CaseCode: "TC-A-001", Seq: 1, Message: PrefixReviewChanges + "- src/web/app/a.page.ts:4 [naming] use getByRole for the save button", At: at},
		{JobID: "j", ProductID: 3, CaseCode: "TC-A-001", Seq: 2, Message: PrefixCheckErrors + "src/web/app/a.page.ts: TS2339 Property 'goto' does not exist", At: at},
		{JobID: "j", ProductID: 3, CaseCode: "TC-A-001", Seq: 3, Message: "the spec passed", At: at},
	}
	c := RepairCandidates(evs)
	if len(c) != 1 || !strings.Contains(c[0].Lesson, "use getByRole for the save button") || !strings.Contains(c[0].Lesson, "TS2339 Property 'goto'") {
		t.Fatalf("%+v", c)
	}
	if s, ok := Signature(PrefixCheckErrors + "src/web/app/a.page.ts: TS2339 Property 'goto' does not exist"); !ok || strings.HasPrefix(s, "the check") {
		t.Fatalf("%q %v", s, ok)
	}
}
