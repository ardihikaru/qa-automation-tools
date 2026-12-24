package knowledge

import (
	"errors"
	"testing"
)

func TestCleanMermaid(t *testing.T) {
	ok := []string{"", "flowchart TD\n  A[\"Click Save\"] --> B[\"Call the patient\"]\n  B --> C[\"Open the href column; click it\"]", "flowchart TD\n  A[\"start\"] --> B", "```mermaid\ngraph LR\nA-->B\n```"}
	for _, s := range ok {
		if _, err := CleanMermaid(s); err != nil {
			t.Errorf("%q refused: %v", s, err)
		}
	}
	bad := []string{"flowchart TD\nA-->B;click A call x()", "flowchart TD\n  CLICK A href \"http://x\"", "sequenceDiagram\nA->>B: hi", "flowchart TD\nA-->B\nclick A \"http://x\"", "%%{init: {}}%%\nflowchart TD\nA-->B", "flowchart TD\nA[\"<script>x</script>\"]"}
	for _, s := range bad {
		if _, err := CleanMermaid(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestReplaceCodes(t *testing.T) {
	in := "flowchart TD\nA[\"NEW-1\"]-->B[\"NEW-10, TC-OUT-001\"]"
	want := "flowchart TD\nA[\"L-C1\"]-->B[\"NEW-10, TC-OUT-001\"]"
	if got := replaceCodes(in, map[string]string{"NEW-1": "L-C1"}); got != want {
		t.Fatalf("got %q", got)
	}
}

func TestParseAndCheckCompose(t *testing.T) {
	reply := "```json\n" + `{"story_text":"As a clerk I want X so that Y","description":"How it works","flow_mermaid":"flowchart TD\nA[\"a\"]-->B[\"b\"]",
"linked_cases":[{"code":"TC-APPT-001","reason":"booking"},{"code":"TC-FAKE-999","reason":"invented"},{"code":"TC-APPT-001","reason":"dup"}],
"new_cases":[{"scenario":"Given a, when b, then c","polarity":"neg","level":"web","priority":"p1"},{"scenario":"  ","polarity":"+","level":"API","priority":"P0"}]}` + "\n```"
	r, err := parseComposeReply(reply)
	if err != nil {
		t.Fatal(err)
	}
	cands := []composeCandidate{{Code: "TC-APPT-001", StoryCode: "US-APPT-01", Scenario: "s", Status: "automated"}}
	res, err := checkCompose(r, cands, "typed")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.LinkedCases) != 1 || res.LinkedCases[0].StoryCode != "US-APPT-01" {
		t.Fatalf("links = %+v", res.LinkedCases)
	}
	if len(res.NewCases) != 1 {
		t.Fatalf("new cases = %+v", res.NewCases)
	}
	c := res.NewCases[0]
	if c.Ref != "NEW-1" {
		t.Fatalf("ref = %q", c.Ref)
	}
	if c.Polarity != "-" || c.Level != "WEB" || c.Priority != "P1" {
		t.Fatalf("normalized = %+v", c)
	}
	r.FlowMermaid = ""
	var fe *errFlow
	res, err = checkCompose(r, cands, "typed")
	if !errors.As(err, &fe) || res == nil || res.FlowMermaid != "" || len(res.NewCases) != 1 || len(res.Notes) != 1 {
		t.Fatalf("a bad flow alone keeps the rest: %+v %v", res, err)
	}
	if res, err := checkCompose(composeReply{}, cands, "typed"); err == nil || res != nil {
		t.Fatalf("an empty reply must be refused: %+v", res)
	}
	if _, err := parseComposeReply("not json"); err == nil {
		t.Fatal("prose accepted")
	}
}
