package caseauto

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CASE_AUTO_PR.md: with Machine.AutoPR every write of the job's files is a checkpoint. The files
// are committed and pushed at once, and the first checkpoint opens a draft pull request; publish
// commits what is left, sets the final title and body and marks the pull request ready.

// PRDrafter is optional on RepoOps. Without it the first checkpoint opens a normal pull request
// and publish leaves its title and body as they were.
type PRDrafter interface {
	OpenDraftPR(ctx context.Context, ws Workspace, title, body string) (string, error)
	ReadyPR(ctx context.Context, ws Workspace, prURL, title, body string) error
	CommentPR(ctx context.Context, ws Workspace, prURL, body string) error
}

// BaseRebaser is optional on RepoOps (CASE_AUTO_PR.md §3.3): before a draft pull request is marked
// ready, the job branch is rebased onto the latest origin/<Workspace.Base> and force-pushed with a
// lease. rewrote reports whether the branch changed; an error keeps the pull request a draft.
type BaseRebaser interface {
	RebaseOnBase(ctx context.Context, ws Workspace) (rewrote bool, err error)
}

// checkpointer is the checkpoint state of one job run (Machine.cp).
type checkpointer struct {
	ws     Workspace
	last   string // fingerprint of the files at the last commit
	n      int    // checkpoints committed
	prURL  string // the pull request the first checkpoint opened
	draft  bool   // prURL was opened as a draft
	pushed bool
}

// BranchFiler is optional on RepoOps: the files (project-relative) the job's branch already adds
// over the default branch. Only a job that continues an earlier job's open pull request asks.
type BranchFiler interface {
	BranchAddedFiles(ctx context.Context, ws Workspace) ([]string, error)
}

// BranchModifier is optional on RepoOps: the existing files (project-relative) the reused branch
// changes over the default branch. They stay foreign to the job; the pull request body lists them.
type BranchModifier interface {
	BranchModifiedFiles(ctx context.Context, ws Workspace) ([]string, error)
}

// startCheckpoints sets up the checkpoint state of a new job run. A job that continues an earlier
// job's open pull request (Job.ReusePRURL, CASE_AUTO_PR.md §3.1) starts with that pull request:
// the first checkpoint pushes onto it instead of opening a draft, and publish edits it and marks
// it ready (draft is set so finalPR always refreshes its title and body; marking an already-ready
// pull request ready is a no-op).
func (m *Machine) startCheckpoints(ctx context.Context, job Job, ws Workspace) {
	if !m.AutoPR {
		return
	}
	m.cp = &checkpointer{ws: ws}
	if job.ReusePRURL == "" {
		return
	}
	m.cp.prURL, m.cp.draft = job.ReusePRURL, true
	m.setPayload(ctx, job, "draft_pr_url", job.ReusePRURL)
	m.ev(ctx, job, "info", StepPR, "continuing the open pull request of an earlier job: "+job.ReusePRURL+" (branch "+job.Branch+")")
	m.resetReusedPR(ctx, job, ws, job.ReusePRURL)
}

