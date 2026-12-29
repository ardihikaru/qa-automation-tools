// Package caseauto is the "create automation" state machine of CASE_AUTOMATION.md:
//
//	prepare -> generate -> write -> run -> (repair <= 3) -> approval -> push -> pr -> done
//
// Everything with a side effect is behind an interface (repo, LLM, executor, approvals, events,
// GAOS Inbox) so the machine is unit-tested with fakes. The only LLM path is ai.Service
// (ai-manager, claude-ardi). Every event, log line and LLM-bound text goes through Redactor.
package caseauto

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

// Steps of the event log (job_events.step).
const (
	StepPrepare  = "prepare"
	StepGenerate = "generate"
	StepWrite    = "write"
	StepRun      = "run"
	StepRepair   = "repair"
	StepApproval = "approval"
	StepPush     = "push"
	StepPR       = "pr"
	StepDone     = "done"
)

// Approval statuses (case_approvals.status).
const (
	ApprovalOpen     = "open"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
	ApprovalChanges  = "changes"
	ApprovalExpired  = "expired"
)

// Case is what the LLM is told about the test case.
type Case struct {
	Code      string
	Scenario  string
	StoryCode string
	StoryText string
	Features  []string
	// Level is the catalog level (WEB, E2E, API, ...): v2 takes the web path for WEB and E2E.
	Level string
}

// Job is one create-automation run.
type Job struct {
	ID            string
	ProductID     int
	ProductName   string
	Case          Case
	Branch        string   // qa-auto/<code-lower>
	DefaultBranch string   // the PR base
	AllowedHosts  []string // hosts a literal URL in the spec may use (the staging host)
	JobURL        string   // link to the job page, for the PR body
	GaosProductID string   // "" = the product is not GAOS-integrated: dashboard door only
	Kind          string   // GAOS_RELEASE_B.md §3.2: "be" | "fullstack" | "" (any folder)
	SpecPath      string   // set on resume: the file already written; on an update: the existing spec
	// UpdateNote is set on an update (GAOS mode update): the existing spec at SpecPath is
	// rewritten in place so that it covers this change. "" = a new spec is created.
	UpdateNote string

	// AgentVersion is payload.agent_version (CASE_AUTOMATION_AGENT.md decision 2), decided at
	// enqueue: 2 runs the role-based machine of machine_v2.go, anything else this one.
	AgentVersion int
	// V2 is the v2 payload of a job being resumed (V2StateFromPayload); nil for a new job.
	V2 *V2State
	// ProductRepos are the names of the product's repos that are cloned and verified, and
	// AutomationRepo the name of its automation repo (Manifest.Check).
	ProductRepos   []string
	AutomationRepo string

	// ReusePRURL is the still-open pull request of an earlier job of this case whose branch
	// (Branch) this job continues (CASE_AUTO_PR.md §3.1): no new draft is opened; checkpoints
	// are pushed onto it and publish updates it. "" = a fresh branch and pull request.
	ReusePRURL string
}

// Workspace identifies the prepared worktree to the adapters.
type Workspace struct {
	Dir    string // backend path of the worktree
	Branch string
	Base   string
}

// RepoOps is the git side. The api adapter guards Push and OpenPR with repoWriteAllowed.
type RepoOps interface {
	Prepare(ctx context.Context, job Job) (Workspace, error)
	Open(ctx context.Context, job Job) (Workspace, error)
	ReadFile(ws Workspace, rel string) ([]byte, error)
	ListSpecs(ws Workspace) ([]string, error)
	// ReadLearned returns the learned policy files (.claude/rules/learned-*.md) of the worktree,
	// sorted by path (LEARNING_LOOP.md decision 8).
	ReadLearned(ws Workspace) ([]LearnedFile, error)
	WriteFile(ws Workspace, rel string, data []byte) error
	DiffStat(ctx context.Context, ws Workspace, rel string) (string, error)
	Commit(ctx context.Context, ws Workspace, message, rel string) error
	Push(ctx context.Context, ws Workspace) error
	OpenPR(ctx context.Context, ws Workspace, title, body string) (string, error)
}

// HeadReader is optional on RepoOps: the commit the worktree's HEAD names after the push
// (GAOS_RELEASE_B.md §3.3). A repo without it records no pushed_sha.
type HeadReader interface {
	HeadSHA(ctx context.Context, ws Workspace) (string, error)
}

// AutoMerger decides and performs the pinned auto-merge of an opened spec pull request
// (GAOS_RELEASE_B.md §4). It answers "enabled", "off" or "refused:<token>"; it never fails the job.
type AutoMerger interface {
	AutoMerge(ctx context.Context, in AutoMergeIn) string
}

// AutoMergeIn is everything the auto-merge decision reads (GAOS_RELEASE_B.md §4).
type AutoMergeIn struct {
	Job       Job
	Workspace Workspace
	PRURL     string
	PushedSHA string // "" when HEAD could not be read
	// ApprovalSource is where the approving answer came from (Source*): only a person in the
	// QA tool ("qa-tool:*") may lead to an auto-merge, never an answer relayed by GAOS.
	ApprovalSource string
	// SpecPath and SpecContent are the file and the exact bytes the person approved: the
	// commit must hold that file, those bytes, and nothing else.
	SpecPath    string
	SpecContent string
	// ConflictResolved: a rebase conflict was resolved after the approval (CASE_AUTO_PR.md §3.4),
	// so the commit is not what was approved. Never auto-merged.
	ConflictResolved bool
}

