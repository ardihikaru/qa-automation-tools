package caseauto

import (
	"strings"
	"testing"
)

// TestReplyResolverStrayBlockIgnored checks that code quoted in prose no longer refuses a reply.
func TestReplyResolverStrayBlockIgnored(t *testing.T) {
	// A slice reply with a quoted snippet before its HANDOFF is accepted.
	reply := "The page uses:\n```ts\nconst x = 1\n```\n" + jsonBlock("HANDOFF", `{"status":"BLOCKED","blocked_reason":"x"}`)
	r, err := ParseRoleReply(RoleSlice, reply, v2Code, "")
	if err != nil || r.Handoff == nil || r.Handoff.Status != StatusBlocked {
		t.Fatalf("stray block refused: %v %+v", err, r)
	}
	// A reviewer reply quoting the offending code before its REVIEW is accepted.
	reply = "Line 3 does:\n```ts\npage.locator('#save')\n```\n" + jsonBlock("REVIEW", `{"status":"CHANGES_REQUIRED","findings":[{"file":"a.ts","line":3,"rule":"5.5","fix":"getByRole"}]}`)
	r, err = ParseRoleReply(RoleReviewer, reply, v2Code, "")
	if err != nil || r.Review == nil || len(r.Review.Findings) != 1 {
		t.Fatalf("reviewer stray block refused: %v %+v", err, r)
	}
	// No salvage note is needed when the marked block is present.
	if len(r.Notes) != 0 {
		t.Fatalf("unexpected notes: %v", r.Notes)
	}
}

// TestReplyResolverDecoratedMarkers checks the Markdown variants of marker lines.
func TestReplyResolverDecoratedMarkers(t *testing.T) {
	review := `{"status":"APPROVED","findings":[]}`
	// Each variant must be read as a REVIEW block and leave a normalisation note.
	for name, reply := range map[string]string{
		"bold":         "**REVIEW:**\n```json\n" + review + "\n```\n",
		"heading":      "### REVIEW:\n```json\n" + review + "\n```\n",
		"inline code":  "`REVIEW:`\n```json\n" + review + "\n```\n",
		"same-line":    "REVIEW: ```json\n" + review + "\n```\n",
		"bold+fence":   "**REVIEW:** ```json\n" + review + "\n```\n",
		"quote prefix": "> REVIEW:\n```json\n" + review + "\n```\n",
	} {
		r, err := ParseRoleReply(RoleReviewer, reply, v2Code, "")
		if err != nil || r.Review == nil || r.Review.Status != StatusApproved {
			t.Errorf("%s: %v %+v", name, err, r)
			continue
		}
		if len(r.Notes) == 0 || !strings.Contains(r.Notes[0], "normalised marker") {
			t.Errorf("%s: missing note: %v", name, r.Notes)
		}
	}
	// A decorated FILE marker keeps its path without the inline-code wrapping.
	reply := "**FILE:** `" + v2Spec + "`\n```ts\nx\n```\n"
	r, err := ParseRoleReply(RoleSpec, reply, v2Code, "")
	if err != nil || r.SpecFile(v2Code).Path != v2Spec {
		t.Fatalf("decorated FILE: %v %+v", err, r)
	}
	// A FILE marker with a fence on the same line is read too.
	reply = "FILE: " + v2Spec + " ```ts\nx\n```\n"
	if r, err = ParseRoleReply(RoleSpec, reply, v2Code, ""); err != nil || r.SpecFile(v2Code).Path != v2Spec {
		t.Fatalf("same-line FILE fence: %v %+v", err, r)
	}
}

// TestReplyResolverProseIsNotMarker checks that a marker word with prose after it stays prose.
func TestReplyResolverProseIsNotMarker(t *testing.T) {
	// "REVIEW: looks fine" is prose, so the reply still has no REVIEW block.
	if _, err := ParseRoleReply(RoleReviewer, "REVIEW: looks fine\n", v2Code, ""); err == nil {
		t.Fatal("prose accepted as a REVIEW")
	}
	// A FILE marker with two tokens is not a path.
	if _, err := ParseRoleReply(RoleSpec, "FILE: a b\n```ts\nx\n```\n", v2Code, ""); err == nil {
		t.Fatal("FILE with two tokens accepted")
	}
	// Marker words inside a FILE body are content, not markers.
	body := "// REVIEW:\nconst s = 'FILE: x.ts'"
	r, err := ParseRoleReply(RoleSpec, fileBlock(v2Spec, body), v2Code, "")
	if err != nil || r.SpecFile(v2Code).Content != body+"\n" {
		t.Fatalf("marker inside a body: %v %+v", err, r)
	}
}

