package caseauto

// The spec review (CASE_AUTOMATION_AGENT.md §17.3): only a job with a coding policy runs it. After
// the static check is green and before the staging run, an independent conversation judges the
// files the spec role wrote against the policy and the case. The approval is bound to the exact
// content reviewed (filesDigest): a repair changes the digest, so the repaired spec is reviewed
// again before its run, and what publish commits was always approved.

import (
	"context"
	"fmt"
	"strings"
)

// SpecReviewRecord is payload.spec_review: the last spec review. Digest identifies the content of
// the spec role's files it judged; publish and a resume accept only an APPROVED digest.
type SpecReviewRecord struct {
	Status        string    `json:"status"`
	Changes       int       `json:"changes"`
	FindingsCount int       `json:"findings_count"`
	Findings      []Finding `json:"findings,omitempty"`
	Digest        string    `json:"digest"`
}

const specReviewerRules = `You are the independent SPEC REVIEWER. You did not write these files. Judge the spec and its helpers, before they are run, against the CODING POLICY above and the manual test case below.
Answer with EITHER read requests OR exactly one "REVIEW:" line followed by one fenced JSON block, never both, and no files:
- Read requests: lines "NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" (a line range of a clipped file), "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" only, no other text (at most 8 per reply, 4 request replies per turn). <repo> is a key of the manifest's repos (automation, frontend, ...).
- Result:
  {"status":"APPROVED"|"CHANGES_REQUIRED"|"BLOCKED","findings":[{"file":"...","line":0,"policy":"<id or empty>","rule":"...","fix":"..."}],"blocked_reason":"..."}
CHANGES_REQUIRED needs at least one finding with a concrete fix. BLOCKED stops the job for a human (blocked_reason required): use it only when no change of these files can make the case automatable.
Check, besides the policy:
- every expected result of the case is really asserted, on a value the application produced: no assertion that cannot fail, none that only repeats the test's own input, no branch or catch that lets the test pass without asserting;
- the setup matches the case, and everything the test creates is removed again (cleanup.add) even when an assertion fails;
- an API spec gets its client from the host fixture of the service (src/fixtures/api.fixtures.ts, which the spec role may extend by adding lines), not from a client it constructs or signs in itself; only a host without a fixture is an exception;
- a negative case asserts the error's code or type, not only its text or the HTTP status; the tags fit the case and what the test does;
- no unused import, variable or helper, and no copy of a helper, factory or client that already exists (GREP before you say so).
The path and the file name of the case spec are set by the pipeline (one spec file per case, named by its code, whatever the policy says about spec file names): never ask to move, rename, split or merge it.
List EVERY problem in this one review. Ask for changes for a broken [blocker] rule, a correctness problem, or a [should-fix] rule with a clear fix. The spec role can change only the files under review: a problem elsewhere is a note in an APPROVED review with rule "out-of-scope (note)". The static check (typecheck, lint, format) is green already: do not report formatting.
`

// policyFindingNote is added to a reviewer's rules when the job has a policy.
const policyFindingNote = `Each finding also has "policy": the id of the CODING POLICY rule it breaks, exactly as listed above, or "" for a problem no listed rule covers (a correctness problem still counts). Never write an id that is not listed. A broken [blocker] rule in a file you judge is a CHANGES_REQUIRED finding.
`

// specFiles are the files the spec role wrote.
func (v *v2) specFiles() []string {
	var out []string
	for _, f := range v.files {
		if f.Role == RoleSpec {
			out = append(out, f.Path)
		}
	}
	return out
}

func (v *v2) specDigest() string {
	return filesDigest(v.specFiles(), func(p string) ([]byte, error) { return v.m.Repo.ReadFile(v.ws, p) })
}

// specReviewed reports whether the spec role's files, as they are now, have passed the spec review
// (always true for a job without a policy).
func (v *v2) specReviewed() bool {
	return v.policy == nil || (v.specRev != nil && v.specRev.Status == StatusApproved && v.specRev.Digest == v.specDigest())
}