// LLM is satisfied by *ai.Service: the only way this package talks to a model.
type LLM interface {
	ChatMessages(ctx context.Context, messages []models.Message, opts ai.ChatOpts) (string, error)
}

// UpstreamName names the AI upstream behind l for job event text (for example "claude-ardi"), read
// from the live config through the optional Upstream method of *ai.Service, so the text can never
// drift from the setting. It falls back to "the AI" when l does not say (test fakes).
func UpstreamName(l LLM) string {
	if u, ok := l.(interface{ Upstream() string }); ok {
		if n := u.Upstream(); n != "" {
			return n
		}
	}
	return "the AI"
}

// RunRequest asks the executor to run the case's spec in a workspace.
type RunRequest struct {
	Workspace Workspace
	CaseCode  string
	SpecPath  string
	Repair    int
	// RepeatEach is case_run's repeat_each (v2: 1..3); 0 = not sent.
	RepeatEach int
}

// RunResult is the verdict of one run.
type RunResult struct {
	Pass    bool
	Message string
	Tail    string
	Passed  int
	Failed  int
	Skipped int
	// Report is the executor's raw case_run result (v2: RepeatVerdictFromResult); nil = none.
	Report map[string]interface{}
}

// Executor runs a spec (case_run on the worktree). emit forwards the executor's own events.
type Executor interface {
	RunCase(ctx context.Context, req RunRequest, emit func(level, step, msg string)) (RunResult, error)
}

// Approval is one row of case_approvals.
type Approval struct {
	ExternalID  string
	Status      string
	AnsweredBy  string
	Text        string
	GaosCreated bool
	// HISTORY_ANSWER.md: where the answer came from (Source*), who gave it, and when.
	Source     string
	Actor      string
	AnsweredAt *time.Time
}

// Approvals is the approval record shared by the two doors.
type Approvals interface {
	// Open creates the open approval; it is idempotent on externalID.
	Open(ctx context.Context, jobID string, productID int, caseCode, externalID string) error
	Get(ctx context.Context, externalID string) (*Approval, error)
	MarkGaosCreated(ctx context.Context, externalID string) error
	// Answer sets the status only while it is open; it reports whether this call did.
	Answer(ctx context.Context, externalID, status, by, text string) (bool, error)
}

// Events is the job_events sink.
type Events interface {
	Add(ctx context.Context, jobID, level, step, message string) error
}

// State persists facts of the job (payload keys: spec_path, spec_content, report, ...).
type State interface {
	SetPayload(ctx context.Context, jobID, key string, value interface{})
}

// Inbox is the GAOS Inbox client (*gaossync.Syncer).
type Inbox interface {
	CreateInboxItem(ctx context.Context, gaosPID string, req gaossync.InboxCreate) (*gaossync.InboxCreated, error)
	GetInboxItem(ctx context.Context, gaosPID, externalID string) (*gaossync.InboxItem, error)
}

// Outcome is what a finished job produced.
type Outcome struct {
	PRURL    string
	SpecPath string
	Repairs  int
}

// Machine runs create jobs. Zero values of the tuning fields take the defaults of NewMachine.
type Machine struct {
	Repo      RepoOps
	LLM       LLM
	Exec      Executor
	Approvals Approvals
	Events    Events
	State     State
	Inbox     Inbox // nil = no GAOS door
	Redact    *Redactor
	// AutoMerge is nil unless the api adapter wires one (GAOS_RELEASE_B.md §4).
	AutoMerge AutoMerger
	// AutoPR (CASE_AUTO_PR.md): every write is a checkpoint commit pushed at once, the first one
	// opens a draft pull request, and the approval step is skipped: once the spec passes the PR
	// gets its final body and is marked ready; the PR review is the human gate. The answer it
	// records has SourceAutoPR, which the auto-merge refuses (only a qa-tool: answer may auto-merge).
	AutoPR bool
	cp     *checkpointer // AutoPR: the checkpoint state of the current run (checkpoint.go)

	MaxRepairs      int // repair rounds after the first generation (3)
	MaxChangeRounds int // "needs changes" rounds the human may ask (2)
	// MaxConflictRounds is how many replies may go into resolving a rebase conflict before the
	// pull request is marked ready (conflict.go); 0 leaves every conflict to a person.
	MaxConflictRounds int
	Poll              time.Duration // approval record poll (2 s)
	GaosPoll          time.Duration // GAOS Inbox poll fallback (30 s)
	ApprovalTTL       time.Duration // 72 h
	// v2 only (machine_v2.go): the catalog renderer, the case's routes, the per-product queue
	// and its timing (30 s, 72 h), and the per-call byte cap (MaxCallBytes).
	Catalog         CatalogRenderer
	Routes          RouteSource
	Queue           ProductQueue
	ProductWaitPoll time.Duration
	ProductWaitMax  time.Duration
	MaxCall         int
	Now             func() time.Time
	Sleep           func(ctx context.Context, d time.Duration) error
	// onWarn, when set, sees every warn event (step, message) before it is stored; Set Complete
	// keeps the last one as the reason of a failure (CASE_MANUAL_COMPLETE.md §5.3).
	onWarn func(step, msg string)
}

