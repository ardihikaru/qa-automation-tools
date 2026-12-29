package caseauto

// The v2 case_create machine (CASE_AUTOMATION_AGENT.md §7): the automation repo's SOP phases 2-6
// as separate claude-ardi conversations, one per role (slice, reviewer, spec), with the role
// prompts loaded from the repos that own them (manifest.go), the read protocol (readproto.go),
// the per-role write rules (rules_v2.go), the counters (counters.go), static checks and repeated
// runs on the executor, and the catalog row flipped to automated in the same branch.
//
//	prepare - context -+- [WEB] slice - check - review -+- APPROVED --------------------+
//	                   |        ^                       +- CHANGES_REQUIRED (≤ 2)        |
//	                   |        +-----------------------+                               |
//	                   +- [API] ----------------------------------------------------------+
//	                                                                                     v
//	        spec - check - [spec review] - run - pass - catalog - check - approval - push - pr - done
//
// The spec role's turns use the v1 step names generate/repair/write/run (the learning loop
// reads them); the new steps are context, slice, review, check, catalog and blocked. v1
// (machine.go) is untouched; Run and Resume dispatch on Job.AgentVersion.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/qa-automation/ai-backend/internal/models"
	"github.com/qa-automation/ai-backend/internal/services/ai"
	"github.com/qa-automation/ai-backend/internal/services/gaossync"
)

// AgentVersion2 is payload.agent_version of a role-based job.
const AgentVersion2 = 2

// v2 steps (job_events.step).
const (
	StepContext = "context"
	StepSlice   = "slice"
	StepReview  = "review"
	StepCheck   = "check"
	StepCatalog = "catalog"
	StepBlocked = "blocked"
)

// AutoMergeRefusedMultiFile is the auto_merge outcome of every v2 job (decision 9).
const AutoMergeRefusedMultiFile = "refused:multi-file"

// Decision 10: one active v2 create per product, by queueing.
const (
	ProductWaitPoll = 30 * time.Second
	ProductWaitMax  = 72 * time.Hour
)

// Event prefixes the learning loop reads (learnloop.Prefix*), besides v1's.
const (
	PrefixReviewChanges = "the review asked for changes: "
	PrefixCheckErrors   = "the check found new errors: "
)

// maxCheckBack is the most bytes of new check errors that go back to a role (§7.2 check).
const maxCheckBack = 3500

// RepoV2 is the v2 side of the repo adapter (§9). It is its own interface so v1's RepoOps and
// its fakes stay unchanged; a v2 job fails at prepare when the adapter lacks it. Paths are
// relative to the automation project (the repo's sub_dir), as for RepoOps.
type RepoV2 interface {
	// ProjectDir is the backend path of the automation project inside ws (the read root of the
	// automation repo).
	ProjectDir(ws Workspace) string
	// PrepareReadOnly creates the pinned, detached, read-only worktree of product repo name
	// (manifest key key) at sha, or at the current commit of branch ("" = the repo's default
	// branch) when sha is "". CleanupReadOnly removes them (best effort).
	PrepareReadOnly(ctx context.Context, job Job, key, name, branch, sha string) (ReadOnlyCheckout, error)
	CleanupReadOnly(ctx context.Context, job Job, repos map[string]string)
	// WriteRoleFile writes one role file; the adapter re-checks WriteGuard itself.
	WriteRoleFile(ws Workspace, role string, g GuardScope, rel string, data []byte) error
	// WriteRoleInsert writes an INSERT result (§6.5): data is base with lines added. The adapter
	// re-checks WriteGuardInsert, that the file on disk still equals base and OnlyInserted.
	WriteRoleInsert(ws Workspace, role string, g GuardScope, rel string, base, data []byte) error
	// DeleteRoleFile deletes one existing role file; the adapter re-checks WriteGuard itself.
	DeleteRoleFile(ws Workspace, role string, g GuardScope, rel string) error
	// WriteCatalog writes the epic file; it accepts only docs/test-catalog/*.md.
	WriteCatalog(ws Workspace, epicFile string, data []byte) error
	// ReadDocs returns the project's docs tree (path -> bytes) for the catalog renderer.
	ReadDocs(ws Workspace) (map[string][]byte, error)
	// ReadAt returns a project file at commit sha (the worktree's base).
	ReadAt(ws Workspace, sha, rel string) ([]byte, error)
	DiffStatFiles(ctx context.Context, ws Workspace, rels []string) (string, error)
	// CommitFiles commits exactly rels.
	CommitFiles(ctx context.Context, ws Workspace, message string, rels []string) error
}

// ReadOnlyCheckout is one pinned read-only worktree.
type ReadOnlyCheckout struct {
	Dir    string // the project directory (the repo's sub_dir included)
	SHA    string
	Branch string
}

// CheckRunner is the v2 side of the executor (case_check, §8).
type CheckRunner interface {
	Check(ctx context.Context, ws Workspace, checks, files []string, emit func(level, step, msg string)) (CheckResult, error)
}

// CheckResult is a case_check result.
type CheckResult struct {
	ExitCode int
	Checks   []CheckOutcome
}

// CheckOutcome is one check: errors are "<file>(<line>): <code> <message>".
type CheckOutcome struct {
	Name   string
	OK     bool
	Errors []string
	Tail   string
}

// CatalogRenderer renders the case's row as automated (knowledge.RenderCaseAutomated).
type CatalogRenderer interface {
	RenderAutomated(files map[string][]byte, code string, specPaths []string) (file string, content []byte, err error)
}

// CaseRoute is a web route of the case (NAVIGATION_MAP.md): the app, the path and the page
// object classes the map links to it.
type CaseRoute struct {
	App         string
	Path        string
	PageObjects []string
}

// RouteSource returns the case's web routes.
type RouteSource interface {
	CaseRoutes(ctx context.Context, job Job) ([]CaseRoute, error)
}

// ProductQueue reports the id of an older v2 create of the job's product that has not ended
// ("" = none) (decision 10).
type ProductQueue interface {
	BlockingJob(ctx context.Context, job Job) (string, error)
}

// ---------------------------------------------------------------------------------------------
// Payload (§9)

// AgentSource is one file the job's prompts were built from, with its repo's SHA.
type AgentSource struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
	SHA  string `json:"sha"`
}

// ReadRootRecord is one pinned checkout (the automation repo: the job's worktree base).
type ReadRootRecord struct {
	Repo   string `json:"repo"`
	Name   string `json:"name"`
	Branch string `json:"branch"`
	SHA    string `json:"sha"`
}

// JobFile is one file the job wrote, with the role that wrote it.
type JobFile struct {
	Path string `json:"path"`
	Role string `json:"role"`
	// Insert is true when the role only extended the file with INSERT blocks (§6.5): the file may
	// be larger than 20 KiB, and a resume checks that it only gained lines.
	Insert bool `json:"insert,omitempty"`
}

// ReviewRecord is payload.review: the last review.
type ReviewRecord struct {
	Status        string `json:"status"`
	Changes       int    `json:"changes"`
	FindingsCount int    `json:"findings_count"`
}

// CheckBaseline is payload.check_baseline: error keys ("<file>: <code> <message>", no line)
// that existed before the job touched anything.
type CheckBaseline struct {
	Typecheck []string            `json:"typecheck"`
	Files     map[string][]string `json:"files"`
}

// CheckRecord is payload.check: the last check.
type CheckRecord struct {
	OK        bool     `json:"ok"`
	Checks    []string `json:"checks"`
	Files     []string `json:"files"`
	NewErrors []string `json:"new_errors"`
}

// RunVerdict is payload.run_verdict: the last repeated run.
type RunVerdict struct {
	Pass       bool           `json:"pass"`
	Message    string         `json:"message"`
	RepeatEach int            `json:"repeat_each"`
	Tests      int            `json:"tests"`
	Results    map[string]int `json:"results"`
}

// HandoffSummary is the approval card's view of the last slice handoff.
type HandoffSummary struct {
	Status      string   `json:"status"`
	App         string   `json:"app"`
	Route       string   `json:"route"`
	Changed     []string `json:"changed"`
	Deleted     []string `json:"deleted,omitempty"`
	Assumptions []string `json:"assumptions"`
}

// ApprovalCard is payload.approval_card (§7.2 approval): what the dashboard card and the GAOS
// item add for a v2 job.
type ApprovalCard struct {
	FilesByRole map[string][]string `json:"files_by_role"`
	EpicFile    string              `json:"epic_file"`
	Handoff     *HandoffSummary     `json:"handoff,omitempty"`
	Review      *ReviewRecord       `json:"review,omitempty"`
	SpecReview  *ReviewRecord       `json:"spec_review,omitempty"`
	Check       *CheckRecord        `json:"check,omitempty"`
	Passed      string              `json:"passed"`
	DiffStat    string              `json:"diff_stat"`
}

// V2State is the v2 part of a job's payload, read back for a resume.
type V2State struct {
	AgentSources  []AgentSource    `json:"agent_sources"`
	ReadRoots     []ReadRootRecord `json:"read_roots"`
	Files         []JobFile        `json:"files"`
	Handoffs      []SliceHandoff   `json:"handoffs"`
	Review        *ReviewRecord    `json:"review"`
	CheckBaseline *CheckBaseline   `json:"check_baseline"`
	Check         *CheckRecord     `json:"check"`
	RepeatEach    int              `json:"repeat_each"`
	Counters      *Counters        `json:"counters"`
	EpicFile      string           `json:"epic_file"`
	BaseSHA       string           `json:"base_sha"`
	RunVerdict    *RunVerdict      `json:"run_verdict"`
	// SpecReview is the last spec review (specreview.go); nil without a coding policy.
	SpecReview *SpecReviewRecord `json:"spec_review"`
}

// V2StateFromPayload reads the v2 keys of a job payload (decoded JSON or values this process
// set). Unreadable keys are left empty.
func V2StateFromPayload(p map[string]interface{}) *V2State {
	st := &V2State{}
	keys := []string{"agent_sources", "read_roots", "files", "handoffs", "review", "check_baseline", "check", "repeat_each", "counters", "epic_file", "base_sha", "run_verdict", "spec_review"}
	sub := map[string]interface{}{}
	for _, k := range keys {
		if v, ok := p[k]; ok {
			sub[k] = v
		}
	}
	for _, k := range keys {
		one := map[string]interface{}{}
		if v, ok := sub[k]; ok {
			one[k] = v
		}
		b, err := json.Marshal(one)
		if err == nil {
			_ = json.Unmarshal(b, st) // a bad key leaves only that field empty
		}
	}
	return st
}

// ---------------------------------------------------------------------------------------------
// The run

type roleParts struct {
	files  []PromptPart
	always []PromptPart
}

type roleConv struct {
	role string
	msgs []models.Message
	sess *ReadSession
	ref  ai.ConvRef
	// splitRequired stays true after an oversize file was refused in this conversation.
	splitRequired bool
	// optional are the served files of the first prompt that may be left out when it is too large
	// (open): the role can NEED them. Only context, never a file the role changes or judges.
	optional []optionalBlock
}

type optionalBlock struct{ text, short string }

type origEntry struct {
	data []byte
	ok   bool
}

type v2 struct {
	// inherited are the files an earlier job left on the reused branch, path -> added (false =
	// modified). They are in the pull request although this job may not write them.
	inherited map[string]bool
	m         *Machine
	job       Job
	repo      RepoV2
	chk       CheckRunner
	ws        Workspace
	proj      string

	man       *Manifest
	web       bool
	lane      string // LaneWeb, LaneREST, LaneGraphQL or "" (an API case of unknown lane)
	contract  bool   // the API contract slice + contract review run before the spec
	app       string
	guard     GuardScope
	checkouts map[string]Checkout
	roRepos   map[string]string // key -> repo name of every pinned read-only worktree
	sources   []AgentSource
	roots     []ReadRootRecord
	baseSHA   string
	prompts   map[string]roleParts
	extraRead []RepoPath // prompt/always/app_map files the backend reads for prompts

	baseline    map[string]bool
	baselineRec CheckBaseline
	baselined   map[string]bool

	files    []JobFile
	fileRole map[string]string
	// insertMask is, per file the job extended with INSERT, the exact mask of the lines the job
	// added since prepare (indexed like strings.Split(content, "\n")). Memory only: after a
	// resume the review excerpt falls back to ChangedLines.
	insertMask map[string][]bool
	created    map[string]bool
	orig       map[string]origEntry

	counters    Counters
	handoffs    []SliceHandoff
	policy      *PolicyIndex // nil = the manifest names no coding policy
	policyRec   PolicyRecord
	specRev     *SpecReviewRecord
	specReviews int

	review    *Review
	reviewRec *ReviewRecord
	checkRec  *CheckRecord
	repeat    int
	verdict   *RunVerdict
	runs      int
	epicFile  string
	routes    []CaseRoute
	poFiles   []string // page object files of the case's route (automation paths)
	poImports map[string]bool
	exImports map[string]bool
	areaImps  map[string]map[string]bool // helper import allow-list per contract area (src/api/rest, src/api/graphql, src/data)
	fixtures  map[string]bool
	specRest  string // v1's prompt content for the spec role (case, fixtures, clients, examples, policies)

	slice   *roleConv
	spec    *roleConv
	reviews int
}

func (m *Machine) newV2(job Job) (*v2, error) {
	repo, ok := m.Repo.(RepoV2)
	if !ok {
		return nil, errors.New("the repo adapter cannot run agent_version 2 jobs")
	}
	chk, ok := m.Exec.(CheckRunner)
	if !ok {
		return nil, errors.New("the executor adapter cannot run case_check")
	}
	return &v2{m: m, job: job, repo: repo, chk: chk, checkouts: map[string]Checkout{}, roRepos: map[string]string{},
		prompts: map[string]roleParts{}, baseline: map[string]bool{}, baselined: map[string]bool{},
		baselineRec: CheckBaseline{Typecheck: []string{}, Files: map[string][]string{}},
		fileRole:    map[string]string{}, created: map[string]bool{}, orig: map[string]origEntry{}, insertMask: map[string][]bool{},
		poImports: map[string]bool{}, exImports: map[string]bool{}, areaImps: map[string]map[string]bool{}}, nil
}

func (v *v2) code() string { return v.job.Case.Code }

func (v *v2) fail(ctx context.Context, step, format string, a ...interface{}) error {
	return v.m.fail(ctx, v.job, step, format, a...)
}

func (v *v2) ev(ctx context.Context, level, step, msg string) { v.m.ev(ctx, v.job, level, step, msg) }

func (v *v2) set(ctx context.Context, key string, val interface{}) {
	v.m.setPayload(ctx, v.job, key, val)
}

func (m *Machine) maxCall() int {
	if m.MaxCall > 0 {
		return m.MaxCall
	}
	return MaxCallBytes
}

// runV2 runs a new v2 job.
func (m *Machine) runV2(ctx context.Context, job Job) (*Outcome, error) {
	if !CaseCodeRe.MatchString(job.Case.Code) {
		return nil, m.fail(ctx, job, StepPrepare, "invalid case code")
	}
	v, err := m.newV2(job)
	if err != nil {
		return nil, m.fail(ctx, job, StepPrepare, "%v", err)
	}
	defer v.cleanup(ctx)
	// A retried job starts from scratch: what an earlier attempt recorded is not this run's.
	for _, k := range []string{"files", "handoffs", "review", "check", "approval_card", "run_verdict", "spec_review", "coding_policy"} {
		m.setPayload(ctx, job, k, nil)
	}
	m.setPayload(ctx, job, "epic_file", "")
	if err := v.waitProduct(ctx); err != nil {
		return nil, err
	}
	m.ev(ctx, job, "info", StepPrepare, "preparing the worktree on branch "+job.Branch+" (agent version 2)")
	ws, err := m.Repo.Prepare(ctx, job)
	if err != nil {
		return nil, m.fail(ctx, job, StepPrepare, "could not prepare the worktree: %v", err)
	}
	v.ws, v.proj = ws, v.repo.ProjectDir(ws)
	m.startCheckpoints(ctx, job, ws)
	if err := v.adoptBranchFiles(ctx); err != nil {
		return nil, err
	}
	if hr, ok := m.Repo.(HeadReader); ok {
		if sha, err := hr.HeadSHA(ctx, ws); err == nil && shaRe.MatchString(sha) {
			v.baseSHA = sha
		}
	}
	v.set(ctx, "base_sha", v.baseSHA)
	if err := v.context(ctx, false); err != nil {
		return nil, err
	}
	if v.web || v.contract {
		if err := v.sliceReview(ctx, ""); err != nil {
			return nil, err
		}
	}
	if err := v.specRound(ctx, ""); err != nil {
		return nil, err
	}
	if err := v.catalog(ctx); err != nil {
		return nil, err
	}
	return v.finish(ctx)
}