// TestReplyResolverSalvage checks the fallback for a missing marker line.
func TestReplyResolverSalvage(t *testing.T) {
	// A reviewer reply with one unmarked REVIEW-shaped JSON block is salvaged.
	r, err := ParseRoleReply(RoleReviewer, "Result:\n```json\n{\"status\":\"APPROVED\",\"findings\":[]}\n```\n", v2Code, "")
	if err != nil || r.Review == nil || r.Review.Status != StatusApproved {
		t.Fatalf("reviewer salvage: %v %+v", err, r)
	}
	if len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "salvaged") {
		t.Fatalf("salvage note: %v", r.Notes)
	}
	// A code snippet next to the JSON does not block the salvage.
	r, err = ParseRoleReply(RoleReviewer, "```ts\nx()\n```\n```json\n{\"status\":\"APPROVED\",\"findings\":[]}\n```\n", v2Code, "")
	if err != nil || r.Review == nil {
		t.Fatalf("salvage with snippet: %v", err)
	}
	// Slice and spec HANDOFFs are salvaged the same way.
	if r, err = ParseRoleReply(RoleSlice, "```json\n{\"status\":\"BLOCKED\",\"blocked_reason\":\"x\"}\n```\n", v2Code, ""); err != nil || r.Handoff == nil {
		t.Fatalf("slice salvage: %v", err)
	}
	if r, err = ParseRoleReply(RoleSpec, "```json\n{\"status\":\"NEEDS_PAGE_OBJECT\",\"reason\":\"no locator\"}\n```\n", v2Code, ""); err != nil || r.SpecHandoff == nil {
		t.Fatalf("spec salvage: %v", err)
	}
	// Ambiguous or invalid candidates are never guessed.
	bad := map[string]string{
		"two candidates": "```json\n{\"status\":\"APPROVED\",\"findings\":[]}\n```\n```json\n{\"status\":\"APPROVED\",\"findings\":[]}\n```\n",
		"bad status":     "```json\n{\"status\":\"LGTM\"}\n```\n",
		"unknown field":  "```json\n{\"status\":\"APPROVED\",\"score\":1}\n```\n",
		"not json":       "```ts\nx()\n```\n",
	}
	for name, reply := range bad {
		_, err := ParseRoleReply(RoleReviewer, reply, v2Code, "")
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		// The refusal explains that unmarked blocks were ignored.
		if !strings.Contains(err.Error(), "had no REVIEW: line") {
			t.Errorf("%s: no hint in %q", name, err)
		}
	}
	// The spec role never salvages a HANDOFF next to FILE blocks.
	if _, err := ParseRoleReply(RoleSpec, fileBlock("tests/web/app/helpers.ts", "y")+"```json\n{\"status\":\"BLOCKED\",\"blocked_reason\":\"x\"}\n```\n", v2Code, ""); err == nil {
		t.Fatal("spec salvage next to files accepted")
	}
}

// TestReplyResolverReadRequests checks the relaxed read-request classification.
func TestReplyResolverReadRequests(t *testing.T) {
	// Request lines inside a fence, with bullets or emphasis, are all read.
	reply := "I need:\n```\nNEED: automation:src/a.ts\n```\n- **NEED:** `frontend:src/b.tsx`\n1. LIST: automation:src\nGREP: frontend:src foo.*\n"
	k, reqs, err := ClassifyReply(reply)
	if err != nil || k != ReplyRequests || len(reqs) != 4 {
		t.Fatalf("relaxed requests: %v %v %+v", k, err, reqs)
	}
	// Decoration is stripped from the target, and a GREP pattern keeps its trailing star.
	if reqs[1].Target != (RepoPath{"frontend", "src/b.tsx"}) || reqs[3].Pattern != "foo.*" {
		t.Fatalf("parsed: %+v", reqs)
	}
	// A decorated result marker next to requests is still refused.
	if _, _, err := ClassifyReply("NEED: automation:a.ts\n**REVIEW:**\n```json\n{}\n```\n"); err == nil {
		t.Fatal("requests + decorated REVIEW accepted")
	}
}