// NewMachine returns a Machine with the production defaults.
func NewMachine(repo RepoOps, llm LLM, exec Executor, ap Approvals, ev Events, st State, inbox Inbox, red *Redactor) *Machine {
	return &Machine{Repo: repo, LLM: llm, Exec: exec, Approvals: ap, Events: ev, State: st, Inbox: inbox, Redact: red,
		MaxRepairs: 3, MaxChangeRounds: 2, MaxConflictRounds: defaultConflictRounds, Poll: 2 * time.Second, GaosPoll: 30 * time.Second, ApprovalTTL: 72 * time.Hour,
		ProductWaitPoll: ProductWaitPoll, ProductWaitMax: ProductWaitMax, MaxCall: MaxCallBytes}
}

func (m *Machine) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Machine) sleep(ctx context.Context, d time.Duration) error {
	if m.Sleep != nil {
		return m.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ev writes one redacted, clipped event. A failing store never stops the job.
func (m *Machine) ev(ctx context.Context, job Job, level, step, msg string) {
	msg = Clip(m.Redact.Redact(msg), 1000)
	if level == "warn" && m.onWarn != nil {
		m.onWarn(step, msg)
	}
	if m.Events == nil {
		return
	}
	if err := m.Events.Add(context.WithoutCancel(ctx), job.ID, level, step, msg); err != nil {
		log.Printf("caseauto: job %s: event not stored: %v", job.ID, err)
	}
}

func (m *Machine) setPayload(ctx context.Context, job Job, key string, v interface{}) {
	if m.State != nil {
		m.State.SetPayload(context.WithoutCancel(ctx), job.ID, key, v)
	}
}

// stepErr is a failure that already has its event.
type stepErr struct{ msg string }

func (e *stepErr) Error() string { return e.msg }

func (m *Machine) fail(ctx context.Context, job Job, step, format string, a ...interface{}) error {
	msg := Clip(m.Redact.Redact(fmt.Sprintf(format, a...)), 900)
	m.ev(ctx, job, "error", step, msg)
	if m.AutoPR {
		m.commentFailure(job, msg)
	}
	return &stepErr{msg: msg}
}

// run is the state of one Run call.
type run struct {
	job    Job
	ws     Workspace
	convo  []models.Message
	file   GeneratedFile
	result RunResult
	opts   ValidateOptions
	runs   int // executor runs so far (the "repair" param)

	policy    *PolicyIndex // nil = the repo names no coding policy (policy_v1.go)
	policyRec PolicyRecord
	original  string // an update: the spec before the job ("" = a new spec)
}

// Run executes the whole machine for a new job: the v2 machine (machine_v2.go) for a job
// enqueued with agent_version 2, else v1.
func (m *Machine) Run(ctx context.Context, job Job) (*Outcome, error) {
	if job.AgentVersion == AgentVersion2 {
		return m.runV2(ctx, job)
	}
	if !CaseCodeRe.MatchString(job.Case.Code) {
		return nil, m.fail(ctx, job, StepPrepare, "invalid case code")
	}
	m.ev(ctx, job, "info", StepPrepare, "preparing the worktree on branch "+job.Branch)
	ws, err := m.Repo.Prepare(ctx, job)
	if err != nil {
		return nil, m.fail(ctx, job, StepPrepare, "could not prepare the worktree: %v", err)
	}
	r := &run{job: job, ws: ws}
	m.startCheckpoints(ctx, job, ws)
	if err := m.initialConvo(ctx, r); err != nil {
		return nil, err
	}
	if err := m.build(ctx, r, StepGenerate); err != nil {
		return nil, err
	}
	return m.finish(ctx, r)
}

// Resume continues a job whose approval was open when the backend restarted: it skips to the
// approval step using the file already written in the worktree.
func (m *Machine) Resume(ctx context.Context, job Job) (*Outcome, error) {
	if job.AgentVersion == AgentVersion2 {
		return m.resumeV2(ctx, job)
	}
	if job.SpecPath == "" || !(PathRe(job.Case.Code).MatchString(job.SpecPath) || job.UpdateNote != "" && UpdatePathOK(job.Case.Code, job.SpecPath)) {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: the job has no valid spec path")
	}
	ws, err := m.Repo.Open(ctx, job)
	if err != nil {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: %v", err)
	}
	data, err := m.Repo.ReadFile(ws, job.SpecPath)
	if err != nil {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: the spec file is gone")
	}
	r := &run{job: job, ws: ws, file: GeneratedFile{Path: job.SpecPath, Content: string(data)}, result: RunResult{Pass: true, Message: "passed before the restart"}}
	if m.AutoPR {
		m.cp = &checkpointer{ws: ws, prURL: job.ReusePRURL, draft: job.ReusePRURL != ""}
	}
	m.ev(ctx, job, "info", StepApproval, "resuming after a backend restart")
	return m.finish(ctx, r)
}

// finish runs approval (and change rounds), then push and PR.
func (m *Machine) finish(ctx context.Context, r *run) (*Outcome, error) {
	job := r.job
	if m.AutoPR {
		m.closeOpenApprovals(ctx, job.ID)
		return m.publish(ctx, r, autoApproval(job.ID))
	}
	for round := 0; ; round++ {
		ext := fmt.Sprintf("qa-%s-pr", job.ID)
		if round > 0 {
			ext = fmt.Sprintf("qa-%s-pr%d", job.ID, round+1)
		}
		ap, err := m.approve(ctx, r, ext)
		if err != nil {
			return nil, err
		}
		switch ap.Status {
		case ApprovalApproved:
			return m.publish(ctx, r, ap)
		case ApprovalRejected:
			return nil, m.fail(ctx, job, StepApproval, "rejected%s", byText(ap))
		case ApprovalExpired:
			return nil, m.fail(ctx, job, StepApproval, "approval expired")
		case ApprovalChanges:
			if round >= m.MaxChangeRounds {
				return nil, m.fail(ctx, job, StepApproval, "changes were requested too many times%s", byText(ap))
			}
			m.ev(ctx, job, "info", StepApproval, "changes requested"+byText(ap))
			if r.convo == nil {
				if err := m.initialConvo(ctx, r); err != nil {
					return nil, err
				}
				r.convo = append(r.convo, models.Message{Role: "assistant", Content: render(r.file), Kind: "reply"})
			}
			r.convo = append(r.convo, models.Message{Role: "user", Kind: "feedback", Content: m.Redact.Redact("A reviewer asked for changes:\n" + Clip(ap.Text, 1000) +
				"\n\nReturn the complete corrected file in the same format.")})
			if err := m.build(ctx, r, StepRepair); err != nil {
				return nil, err
			}
		default:
			return nil, m.fail(ctx, job, StepApproval, "unexpected approval status %q", ap.Status)
		}
	}
}

// autoApproval is the answer AutoPR records in place of a person's.
func autoApproval(jobID string) *Approval {
	return &Approval{ExternalID: fmt.Sprintf("qa-%s-pr", jobID), Status: ApprovalApproved, AnsweredBy: "auto-pr", Source: SourceAutoPR}
}

// closeOpenApprovals answers, as auto PR, any approval of the job still open: a job whose card
// was open when AutoPR was switched on is resumed straight to publish, and its record must not
// stay open. Answer only changes an open row, so this is a no-op for a new job.
func (m *Machine) closeOpenApprovals(ctx context.Context, jobID string) {
	if m.Approvals == nil {
		return
	}
	for round := 0; round <= m.MaxChangeRounds; round++ {
		ext := fmt.Sprintf("qa-%s-pr", jobID)
		if round > 0 {
			ext = fmt.Sprintf("qa-%s-pr%d", jobID, round+1)
		}
		meta := AnswerMeta{By: "system", Source: SourceAutoPR, Actor: "auto-pr"}
		if sa, ok := m.Approvals.(SourcedAnswerer); ok {
			_, _ = sa.AnswerSourced(ctx, ext, ApprovalApproved, meta)
		} else {
			_, _ = m.Approvals.Answer(ctx, ext, ApprovalApproved, meta.By, "")
		}
	}
}

// reviewNote is the PR body's sentence about who looked at the change before the PR existed.
func reviewNote(ap *Approval) string {
	if ap != nil && ap.Source == SourceAutoPR {
		return "Opened automatically after the run passed (auto PR); no person has reviewed it yet. Review it here before merging."
	}
	return "Generated by the QA automation tools; reviewed by a human before this PR was opened."
}

func byText(a *Approval) string {
	s := ""
	if w := a.Who(); w != "" {
		s = " by " + w
	}
	if a.Text != "" {
		s += ": " + Clip(a.Text, 300)
	}
	return s
}

func render(f GeneratedFile) string {
	return "FILE: " + f.Path + "\n```ts\n" + strings.TrimRight(f.Content, "\n") + "\n```"
}

const systemRules = `You write ONE Playwright test file (TypeScript, @playwright/test) that automates a single manual test case of SUT, a hospital information system.
Rules:
- Reply with exactly one line "FILE: <path>" followed by exactly one fenced code block holding the whole file. No other code blocks.
- <path> must be tests/web/<app>/<CASE_CODE>.spec.ts (browser UI; <app> is one of the WEB APP FOLDERS below, never a feature or menu name) or tests/api/rest/<module>/<CASE_CODE>.spec.ts (REST), <module> lower case.
- Every test(...) title must start with the case code, followed by a space and a short description. No test.only/skip/fixme.
- Follow the repo guide and copy the helper imports, fixtures and style of the example specs. Do not invent helpers that the examples do not show.
- Never hard-code URLs, hosts or credentials: use what the examples use (config, fixtures, process.env.NAME for a single named variable). Never print, log or iterate process.env.
- REST specs MUST call the service through one of the repo's client fixtures listed under AVAILABLE FIXTURES (for example the vendor API client), exactly as the example specs do. The raw 'request' fixture has NO base URL in the api projects: never call request.get('/path') or build URLs yourself, and never call a client method the examples or fixture files do not show.\n- To reach a service for which no client method exists (for example a plain GET of a status route), build the URL from the repo's registry: import { restServices } from '@config/targets' and use restServices['<service>'].baseURL with the anonymousContext/request fixtures, exactly as the repo's setup files do. Never import @config/env and never read process.env directly except for one named variable the examples use. If a credential the case needs is not provided by any fixture, still write the best spec against the fixtures and do not invent env variables.\n- No child processes, no eval, no dynamic import or require, no file-system access.
- At most 20 KiB.`

var (
	apiImportRe = regexp.MustCompile(`from '@api/([^']+)'`)
	methodRe    = regexp.MustCompile(`(?m)^ {2}(?:public\s+)?(?:async\s+)?([a-zA-Z_]\w*)\(`)
)

// clientDocs summarises the client classes the fixture files import from @api/*: the head of
// each client file (constructor, base helpers) and its method names. The generator otherwise
// invents methods (vendorApi.serviceStatus) that do not exist. Bounded to ~6 KiB.
func (m *Machine) clientDocs(r *run, fixtureSrc []string) string {
	var out strings.Builder
	seen := map[string]bool{}
	for _, src := range fixtureSrc {
		for _, mm := range apiImportRe.FindAllStringSubmatch(src, -1) {
			rel := mm[1]
			if !strings.HasSuffix(rel, ".client") || seen[rel] || strings.Contains(rel, "..") {
				continue
			}
			seen[rel] = true
			b, err := m.Repo.ReadFile(r.ws, "src/api/"+rel+".ts")
			if err != nil {
				continue
			}
			text := string(b)
			head := text
			if lines := strings.Split(text, "\n"); len(lines) > 60 {
				head = strings.Join(lines[:60], "\n")
			}
			var names []string
			for _, nm := range methodRe.FindAllStringSubmatch(text, -1) {
				if nm[1] != "constructor" {
					names = append(names, nm[1])
				}
			}
			fmt.Fprintf(&out, "// src/api/%s.ts (head)\n%s\n// methods: %s\n\n", rel, Clip(head, 2500), strings.Join(names, ", "))
			if out.Len() > 6000 {
				break
			}
		}
	}
	return Clip(out.String(), 6500)
}

// initialConvo reads the repo guide and two style examples and builds the first prompt.
func (m *Machine) initialConvo(ctx context.Context, r *run) error {
	job := r.job
	var guide string
	if b, err := m.Repo.ReadFile(r.ws, "AGENTS.md"); err == nil {
		if len(b) > GuideClip {
			m.ev(ctx, job, "warn", StepGenerate, fmt.Sprintf("AGENTS.md is %d bytes; only the first %d reach the model", len(b), GuideClip))
		}
		guide = Clip(string(b), GuideClip)
	} else {
		m.ev(ctx, job, "warn", StepGenerate, "no AGENTS.md in the repo; continuing without it")
	}
	specs, err := m.Repo.ListSpecs(r.ws)
	if err != nil {
		return m.fail(ctx, job, StepGenerate, "could not list the repo's specs: %v", err)
	}
	var examples []string
	r.opts = ValidateOptions{Code: job.Case.Code, AllowedHosts: job.AllowedHosts, AllowedImports: map[string]bool{}, Kind: job.Kind, WebApps: WebAppsFromSpecs(specs)}
	var current string // an update: the existing spec, as the default branch holds it
	if job.UpdateNote != "" {
		if !UpdatePathOK(job.Case.Code, job.SpecPath) {
			return m.fail(ctx, job, StepGenerate, "cannot update: the case's spec path %q is not a spec of %s", job.SpecPath, job.Case.Code)
		}
		b, err := m.Repo.ReadFile(r.ws, job.SpecPath)
		if err != nil {
			return m.fail(ctx, job, StepGenerate, "cannot update: %s is not in the repo", job.SpecPath)
		}
		current = Clip(string(b), MaxSpecBytes)
		r.original = string(b)
		// The spec keeps the imports it already has.
		for imp := range importSet(r.original) {
			r.opts.AllowedImports[imp] = true
		}
		r.opts.UpdatePath = job.SpecPath
	}
	for _, p := range pickExamples(specs, job.Case.Code, 2) {
		b, err := m.Repo.ReadFile(r.ws, p)
		if err != nil {
			continue
		}
		src := Clip(string(b), 6000)
		for _, imp := range ImportSpecs(src) {
			if !strings.HasPrefix(imp, ".") {
				r.opts.AllowedImports[imp] = true
			}
		}
		examples = append(examples, "// "+p+"\n"+src)
	}
	if len(examples) == 0 {
		m.ev(ctx, job, "warn", StepGenerate, "the repo has no example specs to copy from")
	}
	// The repo's fixture declarations: the only names a spec may destructure. Without them the
	// generator guesses (e.g. hisVendorBackendMasterDataRest) and the first run dies at load time.
	var fixtureSrc []string
	for _, fp := range []string{"src/fixtures/api.fixtures.ts", "src/fixtures/web.fixtures.ts"} {
		if b, err := m.Repo.ReadFile(r.ws, fp); err == nil {
			fixtureSrc = append(fixtureSrc, string(b))
		}
	}
	r.opts.Fixtures = FixtureNames(fixtureSrc...)
	clientDocs := m.clientDocs(r, fixtureSrc)
	c := job.Case
	var sb strings.Builder
	sb.WriteString(systemRules)
	if len(r.opts.WebApps) > 0 {
		fmt.Fprintf(&sb, "\nWEB APP FOLDERS (Playwright runs web specs only in tests/web/<one of these>/): %s\n", strings.Join(r.opts.WebApps, ", "))
	}
	fmt.Fprintf(&sb, "\n\nCASE_CODE: %s\nSCENARIO:\n%s\n", c.Code, Clip(c.Scenario, 4000))
	if c.StoryCode != "" || c.StoryText != "" {
		fmt.Fprintf(&sb, "USER STORY %s: %s\n", c.StoryCode, Clip(c.StoryText, 1500))
	}
	if len(c.Features) > 0 {
		fmt.Fprintf(&sb, "FEATURES: %s\n", strings.Join(c.Features, ", "))
	}
	if job.UpdateNote != "" {
		fmt.Fprintf(&sb, "\nUPDATE OF AN EXISTING SPEC: This case already has a spec at %s. Update it — return the whole updated file at the same path (FILE: %s) — so that it covers this change:\n%s\n",
			job.SpecPath, job.SpecPath, Clip(job.UpdateNote, 8000))
		sb.WriteString("\nCURRENT FILE " + job.SpecPath + ":\n```ts\n" + strings.TrimRight(current, "\n") + "\n```\n")
	}
	if guide != "" {
		sb.WriteString("\nREPO GUIDE (AGENTS.md):\n" + guide + "\n")
	}
	policy, err := m.loadPolicy(ctx, r)
	if err != nil {
		return err
	}
	sb.WriteString(policy)
	sb.WriteString(m.learnedBlock(ctx, r))
	if len(r.opts.Fixtures) > 0 {
		names := make([]string, 0, len(r.opts.Fixtures))
		for n := range r.opts.Fixtures {
			names = append(names, n)
		}
		sort.Strings(names)
		sb.WriteString("\nAVAILABLE FIXTURES (a test callback may destructure ONLY these, plus page, request, context, browser, baseURL; never invent a fixture or a client that is not shown): " + strings.Join(names, ", ") + "\n")
		for _, src := range fixtureSrc {
			sb.WriteString("\nFIXTURE FILE (clipped):\n```ts\n" + Clip(src, 5000) + "\n```\n")
		}
	}
	if clientDocs != "" {
		sb.WriteString("\nCLIENTS BEHIND THE FIXTURES (these are the ONLY methods that exist; call nothing else):\n" + clientDocs + "\n")
	}
	for _, e := range examples {
		sb.WriteString("\nEXAMPLE SPEC:\n```ts\n" + e + "\n```\n")
	}
	if len(job.AllowedHosts) > 0 {
		sb.WriteString("\nThe only host a literal URL may name is: " + strings.Join(job.AllowedHosts, ", ") + "\n")
	}
	r.convo = []models.Message{{Role: "user", Content: m.Redact.Redact(sb.String()), Kind: "prompt"}}
	return nil
}

// pickExamples prefers specs of the same module (the code's middle token), else the first ones.
func pickExamples(specs []string, code string, n int) []string {
	sorted := append([]string(nil), specs...)
	sort.Strings(sorted)
	tok := strings.ToLower(strings.Split(code, "-")[1])
	var same, rest []string
	for _, s := range sorted {
		if strings.Contains(s, "/"+tok+"/") {
			same = append(same, s)
		} else {
			rest = append(rest, s)
		}
	}
	out := append(same, rest...)
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// build runs the generate/write/run loop until the spec passes or the repair budget is spent.
// first is StepGenerate for a new job or StepRepair after a reviewer asked for changes.
func (m *Machine) build(ctx context.Context, r *run, first string) error {
	job := r.job
	step := first
	for i := 0; ; i++ {
		if i > m.MaxRepairs {
			return m.fail(ctx, job, StepRepair, "the spec still fails after %d repairs: %s", m.MaxRepairs, r.result.Message)
		}
		if i > 0 {
			step = StepRepair
		}
		m.ev(ctx, job, "info", step, fmt.Sprintf("asking %s (%s, round %d)", UpstreamName(m.LLM), step, i+1))
		reply, err := m.LLM.ChatMessages(ctx, r.convo, ai.ChatOpts{Temperature: 0.2, Feature: "case-automation", Caller: "qa-case-automation",
			Conversation: &ai.ConvRef{Kind: ai.ConvJob, Ref: job.ID, ProductID: job.ProductID, Title: job.Case.Code}})
		if err != nil {
			return m.fail(ctx, job, step, "the LLM call failed: %v", err)
		}
		r.convo = append(r.convo, models.Message{Role: "assistant", Content: m.Redact.Redact(reply), Kind: "reply"})
		f, err := ParseReply(reply)
		if err == nil {
			err = Validate(f, r.opts)
		}
		if err == nil {
			err = r.checkPolicy(f)
		}
		if err != nil {
			m.ev(ctx, job, "warn", step, "the reply was refused: "+err.Error())
			r.convo = append(r.convo, models.Message{Role: "user", Kind: "refusal", Content: "Your reply was refused: " + err.Error() + ". Return the complete corrected file in the required format."})
			r.result = RunResult{Message: "invalid reply: " + err.Error()}
			continue
		}
		m.ev(ctx, job, "info", StepWrite, "writing "+f.Path)
		if err := m.Repo.WriteFile(r.ws, f.Path, []byte(f.Content)); err != nil {
			return m.fail(ctx, job, StepWrite, "could not write the spec: %v", err)
		}
		r.file = f
		m.setPayload(ctx, job, "spec_path", f.Path)
		m.setPayload(ctx, job, "spec_content", m.Redact.Redact(f.Content))
		m.setPayload(ctx, job, "spec_paths", []string{f.Path})
		if m.AutoPR {
			path := f.Path
			if err := m.checkpoint(ctx, job, fmt.Sprintf("%s, round %d", step, i+1), []string{path}, true, func(msg string) error {
				return m.Repo.Commit(ctx, r.ws, msg, path)
			}); err != nil {
				return err
			}
		}
		m.ev(ctx, job, "info", StepRun, "running "+f.Path)
		res, err := m.Exec.RunCase(ctx, RunRequest{Workspace: r.ws, CaseCode: job.Case.Code, SpecPath: f.Path, Repair: r.runs}, func(level, st, msg string) {
			if st == "" {
				st = StepRun
			}
			m.ev(ctx, job, level, st, msg)
		})
		r.runs++
		if err != nil {
			return m.fail(ctx, job, StepRun, "the executor run failed: %v", err)
		}
		r.result = res
		m.setPayload(ctx, job, "report", map[string]int{"passed": res.Passed, "failed": res.Failed, "skipped": res.Skipped})
		if res.Pass {
			m.ev(ctx, job, "info", StepRun, "the spec passed")
			return nil
		}
		notPass := "the spec did not pass: " + res.Message
		if x := FailureExcerpt(res.Tail); x != "" {
			notPass += "\n" + x
		}
		m.ev(ctx, job, "warn", StepRun, notPass)
		if why := envFailure(res.Tail); why != "" {
			// A config/environment failure is not the spec's fault: another LLM round cannot fix it.
			return m.fail(ctx, job, StepRun, "the run failed before any test was collected (%s); fix the automation repo's environment (env file on the executor host), then retry", why)
		}
		r.convo = append(r.convo, models.Message{Role: "user", Kind: "run_result", Content: m.Redact.Redact("The spec was run against staging and did not pass: " + res.Message +
			"\nOutput tail:\n" + Clip(res.Tail, 3500) + "\n\nFix the spec. Return the complete corrected file in the required format.")})
	}
}

// envFailure recognises output of a run that died while loading the automation repo's
// configuration (missing/invalid env values), as opposed to a failing test. "" = not one.
func envFailure(tail string) string {
	for _, marker := range []string{"Invalid configuration for TEST_ENV", "Expected values in env/.env.", "Cannot find module", "ERR_MODULE_NOT_FOUND"} {
		if strings.Contains(tail, marker) {
			return marker
		}
	}
	return ""
}

// approve opens the approval, asks GAOS too when integrated, and waits for the first answer.
func (m *Machine) approve(ctx context.Context, r *run, ext string) (*Approval, error) {
	job := r.job
	stat, err := m.Repo.DiffStat(ctx, r.ws, r.file.Path)
	if err != nil {
		stat = "(diff stat unavailable)"
	}
	var inbox Inbox
	if job.GaosProductID != "" && m.Inbox != nil {
		inbox = m.Inbox
	}
	a, err := AwaitApproval(ctx, AwaitDeps{
		HoldChanges: func() bool { return ai.Off(m.LLM) },
		Approvals:   m.Approvals, Inbox: inbox, Poll: m.Poll, GaosPoll: m.GaosPoll, TTL: m.ApprovalTTL,
		Now: m.now, Sleep: m.sleep,
		Event: func(level, msg string) { m.ev(ctx, job, level, StepApproval, msg) },
	}, AwaitRequest{
		JobID: job.ID, ProductID: job.ProductID, CaseCode: job.Case.Code, ExternalID: ext,
		GaosProductID: job.GaosProductID, LogPrefix: "caseauto",
		WaitingMsg: "waiting for approval of " + r.file.Path + "\n" + Clip(stat, 600),
		Item: gaossync.InboxCreate{
			Title:    Clip(m.Redact.Redact(fmt.Sprintf("Approve automation PR for %s", job.Case.Code)), 120),
			Question: Clip(m.Redact.Redact(fmt.Sprintf("QA tools generated and ran an automation spec for %s (%s). Open a pull request on the automation repo?", job.Case.Code, r.result.Message)), 500),
			Context:  Clip(m.Redact.Redact(fmt.Sprintf("Product: %s\nSpec: %s\n%s\nJob: %s", job.ProductName, r.file.Path, stat, job.JobURL)), 1500),
			Options: []gaossync.InboxOption{
				{Label: "Approve", Description: "Commit, push the branch and open the pull request"},
				{Label: "Reject", Description: "Discard the generated spec"},
				{Label: "Needs changes", Description: "Reply with what to change; the spec is regenerated"},
			},
		},
	})
	var af *ApprovalFailure
	if errors.As(err, &af) {
		return nil, m.fail(ctx, job, StepApproval, "%s", af.Msg)
	}
	return a, err
}

// DecisionFromAnswer maps a GAOS Inbox answer (the option label, else the choice) to an approval
// status. ok is false for an answer that is none of the three options.
func DecisionFromAnswer(optionLabel, choice string) (string, bool) {
	for _, s := range []string{optionLabel, choice} {
		l := strings.ToLower(strings.Trim(strings.TrimSpace(s), `"`))
		switch {
		case l == "":
		case strings.Contains(l, "approve"):
			return ApprovalApproved, true
		case strings.Contains(l, "reject"):
			return ApprovalRejected, true
		case strings.Contains(l, "change"):
			return ApprovalChanges, true
		}
	}
	return "", false
}

// specTitle is the short title of the first test in the generated file with the case code
// removed ("the liveness probe answers 200 ..."); "" when the file has none.
func specTitle(content, code string) string {
	for _, t := range testTitleRe.FindAllStringSubmatch(content, -1) {
		title := strings.TrimSpace(strings.TrimPrefix(t[1]+t[2]+t[3], code))
		title = strings.TrimLeft(title, " :-\u00b7")
		if title != "" {
			return title
		}
	}
	return ""
}

// publish commits, pushes and opens the pull request after an approval.
func (m *Machine) publish(ctx context.Context, r *run, ap *Approval) (*Outcome, error) {
	job := r.job
	title := specTitle(r.file.Content, job.Case.Code)
	if title == "" {
		title = firstLine(job.Case.Scenario)
	}
	if title == "" {
		title = job.Case.Code
	}
	title = Clip(m.Redact.Redact(title), 72)
	verb := "automate"
	if job.UpdateNote != "" {
		verb = "update"
	}
	msg := fmt.Sprintf("test(%s): %s %s", job.Case.Code, verb, title)
	// GAOS_RELEASE_B.md §3.3: what an earlier attempt of this job recorded is not this commit.
	m.setPayload(ctx, job, "pushed_sha", "")
	m.setPayload(ctx, job, "auto_merge", "")
	m.ev(ctx, job, "info", StepPush, "approved"+byText(ap)+"; committing and pushing "+job.Branch)
	if m.AutoPR && m.cp != nil {
		path := r.file.Path
		if err := m.checkpoint(ctx, job, "passed", []string{path}, false, func(c string) error {
			return m.Repo.Commit(ctx, r.ws, msg, path)
		}); err != nil {
			return nil, err
		}
	} else {
		if err := m.Repo.Commit(ctx, r.ws, msg, r.file.Path); err != nil {
			return nil, m.fail(ctx, job, StepPush, "commit failed: %v", err)
		}
		if err := m.Repo.Push(ctx, r.ws); err != nil {
			return nil, m.fail(ctx, job, StepPush, "push failed: %v", err)
		}
	}
	// Built when it is needed: a resolved conflict replaces r.result.
	body := func() string {
		return m.Redact.Redact(fmt.Sprintf("Automates **%s** (product %s).\n\n%s\n\nRun on staging: %s (passed %d, failed %d, skipped %d).\nApproved%s.\nJob: %s\n\n%s%s",
			job.Case.Code, job.ProductName, Clip(job.Case.Scenario, 1500), r.result.Message, r.result.Passed, r.result.Failed, r.result.Skipped, byText(ap), job.JobURL, r.policyNote(), reviewNote(ap)))
	}
	url, ready, note, err := m.finalPR(ctx, job, r.ws, readyTitle(msg), body, r.conflictJob(m, msg))
	if err != nil {
		return nil, m.fail(ctx, job, StepPR, "opening the pull request failed: %v", err)
	}
	// The commit a person approved, as pushed: GAOS runs the case after the merge only at this
	// commit, and the auto-merge is pinned to it (GAOS_RELEASE_B.md §3.3). Read after finalPR:
	// its rebase onto the base (CASE_AUTO_PR.md §3.3) may have rewritten and force-pushed HEAD.
	// A value an earlier attempt of the job recorded was cleared before the commit.
	pushed := ""
	if hr, ok := m.Repo.(HeadReader); ok {
		if sha, err := hr.HeadSHA(ctx, r.ws); err == nil && shaRe.MatchString(sha) {
			pushed = sha
			m.setPayload(ctx, job, "pushed_sha", sha)
		}
	}
	if ready {
		m.readySignals(ctx, job, r.ws, url, fmt.Sprintf("Run on staging: %s (passed %d, failed %d, skipped %d).",
			r.result.Message, r.result.Passed, r.result.Failed, r.result.Skipped))
	}
	m.setPayload(ctx, job, "pr_url", url)
	m.ev(ctx, job, "info", StepDone, "pull request opened: "+url)
	if m.AutoMerge != nil {
		src := ""
		if ap != nil {
			src = ap.Source
		}
		outcome := m.AutoMerge.AutoMerge(ctx, AutoMergeIn{Job: job, Workspace: r.ws, PRURL: url, PushedSHA: pushed,
			ApprovalSource: src, SpecPath: r.file.Path, SpecContent: r.file.Content, ConflictResolved: note != nil})
		m.setPayload(ctx, job, "auto_merge", outcome)
		switch {
		case outcome == AutoMergeEnabled:
			m.ev(ctx, job, "info", StepDone, "auto-merge enabled, pinned to "+pushed)
		case strings.HasPrefix(outcome, "refused:"):
			m.ev(ctx, job, "warn", StepDone, "auto-merge not enabled ("+strings.TrimPrefix(outcome, "refused:")+"); a person merges the pull request")
		}
	}
	return &Outcome{PRURL: url, SpecPath: r.file.Path, Repairs: r.runs - 1}, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// IsStepErr reports whether err already has its event in the log.
func IsStepErr(err error) bool {
	var s *stepErr
	return errors.As(err, &s)
}

// The auto-merge outcomes (GAOS_RELEASE_B.md §3.3).
const (
	AutoMergeEnabled = "enabled"
	AutoMergeOff     = "off"
)

// shaRe is a full commit id.
var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)
