package caseauto

// The coding policy of a v1 job (machine.go): an update of an existing spec, or a create that was
// enqueued as v1 although the repo has a manifest. v1 has no static check and no reviewer, so the
// policy reaches it through the prompt and the line gates only; the pull request says so.

import (
	"context"
	"fmt"
	"strings"
)

// loadPolicy reads the coding policy named by the worktree's manifest and returns its prompt
// block. No manifest, or one without coding_policy, is "" and leaves the job as it was; a policy
// that is configured but unusable fails the job before any LLM call, as in v2.
func (m *Machine) loadPolicy(ctx context.Context, r *run) (string, error) {
	job := r.job
	raw, err := m.Repo.ReadFile(r.ws, ManifestPath)
	if err != nil {
		return "", nil
	}
	fail := func(format string, a ...interface{}) (string, error) {
		return "", m.fail(ctx, job, StepGenerate, format, a...)
	}
	man, err := ParseManifest(raw)
	if err != nil {
		return fail("%v", err)
	}
	if man.CodingPolicy == "" {
		return "", nil
	}
	if err := man.Check(job.ProductRepos, job.AutomationRepo); err != nil {
		return fail("%v", err)
	}
	rp, err := ParseRepoPath(man.CodingPolicy)
	if err != nil {
		return fail("manifest: coding_policy: %v", err)
	}
	repo, ok := m.Repo.(RepoV2)
	if !ok {
		return fail("cannot read the coding policy %s: the repo adapter has no pinned checkouts", rp)
	}
	co := Checkout{Dir: repo.ProjectDir(r.ws)}
	if rp.Repo != RepoAutomation {
		ro, err := repo.PrepareReadOnly(ctx, job, rp.Repo, man.Repos[rp.Repo], "", "")
		if err != nil {
			return fail("could not pin the %s checkout: %v", rp.Repo, err)
		}
		defer repo.CleanupReadOnly(context.WithoutCancel(ctx), job, map[string]string{rp.Repo: man.Repos[rp.Repo]})
		co = Checkout{Dir: ro.Dir, SHA: ro.SHA}
	} else if hr, ok := m.Repo.(HeadReader); ok {
		co.SHA, _ = hr.HeadSHA(ctx, r.ws)
	}
	data, refusal := NewReadSession(NewReadConfig(man, map[string]Checkout{rp.Repo: co}, nil, m.Redact)).readConfined(rp)
	if refusal != "" {
		return fail("cannot read the coding policy %s: %s", rp, refusal)
	}
	ix, err := ParsePolicyIndex(data)
	if err != nil {
		return fail("the coding policy %s cannot be used: %v", rp, err)
	}
	paths := []string{job.SpecPath}
	if job.UpdateNote == "" {
		lane := LaneForLevel(job.Case.Level)
		if lane == "" && job.Kind == "fullstack" {
			lane = LaneWeb
		}
		paths = policyPaths(policySubjectSpec, GuardScope{Code: job.Case.Code, Lane: lane, Contract: true})
	}
	rec := PolicyRecord{Repo: man.Repos[rp.Repo], Path: rp.Path, SHA: co.SHA, Rules: len(ix.Rules)}
	rules := ix.ForPaths(job.AutomationRepo, paths)
	if len(rules) == 0 {
		return fail("the coding policy has no rule for %s: check the scopes of its index", strings.Join(paths, ", "))
	}
	text, short, err := RenderPolicy(rules, fmt.Sprintf("%s@%.12s", rec.Repo, rec.SHA), MaxPolicyBytes)
	if err != nil {
		return fail("%v", err)
	}
	if len(short) > 0 {
		m.ev(ctx, job, "warn", StepGenerate, "the coding policy shows only the title of these should-fix rules to fit: "+strings.Join(short, ", "))
	}
	r.policy, r.policyRec = ix, rec
	// An example spec does not open the import floor (DB helpers, @config/env): only the spec being
	// updated keeps such an import.
	own := importSet(r.original)
	for imp := range r.opts.AllowedImports {
		if _, denied := ImportDenied(imp, ""); denied && !own[imp] {
			delete(r.opts.AllowedImports, imp)
		}
	}
	m.setPayload(ctx, job, "coding_policy", rec)
	m.ev(ctx, job, "info", StepGenerate, fmt.Sprintf("coding policy: %d active rule(s) of %s at %.12s", rec.Rules, rp, rec.SHA))
	return "\n" + text + "Where the rules at the top or an example spec differ from the coding policy, the coding policy wins for the lines you add or change; the reply format, the one file and the path stay as they are.\n", nil
}

// checkPolicy applies the policy gates to a v1 reply: only the lines the reply adds or changes in
// an existing spec, every line of a new one.
func (r *run) checkPolicy(f GeneratedFile) error {
	if r.policy == nil {
		return nil
	}
	var old *string
	var existing map[string]bool
	if r.original != "" {
		old, existing = &r.original, importSet(r.original)
	}
	return checkPolicyGates(f.Path, f.Content, checkedLines(old, f.Content), existing, r.policy)
}

// policyNote is the pull request's statement about the coding policy of a v1 job.
func (r *run) policyNote() string {
	if r.policy == nil {
		return ""
	}
	return fmt.Sprintf("Coding policy: %s %s at %s (%d active rules), given to the author and checked by the automatic line gates.\nNot verified: no independent review against the policy, no typecheck, lint or format check ran for this change.\n\n",
		r.policyRec.Repo, r.policyRec.Path, r.policyRec.SHA, r.policyRec.Rules)
}