// fingerprint hashes the paths and current content of rels; a file that cannot be read counts as
// absent.
func (m *Machine) fingerprint(ws Workspace, rels []string) string {
	h := sha256.New()
	for _, rel := range rels {
		h.Write([]byte(rel))
		h.Write([]byte{0})
		if b, err := m.Repo.ReadFile(ws, rel); err == nil {
			h.Write(b)
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// checkpoint commits rels when they changed since the last checkpoint, pushes the branch and,
// when openDraft and no pull request exists yet, opens the draft pull request. commit commits
// rels with the message (v1 Commit, v2 CommitFiles).
func (m *Machine) checkpoint(ctx context.Context, job Job, label string, rels []string, openDraft bool, commit func(msg string) error) error {
	cp := m.cp
	if cp == nil || len(rels) == 0 {
		return nil
	}
	fp := m.fingerprint(cp.ws, rels)
	if fp == cp.last {
		return nil
	}
	n := cp.n + 1
	msg := fmt.Sprintf("test(%s): checkpoint %d (%s)", job.Case.Code, n, label)
	if err := commit(msg); err != nil {
		if !strings.Contains(err.Error(), "nothing to commit") {
			return m.fail(ctx, job, StepPush, "checkpoint %d: commit failed: %v", n, err)
		}
		// The files equal what is committed already (a rewrite with the same bytes).
		cp.last = fp
		return nil
	}
	cp.n, cp.last = n, fp
	if err := m.Repo.Push(ctx, cp.ws); err != nil {
		return m.fail(ctx, job, StepPush, "checkpoint %d: push failed: %v", n, err)
	}
	cp.pushed = true
	m.ev(ctx, job, "info", StepPush, fmt.Sprintf("checkpoint %d (%s): committed and pushed %s", n, label, job.Branch))
	if !openDraft || cp.prURL != "" {
		return nil
	}
	title := m.draftTitle(job)
	body := m.Redact.Redact(fmt.Sprintf("Work in progress: the QA automation tools are generating the automation for **%s** (product %s).\n\n"+
		"Every write of the job is pushed here as a checkpoint commit. The pull request is marked ready, with the run result, once the spec passes; if the job fails, the reason is added as a comment.\n\nJob: %s",
		job.Case.Code, job.ProductName, job.JobURL))
	var url string
	var err error
	if d, ok := m.Repo.(PRDrafter); ok {
		url, err = d.OpenDraftPR(ctx, cp.ws, title, body)
		cp.draft = err == nil
	} else {
		url, err = m.Repo.OpenPR(ctx, cp.ws, title, body)
	}
	if err != nil {
		return m.fail(ctx, job, StepPR, "opening the draft pull request failed: %v", err)
	}
	cp.prURL = url
	// Not pr_url: the orphan resume treats a job with pr_url as completed.
	m.setPayload(ctx, job, "draft_pr_url", url)
	if cp.draft {
		m.setPayload(ctx, job, "pr_state", PRStateDraft)
	}
	m.ev(ctx, job, "info", StepPR, "draft pull request opened: "+url)
	m.labelAssisted(ctx, job, cp.ws, url)
	return nil
}

// finalPR turns the checkpoint pull request into the final one (title, body, ready), or opens it
// when no checkpoint opened one (a job resumed across the switch). ready reports whether the pull
// request is no longer a draft (CASE_AUTO_PR.md §3.2): only then does publish add the ready signals.
// note is set when a conflict with the base was resolved on the way (§3.4); the run result behind
// body is then the one of the merged branch, so body is called after that.
func (m *Machine) finalPR(ctx context.Context, job Job, ws Workspace, title string, body func() string, cj *conflictJob) (url string, ready bool, note *ConflictNote, err error) {
	cp := m.cp
	if cp == nil || cp.prURL == "" {
		m.ev(ctx, job, "info", StepPR, "opening the pull request")
		url, err = m.Repo.OpenPR(ctx, ws, title, body())
		return url, err == nil, nil, err
	}
	d, ok := m.Repo.(PRDrafter)
	if !ok || !cp.draft {
		return cp.prURL, true, nil, nil
	}
	// CASE_AUTO_PR.md §3.3: rebase onto the latest origin/<base> and force-push before ready; a
	// branch that cannot be rebased stays a draft.
	if rb, ok := m.Repo.(BaseRebaser); ok {
		m.ev(ctx, job, "info", StepPR, "rebasing "+job.Branch+" onto origin/"+cp.ws.Base+" before marking the pull request ready")
		rewrote, err := rb.RebaseOnBase(ctx, cp.ws)
		if cr, ok := m.Repo.(ConflictResolver); ok && m.MaxConflictRounds > 0 && errors.Is(err, ErrRebaseConflict) {
			if note, err = m.resolveConflict(ctx, job, cp.ws, cr, cj); err != nil {
				if ctx.Err() != nil {
					return "", false, nil, ctx.Err()
				}
				m.setPayload(ctx, job, "pr_state", PRStateDraft)
				reason := Clip(m.Redact.Redact(err.Error()), 900)
				// Set Complete has its own give-up text (CASE_MANUAL_COMPLETE.md §5.2).
				comment := conflictComment(job, cp.ws, reason)
				if cj.giveUp != nil {
					comment = cj.giveUp(job, cp.ws, reason)
				}
				if err := d.CommentPR(ctx, cp.ws, cp.prURL, m.Redact.Redact(comment)); err != nil {
					m.prWarn(ctx, job, "the conflict could not be commented on the pull request", err)
				}
				return cp.prURL, false, nil, nil
			}
		}
		if err != nil {
			m.ev(ctx, job, "warn", StepPR, "the branch could not be rebased onto origin/"+cp.ws.Base+" ("+Clip(m.Redact.Redact(err.Error()), 300)+"); the pull request stays a draft")
			m.setPayload(ctx, job, "pr_state", PRStateDraft)
			return cp.prURL, false, nil, nil
		}
		if rewrote {
			m.ev(ctx, job, "info", StepPush, "rebased onto origin/"+cp.ws.Base+" and force-pushed "+job.Branch)
		}
	}
	m.ev(ctx, job, "info", StepPR, "marking the pull request ready for review")
	switch err := d.ReadyPR(ctx, cp.ws, cp.prURL, title, withNote(body(), note)); {
	case err == nil:
		return cp.prURL, true, note, nil
	case errors.Is(err, ErrEditAfterReady):
		m.ev(ctx, job, "warn", StepPR, "the pull request is ready but its title and body could not be updated ("+Clip(m.Redact.Redact(err.Error()), 300)+"); its body may still read \"Work in progress\"")
		return cp.prURL, true, note, nil
	default:
		m.ev(ctx, job, "warn", StepPR, "the pull request could not be marked ready ("+Clip(m.Redact.Redact(err.Error()), 300)+"); it stays a draft")
		m.setPayload(ctx, job, "pr_state", PRStateDraft)
		return cp.prURL, false, note, nil
	}
}

// commentFailure adds a failed job's reason to its checkpoint pull request (best effort).
func (m *Machine) commentFailure(job Job, msg string) {
	cp := m.cp
	if cp == nil || cp.prURL == "" {
		return
	}
	d, ok := m.Repo.(PRDrafter)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	body := fmt.Sprintf("The QA automation job failed: %s\n\nThe checkpoints above are what it wrote. Close this pull request, or fix it by hand. Job: %s", msg, job.JobURL)
	if err := d.CommentPR(ctx, cp.ws, cp.prURL, m.Redact.Redact(body)); err != nil {
		m.ev(ctx, job, "warn", StepPR, "the failure could not be commented on the pull request: "+Clip(m.Redact.Redact(err.Error()), 300))
	}
}