// reviewSpec reviews the spec role's files unless this exact content was approved already. It
// returns the feedback for the spec role ("" = approved). Every CHANGES_REQUIRED counts in
// spec_review_changes; past its limit the job fails with the findings.
func (v *v2) reviewSpec(ctx context.Context) (string, error) {
	if v.specReviewed() {
		return "", nil
	}
	v.specReviews++
	v.reset(ctx, CounterReviewerRefusals)
	rc := v.newConv(RoleSpecReviewer, fmt.Sprintf("%s-%d", RoleSpecReviewer, v.specReviews))
	var sb strings.Builder
	sb.WriteString(specReviewerRules + policyFindingNote)
	fmt.Fprintf(&sb, "\nCASE_CODE: %s\nLEVEL: %s\nSCENARIO:\n%s\n", v.code(), v.job.Case.Level, Clip(v.job.Case.Scenario, 4000))
	if v.job.Case.StoryCode != "" || v.job.Case.StoryText != "" {
		fmt.Fprintf(&sb, "USER STORY %s: %s\n", v.job.Case.StoryCode, Clip(v.job.Case.StoryText, 1500))
	}
	if v.specRev != nil && len(v.specRev.Findings) > 0 {
		sb.WriteString("\nThe previous review of this spec asked for these changes. Check that each one is fixed; ask for something new only when it breaks a [blocker] rule or is a correctness problem:\n" + formatFindings(v.specRev.Findings) + "\n")
	}
	sb.WriteString("\n" + ReadPreface + "\n")
	for _, p := range v.specFiles() {
		b, err := v.m.Repo.ReadFile(v.ws, p)
		if err != nil {
			return "", v.fail(ctx, StepReview, "could not read %s for its review: %v", p, err)
		}
		state := "new file"
		if _, existed := v.original(p); existed {
			state = "existing file, extended by the job"
		}
		fmt.Fprintf(&sb, "\nFILE UNDER REVIEW automation:%s (%s, full):\n```ts\n%s\n```\n", p, state, strings.TrimRight(string(b), "\n"))
	}
	if v.web || v.contract {
		sb.WriteString(v.pageObjectBlock(rc))
	}
	if err := v.open(ctx, rc, StepReview, sb.String()); err != nil {
		return "", err
	}
	digest := v.specDigest()
	rv, err := v.askReview(ctx, rc, "automation:"+v.specPath())
	if err != nil {
		return "", err
	}
	v.specRev = &SpecReviewRecord{Status: rv.Status, Changes: v.counters.SpecReviewChanges, FindingsCount: len(rv.Findings), Findings: rv.Findings, Digest: digest}
	v.set(ctx, "spec_review", v.specRev)
	switch rv.Status {
	case StatusBlocked:
		return "", v.blocked(ctx, RoleSpecReviewer, rv.BlockedReason)
	case StatusApproved:
		v.ev(ctx, "info", StepReview, "the spec was approved")
		return "", nil
	}
	findings := formatFindings(rv.Findings)
	v.ev(ctx, "warn", StepReview, PrefixReviewChanges+findings)
	if err := v.inc(ctx, StepReview, CounterSpecReviewChanges, findings); err != nil {
		return "", err
	}
	v.specRev.Changes = v.counters.SpecReviewChanges
	v.set(ctx, "spec_review", v.specRev)
	return "The independent spec reviewer asked for changes (CHANGES_REQUIRED):\n" + findings +
		"\n\nFix them. Return the complete corrected files in the required format.", nil
}

// askReview runs a reviewer conversation until it answers with a REVIEW: a refused reply goes
// back once (reviewer_refusals), and the policy ids of the findings are checked against the index.
func (v *v2) askReview(ctx context.Context, rc *roleConv, example string) (*Review, error) {
	for {
		rr, refusal, err := v.turn(ctx, rc, StepReview)
		if err != nil {
			return nil, err
		}
		if refusal != "" {
			v.ev(ctx, "warn", StepReview, PrefixRefusedEvent+refusal)
			if err := v.inc(ctx, StepReview, CounterReviewerRefusals, ""); err != nil {
				return nil, err
			}
			rc.add("user", refusalMsg(refusal, `Answer with read requests ("NEED: <repo>:<path>" lines only, e.g. "NEED: `+example+`") OR exactly one REVIEW block.`), "refusal")
			continue
		}
		if unknown := v.policy.CheckFindings(rr.Review.Findings); len(unknown) > 0 {
			v.ev(ctx, "warn", StepReview, "the review cited policy ids that are not in the coding policy; they were removed: "+strings.Join(unknown, ", "))
		}
		return rr.Review, nil
	}
}