// resumeV2 continues a v2 job whose approval was open (or approved) when the backend stopped
// (§7.2 Resume): the files of payload.files are checked against the write rules again, the
// read-only worktrees are re-created at their recorded SHAs and the approval loop resumes.
func (m *Machine) resumeV2(ctx context.Context, job Job) (*Outcome, error) {
	st := job.V2
	if st == nil || len(st.Files) == 0 {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: the job has no files")
	}
	v, err := m.newV2(job)
	if err != nil {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: %v", err)
	}
	defer v.cleanup(ctx)
	ws, err := m.Repo.Open(ctx, job)
	if err != nil {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: %v", err)
	}
	v.ws, v.proj = ws, v.repo.ProjectDir(ws)
	if m.AutoPR {
		m.cp = &checkpointer{ws: ws, prURL: job.ReusePRURL, draft: job.ReusePRURL != ""}
	}
	if err := v.adoptBranchFiles(ctx); err != nil {
		return nil, err
	}
	v.baseSHA = st.BaseSHA
	v.epicFile = st.EpicFile
	v.handoffs = st.Handoffs
	v.reviewRec, v.checkRec, v.verdict, v.specRev = st.Review, st.Check, st.RunVerdict, st.SpecReview
	if st.Counters != nil {
		v.counters = *st.Counters
	}
	if st.CheckBaseline != nil {
		v.baselineRec = *st.CheckBaseline
		if v.baselineRec.Files == nil {
			v.baselineRec.Files = map[string][]string{}
		}
		for _, k := range v.baselineRec.Typecheck {
			v.baseline[k] = true
		}
		for f, ks := range v.baselineRec.Files {
			v.baselined[f] = true
			for _, k := range ks {
				v.baseline[k] = true
			}
		}
	}
	for _, f := range st.Files {
		v.addFile(f.Path, f.Role, f.Insert)
	}
	if err := v.context(ctx, true); err != nil {
		return nil, err
	}
	for _, f := range v.files {
		data, err := m.Repo.ReadFile(ws, f.Path)
		if err != nil {
			return nil, m.fail(ctx, job, StepApproval, "cannot resume: %s", f.Path)
		}
		old, existed := v.original(f.Path)
		if f.Insert {
			// An extended file must still hold every line it had at prepare, and the lines the job
			// added are what the insert guard judges.
			// The per-file limit is per reply and was checked at write time; the resume checks the path
			// rules and that the file only gained lines.
			if !existed || OnlyInserted(string(old), string(data)) != nil ||
				WriteGuardInsert(f.Role, f.Path, 1, v.guard) != nil {
				return nil, m.fail(ctx, job, StepApproval, "cannot resume: %s", f.Path)
			}
		} else if err := WriteGuard(f.Role, f.Path, len(data), v.guard); err != nil {
			return nil, m.fail(ctx, job, StepApproval, "cannot resume: %s", f.Path)
		} else if existed && (f.Role == RoleSpec || len(old) > MaxWriteFileBytes) {
			return nil, m.fail(ctx, job, StepApproval, "cannot resume: %s", f.Path)
		}
		if !existed {
			v.created[f.Path] = true
		}
	}
	if v.specPath() == "" {
		return nil, m.fail(ctx, job, StepApproval, "cannot resume: the job wrote no spec")
	}
	m.ev(ctx, job, "info", StepApproval, "resuming after a backend restart")
	// The files on disk must be the ones the spec review approved; else they are reviewed now.
	if !v.specReviewed() {
		feedback, err := v.reviewSpec(ctx)
		if err != nil {
			return nil, err
		}
		if feedback != "" {
			if err := v.reopenSpec(ctx); err != nil {
				return nil, err
			}
			if err := v.specRound(ctx, feedback); err != nil {
				return nil, err
			}
			if err := v.catalog(ctx); err != nil {
				return nil, err
			}
		}
	}
	return v.finish(ctx)
}

// cleanup removes the pinned read-only worktrees (they are re-created on a resume).
func (v *v2) cleanup(ctx context.Context) {
	if len(v.roRepos) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	v.repo.CleanupReadOnly(cctx, v.job, v.roRepos)
}

// waitProduct is decision 10: while an older v2 create of the same product has not ended, wait
// (event once per job waited for, re-checked every 30 s, at most 72 h).
func (v *v2) waitProduct(ctx context.Context) error {
	if v.m.Queue == nil {
		return nil
	}
	poll, max := v.m.ProductWaitPoll, v.m.ProductWaitMax
	if poll <= 0 {
		poll = ProductWaitPoll
	}
	if max <= 0 {
		max = ProductWaitMax
	}
	start := v.m.now()
	last := ""
	for {
		id, err := v.m.Queue.BlockingJob(ctx, v.job)
		if err != nil {
			return v.fail(ctx, StepPrepare, "could not check the other jobs of this product: %v", err)
		}
		if id == "" {
			if last != "" {
				v.ev(ctx, "info", StepPrepare, "job "+last+" of this product has ended; continuing")
			}
			return nil
		}
		if id != last {
			v.ev(ctx, "info", StepPrepare, "waiting for job "+id+" of this product")
			last = id
		}
		if v.m.now().Sub(start) >= max {
			return v.fail(ctx, StepPrepare, "waited too long for job %s", id)
		}
		if err := v.m.sleep(ctx, poll); err != nil {
			return v.fail(ctx, StepPrepare, "stopped while waiting for job %s: %v", id, err)
		}
	}
}

// ---------------------------------------------------------------------------------------------
// context

// context reads and checks the manifest from the job's worktree, pins the read-only worktrees,
// loads the role prompts, takes the typecheck baseline (not on a resume), and for a web case
// resolves the app and serves the existing page objects to the slice conversation.
func (v *v2) context(ctx context.Context, resume bool) error {
	job := v.job
	raw, err := v.m.Repo.ReadFile(v.ws, ManifestPath)
	if err != nil {
		return v.fail(ctx, StepContext, "manifest removed or unreadable: %v", err)
	}
	man, err := ParseManifest(raw)
	if err != nil {
		return v.fail(ctx, StepContext, "%v", err)
	}
	if err := man.Check(job.ProductRepos, job.AutomationRepo); err != nil {
		return v.fail(ctx, StepContext, "%v", err)
	}
	v.man = man
	v.sources = []AgentSource{{Repo: RepoAutomation, Path: ManifestPath, SHA: v.baseSHA}}

	// Pinned checkouts: the automation repo is the job's worktree; every other repo a read-only
	// worktree (at the recorded SHA on a resume).
	v.checkouts[RepoAutomation] = Checkout{Dir: v.proj, SHA: v.baseSHA}
	v.roots = []ReadRootRecord{{Repo: RepoAutomation, Name: job.AutomationRepo, Branch: job.DefaultBranch, SHA: v.baseSHA}}
	recorded := map[string]string{}
	if resume && job.V2 != nil {
		for _, r := range job.V2.ReadRoots {
			recorded[r.Repo] = r.SHA
		}
	}
	keys := make([]string, 0, len(man.Repos))
	for k := range man.Repos {
		if k != RepoAutomation {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		branch := ""
		for _, r := range man.ReadRoots {
			if r.Repo == k && r.Branch != "" {
				branch = r.Branch
			}
		}
		sha := recorded[k]
		if resume && sha == "" {
			return v.fail(ctx, StepContext, "cannot resume: no recorded commit for the %s checkout", k)
		}
		co, err := v.repo.PrepareReadOnly(ctx, job, k, man.Repos[k], branch, sha)
		if err != nil {
			return v.fail(ctx, StepContext, "could not pin the %s checkout: %v", k, err)
		}
		v.roRepos[k] = man.Repos[k]
		v.checkouts[k] = Checkout{Dir: co.Dir, SHA: co.SHA}
		v.roots = append(v.roots, ReadRootRecord{Repo: k, Name: man.Repos[k], Branch: co.Branch, SHA: co.SHA})
		v.ev(ctx, "info", StepContext, fmt.Sprintf("pinned %s (%s) at %.12s", k, man.Repos[k], co.SHA))
	}
	v.set(ctx, "read_roots", v.roots)

	// Lane and write scope. The case's level picks the pipeline (WEB/E2E: page objects; API/GQL:
	// the API contract layer); the GAOS kind decides only an unknown level, and a backend-only
	// repo never runs the web path.
	v.lane = LaneForLevel(job.Case.Level)
	switch {
	case job.Kind == "be" && v.lane == LaneWeb:
		v.lane = ""
	case v.lane == "" && job.Kind == "fullstack":
		v.lane = LaneWeb
	}
	v.web = v.lane == LaneWeb
	if !v.web && man.API != nil {
		// The API pipeline's prompts (docs/api-e2e-pipeline.md): contract slice, contract review, spec.
		v.man = man.ForAPI()
		v.contract = IsAPILane(v.lane)
	}
	v.guard = GuardScope{Code: job.Case.Code, Kind: job.Kind, Protected: man.Protected, Lane: v.lane, Contract: v.contract}
	v.repeat = man.RepeatFor(v.web)
	v.set(ctx, "repeat_each", v.repeat)

	// Every file the backend itself reads for prompts.
	for _, role := range []string{RoleSlice, RoleReviewer, RoleSpec} {
		for _, p := range v.man.RolePrompts(role) {
			if rp, err := ParseRepoPath(p); err == nil {
				v.extraRead = append(v.extraRead, rp)
			}
		}
	}
	for _, a := range v.man.Always {
		if rp, err := ParseRepoPath(a.File); err == nil {
			v.extraRead = append(v.extraRead, rp)
		}
	}
	if man.AppMap != "" {
		if rp, err := ParseRepoPath(man.AppMap); err == nil {
			v.extraRead = append(v.extraRead, rp)
		}
	}
	if err := v.loadPrompts(ctx); err != nil {
		return err
	}
	if err := v.loadPolicy(ctx); err != nil {
		return err
	}

	// The typecheck baseline on the untouched worktree.
	if !resume {
		v.ev(ctx, "info", StepContext, "baseline: typecheck of the untouched worktree")
		res, err := v.chk.Check(ctx, v.ws, []string{"typecheck"}, nil, v.emit(StepContext))
		if err != nil {
			return v.fail(ctx, StepContext, "the baseline check could not run: %v", err)
		}
		for _, k := range errorKeys(res) {
			if !v.baseline[k] {
				v.baseline[k] = true
				v.baselineRec.Typecheck = append(v.baselineRec.Typecheck, k)
			}
		}
		v.set(ctx, "check_baseline", v.baselineRec)
		if n := len(v.baselineRec.Typecheck); n > 0 {
			v.ev(ctx, "warn", StepContext, fmt.Sprintf("the untouched worktree already has %d typecheck error(s); only new ones count", n))
		}
	}

	// The spec role's v1 context (fixtures, client docs, examples, learned policies).
	if err := v.loadSpecContext(ctx); err != nil {
		return err
	}
	switch {
	case v.web:
		if err := v.webContext(ctx, resume); err != nil {
			return err
		}
	case v.contract && !resume:
		if err := v.startSlice(ctx); err != nil {
			return err
		}
	}
	v.set(ctx, "agent_sources", v.sources)
	path := "API"
	switch {
	case v.web:
		path = "web (app " + v.app + ")"
	case v.contract:
		path = "API " + v.lane + " (contract slice, contract review, spec)"
	case v.lane != "":
		path = "API " + v.lane + " (spec only: the manifest has no api pipeline)"
	}
	v.ev(ctx, "info", StepContext, fmt.Sprintf("manifest checked; %s path; %d repo checkout(s); runs repeat %d×", path, len(v.checkouts), v.repeat))
	return nil
}

// backendSession is a read session for the prompts the backend assembles: the manifest's read
// roots and files plus every prompt, always and app_map file.
func (v *v2) backendSession() *ReadSession {
	cfg := NewReadConfig(v.man, v.checkouts, nil, v.m.Redact)
	cfg.Files = append(cfg.Files, v.extraRead...)
	return NewReadSession(cfg)
}

// roleSession is the read session of one role conversation (§5): the manifest's roots and files;
// the role's write scope is served unclipped up to 20 KiB.
func (v *v2) roleSession(role string) *ReadSession {
	var scope func(RepoPath) bool
	if role == RoleSlice || role == RoleSpec {
		scope = func(rp RepoPath) bool {
			return rp.Repo == RepoAutomation && WriteGuard(role, rp.Path, 0, v.guard) == nil
		}
	}
	cfg := NewReadConfig(v.man, v.checkouts, scope, v.m.Redact)
	cfg.Files = append(cfg.Files, v.extraRead...)
	return NewReadSession(cfg)
}

func (v *v2) sha(repo string) string { return v.checkouts[repo].SHA }

func (v *v2) addSource(rp RepoPath) {
	for _, s := range v.sources {
		if s.Repo == rp.Repo && s.Path == rp.Path {
			return
		}
	}
	v.sources = append(v.sources, AgentSource{Repo: rp.Repo, Path: rp.Path, SHA: v.sha(rp.Repo)})
}

// loadPrompts reads every role's prompt files and always sections, and checks that each role's
// parts 1-2 fit (§7.1): a prompt over MaxRolePartsBytes fails the job, cut always parts are a warn event.
func (v *v2) loadPrompts(ctx context.Context) error {
	sess := v.backendSession()
	read := func(s string) (string, error) {
		rp, err := ParseRepoPath(s)
		if err != nil {
			return "", err
		}
		text, _, err := sess.ReadForPrompt(rp, MaxReadFileBytes)
		if err != nil {
			return "", fmt.Errorf("%s: %v", s, err)
		}
		v.addSource(rp)
		return text, nil
	}
	always := make([]string, len(v.man.Always))
	for i, a := range v.man.Always {
		t, err := read(a.File)
		if err != nil {
			return v.fail(ctx, StepContext, "cannot read always[%d]: %v", i, err)
		}
		always[i] = t
	}
	for _, role := range []string{RoleSlice, RoleReviewer, RoleSpec} {
		var parts roleParts
		for _, p := range v.man.RolePrompts(role) {
			t, err := read(p)
			if err != nil {
				return v.fail(ctx, StepContext, "cannot read the %s prompt: %v", role, err)
			}
			parts.files = append(parts.files, PromptPart{Name: p, Text: t})
		}
		for i, a := range v.man.Always {
			text := always[i]
			name := a.File
			if a.Sections != nil {
				prefixes, ok := a.Sections[role]
				if !ok {
					continue
				}
				t, err := ExtractSections(text, prefixes)
				if err != nil {
					return v.fail(ctx, StepContext, "manifest: always[%d] %s for %s: %v", i, a.File, role, err)
				}
				text, name = t, a.File+" ("+strings.Join(prefixes, ", ")+")"
			}
			parts.always = append(parts.always, PromptPart{Name: name, Text: text})
		}
		ap, err := AssembleRolePrompt(parts.files, parts.always, "")
		if errors.Is(err, ErrRolePromptTooLarge) {
			return v.fail(ctx, StepContext, "role prompt too large (%s)", role)
		}
		if err != nil {
			return v.fail(ctx, StepContext, "%v", err)
		}
		if len(ap.Cut) > 0 {
			v.ev(ctx, "warn", StepContext, fmt.Sprintf("the %s prompt leaves out %s (parts 1-2 over the size limit)", role, strings.Join(ap.Cut, ", ")))
		}
		v.prompts[role] = parts
	}
	return nil
}

// loadPolicy reads the coding policy the manifest names from its pinned checkout and checks that
// every role's block can be rendered. A policy that is configured but unreadable, empty or too
// large fails the job here, before any LLM call.
func (v *v2) loadPolicy(ctx context.Context) error {
	if v.man.CodingPolicy == "" {
		return nil
	}
	rp, err := ParseRepoPath(v.man.CodingPolicy)
	if err != nil {
		return v.fail(ctx, StepContext, "manifest: coding_policy: %v", err)
	}
	data, refusal := v.backendSession().readConfined(rp)
	if refusal != "" {
		return v.fail(ctx, StepContext, "cannot read the coding policy %s: %s", rp, refusal)
	}
	ix, err := ParsePolicyIndex(data)
	if err != nil {
		return v.fail(ctx, StepContext, "the coding policy %s cannot be used: %v", rp, err)
	}
	v.policy = ix
	v.policyRec = PolicyRecord{Repo: v.man.Repos[rp.Repo], Path: rp.Path, SHA: v.sha(rp.Repo), Rules: len(ix.Rules)}
	v.addSource(rp)
	for _, subject := range []string{policySubjectSlice, policySubjectSpec} {
		if subject == policySubjectSlice && !v.web && !v.contract {
			continue
		}
		_, short, err := v.policyBlock(subject)
		if err != nil {
			return v.fail(ctx, StepContext, "%v", err)
		}
		if len(short) > 0 {
			v.ev(ctx, "warn", StepContext, fmt.Sprintf("the coding policy of the %s work shows only the title of %d should-fix rule(s) to fit: %s", subject, len(short), strings.Join(short, ", ")))
		}
	}
	v.set(ctx, "coding_policy", v.policyRec)
	v.ev(ctx, "info", StepContext, fmt.Sprintf("coding policy: %d active rule(s) of %s at %.12s", len(ix.Rules), rp, v.sha(rp.Repo)))
	return nil
}

// policyBlock is the policy text for the files of subject ("" without a policy).
func (v *v2) policyBlock(subject string) (string, []string, error) {
	if v.policy == nil {
		return "", nil, nil
	}
	rules := v.policy.ForPaths(v.job.AutomationRepo, policyPaths(subject, v.guard))
	if len(rules) == 0 {
		return "", nil, fmt.Errorf("the coding policy has no rule for the %s work of %s: check the scopes of its index", subject, v.job.AutomationRepo)
	}
	return RenderPolicy(rules, fmt.Sprintf("%s@%.12s", v.policyRec.Repo, v.policyRec.SHA), MaxPolicyBytes)
}

// loadSpecContext gathers v1's spec context: example specs (and their imports), the fixture
// declarations, the clients behind them, learned policies.
func (v *v2) loadSpecContext(ctx context.Context) error {
	job := v.job
	r := &run{job: job, ws: v.ws}
	specs, err := v.m.Repo.ListSpecs(v.ws)
	if err != nil {
		return v.fail(ctx, StepContext, "could not list the repo's specs: %v", err)
	}
	var examples []string
	for _, p := range pickExamples(laneSpecs(specs, v.lane), job.Case.Code, 2) {
		b, err := v.m.Repo.ReadFile(v.ws, p)
		if err != nil {
			continue
		}
		src := Clip(string(b), 6000)
		for _, imp := range ImportSpecs(src) {
			if !strings.HasPrefix(imp, ".") {
				v.exImports[imp] = true
			}
		}
		examples = append(examples, "// "+p+"\n"+src)
	}
	var fixtureSrc []string
	for _, fp := range []string{"src/fixtures/api.fixtures.ts", "src/fixtures/web.fixtures.ts"} {
		if b, err := v.m.Repo.ReadFile(v.ws, fp); err == nil {
			fixtureSrc = append(fixtureSrc, string(b))
		}
	}
	v.fixtures = FixtureNames(fixtureSrc...)
	clientDocs := v.m.clientDocs(r, fixtureSrc)
	c := job.Case
	var sb strings.Builder
	fmt.Fprintf(&sb, "CASE_CODE: %s\nLEVEL: %s\nSCENARIO:\n%s\n", c.Code, c.Level, Clip(c.Scenario, 4000))
	if c.StoryCode != "" || c.StoryText != "" {
		fmt.Fprintf(&sb, "USER STORY %s: %s\n", c.StoryCode, Clip(c.StoryText, 1500))
	}
	if len(c.Features) > 0 {
		fmt.Fprintf(&sb, "FEATURES: %s\n", strings.Join(c.Features, ", "))
	}
	sb.WriteString(v.m.learnedBlock(ctx, r))
	if len(v.fixtures) > 0 {
		names := SortedPaths(v.fixtures)
		sb.WriteString("\nAVAILABLE FIXTURES (a test callback may destructure ONLY these, plus page, request, context, browser, baseURL): " + strings.Join(names, ", ") + "\n")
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
	v.specRest = sb.String()
	return nil
}

var classDeclRe = regexp.MustCompile(`(?m)^\s*(?:export\s+)?(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_]\w*)`)

// webContext resolves the case's app from the app map and starts the slice conversation with
// the app's page object listing and up to 4 page objects of the route, served unclipped (≤ 20 KiB)
// and marked servedFull.
func (v *v2) webContext(ctx context.Context, resume bool) error {
	if v.m.Routes != nil {
		routes, err := v.m.Routes.CaseRoutes(ctx, v.job)
		if err != nil {
			v.ev(ctx, "warn", StepContext, "the navigation map could not be read: "+err.Error())
		}
		v.routes = routes
	}
	apps, err := v.appMapApps()
	if err != nil {
		return v.fail(ctx, StepContext, "%v", err)
	}
	for _, r := range v.routes {
		if apps[r.App] && v.app == "" {
			v.app = r.App
		}
	}
	if v.app == "" && len(apps) == 1 {
		for a := range apps {
			v.app = a
		}
	}
	if v.app == "" {
		return v.fail(ctx, StepContext, "the case's route has no app in the app map")
	}
	v.guard.App = v.app

	// Page object files: every .ts under src/web/<app>/ at prepare (for the import allow-list),
	// and the files declaring the route's page object classes.
	classes := map[string]bool{}
	for _, r := range v.routes {
		if r.App != v.app {
			continue
		}
		for _, c := range r.PageObjects {
			classes[c] = true
		}
	}
	root := filepath.Join(v.proj, "src", "web", v.app)
	var srcs []string
	seen := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".ts") || seen >= 2000 {
			return nil
		}
		seen++
		rel, err := filepath.Rel(v.proj, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		data, ok := v.original(rel)
		if !ok || len(data) > MaxReadFileBytes {
			return nil
		}
		text := string(data)
		srcs = append(srcs, text)
		if len(v.poFiles) < 4 {
			for _, m := range classDeclRe.FindAllStringSubmatch(text, -1) {
				if classes[m[1]] {
					v.poFiles = append(v.poFiles, rel)
					break
				}
			}
		}
		return nil
	})
	sort.Strings(v.poFiles)
	v.poImports = AllowedImportsFrom(srcs...)
	if resume {
		return nil
	}
	return v.startSlice(ctx)
}

// appMapApps reads manifest.app_map: a JSON object whose "apps" object is keyed by app name
// (the standards repo's page object app config); the keys are the apps.
func (v *v2) appMapApps() (map[string]bool, error) {
	if v.man.AppMap == "" {
		return nil, errors.New("manifest: app_map is required for web cases")
	}
	rp, err := ParseRepoPath(v.man.AppMap)
	if err != nil {
		return nil, fmt.Errorf("manifest: app_map: %v", err)
	}
	text, _, err := v.backendSession().ReadForPrompt(rp, MaxReadFileBytes)
	if err != nil {
		return nil, fmt.Errorf("cannot read the app map: %v", err)
	}
	v.addSource(rp)
	var doc struct {
		Apps map[string]json.RawMessage `json:"apps"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil || len(doc.Apps) == 0 {
		return nil, errors.New("the app map has no \"apps\" object")
	}
	out := map[string]bool{}
	for k := range doc.Apps {
		if appNameRe.MatchString(k) {
			out[k] = true
		}
	}
	return out, nil
}

// ---------------------------------------------------------------------------------------------
// Conversations and the read protocol

func (v *v2) newConv(role, refSuffix string) *roleConv {
	return &roleConv{role: role, sess: v.roleSession(role), ref: ai.ConvRef{Kind: ai.ConvJob, Ref: v.job.ID + ":" + refSuffix,
		ProductID: v.job.ProductID, Title: v.code() + " · " + role}}
}

// open assembles the role's first prompt (§7.1 order) with rest as part 3; the coding policy goes
// in front of it. With a policy the first prompt stays under 3/4 of the call cap, so the
// conversation has room to grow: optional files are replaced by a NEED hint, the last one first.
func (v *v2) open(ctx context.Context, rc *roleConv, step, rest string) error {
	parts, subject := v.prompts[rc.role], policySubjectSlice
	switch rc.role {
	case RoleSpec:
		subject = policySubjectSpec
	case RoleSpecReviewer:
		// The spec role's rules, without its role prompt: it judges, it does not write.
		parts, subject = roleParts{always: v.prompts[RoleSpec].always}, policySubjectSpec
	}
	policy, _, err := v.policyBlock(subject)
	if err != nil {
		return v.fail(ctx, step, "%v", err)
	}
	ap, err := AssembleRolePrompt(parts.files, parts.always, policy+rest)
	if err != nil {
		return v.fail(ctx, step, "role prompt too large (%s)", rc.role)
	}
	if policy != "" {
		left := 0
		for i := len(rc.optional) - 1; i >= 0 && len(ap.Text) > v.m.maxCall()*3/4; i-- {
			ap.Text = strings.Replace(ap.Text, rc.optional[i].text, rc.optional[i].short, 1)
			left++
		}
		if left > 0 {
			v.ev(ctx, "info", step, fmt.Sprintf("%d context file(s) left out of the %s prompt to save room (it can request them)", left, rc.role))
		}
	}
	rc.msgs = []models.Message{{Role: "user", Content: v.m.Redact.Redact(ap.Text), Kind: "prompt"}}
	return nil
}

func (rc *roleConv) add(role, content, kind string) {
	rc.msgs = append(rc.msgs, models.Message{Role: role, Content: content, Kind: kind})
}

// replyKind labels a stored reply (read_request, handoff, review, reply).
func replyKind(role string) func(string) string {
	return func(reply string) string {
		if k, _, err := ClassifyReply(reply); err == nil && k == ReplyRequests {
			return "read_request"
		}
		switch {
		case (role == RoleReviewer || role == RoleSpecReviewer) && strings.Contains(reply, "REVIEW:"):
			return "review"
		case strings.Contains(reply, "HANDOFF:"):
			return "handoff"
		}
		return "reply"
	}
}

func (v *v2) saveCounters(ctx context.Context) {
	c := v.counters
	v.set(ctx, "counters", c)
}

// inc counts one event; past its limit the job fails with the §7.1 text.
func (v *v2) inc(ctx context.Context, step, name, detail string) error {
	err := v.counters.Inc(name, detail)
	v.saveCounters(ctx)
	if err != nil {
		return v.fail(ctx, step, "%s", err.Error())
	}
	return nil
}

func (v *v2) reset(ctx context.Context, name string) {
	_ = v.counters.Reset(name)
	v.saveCounters(ctx)
}

// call is one ChatMessages call of a role: llm_calls, the per-call cap (FitMessages: superseded
// files and old messages dropped first), then ai.Service (ai-manager, claude-ardi: the only LLM path).
func (v *v2) call(ctx context.Context, rc *roleConv, step string) (string, error) {
	if err := v.inc(ctx, step, CounterLLMCalls, ""); err != nil {
		return "", err
	}
	msgs, dropped, err := FitMessages(rc.msgs, v.m.maxCall())
	if err != nil {
		return "", v.fail(ctx, step, "prompt too large")
	}
	if len(dropped) > 0 {
		rc.msgs = msgs
		v.ev(ctx, "warn", step, fmt.Sprintf("%d older message part(s) dropped to fit the call", len(dropped)))
	}
	v.ev(ctx, "info", step, fmt.Sprintf("asking %s (%s, call %d)", UpstreamName(v.m.LLM), rc.role, v.counters.LLMCalls))
	ref := rc.ref
	reply, err := v.m.LLM.ChatMessages(ctx, msgs, ai.ChatOpts{Temperature: 0.2, Feature: "case-automation", Caller: "qa-case-automation",
		Conversation: &ref, ReplyKind: replyKind(rc.role)})
	if err != nil {
		return "", v.fail(ctx, step, "the LLM call failed: %v", err)
	}
	return reply, nil
}

// turn runs one role turn: read requests are served (§5) until the role answers with a result.
// It returns the parsed result, or the refusal text of a refused reply (the caller counts it).
func (v *v2) turn(ctx context.Context, rc *roleConv, step string) (*RoleReply, string, error) {
	rc.sess.StartTurn()
	for {
		reply, err := v.call(ctx, rc, step)
		if err != nil {
			return nil, "", err
		}
		red := v.m.Redact.Redact(reply)
		kind, reqs, cerr := ClassifyReply(reply)
		if cerr != nil {
			rc.add("assistant", red, "reply")
			return nil, cerr.Error(), nil
		}
		if kind == ReplyRequests {
			rc.add("assistant", red, "read_request")
			ans := rc.sess.Answer(reqs)
			if ans.Refused {
				return nil, "read requests after the read budget was spent", nil
			}
			for _, it := range ans.Items {
				v.ev(ctx, "info", step, it.Log)
			}
			// A checkout that is gone makes every read a refusal, and a reviewer that can read nothing
			// may still approve: stop here instead.
			for _, it := range ans.Items {
				if it.Text == readRefusedCheckout {
					return nil, "", v.fail(ctx, step, "the %s checkout of this job is gone (its worktree was removed while the job was running); start a new job", it.Request.Target.Repo)
				}
			}
			if ans.BudgetSpent {
				v.ev(ctx, "info", step, "read budget spent: the role must return its result now")
			}
			rc.msgs = append(rc.msgs, models.Message{Role: "user", Content: ans.Text, Stored: ans.Stub, Kind: MessageKindReadResult})
			continue
		}
		rr, perr := ParseRoleReply(parseRole(rc.role), reply, v.code(), v.job.Kind)
		rc.add("assistant", red, replyKind(rc.role)(reply))
		if perr != nil {
			return nil, perr.Error(), nil
		}
		// Apply every INSERT block to its file as it is now; a failed anchor is a refused reply.
		if ierr := v.resolveInserts(parseRole(rc.role), rr.Files); ierr != nil {
			return nil, ierr.Error(), nil
		}
		// Log every normalisation or salvage the reply resolver applied, so drifting roles show up.
		for _, n := range rr.Notes {
			v.ev(ctx, "warn", step, "reply resolved: "+n)
		}
		return rr, "", nil
	}
}

// parseRole is the reply format of a role: the spec reviewer answers like the reviewer.
func parseRole(role string) string {
	if role == RoleSpecReviewer {
		return RoleReviewer
	}
	return role
}

func refusalMsg(why, what string) string {
	return "Your reply was refused: " + why + ". " + what
}

// blocked ends the job: a BLOCKED answer is an error event with step blocked (§7.2).
func (v *v2) blocked(ctx context.Context, role, reason string) error {
	return v.fail(ctx, StepBlocked, "the %s role answered BLOCKED: %s", role, Clip(reason, 700))
}

// ---------------------------------------------------------------------------------------------
// Files, checks

// addFile records a file the job wrote. insert is true for an INSERT write; a later FILE write of
// the same path (only possible for a small file) clears the flag.
func (v *v2) addFile(rel, role string, insert bool) {
	if _, ok := v.fileRole[rel]; ok {
		if !insert {
			for i := range v.files {
				if v.files[i].Path == rel {
					v.files[i].Insert = false
				}
			}
		}
		return
	}
	v.fileRole[rel] = role
	v.files = append(v.files, JobFile{Path: rel, Role: role, Insert: insert})
}

// insertedFile reports whether the job wrote rel only through INSERT blocks.
func (v *v2) insertedFile(rel string) bool {
	for _, f := range v.files {
		if f.Path == rel {
			return f.Insert
		}
	}
	return false
}

// serveInsertExcerpt writes the "CHANGED FILE" block of a file the job extended with INSERT and
// that existed at prepare: the added lines with context (InsertExcerpt) instead of the whole
// file, which a clip could cut before the added lines. It returns false when rel is not such a
// file (the caller serves it whole).
func (v *v2) serveInsertExcerpt(sb *strings.Builder, sess *ReadSession, rel string, served map[string]bool) bool {
	base, existed := v.original(rel)
	if !v.insertedFile(rel) || !existed {
		return false
	}
	rp := RepoPath{Repo: RepoAutomation, Path: rel}
	served[rp.String()] = true
	text, err := sess.ReadExcerptForPrompt(rp, string(base), v.insertMask[rel], ReadFullBytes)
	if err != nil {
		fmt.Fprintf(sb, "\nCHANGED FILE %s: [not served: %s]\n", rp, Clip(err.Error(), 120))
		return true
	}
	fmt.Fprintf(sb, "\nCHANGED FILE %s (extended with INSERT: the added lines are marked \"+\" after their line number, with the lines around them; NEED a range for more):\n```\n%s\n```\n", rp, strings.TrimRight(text, "\n"))
	return true
}

// resolveInserts applies the hunks of every INSERT file of a reply to the file as it is now in
// the job's worktree (§6.5). A missing file or an anchor that does not match exactly once is
// returned as the reason of a refused reply.
func (v *v2) resolveInserts(role string, files []GeneratedFile) error {
	for i := range files {
		f := &files[i]
		if !f.Insert {
			continue
		}
		// The path rules of the role (table, floor, deny list, .ts) run before the file is read, so
		// a refusal never tells the role anything about a file it may not write.
		if err := WriteGuardInsert(role, f.Path, 1, v.guard); err != nil {
			return err
		}
		base, err := v.m.Repo.ReadFile(v.ws, f.Path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("INSERT: %s: the file does not exist; create a new file with FILE: instead", Clip(f.Path, 120))
			}
			return fmt.Errorf("INSERT: %s: the file cannot be extended (not a regular file, or too large to read)", Clip(f.Path, 120))
		}
		if err := ResolveInsert(f, string(base)); err != nil {
			return err
		}
	}
	return nil
}

func (v *v2) filePaths() []string {
	out := make([]string, 0, len(v.files))
	for _, f := range v.files {
		out = append(out, f.Path)
	}
	return out
}

func (v *v2) specPath() string {
	for _, f := range v.files {
		if f.Role == RoleSpec && isCaseSpec(f.Path, v.guard) {
			return f.Path
		}
	}
	return ""
}

// original is a file's content at prepare (ok=false: it did not exist then). A file the job has
// not written is read from the worktree; one it wrote (a resume) from the base commit.
func (v *v2) original(rel string) ([]byte, bool) {
	if e, ok := v.orig[rel]; ok {
		return e.data, e.ok
	}
	var e origEntry
	if _, wrote := v.fileRole[rel]; wrote {
		if v.baseSHA != "" {
			if b, err := v.repo.ReadAt(v.ws, v.baseSHA, rel); err == nil {
				e = origEntry{b, true}
			}
		}
	} else if b, err := v.m.Repo.ReadFile(v.ws, rel); err == nil {
		e = origEntry{b, true}
	}
	v.orig[rel] = e
	return e.data, e.ok
}

// imports is the §6.3 allow-list of a file kind (CheckReply adds the fixed entries).
func (v *v2) imports(kind, rel string) map[string]bool {
	out := map[string]bool{}
	switch kind {
	case FileKindSpec:
		for k := range v.exImports {
			out[k] = true
		}
		if strings.HasPrefix(rel, "tests/api/") {
			for k := range v.apiSpecAliases() {
				out[k] = true
			}
		} else {
			v.shared(out, "src/api/rest", "src/api/graphql", "src/data", "src/web/"+v.app, "tests/web/"+v.app)
		}
		v.shared(out, "src/api/core", "src/utils")
	case FileKindPageObject:
		for k := range v.poImports {
			out[k] = true
		}
		v.shared(out, "src/web/"+v.app, "src/utils")
	case FileKindHelper:
		v.shared(out, "src/api/core", "src/api/rest", "src/api/graphql", "src/data", "src/utils")
		for k := range v.areaImports(rel) {
			out[k] = true
		}
		dir := path.Dir(rel)
		ents, _ := os.ReadDir(filepath.Join(v.proj, filepath.FromSlash(dir)))
		var srcs []string
		for _, e := range ents {
			p := dir + "/" + e.Name()
			if !e.Type().IsRegular() || !strings.HasSuffix(p, ".ts") || v.created[p] {
				continue
			}
			if b, ok := v.original(p); ok && len(b) <= MaxReadFileBytes {
				srcs = append(srcs, string(b))
			}
		}
		for k := range AllowedImportsFrom(srcs...) {
			out[k] = true
		}
	}
	for _, e := range v.man.ExtraImportsFor(kind) {
		out[e] = true
	}
	return out
}

// unsafeModuleRe finds a module that reaches a process, the file system, the network, the
// environment, a database or credentials: a role may not start importing it by its alias (an
// import the repo's own specs already have stays allowed by the sibling rules).
var unsafeModuleRe = regexp.MustCompile(`['"](?:node:)?(?:child_process|fs|fs/promises|net|tls|http|https|worker_threads|vm|dgram)['"]|\bprocess\s*\.\s*env\b|@config/env|config/env['"]|['"][^'"]*(?:credential[\w-]*|\.db)['"]|['"](?:pg|mysql2?|mongodb|ioredis|redis)(?:/[^'"]*)?['"]`)

// shared adds to out the import aliases of the project's shared files under dirs, as they were at
// prepare or as this job wrote them, without the import deny floor and without the unsafe modules.
func (v *v2) shared(out map[string]bool, dirs ...string) {
	for _, dir := range dirs {
		key := "shared:" + dir
		m, ok := v.areaImps[key]
		if !ok {
			m = map[string]bool{}
			v.walkTS(dir, 3000, func(rel string, data []byte) {
				if strings.HasPrefix(dir, "tests/") { // what the app's existing specs import
					if strings.HasSuffix(rel, ".spec.ts") {
						for k := range AllowedImportsFrom(string(data)) {
							m[k] = true
						}
					}
					return
				}
				if a := sharedAlias(rel); a != "" && !unsafeModuleRe.Match(data) {
					m[a] = true
				}
			})
			v.areaImps[key] = m
		}
		for k := range m {
			out[k] = true
		}
		for _, f := range v.files { // the write rules judged the job's own files already
			if strings.HasPrefix(f.Path, dir+"/") {
				if a := sharedAlias(f.Path); a != "" {
					out[a] = true
				}
			}
		}
	}
}

// sharedAlias is the import alias of a shared source file ("" = none, or on the deny floor).
func sharedAlias(rel string) string {
	a := aliasFor("x.ts", "./"+rel)
	if a == "" || a == "@fixtures" {
		return ""
	}
	if _, denied := ImportDenied(a, ""); denied {
		return ""
	}
	return a
}

// readableRepos tells a role which folders its read requests may name, per repo.
func (v *v2) readableRepos() string {
	keys := make([]string, 0, len(v.man.Repos))
	for k := range v.man.Repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var sb strings.Builder
	sb.WriteString("READABLE FOLDERS (LIST and GREP must name one of these or a folder below it; \".\" is the whole repo):\n")
	for _, k := range keys {
		if dirs := rootDirs(v.man.ReadRoots, k); len(dirs) > 0 {
			fmt.Fprintf(&sb, "- %s: %s\n", k, strings.Join(dirs, ", "))
		}
	}
	return sb.String()
}

// writtenSpec is the path of the case spec on the job's branch: this job's own, or the one of the
// earlier job whose pull request it continues ("" = none yet).
func (v *v2) writtenSpec() string {
	if p := v.specPath(); p != "" {
		return p
	}
	var found []string
	for p, ok := range v.created {
		if ok && isCaseSpec(p, v.guard) {
			found = append(found, p)
		}
	}
	sort.Strings(found)
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

func (v *v2) writeContext(role string, sess *ReadSession) WriteContext {
	return WriteContext{Role: role, Guard: v.guard, Original: v.original, Created: v.created, ServedFull: sess.ServedFullPaths(),
		Imports: v.imports, Policy: v.policy, SpecPath: v.writtenSpec(), Validate: ValidateOptions{AllowedHosts: v.job.AllowedHosts, Fixtures: v.fixtures}}
}

// checkReply runs CheckReply for one conversation and remembers that a split became mandatory.
func (v *v2) checkReply(role string, rc *roleConv, files []GeneratedFile) error {
	// Carry the conversation's split state into the checks.
	wc := v.writeContext(role, rc.sess)
	wc.SplitRequired = rc.splitRequired
	err := CheckReply(files, wc)
	// Once set, the flag is never cleared for this conversation.
	if errors.Is(err, ErrSplitRequired) {
		rc.splitRequired = true
	}
	return err
}

// write puts the checked files of one reply on disk. A file that existed at prepare gets its
// lint + format baseline before its first write (§7.2 check).
func (v *v2) write(ctx context.Context, role string, files []GeneratedFile) error {
	var pre []string
	for _, f := range files {
		if _, existed := v.original(f.Path); existed && !v.baselined[f.Path] && FileKindOf(f.Path) != "" {
			pre = append(pre, f.Path)
		}
	}
	if len(pre) > 0 {
		res, err := v.chk.Check(ctx, v.ws, []string{"lint", "format"}, pre, v.emit(StepCheck))
		if err != nil {
			return v.fail(ctx, StepCheck, "the baseline check could not run: %v", err)
		}
		keys := errorKeys(res)
		for _, f := range pre {
			v.baselined[f] = true
			v.baselineRec.Files[f] = []string{}
			for _, k := range keys {
				if strings.HasPrefix(k, f+": ") {
					v.baselineRec.Files[f] = append(v.baselineRec.Files[f], k)
				}
			}
		}
		for _, k := range keys {
			v.baseline[k] = true
		}
		v.set(ctx, "check_baseline", v.baselineRec)
	}
	for _, f := range files {
		if _, existed := v.original(f.Path); !existed {
			v.created[f.Path] = true
		}
		if f.Insert {
			// An INSERT goes through the adapter's insert guard (the file must still equal Base).
			v.ev(ctx, "info", StepWrite, fmt.Sprintf("extending %s (%s, +%d bytes)", f.Path, role, f.Added))
			if err := v.repo.WriteRoleInsert(v.ws, role, v.guard, f.Path, []byte(f.Base), []byte(f.Content)); err != nil {
				return v.fail(ctx, StepWrite, "could not write %s: %v", f.Path, err)
			}
			// Keep the exact added lines since prepare for the reviewer's excerpt.
			v.insertMask[f.Path] = mergeMask(v.insertMask[f.Path], f.AddedLines)
		} else {
			v.ev(ctx, "info", StepWrite, "writing "+f.Path+" ("+role+")")
			// A whole-file write replaces whatever the job inserted before.
			delete(v.insertMask, f.Path)
			if err := v.repo.WriteRoleFile(v.ws, role, v.guard, f.Path, []byte(f.Content)); err != nil {
				return v.fail(ctx, StepWrite, "could not write %s: %v", f.Path, err)
			}
		}
		v.addFile(f.Path, role, f.Insert)
		if role == RoleSpec && isCaseSpec(f.Path, v.guard) {
			v.set(ctx, "spec_path", f.Path)
			v.set(ctx, "spec_content", v.m.Redact.Redact(f.Content))
			v.set(ctx, "spec_paths", []string{f.Path})
		}
	}
	v.set(ctx, "files", v.files)
	return v.checkpoint(ctx, role)
}

// checkpoint commits and pushes the job's files after a write (CASE_AUTO_PR.md).
func (v *v2) checkpoint(ctx context.Context, label string) error {
	if !v.m.AutoPR {
		return nil
	}
	rels := v.commitRels()
	return v.m.checkpoint(ctx, v.job, label, rels, true, func(msg string) error {
		return v.repo.CommitFiles(ctx, v.ws, msg, rels)
	})
}

func (v *v2) emit(step string) func(level, st, msg string) {
	return func(level, st, msg string) {
		if st == "" {
			st = step
		}
		v.m.ev(context.Background(), v.job, level, st, msg)
	}
}

var errLineRe = regexp.MustCompile(`^(.*?)\(\d+(?:,\d+)?\): `)

// errorKey drops the line number: "<file>(<line>): <code> <message>" -> "<file>: <code> <message>".
func errorKey(e string) string {
	return errLineRe.ReplaceAllString(strings.TrimSpace(e), "$1: ")
}

// errorKeys are the keys of every error of a check result; a failed check without parsed errors
// counts as one error naming its output.
func errorKeys(res CheckResult) []string {
	var out []string
	seen := map[string]bool{}
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, c := range res.Checks {
		for _, e := range c.Errors {
			add(errorKey(e))
		}
		if !c.OK && len(c.Errors) == 0 {
			add(c.Name + ": failed: " + lastLine(c.Tail))
		}
	}
	return out
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return Clip(l, 200)
		}
	}
	return "no output"
}

// check runs typecheck, lint and format on the job's files (§7.2 check) and returns the new
// errors for the role that wrote the last files ("" = green), redacted and ≤ 3.5 KiB.
func (v *v2) check(ctx context.Context) (string, error) {
	files := v.filePaths()
	if len(files) > 20 {
		files = files[len(files)-20:]
	}
	checks := []string{"typecheck", "lint", "format"}
	v.ev(ctx, "info", StepCheck, fmt.Sprintf("checking %d file(s): typecheck, lint, format", len(files)))
	res, err := v.chk.Check(ctx, v.ws, checks, files, v.emit(StepCheck))
	if err != nil {
		return "", v.fail(ctx, StepCheck, "the check could not run: %v", err)
	}
	var fresh []string
	for _, k := range errorKeys(res) {
		if !v.baseline[k] {
			fresh = append(fresh, k)
		}
	}
	rec := &CheckRecord{OK: len(fresh) == 0, Checks: checks, Files: files, NewErrors: []string{}}
	for i, e := range fresh {
		if i >= 20 {
			break
		}
		rec.NewErrors = append(rec.NewErrors, Clip(v.m.Redact.Redact(e), 300))
	}
	v.checkRec = rec
	v.set(ctx, "check", rec)
	if len(fresh) == 0 {
		v.ev(ctx, "info", StepCheck, "the check passed (no new errors)")
		return "", nil
	}
	text := Clip(v.m.Redact.Redact(strings.Join(fresh, "\n")), maxCheckBack)
	v.ev(ctx, "warn", StepCheck, PrefixCheckErrors+text)
	return text, nil
}

// ---------------------------------------------------------------------------------------------
// slice and review

const sliceRules = `You are the SLICE role (Page Object slice, SOP phase 2) of an automated pipeline. You write or audit the Playwright page objects one manual test case needs. A separate reviewer checks your work; a separate spec role writes the test.
Reply with EITHER read requests OR your result, never both in one reply:
- Read requests: lines "NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" (a line range, numbered), "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" (at most 8 per reply, 8 request replies per turn). <repo> is a key of the manifest's repos (automation, frontend, ...). A file outside your write scope is clipped at 12 KiB: read the rest with the line range its clip marker names (GREP first to find the lines you need).
- Result: zero or more "FILE: <path>" lines, each followed by one fenced code block holding the whole file, then exactly one "HANDOFF:" line followed by one fenced JSON block:
  {"status":"READY_FOR_REVIEW"|"BLOCKED","app":"<app>","route":"<route>","frontend_sources":["frontend:<path>", ...],"changed":[<exactly the FILE paths>],"deleted":[<existing files to delete, usually none>],"coverage":[{"case":"<CASE_CODE>","interaction":"...","page_object":"...","available":true}],"assumptions":["..."],"blocked_reason":"..."}
  Zero files with READY_FOR_REVIEW is an audit-only result (the existing page objects already cover the case).
Rules:
- Write only src/web/<app>/**/*.ts of the case's app. An existing file may be rewritten with FILE: only after this conversation was served it in full (it was given to you in full below, or NEED it) and only when it is at most 20 KiB; to add code to an existing file (any size) use INSERT: (see INSERT below).
- At most 6 files per reply, 20 KiB each, 60 KiB in total. TypeScript only. A FILE: block over 20 KiB is refused; you MUST then split it into files of at most 10 KiB each.
- In page objects: expect( only inside a method named expectLoaded; no xpath or "//" selectors; .nth(/.first()/.last() need a "// why:" comment on the same or the previous line; no waitForTimeout, setTimeout, force: true, process.env, imports of Node modules (except { randomUUID, randomInt, randomBytes, createHash } from 'node:crypto'; the globals Buffer and URL are fine), @config/env or credential/DB helpers.
- Protected files (config, fixtures, docs, .claude, package files, ...) are never written: if you need one, answer BLOCKED with blocked_reason "protected: <file>: <why>".
- To delete an existing page object file (e.g. a duplicate the reviewer asked you to remove), list it in the HANDOFF's "deleted" (at most 4): only .ts files under src/web/<app>/ that existed before this job and that no other file imports (fix the importers first). Never answer BLOCKED because a file must be deleted.
- If the case cannot be automated (application defect, missing access), answer BLOCKED with the reason.
- INSERT (extend an existing file without resending it): an "INSERT: <path>" line followed by one fenced code block holding one or more hunks, each: a line "<<<<<<< AFTER" (or "<<<<<<< BEFORE"), 1-20 lines copied exactly from the file as it is now (the anchor; together they must occur exactly once in the file: add lines until they do), a line "=======", the new lines, a line ">>>>>>> INSERT". The new lines go right after the anchor (AFTER) or right before it (BEFORE); no existing line may change. You need only the lines around the place (NEED <repo>:<path>#L<from>-<to>), not the whole file. Only the added lines count toward the 20 KiB per file and 60 KiB per reply. An INSERT: path counts as a written file (a HANDOFF lists it in changed). Never send FILE: and INSERT: for the same path.
`

const reviewerRules = `You are the independent PAGE OBJECT REVIEWER (SOP phase 3). You did not write these files. Judge whether the page objects follow the SOP and cover the case.
Answer with EITHER read requests OR exactly one "REVIEW:" line followed by one fenced JSON block, never both, and no files:
- Read requests: lines "NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" (a line range of a clipped file), "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" only, no other text (at most 8 per reply, 8 request replies per turn). <repo> is a key of the manifest's repos (automation, frontend, ...), e.g. "NEED: automation:src/web/<app>/<file>.page.ts". If a page object you must judge is not below, NEED it; do not answer BLOCKED for a file you have not requested.
- Result:
  {"status":"APPROVED"|"CHANGES_REQUIRED"|"BLOCKED","findings":[{"file":"...","line":0,"rule":"...","fix":"..."}],"blocked_reason":"..."}
CHANGES_REQUIRED needs at least one finding with a concrete fix. BLOCKED stops the job for a human (blocked_reason required).
Scope: judge only the files the slice changed and the page objects this case uses (its coverage and their registry wiring). A problem in a file the case neither changed nor uses (a pre-existing duplicate, dead code, an unrelated page object) is no CHANGES_REQUIRED finding: mention it in an APPROVED review's findings with rule "out-of-scope (note)". The slice can write files and delete existing page object files (HANDOFF "deleted"), nothing else.
`

const specRulesV2 = `You are the SPEC role (SOP phase 4-5): you write ONE Playwright test file (TypeScript, @playwright/test) that automates a single manual test case of SUT, plus at most a few helpers it needs.
Reply with EITHER read requests ("NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" for a line range of a clipped file, "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" lines only) OR your result, never both:
- Files: one or more "FILE: <path>" lines, each followed by one fenced code block holding the whole file. Exactly one of them is the case's spec at the SPEC PATH given below (browser UI: tests/web/<APP>/<feature>/<CASE_CODE>.spec.ts, the APP folder exactly, then the feature folder of the page object used, src/web/<APP>/pages/<feature>/; REST: tests/api/rest/<service>/<CASE_CODE>.spec.ts; GraphQL: tests/api/graphql/<endpoint>/<module>/<CASE_CODE>.spec.ts, mirroring src/api/graphql/<endpoint>/<module>/; folders lower case). Playwright runs web specs only in tests/web/<APP>/, REST specs only in tests/api/rest/ and GraphQL specs only in tests/api/graphql/: a spec in any other folder is never found.
- Or exactly one "HANDOFF:" line with one fenced JSON block: {"status":"NEEDS_PAGE_OBJECT","reason":"<what page object or method is missing>"} (web), {"status":"NEEDS_CONTRACT","reason":"<what operation, schema, client method, factory or kit is missing>"} (API, when an APPROVED API CONTRACT LAYER is given below) or {"status":"BLOCKED","blocked_reason":"<why a human must decide, e.g. an application defect>"}.
Rules:
- Every test(...) title starts with the case code, a space and a short description. No test.only/skip/fixme/fail/slow.
- A web spec talks to the page ONLY through the page objects (never page.locator, page.getBy*, page.$ or raw request calls). An API spec (REST or GraphQL) calls the service only through the API clients of src/api/** (a host fixture, or a client constructed with the request fixture like the example specs) and their methods: never raw request.get/post. Import shared files by their alias (@api/..., @data/..., @web/..., @utils/...), never by a relative path. GraphQL: assert the status/message envelope or errors[0].extensions.code, never only HTTP 200.
- No process.env, no waitForTimeout, no setTimeout, no force: true, no imports of Node modules (except { randomUUID, randomInt, randomBytes, createHash } from 'node:crypto'; the globals Buffer and URL are fine), no @config/env, no credential or DB helpers, no child processes, eval or dynamic import. These are about what you ADD: when you modify an existing file, keep its existing import lines exactly as they are.
- A test that creates data must register its removal with cleanup.add(...).
- You may create helpers under tests/web/<APP>/ (web) or the case spec's folder (API), and, unless an APPROVED API CONTRACT LAYER is given below, src/data/** and src/api/<app>/** (a *.db.ts helper only reads: dbSelect with SELECT, never dbWrite); you may modify only files this job created (FILE: the whole file, or INSERT: the added lines, see INSERT below). Protected files are never written: if you need one, answer BLOCKED with "protected: <file>: <why>".
- Exception (insert-only): src/fixtures/api.fixtures.ts may be extended to expose a contract client on its host fixture (AGENTS.md 5.11), e.g. an import line, a type field and the client in the role's return object. NEED it in full first, then send the whole file or INSERT: the added lines: you may only ADD lines; every existing line must stay exactly as it is and in the same order.
- Once written, the spec keeps its path. Comments explain the test to a later reader: never mention a review, this conversation or the pipeline.
- At most 6 files per reply, 20 KiB each, 60 KiB in total. Never hard-code hosts or credentials. A FILE: block over 20 KiB is refused; you MUST then split it into files of at most 10 KiB each.
- INSERT (extend an existing file without resending it): an "INSERT: <path>" line followed by one fenced code block holding one or more hunks, each: a line "<<<<<<< AFTER" (or "<<<<<<< BEFORE"), 1-20 lines copied exactly from the file as it is now (the anchor; together they must occur exactly once in the file: add lines until they do), a line "=======", the new lines, a line ">>>>>>> INSERT". The new lines go right after the anchor (AFTER) or right before it (BEFORE); no existing line may change. You need only the lines around the place (NEED <repo>:<path>#L<from>-<to>), not the whole file. Only the added lines count toward the 20 KiB per file and 60 KiB per reply. An INSERT: path counts as a written file (a HANDOFF lists it in changed). Never send FILE: and INSERT: for the same path.
`

const apiSliceRules = `You are the CONTRACT SLICE role (API contract slice, SOP phase 2 of the API/GraphQL pipeline, docs/api-e2e-pipeline.md) of an automated pipeline. You write or audit the API contract layer one manual test case needs: operations, zod schemas, client methods, factories and kits. A separate reviewer checks your work; a separate spec role writes the test on top of it. You write NO spec.
Reply with EITHER read requests OR your result, never both in one reply:
- Read requests: lines "NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" (a line range, numbered), "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" (at most 8 per reply, 8 request replies per turn). <repo> is a key of the manifest's repos (automation, frontend, ...). A file outside your write scope is clipped at 12 KiB: read the rest with the line range its clip marker names (GREP first to find the lines you need).
- Result: zero or more "FILE: <path>" lines, each followed by one fenced code block holding the whole file, then exactly one "HANDOFF:" line followed by one fenced JSON block:
  {"status":"READY_FOR_REVIEW"|"BLOCKED","app":"<service or GraphQL endpoint, the folder name under src/api/<lane>/>","route":"<GraphQL operation(s) or REST method + route>","frontend_sources":["frontend:<path>", ...],"sources":["<repo>:<path>", ...],"changed":[<exactly the FILE paths>],"coverage":[{"case":"<CASE_CODE>","interaction":"<operation or route + the response shape asserted: envelope / errors[] / HTTP code>","page_object":"<client method / operation constant / schema / factory / kit used>","available":true}],"assumptions":["..."],"blocked_reason":"..."}
  Zero files with READY_FOR_REVIEW is an audit-only result (the existing contract layer already covers the case).
Rules:
- Read the contract from its source, never guess: the GraphQL documents the frontend sends (GREP the frontend repo for the operation name), the schema/resolver when a repo holding them is readable, and the existing contract files. List what you read in "sources"/"frontend_sources". If the operation's arguments or fields cannot be read from any source, answer BLOCKED and name what is missing.
- Search before you create (reuse -> extend -> share -> create): GREP src/api for the operation/field name and route first; never copy an operation into a second file or make a second client for the same host + module. Extend an existing file in place: INSERT: the new code (NEED the lines around the place first), or FILE: the whole file if it is at most 20 KiB and was served in full.
- GraphQL: <module>.operations.ts with one defineOperation<TData, TVars>('Name', ...) constant per operation (from @api/core/graphql-client), selecting only the fields the case asserts; <module>.schemas.ts with strict zod schemas (no z.any(), no .passthrough() for asserted fields); an optional <module>.client.ts extending the module client pattern of the existing modules (see src/api/graphql/<endpoint>/<module>/). REST: <service>.client.ts methods returning APIResponse (no status assertions in the client) and <service>.schemas.ts for success and error bodies.
- No business assertions in clients or kits. Factories give valid unique data (uniqueId). Kits follow docs/kits-catalog.md and key teardown on the literal ids they created.
- Write only src/api/<rest|graphql>/<service or endpoint>/**/*.ts of the case's lane (CONTRACT FOLDER below) and src/data/**/*.ts. An existing file may be rewritten with FILE: only after this conversation was served it in full and only when it is at most 20 KiB; to add code to an existing file (any size, e.g. a new method on a large kit) use INSERT: (see INSERT below). You delete no files.
- At most 6 files per reply, 20 KiB each, 60 KiB in total. TypeScript only. No waitForTimeout, setTimeout, force: true, process.env, imports of Node modules (except { randomUUID, randomInt, randomBytes, createHash } from 'node:crypto'; the globals Buffer and URL are fine), @config/env, credential or DB (*.db.ts) helpers, hard-coded hosts or tokens. A FILE: block over 20 KiB is refused; you MUST then split it into files of at most 10 KiB each.
- Protected files (src/fixtures/**, src/api/core/**, config, docs, .claude, package files, ...) are never written: wiring a client into a host fixture is not needed when the spec can construct the client with the request fixture (as the example specs do). If a protected change is truly required, answer BLOCKED with blocked_reason "protected: <file>: <why>".
- If the case cannot be automated (application defect, missing access), answer BLOCKED with the reason.
- INSERT (extend an existing file without resending it): an "INSERT: <path>" line followed by one fenced code block holding one or more hunks, each: a line "<<<<<<< AFTER" (or "<<<<<<< BEFORE"), 1-20 lines copied exactly from the file as it is now (the anchor; together they must occur exactly once in the file: add lines until they do), a line "=======", the new lines, a line ">>>>>>> INSERT". The new lines go right after the anchor (AFTER) or right before it (BEFORE); no existing line may change. You need only the lines around the place (NEED <repo>:<path>#L<from>-<to>), not the whole file. Only the added lines count toward the 20 KiB per file and 60 KiB per reply. An INSERT: path counts as a written file (a HANDOFF lists it in changed). Never send FILE: and INSERT: for the same path.
`

const apiReviewerRules = `You are the independent API CONTRACT REVIEWER (SOP phase 3 of the API/GraphQL pipeline). You did not write these files. Judge whether the contract layer is faithful to its source, strict, reusable and covers the case, before a spec is written on top of it.
Answer with EITHER read requests OR exactly one "REVIEW:" line followed by one fenced JSON block, never both, and no files:
- Read requests: lines "NEED: <repo>:<path>", "NEED: <repo>:<path>#L<from>-<to>" (a line range of a clipped file), "LIST: <repo>:<dir>", "GREP: <repo>:<dir> <RE2 pattern>" only, no other text (at most 8 per reply, 8 request replies per turn). If a file you must judge is not below, NEED it; do not answer BLOCKED for a file you have not requested.
- Result:
  {"status":"APPROVED"|"CHANGES_REQUIRED"|"BLOCKED","findings":[{"file":"...","line":0,"rule":"...","fix":"..."}],"blocked_reason":"..."}
CHANGES_REQUIRED needs at least one finding with a concrete fix. BLOCKED stops the job for a human (blocked_reason required).
Check: operation names, arguments, types and nullability match the source (frontend documents / schema); fields selected are exactly those the case asserts; zod schemas are strict (no z.any()/z.unknown()/.passthrough() for asserted fields); no duplicate of an existing operation, schema or client (re-run the GREP); the error shape per negative case (status/message envelope vs errors[] vs HTTP code) is recorded; factories/kits are valid, unique and tear down by literal id; no business assertions in clients/kits; no secrets, tokens or hosts. A problem in a file the case neither changed nor uses is no CHANGES_REQUIRED finding: note it in an APPROVED review with rule "out-of-scope (note)". The slice can write contract files only, nothing else.
`

// The two sentences about how a spec gets its API client, and what replaces them in a job with a
// coding policy: one public fixture per backend host, which the spec role may extend (InsertOnlyFiles).
const (
	specClientRule   = `(a host fixture, or a client constructed with the request fixture like the example specs)`
	specClientPolicy = `(the host fixture of the service, named after it in camelCase, called with a role, or with null for a caller without a token; when it does not serve the client this case needs yet, add the client to it with the insert-only exception below. Construct a client in the spec only when no fixture exists for the host, whatever the example specs do)`

	sliceClientRule   = `wiring a client into a host fixture is not needed when the spec can construct the client with the request fixture (as the example specs do).`
	sliceClientPolicy = `the spec role wires a new client into its host fixture; export the client class with a constructor that takes the request fixture and a token, and name the wiring it needs in "assumptions".`
)

// hostFixtureRules is rules as a job with a coding policy gets them.
func (v *v2) hostFixtureRules(rules string) string {
	if v.policy == nil {
		return rules
	}
	return strings.NewReplacer(specClientRule, specClientPolicy, sliceClientRule, sliceClientPolicy).Replace(rules)
}

// startContractSlice opens the contract slice conversation of an API lane: the role prompt, the
// case, the lane's contract folder listing and the fixtures the spec may use.
func (v *v2) startContractSlice(ctx context.Context) error {
	rc := v.newConv(RoleSlice, RoleSlice)
	var sb strings.Builder
	sb.WriteString(v.hostFixtureRules(apiSliceRules))
	fmt.Fprintf(&sb, "\nCASE_CODE: %s\nLEVEL: %s\nSCENARIO:\n%s\n", v.code(), v.job.Case.Level, Clip(v.job.Case.Scenario, 4000))
	if v.job.Case.StoryCode != "" || v.job.Case.StoryText != "" {
		fmt.Fprintf(&sb, "USER STORY %s: %s\n", v.job.Case.StoryCode, Clip(v.job.Case.StoryText, 1500))
	}
	dir := "src/api/" + v.lane
	fmt.Fprintf(&sb, "\nCONTRACT FOLDER: %s/ (mirror the backend module: %s/<service or endpoint>/<module>/)\nSPEC PATH (written later by the spec role): %s\n", dir, dir, caseSpecPathHint(v.guard))
	sb.WriteString(v.readableRepos())
	if len(v.fixtures) > 0 {
		sb.WriteString("FIXTURES A SPEC MAY DESTRUCTURE: " + strings.Join(SortedPaths(v.fixtures), ", ") + "\n")
	}
	list := rc.sess.Answer([]ReadRequest{{Op: ReadList, Target: RepoPath{Repo: RepoAutomation, Path: dir}}})
	rc.sess.StartTurn() // the backend's own listing does not count against the role's budget
	if len(list.Items) == 1 && list.Items[0].Status != ReadStatusRefused {
		sb.WriteString("\nLIST automation:" + dir + "\n" + list.Items[0].Text + "\n")
	}
	if err := v.open(ctx, rc, StepContext, sb.String()); err != nil {
		return err
	}
	v.slice = rc
	return nil
}

// laneSpecs orders specs so the case's lane folder comes first (the example specs of an API case
// are API specs of the same kind).
func laneSpecs(specs []string, lane string) []string {
	prefix := ""
	switch lane {
	case LaneWeb:
		prefix = "tests/web/"
	case LaneREST:
		prefix = "tests/api/rest/"
	case LaneGraphQL:
		prefix = "tests/api/graphql/"
	}
	if prefix == "" {
		return specs
	}
	var in, out []string
	for _, s := range specs {
		if strings.HasPrefix(s, prefix) {
			in = append(in, s)
		} else {
			out = append(out, s)
		}
	}
	if len(in) == 0 {
		return specs
	}
	return in
}

// contractAreaOf is the contract area of a helper path: src/api/rest, src/api/graphql, src/data
// ("" for other src/api folders).
func contractAreaOf(rel string) string {
	for _, a := range []string{"src/api/rest", "src/api/graphql", "src/data"} {
		if strings.HasPrefix(rel, a+"/") {
			return a
		}
	}
	return ""
}

// walkTS calls fn for every .ts file under dir of the project as it was at prepare (files this
// job created are skipped), at most limit files.
func (v *v2) walkTS(dir string, limit int, fn func(rel string, data []byte)) {
	seen := 0
	_ = filepath.WalkDir(filepath.Join(v.proj, filepath.FromSlash(dir)), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".ts") || seen >= limit {
			return nil
		}
		rel, err := filepath.Rel(v.proj, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if v.created[rel] {
			return nil
		}
		seen++
		if data, ok := v.original(rel); ok && len(data) <= MaxReadFileBytes {
			fn(rel, data)
		}
		return nil
	})
}

// areaImports is the import allow-list of a contract area: the bare/alias imports of its
// existing files. A new module folder (no file yet) can then import what its sibling modules
// import (zod, @api/core/graphql-client, ...); the deny floor still applies.
func (v *v2) areaImports(rel string) map[string]bool {
	area := contractAreaOf(rel)
	if area == "" {
		return nil
	}
	if m, ok := v.areaImps[area]; ok {
		return m
	}
	var srcs []string
	v.walkTS(area, 3000, func(_ string, data []byte) { srcs = append(srcs, string(data)) })
	m := AllowedImportsFrom(srcs...)
	v.areaImps[area] = m
	return m
}

// apiSpecAliases are the @api/ and @data/ aliases an API spec may import: every contract file
// (src/api/rest, src/api/graphql, src/data) existing at prepare or written by this job, minus the
// deny floor (DB and credential helpers), plus the bare/alias imports of the existing API specs.
func (v *v2) apiSpecAliases() map[string]bool {
	base, ok := v.areaImps["spec:api"]
	if !ok {
		base = map[string]bool{}
		for _, area := range []string{"src/api/rest", "src/api/graphql", "src/data"} {
			v.walkTS(area, 3000, func(rel string, _ []byte) {
				if a := contractAlias(rel); a != "" {
					base[a] = true
				}
			})
		}
		var srcs []string
		v.walkTS("tests/api", 3000, func(_ string, data []byte) { srcs = append(srcs, string(data)) })
		for k := range AllowedImportsFrom(srcs...) {
			base[k] = true
		}
		v.areaImps["spec:api"] = base
	}
	out := make(map[string]bool, len(base))
	for k := range base {
		out[k] = true
	}
	for _, f := range v.files { // the job's own contract files appear during the job
		if a := contractAlias(f.Path); a != "" {
			out[a] = true
		}
	}
	return out
}

// contractAlias is the @api/ or @data/ import alias of a contract file ("" for other paths and
// for files on the import deny floor).
func contractAlias(rel string) string {
	var alias string
	switch {
	case strings.HasPrefix(rel, "src/api/rest/"), strings.HasPrefix(rel, "src/api/graphql/"):
		alias = "@api/" + strings.TrimPrefix(rel, "src/api/")
	case strings.HasPrefix(rel, "src/data/"):
		alias = "@data/" + strings.TrimPrefix(rel, "src/data/")
	default:
		return ""
	}
	alias = strings.TrimSuffix(alias, ".ts")
	if _, denied := ImportDenied(alias, ""); denied {
		return ""
	}
	return alias
}

// startSlice opens the slice conversation: the role prompt, the case, the app's page object
// listing and up to 4 page objects of the route (served unclipped, marked servedFull).
func (v *v2) startSlice(ctx context.Context) error {
	if !v.web {
		return v.startContractSlice(ctx)
	}
	rc := v.newConv(RoleSlice, RoleSlice)
	var sb strings.Builder
	sb.WriteString(sliceRules)
	fmt.Fprintf(&sb, "\nCASE_CODE: %s\nLEVEL: %s\nSCENARIO:\n%s\n", v.code(), v.job.Case.Level, Clip(v.job.Case.Scenario, 4000))
	if v.job.Case.StoryCode != "" || v.job.Case.StoryText != "" {
		fmt.Fprintf(&sb, "USER STORY %s: %s\n", v.job.Case.StoryCode, Clip(v.job.Case.StoryText, 1500))
	}
	fmt.Fprintf(&sb, "\nAPP: %s (page objects live under src/web/%s/)\n", v.app, v.app)
	for _, r := range v.routes {
		if r.App == v.app {
			fmt.Fprintf(&sb, "ROUTE OF THE CASE (navigation map): %s (page objects: %s)\n", r.Path, strings.Join(r.PageObjects, ", "))
		}
	}
	sb.WriteString(v.readableRepos())
	list := rc.sess.Answer([]ReadRequest{{Op: ReadList, Target: RepoPath{Repo: RepoAutomation, Path: "src/web/" + v.app}}})
	rc.sess.StartTurn() // the backend's own listing does not count against the role's budget
	if len(list.Items) == 1 && list.Items[0].Status != ReadStatusRefused {
		sb.WriteString("\nLIST automation:src/web/" + v.app + "\n" + list.Items[0].Text + "\n")
	}
	if len(v.poFiles) > 0 {
		sb.WriteString("\n" + ReadPreface + "\n")
	}
	for _, p := range v.poFiles {
		text, full, err := rc.sess.ReadForPrompt(RepoPath{Repo: RepoAutomation, Path: p}, ReadFullBytes)
		if err != nil {
			v.ev(ctx, "warn", StepContext, "page object "+p+" not served: "+err.Error())
			continue
		}
		state := "full"
		if !full {
			state = "clipped"
		}
		fmt.Fprintf(&sb, "\nEXISTING PAGE OBJECT automation:%s (%s):\n```ts\n%s\n```\n", p, state, strings.TrimRight(text, "\n"))
	}
	if err := v.open(ctx, rc, StepContext, sb.String()); err != nil {
		return err
	}
	v.slice = rc
	return nil
}

// sliceReview is the web path: slice turn, check, review, until APPROVED (review_changes ≤ 2).
func (v *v2) sliceReview(ctx context.Context, feedback string) error {
	for {
		h, err := v.sliceTurn(ctx, feedback)
		if err != nil {
			return err
		}
		rv, err := v.reviewOnce(ctx, h)
		if err != nil {
			return err
		}
		if rv.Status == StatusApproved {
			if v.web {
				v.ev(ctx, "info", StepReview, "the page objects were approved")
			} else {
				v.ev(ctx, "info", StepReview, "the API contract layer was approved")
			}
			return nil
		}
		// CHANGES_REQUIRED
		findings := formatFindings(rv.Findings)
		v.ev(ctx, "warn", StepReview, PrefixReviewChanges+findings)
		if err := v.inc(ctx, StepReview, CounterReviewChanges, ""); err != nil {
			return err
		}
		v.reviewRec.Changes = v.counters.ReviewChanges
		v.set(ctx, "review", v.reviewRec)
		feedback = "The independent reviewer asked for changes (CHANGES_REQUIRED):\n" + findings +
			"\n\nFix them and return your result again (FILE blocks and one HANDOFF)."
	}
}

func formatFindings(fs []Finding) string {
	var b strings.Builder
	for i, f := range fs {
		if i >= 20 {
			break
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		rule := Clip(f.Rule, 200)
		if f.Policy != "" && !strings.Contains(rule, f.Policy) {
			rule = f.Policy + ": " + rule
		}
		fmt.Fprintf(&b, "- %s:%d [%s] %s", f.File, f.Line, rule, Clip(f.Fix, 600))
	}
	return Clip(b.String(), 3500)
}

// maxReviewPOFiles caps the page object files reviewPOFiles adds to the reviewer prompt.
const maxReviewPOFiles = 6

var poRefIdentRe = regexp.MustCompile(`^[A-Za-z_]\w*`)

// reviewPOFiles lists the page object files the reviewer must see beyond the changed files and the
// route's page objects: the files under src/web/<app>/ (as they are now, after the slice) that
// declare a class the handoff's coverage names, or that the coverage names by path, and the app
// registry (*.app.ts). Without them an audit-only handoff for a route the navigation map does not
// know reaches the reviewer with no page object source at all.
func (v *v2) reviewPOFiles(h *SliceHandoff) []string {
	classes := map[string]bool{}
	paths := map[string]bool{}
	for _, c := range h.Coverage {
		ref := strings.TrimPrefix(strings.TrimSpace(c.PageObject), RepoAutomation+":")
		if strings.HasSuffix(ref, ".ts") {
			paths[ref] = true
			continue
		}
		if m := poRefIdentRe.FindString(ref); m != "" {
			classes[m] = true
		}
	}
	skip := map[string]bool{}
	for _, p := range h.Changed {
		skip[p] = true
	}
	for _, p := range v.poFiles {
		skip[p] = true
	}
	var out []string
	root := filepath.Join(v.proj, "src", "web", v.app)
	seen := 0
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".ts") || seen >= 2000 || len(out) >= maxReviewPOFiles {
			return nil
		}
		seen++
		rel, err := filepath.Rel(v.proj, p)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if skip[rel] {
			return nil
		}
		want := paths[rel] || strings.HasSuffix(rel, ".app.ts")
		if !want && len(classes) > 0 {
			if info, err := d.Info(); err == nil && info.Size() <= MaxReadFileBytes {
				if data, err := os.ReadFile(p); err == nil {
					for _, m := range classDeclRe.FindAllStringSubmatch(string(data), -1) {
						if classes[m[1]] {
							want = true
							break
						}
					}
				}
			}
		}
		if want {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// maxDeletesPerTurn caps the files one slice handoff may delete.
const maxDeletesPerTurn = 4

var importSpecRe = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*|\brequire\s*\(\s*)['"]([^'"]+)['"]`)

// deletedPaths is every file an accepted slice handoff of this job deleted, in order.
func (v *v2) deletedPaths() []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range v.handoffs {
		for _, p := range h.Deleted {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// checkDeletes refuses a slice deletion unless the file is a .ts file under src/web/<app>/ the
// slice may write, existed before the job, was not written by the job, and no other source of the
// project (src/, tests/, config/) imports it.
func (v *v2) checkDeletes(paths []string) error {
	if len(paths) > maxDeletesPerTurn {
		return fmt.Errorf("HANDOFF deleted lists %d files; at most %d per reply", len(paths), maxDeletesPerTurn)
	}
	prefix := "src/web/" + v.app + "/"
	for _, p := range paths {
		if err := CleanRel(p, false); err != nil || !strings.HasPrefix(p, prefix) || !strings.HasSuffix(p, ".ts") {
			return fmt.Errorf("cannot delete %s: only .ts files under %s", Clip(p, 120), prefix)
		}
		if err := WriteGuard(RoleSlice, p, 0, v.guard); err != nil {
			return fmt.Errorf("cannot delete %s: %v", p, err)
		}
		if _, ok := v.fileRole[p]; ok {
			return fmt.Errorf("cannot delete %s: this job wrote it", p)
		}
		if _, existed := v.original(p); !existed {
			return fmt.Errorf("cannot delete %s: it did not exist before the job", p)
		}
		if _, err := os.Lstat(filepath.Join(v.proj, filepath.FromSlash(p))); err != nil {
			return fmt.Errorf("cannot delete %s: it does not exist", p)
		}
		if by := v.importersOf(p, paths); len(by) > 0 {
			return fmt.Errorf("cannot delete %s: imported by %s", p, strings.Join(by, ", "))
		}
	}
	return nil
}

// importersOf lists the project sources (src/, tests/, config/, outside node_modules) that import
// target by a relative or @web/ specifier, skipping the files of skip (deleted together).
func (v *v2) importersOf(target string, skip []string) []string {
	strip := func(p string) string {
		p = strings.TrimSuffix(strings.TrimSuffix(p, ".ts"), ".js")
		return strings.TrimSuffix(p, "/index")
	}
	want := strip(target)
	skipped := map[string]bool{}
	for _, p := range skip {
		skipped[p] = true
	}
	var out []string
	seen := 0
	for _, top := range []string{"src", "tests", "config"} {
		_ = filepath.WalkDir(filepath.Join(v.proj, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.IsDir() {
				if d.Name() == "node_modules" {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".ts") || seen >= 5000 || len(out) >= 5 {
				return nil
			}
			seen++
			rel, err := filepath.Rel(v.proj, p)
			if err != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if skipped[rel] {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return nil
			}
			for _, m := range importSpecRe.FindAllStringSubmatch(string(data), -1) {
				spec := m[1]
				var res string
				switch {
				case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
					res = path.Join(path.Dir(rel), spec)
				case strings.HasPrefix(spec, "@web/"):
					res = "src/web/" + strings.TrimPrefix(spec, "@web/")
				default:
					continue
				}
				if strip(res) == want {
					out = append(out, rel)
					break
				}
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// remove deletes the files of a slice handoff (checked by checkDeletes); the next checkpoint or
// commit stages the deletions (commitRels carries deletedPaths).
func (v *v2) remove(ctx context.Context, role string, paths []string) error {
	for _, p := range paths {
		v.ev(ctx, "info", StepWrite, "deleting "+p+" ("+role+")")
		if err := v.repo.DeleteRoleFile(v.ws, role, v.guard, p); err != nil {
			return v.fail(ctx, StepWrite, "could not delete %s: %v", p, err)
		}
	}
	return nil
}

// sliceTurn runs one slice turn (slice_fixes reset): refused replies and failed checks go back
// to the slice conversation; BLOCKED stops the job. It returns the accepted handoff.
func (v *v2) sliceTurn(ctx context.Context, feedback string) (*SliceHandoff, error) {
	if v.slice == nil {
		if err := v.startSlice(ctx); err != nil {
			return nil, err
		}
	}
	v.reset(ctx, CounterSliceFixes)
	if feedback != "" {
		v.slice.add("user", v.m.Redact.Redact(feedback), "feedback")
	}
	for {
		rr, refusal, err := v.turn(ctx, v.slice, StepSlice)
		if err != nil {
			return nil, err
		}
		if refusal == "" {
			h := rr.Handoff
			if h.Status == StatusBlocked {
				return nil, v.blocked(ctx, RoleSlice, h.BlockedReason)
			}
			if v.web && h.App != v.app {
				refusal = fmt.Sprintf("HANDOFF app is %q; the case's app is %s", Clip(h.App, 60), v.app)
			} else if !v.web && len(h.Deleted) > 0 {
				refusal = "the contract slice deletes no files: leave HANDOFF deleted empty"
			} else if err := v.checkReply(RoleSlice, v.slice, rr.Files); err != nil {
				refusal = err.Error()
			} else if err := v.checkDeletes(h.Deleted); err != nil {
				refusal = err.Error()
			} else if err := v.checkInherited(RoleSlice, rr.Files, h.Deleted); err != nil {
				refusal = err.Error()
			}
		}
		if refusal != "" {
			v.ev(ctx, "warn", StepSlice, PrefixRefusedEvent+refusal)
			if err := v.inc(ctx, StepSlice, CounterSliceFixes, ""); err != nil {
				return nil, err
			}
			v.slice.add("user", refusalMsg(refusal, "Return your corrected result (FILE blocks and one HANDOFF)."), "refusal")
			continue
		}
		h := rr.Handoff
		if err := v.remove(ctx, RoleSlice, h.Deleted); err != nil {
			return nil, err
		}
		v.handoffs = append(v.handoffs, *h)
		if err := v.write(ctx, RoleSlice, rr.Files); err != nil {
			return nil, err
		}
		v.set(ctx, "handoffs", v.handoffs)
		if len(rr.Files) == 0 && len(h.Deleted) == 0 {
			if v.web {
				v.ev(ctx, "info", StepSlice, "audit only: the existing page objects cover the case")
			} else {
				v.ev(ctx, "info", StepSlice, "audit only: the existing API contract layer covers the case")
			}
			return h, nil
		}
		fresh, err := v.check(ctx)
		if err != nil {
			return nil, err
		}
		if fresh == "" {
			return h, nil
		}
		if err := v.inc(ctx, StepCheck, CounterSliceFixes, ""); err != nil {
			return nil, err
		}
		v.slice.add("user", v.m.Redact.Redact("The static check (typecheck, lint, format) found new errors in the files:\n"+fresh+
			"\n\nFix them and return your result again (FILE blocks and one HANDOFF)."), "run_result")
	}
}

// PrefixRefusedEvent is v1's refused-reply event prefix (learnloop.PrefixRefused).
const PrefixRefusedEvent = "the reply was refused: "

// reviewOnce runs one review in a new conversation (§7.2 review).
func (v *v2) reviewOnce(ctx context.Context, h *SliceHandoff) (*Review, error) {
	v.reviews++
	v.reset(ctx, CounterReviewerRefusals)
	rc := v.newConv(RoleReviewer, fmt.Sprintf("%s-%d", RoleReviewer, v.reviews))
	var sb strings.Builder
	if v.web {
		sb.WriteString(reviewerRules + v.findingNote())
		fmt.Fprintf(&sb, "\nCASE_CODE: %s\nSCENARIO:\n%s\nAPP: %s\n", v.code(), Clip(v.job.Case.Scenario, 4000), v.app)
	} else {
		sb.WriteString(apiReviewerRules + v.findingNote())
		fmt.Fprintf(&sb, "\nCASE_CODE: %s\nLEVEL: %s\nSCENARIO:\n%s\nCONTRACT FOLDER: src/api/%s/\n", v.code(), v.job.Case.Level, Clip(v.job.Case.Scenario, 4000), v.lane)
	}
	hj, _ := json.MarshalIndent(h, "", "  ")
	sb.WriteString("\nSLICE HANDOFF:\n```json\n" + string(hj) + "\n```\n\n" + ReadPreface + "\n")
	served := map[string]bool{}
	serve := func(rp RepoPath, label string) {
		if served[rp.String()] {
			return
		}
		served[rp.String()] = true
		text, full, err := rc.sess.ReadForPrompt(rp, ReadFullBytes)
		if err != nil {
			fmt.Fprintf(&sb, "\n%s %s: [not served: %s]\n", label, rp, Clip(err.Error(), 120))
			return
		}
		state := "full"
		if !full {
			state = "clipped"
		}
		block := fmt.Sprintf("\n%s %s (%s):\n```\n%s\n```\n", label, rp, state, strings.TrimRight(text, "\n"))
		sb.WriteString(block)
		if label != "CHANGED FILE" {
			rc.optional = append(rc.optional, optionalBlock{block, fmt.Sprintf("\n%s %s: [not included to save room: NEED it]\n", label, rp)})
		}
	}
	for _, p := range h.Changed {
		// A file the job only extended with INSERT may be too large to serve: show the added lines.
		if v.serveInsertExcerpt(&sb, rc.sess, p, served) {
			continue
		}
		serve(RepoPath{Repo: RepoAutomation, Path: p}, "CHANGED FILE")
	}
	if v.web {
		for _, p := range v.poFiles {
			serve(RepoPath{Repo: RepoAutomation, Path: p}, "PAGE OBJECT OF THE ROUTE")
		}
		for _, p := range v.reviewPOFiles(h) {
			serve(RepoPath{Repo: RepoAutomation, Path: p}, "PAGE OBJECT OF THE HANDOFF")
		}
	}
	srcs := append(append([]string(nil), h.FrontendSources...), h.Sources...)
	for i, s := range srcs {
		if i >= 8 {
			break
		}
		rp, err := ParseRepoPath(s)
		if err != nil {
			if _, ok := v.man.Repos["frontend"]; ok && CleanRel(s, false) == nil {
				rp = RepoPath{Repo: "frontend", Path: s}
			} else {
				fmt.Fprintf(&sb, "\nFRONTEND SOURCE %q: [not served: not a <repo>:<path>]\n", Clip(s, 120))
				continue
			}
		}
		label := "FRONTEND SOURCE"
		if rp.Repo != "frontend" {
			label = "SOURCE"
		}
		serve(rp, label)
	}
	if err := v.open(ctx, rc, StepReview, sb.String()); err != nil {
		return nil, err
	}
	example := "automation:src/web/<app>/<file>.page.ts"
	if !v.web {
		example = "automation:src/api/" + v.lane + "/<service or endpoint>/<module>/<file>.ts"
	}
	rv, err := v.askReview(ctx, rc, example)
	if err != nil {
		return nil, err
	}
	v.review = rv
	v.reviewRec = &ReviewRecord{Status: rv.Status, Changes: v.counters.ReviewChanges, FindingsCount: len(rv.Findings)}
	v.set(ctx, "review", v.reviewRec)
	if rv.Status == StatusBlocked {
		return nil, v.blocked(ctx, RoleReviewer, rv.BlockedReason)
	}
	return rv, nil
}

// findingNote tells a reviewer how to cite the coding policy ("" without one).
func (v *v2) findingNote() string {
	if v.policy == nil {
		return ""
	}
	return policyFindingNote
}

// ---------------------------------------------------------------------------------------------
// spec, run

// startSpec opens the spec conversation: v1's context plus the approved page objects and the
// reviewer's verdict.
func (v *v2) startSpec(ctx context.Context) error {
	rc := v.newConv(RoleSpec, RoleSpec)
	var sb strings.Builder
	sb.WriteString(v.hostFixtureRules(specRulesV2))
	sb.WriteString("\n" + v.specRest)
	switch {
	case v.web:
		fmt.Fprintf(&sb, "\nAPP: %s\nSPEC PATH: %s\n", v.app, caseSpecPathHint(GuardScope{Code: v.code(), Kind: "fullstack", App: v.app}))
		sb.WriteString(v.pageObjectBlock(rc))
	default:
		fmt.Fprintf(&sb, "\nSPEC PATH: %s\n", caseSpecPathHint(v.guard))
		if v.contract {
			sb.WriteString(v.pageObjectBlock(rc))
		}
	}
	if err := v.open(ctx, rc, StepGenerate, sb.String()); err != nil {
		return err
	}
	v.spec = rc
	return nil
}

// pageObjectBlock serves the approved page objects (the slice files and the route's page objects)
// and the reviewer's verdict to the spec role.
func (v *v2) pageObjectBlock(rc *roleConv) string {
	var sb strings.Builder
	if v.web {
		sb.WriteString("\nAPPROVED PAGE OBJECTS (use only these from a web spec):\n" + ReadPreface + "\n")
	} else {
		sb.WriteString("\nAPPROVED API CONTRACT LAYER (call the service only through these and the existing clients; never write src/api/** or src/data/** yourself):\n" + ReadPreface + "\n")
	}
	seen := map[string]bool{}
	var paths []string
	for _, f := range v.files {
		if f.Role == RoleSlice {
			paths = append(paths, f.Path)
		}
	}
	paths = append(paths, v.poFiles...)
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		rp := RepoPath{Repo: RepoAutomation, Path: p}
		var text string
		var err error
		label := "// automation:" + p
		if base, existed := v.original(p); existed && v.insertedFile(p) {
			// An extended file shows the lines the slice added (with context); the rest is unchanged.
			text, err = rc.sess.ReadExcerptForPrompt(rp, string(base), v.insertMask[p], ReadFullBytes)
			label += " (extended: the added lines are marked \"+\" after their line number; NEED a range for more)"
		} else {
			text, _, err = rc.sess.ReadForPrompt(rp, ReadFullBytes)
		}
		if err != nil {
			continue
		}
		block := fmt.Sprintf("\n%s\n```ts\n%s\n```\n", label, strings.TrimRight(text, "\n"))
		sb.WriteString(block)
		rc.optional = append(rc.optional, optionalBlock{block, fmt.Sprintf("\n// automation:%s [not included to save room: NEED it]\n", p)})
	}
	if v.review != nil {
		rj, _ := json.Marshal(v.review)
		sb.WriteString("\nREVIEWER'S VERDICT: " + string(rj) + "\n")
	}
	return sb.String()
}

// specRound runs one spec round (spec_repairs reset): spec -> check -> spec review (with a coding
// policy) -> run until the spec passes;
// NEEDS_PAGE_OBJECT goes through slice -> check -> review and back.
func (v *v2) specRound(ctx context.Context, feedback string) error {
	step := StepGenerate
	if v.spec == nil {
		if err := v.startSpec(ctx); err != nil {
			return err
		}
	} else {
		step = StepRepair
	}
	v.reset(ctx, CounterSpecRepairs)
	if feedback != "" {
		v.spec.add("user", v.m.Redact.Redact(feedback), "feedback")
	}
	for {
		rr, refusal, err := v.turn(ctx, v.spec, step)
		if err != nil {
			return err
		}
		if refusal == "" && rr.SpecHandoff != nil {
			h := rr.SpecHandoff
			if h.Status == StatusBlocked {
				return v.blocked(ctx, RoleSpec, h.BlockedReason)
			}
			webNeed := h.Status == StatusNeedsPageObject && v.web
			apiNeed := h.Status == StatusNeedsContract && v.contract
			switch {
			case h.Status == StatusNeedsPageObject && !v.web:
				refusal = "NEEDS_PAGE_OBJECT is only for web cases; this is an API case"
				if v.contract {
					refusal += " (answer NEEDS_CONTRACT for a missing operation, schema, client method, factory or kit)"
				}
			case h.Status == StatusNeedsContract && !v.contract:
				refusal = "NEEDS_CONTRACT is only for API cases with a contract slice; write what you need under " + helperFolderHint(v.guard) + " or answer BLOCKED"
			case apiNeed:
				v.ev(ctx, "info", step, "the spec role needs more of the API contract layer: "+Clip(h.Reason, 600))
				if err := v.inc(ctx, step, CounterPORequests, ""); err != nil {
					return err
				}
				if err := v.inc(ctx, step, CounterSpecRepairs, "the spec role still needs more of the contract layer: "+Clip(h.Reason, 300)); err != nil {
					return err
				}
				if err := v.sliceReview(ctx, "The spec role needs more from the API contract layer:\n"+h.Reason+
					"\n\nAdd or change the contract files and return your result again (FILE blocks and one HANDOFF)."); err != nil {
					return err
				}
				v.spec.add("user", v.m.Redact.Redact("The API contract layer was updated and approved."+v.pageObjectBlock(v.spec)+
					"\nReturn the case's spec now (FILE blocks)."), "feedback")
				step = StepRepair
				continue
			case webNeed:
				v.ev(ctx, "info", step, "the spec role needs a page object: "+Clip(h.Reason, 600))
				if err := v.inc(ctx, step, CounterPORequests, ""); err != nil {
					return err
				}
				if err := v.inc(ctx, step, CounterSpecRepairs, "the spec role still needs a page object: "+Clip(h.Reason, 300)); err != nil {
					return err
				}
				if err := v.sliceReview(ctx, "The spec role needs more from the page objects:\n"+h.Reason+
					"\n\nAdd or change the page objects and return your result again (FILE blocks and one HANDOFF)."); err != nil {
					return err
				}
				v.spec.add("user", v.m.Redact.Redact("The page objects were updated and approved."+v.pageObjectBlock(v.spec)+
					"\nReturn the case's spec now (FILE blocks)."), "feedback")
				step = StepRepair
				continue
			}
		}
		if refusal == "" {
			if err := v.checkReply(RoleSpec, v.spec, rr.Files); err != nil {
				refusal = err.Error()
			} else if err := v.checkInherited(RoleSpec, rr.Files, nil); err != nil {
				refusal = err.Error()
			}
		}
		if refusal != "" {
			v.ev(ctx, "warn", step, PrefixRefusedEvent+refusal)
			if err := v.inc(ctx, step, CounterSpecRepairs, "invalid reply: "+Clip(refusal, 300)); err != nil {
				return err
			}
			v.spec.add("user", refusalMsg(refusal, "Return the complete corrected files in the required format."), "refusal")
			step = StepRepair
			continue
		}
		if err := v.write(ctx, RoleSpec, rr.Files); err != nil {
			return err
		}
		fresh, err := v.check(ctx)
		if err != nil {
			return err
		}
		if fresh != "" {
			if err := v.inc(ctx, StepCheck, CounterSpecRepairs, "check: "+Clip(firstLine(fresh), 300)); err != nil {
				return err
			}
			v.spec.add("user", v.m.Redact.Redact("The static check (typecheck, lint, format) found new errors in the files:\n"+fresh+
				"\n\nFix them. Return the complete corrected files in the required format."), "run_result")
			step = StepRepair
			continue
		}
		changes, err := v.reviewSpec(ctx)
		if err != nil {
			return err
		}
		if changes != "" {
			// Bounded by spec_review_changes; the fixes get their own repair budget.
			v.reset(ctx, CounterSpecRepairs)
			v.spec.add("user", v.m.Redact.Redact(changes), "feedback")
			step = StepRepair
			continue
		}
		pass, msg, tail, err := v.run(ctx)
		if err != nil {
			return err
		}
		if pass {
			return nil
		}
		if err := v.inc(ctx, StepRun, CounterSpecRepairs, msg); err != nil {
			return err
		}
		v.spec.add("user", v.m.Redact.Redact(fmt.Sprintf("The spec was run against staging with --repeat-each=%d and did not pass: %s\nOutput tail:\n%s\n\nFix the spec. Return the complete corrected files in the required format.",
			v.repeat, msg, Clip(tail, 3500))), "run_result")
		step = StepRepair
	}
}

// run executes the spec with repeat_each and applies RepeatVerdict (§7.2 run).
func (v *v2) run(ctx context.Context) (bool, string, string, error) {
	spec := v.specPath()
	v.ev(ctx, "info", StepRun, fmt.Sprintf("running %s (--repeat-each=%d)", spec, v.repeat))
	res, err := v.m.Exec.RunCase(ctx, RunRequest{Workspace: v.ws, CaseCode: v.code(), SpecPath: spec, Repair: v.runs, RepeatEach: v.repeat}, v.emit(StepRun))
	v.runs++
	if err != nil {
		return false, "", "", v.fail(ctx, StepRun, "the executor run failed: %v", err)
	}
	out := v.judge(res)
	v.setVerdict(ctx, out)
	if out.Pass {
		v.ev(ctx, "info", StepRun, "the spec passed")
		return true, out.Message, "", nil
	}
	notPass := "the spec did not pass: " + out.Message
	if x := FailureExcerpt(res.Tail); x != "" {
		notPass += "\n" + x
	}
	v.ev(ctx, "warn", StepRun, notPass)
	if why := envFailure(res.Tail); why != "" {
		return false, "", "", v.fail(ctx, StepRun, "the run failed before any test was collected (%s); fix the automation repo's environment (env file on the executor host), then retry", why)
	}
	return false, out.Message, res.Tail, nil
}

// judge is the verdict of one executor run: every attempt of the case's tests must have passed.
func (v *v2) judge(res RunResult) *RunVerdict {
	out := RepeatOutcome{Results: map[string]int{}, Message: "the executor returned no report"}
	if res.Report != nil {
		out = RepeatVerdictFromResult(res.Report, v.code(), v.repeat)
	}
	return &RunVerdict{Pass: out.Pass, Message: out.Message, RepeatEach: v.repeat, Tests: out.Tests, Results: out.Results}
}

// report is the passed/failed/skipped count of the verdict.
func (r *RunVerdict) report() map[string]int {
	return map[string]int{"passed": r.Results["passed"], "failed": r.Results["failed"] + r.Results["timedOut"] + r.Results["interrupted"], "skipped": r.Results["skipped"]}
}

func (v *v2) setVerdict(ctx context.Context, r *RunVerdict) {
	v.verdict = r
	v.set(ctx, "run_verdict", r)
	v.set(ctx, "report", r.report())
}

// ---------------------------------------------------------------------------------------------
// catalog

var epicFileRe = regexp.MustCompile(`^docs/test-catalog/[A-Za-z0-9._/-]+\.md$`)

// catalog flips the case's row to automated in its epic file (§7.2 catalog), from the base
// commit's version of the file after a change round, and checks it (catalog + format).
func (v *v2) catalog(ctx context.Context) error {
	if v.m.Catalog == nil {
		return v.fail(ctx, StepCatalog, "the catalog renderer is not configured")
	}
	spec := v.specPath()
	v.ev(ctx, "info", StepCatalog, "marking "+v.code()+" automated in the test catalog")
	files, err := v.repo.ReadDocs(v.ws)
	if err != nil {
		return v.fail(ctx, StepCatalog, "reading the catalog failed: %v", err)
	}
	if v.epicFile != "" {
		base, err := v.repo.ReadAt(v.ws, v.baseSHA, v.epicFile)
		if err != nil {
			return v.fail(ctx, StepCatalog, "reading %s at the base commit failed: %v", v.epicFile, err)
		}
		files[v.epicFile] = base
	}
	file, content, err := v.m.Catalog.RenderAutomated(files, v.code(), []string{spec})
	if err != nil {
		return v.fail(ctx, StepCatalog, "the catalog row could not be written: %v", err)
	}
	if !epicFileRe.MatchString(file) || strings.Contains(file, "..") {
		return v.fail(ctx, StepCatalog, "the catalog renderer named %q, not an epic file", file)
	}
	if !v.baselined[file] {
		res, err := v.chk.Check(ctx, v.ws, []string{"format"}, []string{file}, v.emit(StepCatalog))
		if err != nil {
			return v.fail(ctx, StepCatalog, "the baseline check could not run: %v", err)
		}
		v.baselined[file] = true
		v.baselineRec.Files[file] = errorKeys(res)
		for _, k := range v.baselineRec.Files[file] {
			v.baseline[k] = true
		}
		v.set(ctx, "check_baseline", v.baselineRec)
	}
	if err := v.repo.WriteCatalog(v.ws, file, content); err != nil {
		return v.fail(ctx, StepCatalog, "writing %s failed: %v", file, err)
	}
	v.epicFile = file
	v.set(ctx, "epic_file", file)
	res, err := v.chk.Check(ctx, v.ws, []string{"catalog", "format"}, []string{file}, v.emit(StepCatalog))
	if err != nil {
		return v.fail(ctx, StepCatalog, "the catalog check could not run: %v", err)
	}
	var fresh []string
	for _, k := range errorKeys(res) {
		if !v.baseline[k] {
			fresh = append(fresh, k)
		}
	}
	if len(fresh) > 0 {
		return v.fail(ctx, StepCatalog, "the catalog check failed: %s", Clip(strings.Join(fresh, "; "), 700))
	}
	v.ev(ctx, "info", StepCatalog, file+": "+v.code()+" reads automated; the catalog check passed")
	return v.checkpoint(ctx, "catalog")
}

// ---------------------------------------------------------------------------------------------
// approval, push, pr

func (v *v2) filesByRole() map[string][]string {
	out := map[string][]string{RoleSlice: {}, RoleSpec: {}}
	for _, f := range v.files {
		out[f.Role] = append(out[f.Role], f.Path)
	}
	return out
}

func (v *v2) passedText() string {
	if v.verdict != nil && v.verdict.Pass {
		return fmt.Sprintf("passed %d×", v.verdict.RepeatEach)
	}
	return "not passed"
}

func (v *v2) card(stat string) ApprovalCard {
	c := ApprovalCard{FilesByRole: v.filesByRole(), EpicFile: v.epicFile, Review: v.reviewRec, Check: v.checkRec,
		Passed: v.passedText(), DiffStat: Clip(stat, 1500)}
	if r := v.specRev; r != nil {
		c.SpecReview = &ReviewRecord{Status: r.Status, Changes: r.Changes, FindingsCount: r.FindingsCount}
	}
	if n := len(v.handoffs); n > 0 {
		h := v.handoffs[n-1]
		c.Handoff = &HandoffSummary{Status: h.Status, App: h.App, Route: h.Route, Changed: h.Changed, Deleted: v.deletedPaths(), Assumptions: h.Assumptions}
	}
	return c
}

func (v *v2) cardText(c ApprovalCard) string {
	var b strings.Builder
	for _, role := range []string{RoleSlice, RoleSpec} {
		if fs := c.FilesByRole[role]; len(fs) > 0 {
			fmt.Fprintf(&b, "%s files: %s\n", role, strings.Join(fs, ", "))
		}
	}
	if c.Handoff != nil && len(c.Handoff.Deleted) > 0 {
		fmt.Fprintf(&b, "slice deletions: %s\n", strings.Join(c.Handoff.Deleted, ", "))
	}
	if c.EpicFile != "" {
		fmt.Fprintf(&b, "catalog: %s\n", c.EpicFile)
	}
	if c.Handoff != nil {
		fmt.Fprintf(&b, "slice handoff: %s, app %s, route %s, %d changed\n", c.Handoff.Status, c.Handoff.App, c.Handoff.Route, len(c.Handoff.Changed))
	}
	if c.Review != nil {
		fmt.Fprintf(&b, "review: %s (%d finding(s), %d change round(s))\n", c.Review.Status, c.Review.FindingsCount, c.Review.Changes)
	}
	if c.SpecReview != nil {
		fmt.Fprintf(&b, "spec review: %s (%d finding(s), %d change round(s))\n", c.SpecReview.Status, c.SpecReview.FindingsCount, c.SpecReview.Changes)
	}
	if c.Check != nil {
		state := "green"
		if !c.Check.OK {
			state = fmt.Sprintf("%d new error(s)", len(c.Check.NewErrors))
		}
		fmt.Fprintf(&b, "check: %s\n", state)
	}
	fmt.Fprintf(&b, "run: %s\n", c.Passed)
	return b.String()
}

func (v *v2) commitRels() []string {
	rels := v.filePaths()
	rels = append(rels, v.deletedPaths()...)
	if v.epicFile != "" {
		rels = append(rels, v.epicFile)
	}
	return rels
}

func (v *v2) approve(ctx context.Context, ext string) (*Approval, error) {
	job := v.job
	stat, err := v.repo.DiffStatFiles(ctx, v.ws, v.commitRels())
	if err != nil {
		stat = "(diff stat unavailable)"
	}
	c := v.card(stat)
	v.set(ctx, "approval_card", c)
	text := v.cardText(c)
	var inbox Inbox
	if job.GaosProductID != "" && v.m.Inbox != nil {
		inbox = v.m.Inbox
	}
	a, err := AwaitApproval(ctx, AwaitDeps{
		HoldChanges: func() bool { return ai.Off(v.m.LLM) },
		Approvals:   v.m.Approvals, Inbox: inbox, Poll: v.m.Poll, GaosPoll: v.m.GaosPoll, TTL: v.m.ApprovalTTL,
		Now: v.m.now, Sleep: v.m.sleep,
		Event: func(level, msg string) { v.ev(ctx, level, StepApproval, msg) },
	}, AwaitRequest{
		JobID: job.ID, ProductID: job.ProductID, CaseCode: job.Case.Code, ExternalID: ext,
		GaosProductID: job.GaosProductID, LogPrefix: "caseauto",
		WaitingMsg: fmt.Sprintf("waiting for approval of %d file(s)\n%s%s", len(v.commitRels()), text, Clip(stat, 400)),
		Item: gaossync.InboxCreate{
			Title:    Clip(v.m.Redact.Redact(fmt.Sprintf("Approve automation PR for %s", job.Case.Code)), 120),
			Question: Clip(v.m.Redact.Redact(fmt.Sprintf("QA tools wrote page objects and a spec for %s following the automation repo's SOP (%s). Open a pull request on the automation repo?", job.Case.Code, v.passedText())), 500),
			Context:  Clip(v.m.Redact.Redact(fmt.Sprintf("Product: %s\n%s%s\nJob: %s", job.ProductName, text, Clip(stat, 600), job.JobURL)), 1500),
			Options: []gaossync.InboxOption{
				{Label: "Approve", Description: "Commit, push the branch and open the pull request"},
				{Label: "Reject", Description: "Discard the generated files"},
				{Label: "Needs changes", Description: "Reply with what to change; the spec role reworks it"},
			},
		},
	})
	var af *ApprovalFailure
	if errors.As(err, &af) {
		return nil, v.fail(ctx, StepApproval, "%s", af.Msg)
	}
	return a, err
}

// finish is the approval loop (change rounds ≤ 2, each re-running the spec round and the
// catalog step), then publish.
func (v *v2) finish(ctx context.Context) (*Outcome, error) {
	job := v.job
	if v.m.AutoPR {
		v.m.closeOpenApprovals(ctx, job.ID)
		return v.publish(ctx, autoApproval(job.ID))
	}
	for round := 0; ; round++ {
		ext := fmt.Sprintf("qa-%s-pr", job.ID)
		if round > 0 {
			ext = fmt.Sprintf("qa-%s-pr%d", job.ID, round+1)
		}
		ap, err := v.approve(ctx, ext)
		if err != nil {
			return nil, err
		}
		switch ap.Status {
		case ApprovalApproved:
			return v.publish(ctx, ap)
		case ApprovalRejected:
			return nil, v.fail(ctx, StepApproval, "rejected%s", byText(ap))
		case ApprovalExpired:
			return nil, v.fail(ctx, StepApproval, "approval expired")
		case ApprovalChanges:
			if err := v.inc(ctx, StepApproval, CounterChangeRounds, byText(ap)); err != nil {
				return nil, err
			}
			v.ev(ctx, "info", StepApproval, "changes requested"+byText(ap))
			if err := v.reopenSpec(ctx); err != nil {
				return nil, err
			}
			if err := v.specRound(ctx, "A reviewer asked for changes:\n"+Clip(ap.Text, 1000)+
				"\n\nReturn the complete corrected files in the same format (or a HANDOFF with NEEDS_PAGE_OBJECT)."); err != nil {
				return nil, err
			}
			if err := v.catalog(ctx); err != nil {
				return nil, err
			}
		default:
			return nil, v.fail(ctx, StepApproval, "unexpected approval status %q", ap.Status)
		}
	}
}

// reopenSpec starts the spec conversation of a resumed job again, with the files it wrote.
func (v *v2) reopenSpec(ctx context.Context) error {
	if v.spec != nil {
		return nil
	}
	if err := v.startSpec(ctx); err != nil {
		return err
	}
	var files strings.Builder
	for _, p := range v.specFiles() {
		if b, err := v.m.Repo.ReadFile(v.ws, p); err == nil {
			files.WriteString(render(GeneratedFile{Path: p, Content: string(b)}) + "\n")
		}
	}
	v.spec.add("assistant", v.m.Redact.Redact(files.String()), "reply")
	return nil
}

// evidenceBlock is the SOP §10 evidence of the PR body.
func (v *v2) evidenceBlock() string {
	tests := 0
	if v.verdict != nil {
		tests = v.verdict.Tests
	}
	return fmt.Sprintf("```text\nTEST_ENV: staging\nnpx playwright test %s -g \"%s\" --workers=1 --retries=0 --repeat-each=%d\nresult: %s (%d test(s))\nresidue: not verified by the QA tools\n```",
		v.specPath(), v.code(), v.repeat, v.passedText(), tests)
}

// publish commits exactly the job's files and the epic file, pushes, opens the pull request and
// records auto_merge = refused:multi-file (decision 9).
func (v *v2) publish(ctx context.Context, ap *Approval) (*Outcome, error) {
	job := v.job
	if !v.specReviewed() {
		return nil, v.fail(ctx, StepReview, "the spec changed after its review; it is not published")
	}
	spec := v.specPath()
	content := ""
	if b, err := v.m.Repo.ReadFile(v.ws, spec); err == nil {
		content = string(b)
	}
	title := specTitle(content, job.Case.Code)
	if title == "" {
		title = firstLine(job.Case.Scenario)
	}
	if title == "" {
		title = job.Case.Code
	}
	title = Clip(v.m.Redact.Redact(title), 72)
	msg := fmt.Sprintf("test(%s): automate %s", job.Case.Code, title)
	v.set(ctx, "pushed_sha", "")
	v.set(ctx, "auto_merge", "")
	v.ev(ctx, "info", StepPush, "approved"+byText(ap)+"; committing and pushing "+job.Branch)
	if v.m.AutoPR && v.m.cp != nil {
		rels := v.commitRels()
		if err := v.m.checkpoint(ctx, job, "passed", rels, false, func(string) error {
			return v.repo.CommitFiles(ctx, v.ws, msg, rels)
		}); err != nil {
			return nil, err
		}
	} else {
		if err := v.repo.CommitFiles(ctx, v.ws, msg, v.commitRels()); err != nil {
			return nil, v.fail(ctx, StepPush, "commit failed: %v", err)
		}
		if err := v.m.Repo.Push(ctx, v.ws); err != nil {
			return nil, v.fail(ctx, StepPush, "push failed: %v", err)
		}
	}
	url, ready, _, err := v.m.finalPR(ctx, job, v.ws, readyTitle(msg), func() string { return v.prBody(ap) }, v.conflictJob(msg))
	if err != nil {
		return nil, v.fail(ctx, StepPR, "opening the pull request failed: %v", err)
	}
	// Read after finalPR: its rebase onto the base (CASE_AUTO_PR.md §3.3) may have rewritten HEAD.
	if hr, ok := v.m.Repo.(HeadReader); ok {
		if sha, err := hr.HeadSHA(ctx, v.ws); err == nil && shaRe.MatchString(sha) {
			v.set(ctx, "pushed_sha", sha)
		}
	}
	if ready {
		v.m.readySignals(ctx, job, v.ws, url, "Run on staging: "+v.passedText()+".")
	}
	v.set(ctx, "pr_url", url)
	v.ev(ctx, "info", StepDone, "pull request opened: "+url)
	v.set(ctx, "auto_merge", AutoMergeRefusedMultiFile)
	v.ev(ctx, "warn", StepDone, "auto-merge not enabled (multi-file); a person merges the pull request")
	return &Outcome{PRURL: url, SpecPath: spec, Repairs: v.runs - 1}, nil
}

func (v *v2) inherit(p string, added bool) {
	if v.inherited == nil {
		v.inherited = map[string]bool{}
	}
	v.inherited[p] = added
}

// adoptBranchFiles: a job that continues an earlier job's open pull request (CASE_AUTO_PR.md
// §3.1) starts on that branch, so the files it added (the earlier spec, page objects...) are on
// disk. They count as created by this job, not as files that existed at prepare: the spec role may
// rewrite them and no lint baseline is taken for them. A listing error only warns.
func (v *v2) adoptBranchFiles(ctx context.Context) error {
	if v.job.ReusePRURL == "" {
		return nil
	}
	bf, ok := v.m.Repo.(BranchFiler)
	if !ok {
		return nil
	}
	files, err := bf.BranchAddedFiles(ctx, v.ws)
	if err != nil {
		v.ev(ctx, "warn", StepPrepare, "could not list the files of the reused branch: "+Clip(v.m.Redact.Redact(err.Error()), 300))
		return nil
	}
	for _, f := range files {
		v.orig[f] = origEntry{}
		v.created[f] = true
		v.inherit(f, true)
	}
	if bm, ok := v.m.Repo.(BranchModifier); ok {
		mod, err := bm.BranchModifiedFiles(ctx, v.ws)
		if err != nil {
			v.ev(ctx, "warn", StepPrepare, "could not list the changed files of the reused branch: "+Clip(v.m.Redact.Redact(err.Error()), 300))
		}
		for _, f := range mod {
			v.inherit(f, false)
		}
	}
	if len(files) > 0 {
		v.ev(ctx, "info", StepPrepare, fmt.Sprintf("the reused branch already adds %d file(s); this job may rewrite them", len(files)))
	}
	return nil
}
