package caseauto

// Results and validation of the v2 roles (CASE_AUTOMATION_AGENT.md §6): the reply shapes of the
// slice, reviewer and spec roles (§6.1), the per-role write rules and the protected floor (§6.2),
// the per-kind import allow-list with its deny floor (§6.3) and the source checks (§6.4).
//
// Entry points for the v2 machine:
//   - ParseRoleReply: a result reply -> files + HANDOFF/REVIEW (strict JSON).
//   - CheckReply: every rule of §6.2-§6.4 for the files of one reply (nothing is written before).
//   - WriteGuard: the stateless part of §6.2 (role table, floor, .ts, size), for the repo
//     adapter's own re-check before it writes (the "adapter guard").

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// Write limits (§6.2).
const (
	MaxWriteFileBytes  = 20 << 10 // per file, and the largest existing file a role may modify
	MaxReplyFiles      = 6
	MaxReplyTotalBytes = 60 << 10
	// MaxSplitChunkBytes is the size limit of every file once a split is required.
	MaxSplitChunkBytes = 10 << 10
)

// ErrSplitRequired marks a refusal that makes splitting into small files mandatory.
var ErrSplitRequired = errors.New("split required")

// splitHowTo tells the role how to split, so that existing importers keep working.
const splitHowTo = "Keep the original path, its exported names and public methods, and move parts into new files beside it that the original imports (the case spec stays one file; move helpers out of it)."

// checkSplit refuses a file over MaxWriteFileBytes and, after such a refusal, any file over MaxSplitChunkBytes.
func checkSplit(files []GeneratedFile, required bool) error {
	// The hard limit applies until a split is required; the chunk limit applies afterwards.
	limit := MaxWriteFileBytes
	if required {
		limit = MaxSplitChunkBytes
	}
	// Report the first file over the active limit.
	for _, f := range files {
		// An INSERT that adds too much is refused by WriteGuardInsert's own message, not split; the
		// 10 KiB split limit does not apply to INSERT (§6.5).
		if f.Insert {
			continue
		}
		if len(f.Content) > limit {
			return fmt.Errorf("%w: %s is %d bytes, over %d KiB: you MUST split it into files of at most %d KiB each (at most %d files and %d KiB per reply). %s",
				ErrSplitRequired, Clip(f.Path, 120), len(f.Content), limit>>10, MaxSplitChunkBytes>>10, MaxReplyFiles, MaxReplyTotalBytes>>10, splitHowTo)
		}
	}
	return nil
}

// File kinds for imports (§6.3) and source checks (§6.4).
const (
	FileKindSpec       = "spec"        // tests/**
	FileKindPageObject = "page_object" // src/web/**
	FileKindHelper     = "helper"      // src/api/**, src/data/**
)

// Handoff and review statuses (§6.1).
const (
	StatusReadyForReview  = "READY_FOR_REVIEW"
	StatusBlocked         = "BLOCKED"
	StatusApproved        = "APPROVED"
	StatusChangesRequired = "CHANGES_REQUIRED"
	StatusNeedsPageObject = "NEEDS_PAGE_OBJECT"
	StatusNeedsContract   = "NEEDS_CONTRACT"
)

// Lanes: which pipeline a case runs (its catalog level wins over the GAOS repo kind).
const (
	LaneWeb     = "web"     // WEB/E2E: page object slice, page object review, web spec
	LaneREST    = "rest"    // API: contract slice (src/api/rest), contract review, REST spec
	LaneGraphQL = "graphql" // GQL: contract slice (src/api/graphql), contract review, GraphQL spec
)

// LaneForLevel maps a catalog level to its lane ("" = unknown: the GAOS kind decides).
func LaneForLevel(level string) string {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "WEB", "E2E":
		return LaneWeb
	case "API", "REST":
		return LaneREST
	case "GQL", "GRAPHQL":
		return LaneGraphQL
	}
	return ""
}

// IsAPILane reports whether lane is one of the API lanes.
func IsAPILane(lane string) bool { return lane == LaneREST || lane == LaneGraphQL }

// ProtectedFloor is the built-in protected list (§6.2): never writable by a role. A pattern
// without "/" matches the base name at any depth (gitignore style); one with "/" is anchored at
// the repo root. "**" spans directories, "*" and "?" stay inside one segment.
var ProtectedFloor = []string{
	"playwright.config.ts", "config/**", "src/fixtures/**", "src/api/core/**",
	".github/**", ".claude/**", ".qa-tool/**", "docs/**", "env/**", "mobile/**", "scripts/**",
	"eslint.config.mjs", "tsconfig*.json", "package.json", "package-lock.json", "bun.lock",
	".gitignore", ".prettierrc*", ".prettierignore", "AGENTS.md", "CLAUDE.md",
}

var protectedFloorRes = mustGlobs(ProtectedFloor)

func mustGlobs(ps []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(ps))
	for i, p := range ps {
		re, err := compileGlob(p)
		if err != nil {
			panic(err)
		}
		out[i] = re
	}
	return out
}

// compileGlob turns a protected pattern into an anchored regexp (see ProtectedFloor).
func compileGlob(p string) (*regexp.Regexp, error) {
	if p == "" || len(p) > 200 || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\\\x00[]{}") {
		return nil, fmt.Errorf("invalid pattern %q", Clip(p, 80))
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return nil, fmt.Errorf("invalid pattern %q", Clip(p, 80))
		}
	}
	var b strings.Builder
	b.WriteString("^")
	if !strings.Contains(p, "/") {
		b.WriteString("(?:.*/)?")
	}
	for i := 0; i < len(p); i++ {
		switch {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(".*")
			i++
		case p[i] == '*':
			b.WriteString("[^/]*")
		case p[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// InsertOnlyFiles are files on the protected floor that the spec role may still extend: it may
// add lines (e.g. wire a new contract client into a host fixture) but never change or remove an
// existing one (OnlyInserted). A manifest.protected pattern that matches the file wins.
var InsertOnlyFiles = map[string]bool{
	"src/fixtures/api.fixtures.ts": true,
}

// insertOnly reports whether role may extend rel under the insert-only rule (InsertOnlyFiles).
func insertOnly(role, rel string, extra []string) bool {
	return role == RoleSpec && InsertOnlyFiles[rel] && !isProtectedExtra(rel, extra)
}

// IsProtected reports whether rel matches the protected floor or one of the extra patterns
// (manifest.protected). Invalid extra patterns are ignored here (Manifest.Check refuses them).
func IsProtected(rel string, extra []string) bool {
	for _, re := range protectedFloorRes {
		if re.MatchString(rel) {
			return true
		}
	}
	return isProtectedExtra(rel, extra)
}

// isProtectedExtra reports whether rel matches one of the extra patterns (manifest.protected).
func isProtectedExtra(rel string, extra []string) bool {
	for _, p := range extra {
		if re, err := compileGlob(p); err == nil && re.MatchString(rel) {
			return true
		}
	}
	return false
}

// FileKindOf returns the import/source-check kind of a repo path ("" = no v2 role may write it).
func FileKindOf(rel string) string {
	switch {
	case strings.HasPrefix(rel, "tests/"):
		return FileKindSpec
	case strings.HasPrefix(rel, "src/web/"):
		return FileKindPageObject
	case strings.HasPrefix(rel, "src/api/"), strings.HasPrefix(rel, "src/data/"):
		return FileKindHelper
	}
	return ""
}

var appNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// GuardScope is what the stateless write guard needs to know about the job.
type GuardScope struct {
	Code      string   // the case code (the spec role's spec must be at PathRe(Code))
	Kind      string   // GAOS repo kind: "be" | "fullstack" | ""
	App       string   // the case route's app from the app map (slice role; "" = no web app)
	Protected []string // manifest.protected, added to the floor
	// Lane is the case's pipeline (LaneWeb, LaneREST, LaneGraphQL; "" = decided by Kind). On an
	// API lane the slice role is the contract slice: it writes src/api/<rest|graphql>/** and
	// src/data/**, and the case spec sits in the lane's folder.
	Lane string
	// Contract is set when the API contract slice runs: the contract layer (src/api/**,
	// src/data/**) then belongs to the slice role, and the spec role writes tests/api/** only.
	Contract bool
}

// WriteGuard is the stateless part of §6.2: rel must be a clean repo path ending in .ts, at most
// 20 KiB, not protected, and inside what role may create or modify (slice: src/web/<app>/**;
// spec: the case spec, tests/<web|api/rest>/<module>/** helpers, src/data/**, src/api/<dir>/**).
// A *.db.ts file is read-only towards the database (dbWriteRe, sqlWriteRe). It does not know which files existed at prepare or were served in full;
// CheckReply adds those rules. The repo adapter calls it again before every write.
func WriteGuard(role, rel string, size int, g GuardScope) error {
	return writeGuard(role, rel, size, g)
}

// WriteGuardInsert is WriteGuard for an INSERT (§6.5): size is the number of added bytes, so the
// 20 KiB limit applies to what the role adds and not to the file it extends. The role table, the
// protected floor and the deny list apply unchanged.
func WriteGuardInsert(role, rel string, added int, g GuardScope) error {
	if added <= 0 {
		return fmt.Errorf("%s: an INSERT must add at least one line", Clip(rel, 120))
	}
	// The path rules first (role table, floor, deny list, .ts), then the size of the addition.
	if err := writeGuard(role, rel, 0, g); err != nil {
		return err
	}
	if added > MaxWriteFileBytes {
		return fmt.Errorf("%s: the INSERT adds %d bytes; at most %d KiB per file per reply: send the rest in a later reply", rel, added, MaxWriteFileBytes>>10)
	}
	return nil
}

// writeGuard is the shared body of WriteGuard and WriteGuardInsert.
func writeGuard(role, rel string, size int, g GuardScope) error {
	if err := CleanRel(rel, false); err != nil {
		return fmt.Errorf("%s: %v", Clip(rel, 120), err)
	}
	// An insert-only file (InsertOnlyFiles) skips the floor for the spec role; OnlyInserted in
	// CheckReply then makes sure the role only added lines.
	ins := insertOnly(role, rel, g.Protected)
	if !ins && IsProtected(rel, g.Protected) {
		return fmt.Errorf("protected: %s: answer BLOCKED with \"protected: %s: <why>\" if you need it changed", rel, rel)
	}
	if !strings.HasSuffix(rel, ".ts") {
		return fmt.Errorf("%s: only .ts files may be written", rel)
	}
	if size > MaxWriteFileBytes {
		return fmt.Errorf("%s: larger than %d KiB", rel, MaxWriteFileBytes>>10)
	}
	if _, denied := DeniedPath(rel); denied {
		return fmt.Errorf("%s: this path may never be written", rel)
	}
	switch role {
	case RoleSlice:
		if IsAPILane(g.Lane) {
			return contractSliceGuard(rel, g.Lane)
		}
		if g.App == "" || !appNameRe.MatchString(g.App) {
			return errors.New("the case's route has no app in the app map: no page object can be written")
		}
		if !strings.HasPrefix(rel, "src/web/"+g.App+"/") {
			if strings.HasPrefix(rel, "src/web/") {
				return fmt.Errorf("%s belongs to another app; the case's app is %s", rel, g.App)
			}
			return fmt.Errorf("%s: the slice role may only write src/web/%s/**/*.ts", rel, g.App)
		}
		return nil
	case RoleSpec:
		if ins || isCaseSpec(rel, g) {
			return nil
		}
		if CaseCodeRe.MatchString(g.Code) && PathRe(g.Code).MatchString(rel) {
			return fmt.Errorf("%s: the case spec must be at %s: Playwright runs web specs only in tests/web/<app>/, REST specs in tests/api/rest/ and GraphQL specs in tests/api/graphql/, so a spec anywhere else is never found", rel, caseSpecPathHint(g))
		}
		switch {
		case strings.HasPrefix(rel, "tests/"):
			if !specFolderOK(rel, g) {
				return fmt.Errorf("%s: helpers go under %s", rel, helperFolderHint(g))
			}
			if strings.HasSuffix(rel, ".spec.ts") || strings.HasSuffix(rel, ".test.ts") {
				return fmt.Errorf("%s: the only spec this job may write is the case's own", rel)
			}
			return nil
		case g.Contract && (strings.HasPrefix(rel, "src/api/") || strings.HasPrefix(rel, "src/data/")):
			return fmt.Errorf("%s: the contract layer (src/api/**, src/data/**) belongs to the contract slice: answer HANDOFF {\"status\":\"NEEDS_CONTRACT\",\"reason\":\"…\"} naming what is missing", rel)
		case strings.HasPrefix(rel, "src/data/"):
			return nil
		case strings.HasPrefix(rel, "src/api/"):
			if strings.Count(rel, "/") < 3 {
				return fmt.Errorf("%s: API helpers go under src/api/<app>/", rel)
			}
			return nil
		}
		if g.Contract {
			return fmt.Errorf("%s: the spec role may only write the case spec and helpers under %s", rel, helperFolderHint(g))
		}
		return fmt.Errorf("%s: the spec role may only write the case spec, helpers under %s, src/data/** and src/api/<app>/**", rel, helperFolderHint(g))
	case RoleReviewer:
		return errors.New("the reviewer role writes no files")
	}
	return fmt.Errorf("unknown role %q", role)
}

// contractSliceGuard is the contract slice's write scope on an API lane: the lane's contract
// folder below a service or endpoint (src/api/rest/<service>/**, src/api/graphql/<endpoint>/**)
// and src/data/**. src/api/core/** stays on the protected floor; *.db.ts helpers are writable.
func contractSliceGuard(rel, lane string) error {
	dir := "src/api/" + lane + "/"
	switch {
	case strings.HasPrefix(rel, "src/data/"):
		return nil
	case strings.HasPrefix(rel, dir):
		if strings.Count(strings.TrimPrefix(rel, dir), "/") < 1 {
			return fmt.Errorf("%s: contract files go under %s<service or endpoint>/", rel, dir)
		}
		return nil
	}
	return fmt.Errorf("%s: the contract slice may only write %s<service or endpoint>/**/*.ts and src/data/**/*.ts", rel, dir)
}

func isCaseSpec(rel string, g GuardScope) bool {
	return CaseCodeRe.MatchString(g.Code) && PathRe(g.Code).MatchString(rel) && specFolderOK(rel, g)
}

// specFolderOK applies the folder rule: tests/web/<app>/ or tests/api/rest/<module>/, narrowed by
// the GAOS kind like v1's Validate. The automation repo's web projects run tests/web/<app>/ only
// (one project per app), so when the case's app is known a web path must sit in that app's
// folder: tests/web/admin/ (a feature name, not an app) would make Playwright find no test.
var (
	webModuleRe = regexp.MustCompile(`^tests/web/[a-z0-9][a-z0-9_-]{0,40}/`)
	apiModuleRe = regexp.MustCompile(`^tests/api/rest/[a-z0-9][a-z0-9_-]{0,40}/`)
	gqlModuleRe = regexp.MustCompile(`^tests/api/graphql/[a-z0-9][a-z0-9_-]{0,40}/[a-z0-9][a-z0-9_-]{0,40}/`)
)

func specFolderOK(rel string, g GuardScope) bool {
	web := webModuleRe.MatchString(rel)
	if web && g.App != "" {
		web = strings.HasPrefix(rel, "tests/web/"+g.App+"/")
	}
	rest := apiModuleRe.MatchString(rel)
	gql := gqlModuleRe.MatchString(rel)
	switch g.Lane {
	case LaneWeb:
		return web
	case LaneREST:
		return rest
	case LaneGraphQL:
		return gql
	}
	switch g.Kind {
	case "be":
		return rest || gql
	case "fullstack":
		return web
	}
	return web || rest || gql
}

// Folder hints per lane.
const (
	restSpecHint = "tests/api/rest/<service>/"
	gqlSpecHint  = "tests/api/graphql/<endpoint>/<module>/"
)

// caseSpecPathHint is the case spec path the guard accepts, for error messages and prompts.
func caseSpecPathHint(g GuardScope) string {
	web := "tests/web/" + webAppOrPlaceholder(g.App) + "/<feature>/" + g.Code + ".spec.ts"
	rest := restSpecHint + g.Code + ".spec.ts"
	gql := gqlSpecHint + g.Code + ".spec.ts"
	switch g.Lane {
	case LaneWeb:
		return web
	case LaneREST:
		return rest
	case LaneGraphQL:
		return gql
	}
	switch g.Kind {
	case "be":
		return rest + " or " + gql
	case "fullstack":
		return web
	}
	return web + ", " + rest + " or " + gql
}

// helperFolderHint names the folders a spec helper may go in.
func helperFolderHint(g GuardScope) string {
	web := "tests/web/" + webAppOrPlaceholder(g.App) + "/"
	switch g.Lane {
	case LaneWeb:
		return web
	case LaneREST:
		return restSpecHint
	case LaneGraphQL:
		return gqlSpecHint
	}
	switch g.Kind {
	case "be":
		return restSpecHint + " or " + gqlSpecHint
	case "fullstack":
		return web
	}
	return web + ", " + restSpecHint + " or " + gqlSpecHint
}

func webAppOrPlaceholder(app string) string {
	if app == "" {
		return "<app>"
	}
	return app
}

func kindFolder(kind string) string {
	switch kind {
	case "be":
		return "<api/rest/<service>|api/graphql/<endpoint>/<module>>"
	case "fullstack":
		return "web/<app>/<feature>"
	}
	return "<web/<app>/<feature>|api/rest/<service>|api/graphql/<endpoint>/<module>>"
}

// ---------------------------------------------------------------------------------------------
// Reply shapes (§6.1)

// SliceHandoff is the slice role's HANDOFF block.
type SliceHandoff struct {
	Status          string   `json:"status"`
	App             string   `json:"app"`
	Route           string   `json:"route"`
	FrontendSources []string `json:"frontend_sources"`
	// Sources are the contract slice's sources of truth (API lanes): "<repo>:<path>" of the
	// GraphQL documents, schema, resolver or router it read.
	Sources       []string   `json:"sources,omitempty"`
	Changed       []string   `json:"changed"`
	Deleted       []string   `json:"deleted,omitempty"`
	Coverage      []Coverage `json:"coverage"`
	Assumptions   []string   `json:"assumptions"`
	BlockedReason string     `json:"blocked_reason"`
}

// Coverage is one row of the slice handoff's coverage table.
type Coverage struct {
	Case        string `json:"case"`
	Interaction string `json:"interaction"`
	PageObject  string `json:"page_object"`
	Available   bool   `json:"available"`
}

// SpecHandoff is the spec role's HANDOFF block (NEEDS_PAGE_OBJECT or BLOCKED).
type SpecHandoff struct {
	Status        string `json:"status"`
	Reason        string `json:"reason,omitempty"`
	BlockedReason string `json:"blocked_reason,omitempty"`
}

// Review is the reviewer role's REVIEW block.
type Review struct {
	Status        string    `json:"status"`
	Findings      []Finding `json:"findings"`
	BlockedReason string    `json:"blocked_reason"`
}

// Finding is one reviewer finding.
type Finding struct {
	File string `json:"file"`
	Line int    `json:"line"`
	Rule string `json:"rule"`
	// Policy is the id of the coding policy rule the finding breaks ("" = none: a correctness
	// problem). Only an id of the loaded index survives (PolicyIndex.CheckFindings).
	Policy string `json:"policy,omitempty"`
	Fix    string `json:"fix"`
}

// RoleReply is a parsed result reply. Exactly one of the shapes of the role is set.
type RoleReply struct {
	Role        string
	Files       []GeneratedFile // in reply order
	Handoff     *SliceHandoff   // slice
	SpecHandoff *SpecHandoff    // spec, when it answers without files
	Review      *Review         // reviewer
	// Notes lists every normalisation or salvage the resolver applied, for the event log.
	Notes []string
}

// SpecFile returns the case spec of a spec reply ("" path when there is none).
func (r *RoleReply) SpecFile(code string) GeneratedFile {
	for _, f := range r.Files {
		if PathRe(code).MatchString(f.Path) {
			return f
		}
	}
	return GeneratedFile{}
}

var (
	// markerLineRe matches a bare HANDOFF:/REVIEW: marker line (the canonical form).
	markerLineRe = regexp.MustCompile(`^[ \t]*(HANDOFF|REVIEW):[ \t]*$`)
	// fileMarkRe matches a bare "FILE: <path>" or "INSERT: <path>" marker line (the canonical
	// form); group 1 is the marker, group 2 the path.
	fileMarkRe = regexp.MustCompile(`^[ \t]*(FILE|INSERT):[ \t]*(\S+)[ \t]*$`)
	// fenceOpenRe matches the opening line of a fenced block, with an optional language tag.
	fenceOpenRe = regexp.MustCompile("^[ \t]*```[A-Za-z]*[ \t]*$")
	// fenceCloseRe matches the closing line of a fenced block.
	fenceCloseRe = regexp.MustCompile("^[ \t]*```[ \t]*$")
	// decoratedMarkRe matches a marker wrapped in Markdown decoration ("### REVIEW:", "**FILE:** `a.ts`",
	// "REVIEW: ```json"); group 1 is the marker, group 2 the rest of the line.
	decoratedMarkRe = regexp.MustCompile("^[ \t]*(?:#{1,6}[ \t]+|>[ \t]*)?[*_`]*(FILE|INSERT|HANDOFF|REVIEW)[*_`]*:[*_`]*[ \t]*(.*?)[ \t]*$")
	// inlineFenceRe splits "<rest>```lang" so a marker line may carry its own fence opening.
	inlineFenceRe = regexp.MustCompile("^(.*?)[ \t]*```([A-Za-z]*)$")
)

// replyBlock is one "MARKER line + fenced block" pair, or an unmarked (orphan) fenced block.
type replyBlock struct {
	marker string // FILE | INSERT | HANDOFF | REVIEW, or "" for an orphan block
	path   string // FILE and INSERT only
	body   string
}

// markerLine is the result of resolving one line outside a fenced block into a marker.
type markerLine struct {
	marker string // FILE | INSERT | HANDOFF | REVIEW
	path   string // FILE and INSERT only
	fence  bool   // true when the fence opening sits on the marker line itself
	loose  bool   // true when the canonical form did not match and normalisation was needed
}

// resolveMarker reads one line outside a fenced block as a marker. It accepts the canonical
// form and the usual Markdown variants (heading, bold, inline code, a fence on the same line).
// A marker line carrying other prose ("REVIEW: looks fine") is not a marker.
func resolveMarker(l string) (markerLine, bool) {
	// The canonical FILE:/INSERT: form needs no normalisation.
	if m := fileMarkRe.FindStringSubmatch(l); m != nil {
		return markerLine{marker: m[1], path: m[2]}, true
	}
	// The canonical HANDOFF:/REVIEW: form needs no normalisation.
	if m := markerLineRe.FindStringSubmatch(l); m != nil {
		return markerLine{marker: m[1]}, true
	}
	// Try the decorated forms; anything else is prose.
	m := decoratedMarkRe.FindStringSubmatch(l)
	if m == nil {
		return markerLine{}, false
	}
	// Start from the decorated marker and the remainder of its line.
	out := markerLine{marker: m[1], loose: true}
	rest := m[2]
	// Split off a fence opening written on the marker line itself.
	if f := inlineFenceRe.FindStringSubmatch(rest); f != nil {
		rest, out.fence = f[1], true
	}
	// Drop Markdown emphasis and inline-code wrapping around the remainder.
	rest = strings.Trim(strings.TrimSpace(rest), "*_`")
	if out.marker == "FILE" || out.marker == "INSERT" {
		// A FILE/INSERT marker needs exactly one path token.
		if rest == "" || strings.ContainsAny(rest, " \t") {
			return markerLine{}, false
		}
		out.path = rest
		return out, true
	}
	// HANDOFF:/REVIEW: carry nothing else on their line.
	if rest != "" {
		return markerLine{}, false
	}
	return out, true
}

// splitBlocks reads "MARKER line + fenced block" pairs. Prose outside them is ignored. A fenced
// block without a marker before it is returned as an orphan block (marker "") for the caller to
// ignore or salvage. A marker without a block, or an unclosed block, is an error. notes records
// every normalisation that was needed, for the caller to log.
func splitBlocks(reply string) (blocks []replyBlock, notes []string, err error) {
	// Normalise line endings, then walk the reply line by line.
	lines := strings.Split(strings.ReplaceAll(reply, "\r\n", "\n"), "\n")
	var pending *replyBlock
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		// A marker line opens a pending block that the next fence must fill.
		if mk, ok := resolveMarker(l); ok {
			if pending != nil {
				return nil, notes, fmt.Errorf("%s has no fenced block", pending.label())
			}
			pending = &replyBlock{marker: mk.marker, path: mk.path}
			// Record that a decorated marker had to be normalised.
			if mk.loose {
				notes = append(notes, fmt.Sprintf("normalised marker line %q", Clip(strings.TrimSpace(l), 80)))
			}
			// When the fence opens on the marker line, the body starts on the next line.
			if !mk.fence {
				continue
			}
		} else if !fenceOpenRe.MatchString(l) {
			// Plain prose outside any block.
			continue
		}
		// An unmarked fence becomes an orphan block instead of refusing the whole reply.
		block := pending
		if block == nil {
			block = &replyBlock{}
		}
		// Collect the body up to the closing fence.
		var body []string
		closed := false
		for i++; i < len(lines); i++ {
			if fenceCloseRe.MatchString(lines[i]) {
				closed = true
				break
			}
			body = append(body, lines[i])
		}
		if !closed {
			return nil, notes, fmt.Errorf("the fenced block of %s is not closed", block.label())
		}
		block.body = strings.Join(body, "\n")
		blocks = append(blocks, *block)
		pending = nil
	}
	// A trailing marker with no block after it is an error.
	if pending != nil {
		return nil, notes, fmt.Errorf("%s has no fenced block", pending.label())
	}
	return blocks, notes, nil
}

// label names a block in error messages.
func (b *replyBlock) label() string {
	switch b.marker {
	case "FILE", "INSERT":
		return b.marker + ": " + Clip(b.path, 120)
	case "":
		return "an unmarked block"
	}
	return b.marker + ":"
}

// salvageJSON returns the single orphan block whose body decodes strictly into a value that ok
// accepts. It returns "" when there is none or more than one, so an ambiguous reply is never
// guessed.
func salvageJSON(orphans []string, ok func(body string) bool) string {
	found := ""
	n := 0
	for _, o := range orphans {
		if ok(o) {
			found = o
			n++
		}
	}
	if n != 1 {
		return ""
	}
	return found
}

// orphanHint explains a missing marker when the reply held unmarked fenced blocks.
func orphanHint(orphans []string, marker string) string {
	if len(orphans) == 0 {
		return ""
	}
	return fmt.Sprintf("; %d fenced block(s) had no %s line before them and were ignored", len(orphans), marker)
}

// ParseRoleReply parses a result reply of role into exactly one of the §6.1 shapes; anything
// else is an error (a refused reply). code and kind are the case code and GAOS kind (for the
// spec role's "exactly one case spec at PathRe(code)" rule).
func ParseRoleReply(role, reply, code, kind string) (*RoleReply, error) {
	// Split the reply into marked blocks and orphan (unmarked) fenced blocks.
	blocks, notes, err := splitBlocks(reply)
	if err != nil {
		return nil, err
	}
	r := &RoleReply{Role: role, Notes: notes}
	var handoffs, reviews, orphans []string
	seen := map[string]bool{}
	for _, b := range blocks {
		switch b.marker {
		case "":
			// Unmarked blocks are prose (code quoted in an explanation) unless salvaged below.
			orphans = append(orphans, b.body)
		case "FILE":
			if seen[b.path] {
				return nil, fmt.Errorf("FILE: %s appears twice (as FILE: or INSERT:)", Clip(b.path, 120))
			}
			seen[b.path] = true
			r.Files = append(r.Files, GeneratedFile{Path: b.path, Content: b.body + "\n"})
		case "INSERT":
			// An INSERT block names a file once, and never together with a FILE: of the same path.
			if seen[b.path] {
				return nil, fmt.Errorf("%s appears twice (as FILE: or INSERT:)", Clip(b.path, 120))
			}
			seen[b.path] = true
			// The hunks are parsed now; the machine applies them to the file before the checks.
			hunks, herr := ParseInsertHunks(b.path, b.body)
			if herr != nil {
				return nil, herr
			}
			r.Files = append(r.Files, GeneratedFile{Path: b.path, Insert: true, Hunks: hunks})
		case "HANDOFF":
			handoffs = append(handoffs, b.body)
		case "REVIEW":
			reviews = append(reviews, b.body)
		}
	}
	switch role {
	case RoleSlice:
		if len(reviews) > 0 {
			return nil, errors.New("the slice role answers with a HANDOFF block, not a REVIEW")
		}
		// Salvage a HANDOFF whose marker line was missing: exactly one unmarked block must decode.
		if len(handoffs) == 0 {
			if body := salvageJSON(orphans, func(b string) bool {
				var h SliceHandoff
				return decodeStrict([]byte(b), &h) == nil && (h.Status == StatusReadyForReview || h.Status == StatusBlocked)
			}); body != "" {
				handoffs = append(handoffs, body)
				r.Notes = append(r.Notes, "salvaged an unmarked block as the HANDOFF")
			}
		}
		if len(handoffs) != 1 {
			return nil, fmt.Errorf("the reply must contain exactly one HANDOFF: block (found %d%s)", len(handoffs), orphanHint(orphans, "HANDOFF:"))
		}
		var h SliceHandoff
		if err := decodeStrict([]byte(handoffs[0]), &h); err != nil {
			return nil, fmt.Errorf("HANDOFF is not valid JSON of the required shape: %v", err)
		}
		switch h.Status {
		case StatusReadyForReview:
			if strings.TrimSpace(h.App) == "" || strings.TrimSpace(h.Route) == "" {
				return nil, errors.New("HANDOFF READY_FOR_REVIEW needs app and route")
			}
		case StatusBlocked:
			if strings.TrimSpace(h.BlockedReason) == "" {
				return nil, errors.New("HANDOFF BLOCKED needs blocked_reason")
			}
			if len(r.Files) > 0 {
				return nil, errors.New("a BLOCKED handoff comes without files")
			}
		default:
			return nil, fmt.Errorf("HANDOFF status must be READY_FOR_REVIEW or BLOCKED (got %q)", Clip(h.Status, 40))
		}
		if !sameSet(h.Changed, r.filePaths()) {
			return nil, errors.New("HANDOFF changed must list exactly the FILE: paths of this reply")
		}
		if h.Status == StatusBlocked && len(h.Deleted) > 0 {
			return nil, errors.New("a BLOCKED handoff deletes no files")
		}
		gone := map[string]bool{}
		for _, p := range h.Deleted {
			if gone[p] {
				return nil, fmt.Errorf("HANDOFF deleted lists %s twice", Clip(p, 120))
			}
			gone[p] = true
			if seen[p] {
				return nil, fmt.Errorf("%s is both a FILE: and in HANDOFF deleted", Clip(p, 120))
			}
		}
		r.Handoff = &h
	case RoleReviewer:
		if len(r.Files) > 0 || len(handoffs) > 0 {
			return nil, errors.New("the reviewer answers with exactly one REVIEW: block and no files")
		}
		// Salvage a REVIEW whose marker line was missing: exactly one unmarked block must decode.
		if len(reviews) == 0 {
			if body := salvageJSON(orphans, func(b string) bool {
				var rv Review
				return decodeStrict([]byte(b), &rv) == nil && (rv.Status == StatusApproved || rv.Status == StatusChangesRequired || rv.Status == StatusBlocked)
			}); body != "" {
				reviews = append(reviews, body)
				r.Notes = append(r.Notes, "salvaged an unmarked block as the REVIEW")
			}
		}
		if len(reviews) != 1 {
			return nil, fmt.Errorf("the reply must contain exactly one REVIEW: block (found %d%s)", len(reviews), orphanHint(orphans, "REVIEW:"))
		}
		var rv Review
		if err := decodeStrict([]byte(reviews[0]), &rv); err != nil {
			return nil, fmt.Errorf("REVIEW is not valid JSON of the required shape: %v", err)
		}
		switch rv.Status {
		case StatusApproved:
		case StatusChangesRequired:
			if len(rv.Findings) == 0 {
				return nil, errors.New("CHANGES_REQUIRED needs at least one finding")
			}
		case StatusBlocked:
			if strings.TrimSpace(rv.BlockedReason) == "" {
				return nil, errors.New("REVIEW BLOCKED needs blocked_reason")
			}
		default:
			return nil, fmt.Errorf("REVIEW status must be APPROVED, CHANGES_REQUIRED or BLOCKED (got %q)", Clip(rv.Status, 40))
		}
		r.Review = &rv
	case RoleSpec:
		if len(reviews) > 0 {
			return nil, errors.New("the spec role does not answer with a REVIEW block")
		}
		// Salvage a spec HANDOFF whose marker line was missing, only when no files were sent.
		if len(handoffs) == 0 && len(r.Files) == 0 {
			if body := salvageJSON(orphans, func(b string) bool {
				var h SpecHandoff
				return decodeStrict([]byte(b), &h) == nil && (h.Status == StatusNeedsPageObject || h.Status == StatusNeedsContract || h.Status == StatusBlocked)
			}); body != "" {
				handoffs = append(handoffs, body)
				r.Notes = append(r.Notes, "salvaged an unmarked block as the HANDOFF")
			}
		}
		switch {
		case len(handoffs) == 1 && len(r.Files) == 0:
			var h SpecHandoff
			if err := decodeStrict([]byte(handoffs[0]), &h); err != nil {
				return nil, fmt.Errorf("HANDOFF is not valid JSON of the required shape: %v", err)
			}
			switch {
			case (h.Status == StatusNeedsPageObject || h.Status == StatusNeedsContract) && strings.TrimSpace(h.Reason) != "" && h.BlockedReason == "":
			case h.Status == StatusBlocked && strings.TrimSpace(h.BlockedReason) != "" && h.Reason == "":
			default:
				return nil, errors.New(`HANDOFF must be {"status":"NEEDS_PAGE_OBJECT","reason":"…"} (web), {"status":"NEEDS_CONTRACT","reason":"…"} (API) or {"status":"BLOCKED","blocked_reason":"…"}`)
			}
			r.SpecHandoff = &h
		case len(handoffs) == 0 && len(r.Files) > 0:
			n := 0
			for _, f := range r.Files {
				if PathRe(code).MatchString(f.Path) {
					n++
				}
			}
			if n != 1 {
				return nil, fmt.Errorf("exactly one file must be the case's spec tests/%s/%s.spec.ts (found %d)", kindFolder(kind), code, n)
			}
		default:
			return nil, errors.New("the spec role answers with FILE: blocks (one of them the case's spec) or with exactly one HANDOFF: block, not both" + orphanHint(orphans, "FILE: or HANDOFF:"))
		}
	default:
		return nil, fmt.Errorf("unknown role %q", role)
	}
	return r, nil
}

func (r *RoleReply) filePaths() []string {
	out := make([]string, len(r.Files))
	for i, f := range r.Files {
		out[i] = f.Path
	}
	return out
}

func sameSet(a, b []string) bool {
	m := map[string]int{}
	for _, x := range a {
		m[x]++
	}
	for _, x := range b {
		m[x]--
	}
	for _, v := range m {
		if v != 0 {
			return false
		}
	}
	return len(a) == len(b)
}

// ---------------------------------------------------------------------------------------------
// Write rules, imports and source checks for one reply (§6.2-§6.4)

// WriteContext is everything CheckReply needs about the job and the role conversation.
type WriteContext struct {
	Role  string
	Guard GuardScope
	// SplitRequired is true once this conversation had a file refused as too large.
	SplitRequired bool
	// Original returns a file's content at prepare (ok=false: it did not exist then).
	Original func(rel string) (content []byte, ok bool)
	// Created lists the files this job created (the spec role may modify only those).
	Created map[string]bool
	// ServedFull lists the automation-repo files this role conversation was served unclipped.
	ServedFull map[string]bool
	// Imports returns the allowed bare/alias imports of a file kind for rel (§6.3), built by the
	// caller from the files at prepare: spec -> the example specs' imports; page_object -> the
	// files under src/web/<app>/; helper -> the files in rel's directory. Plus extra_imports.
	// The fixed entries (@playwright/test, @config/targets, @fixtures for specs, relative paths)
	// and the deny floor are applied here. nil = no extra imports.
	Imports func(kind, rel string) map[string]bool
	// Validate holds the v1 options for the case spec (hosts, fixtures, kind); Code is taken from
	// Guard.Code. AllowedHosts also applies the literal-host rule to every other file.
	Validate ValidateOptions
	// Policy is the loaded coding policy: it turns on the policy gates (checkPolicyGates). nil =
	// the job has no policy.
	Policy *PolicyIndex
	// SpecPath is where this job's case spec is already ("" = not written yet). A later reply must
	// keep it: a moved spec would leave the old one behind.
	SpecPath string
}

// CheckReply applies §6.2-§6.4 to every file of one reply: ≤ 6 files and ≤ 60 KiB in total,
// the role table and floor (WriteGuard), no blind rewrites (an existing file must be served in
// full and be ≤ 20 KiB; the spec role modifies only files this job created), UTF-8, imports and
// source checks. The case spec also passes v1's Validate (titles, fixtures, hosts). The first
// violation is returned as the reason for a refused reply; nothing is written before.
func CheckReply(files []GeneratedFile, wc WriteContext) error {
	if len(files) > MaxReplyFiles {
		return fmt.Errorf("at most %d files per reply (got %d)", MaxReplyFiles, len(files))
	}
	// Size is checked before the total, so an oversize file always gets the split instruction.
	if err := checkSplit(files, wc.SplitRequired); err != nil {
		return err
	}
	total := 0
	for _, f := range files {
		// An INSERT counts what it adds; a FILE counts its whole content.
		total += writeSize(f)
	}
	if total > MaxReplyTotalBytes {
		return fmt.Errorf("at most %d KiB per reply in total", MaxReplyTotalBytes>>10)
	}
	for _, f := range files {
		if err := checkOne(f, wc); err != nil {
			return err
		}
	}
	if wc.Policy == nil {
		return nil
	}
	// The policy gates come last and report the violations of every file together: a reply that
	// breaks three rules costs one round, not three.
	var broken []string
	for _, f := range files {
		var prev *string
		var existing map[string]bool
		if f.Insert {
			// An INSERT is judged against the file it extended, as it was right before.
			s := f.Base
			prev, existing = &s, importSet(s)
		} else if wc.Original != nil {
			if old, ok := wc.Original(f.Path); ok {
				s := string(old)
				prev, existing = &s, importSet(s)
			}
		}
		checked := checkedLines(prev, f.Content)
		if f.Insert && f.AddedLines != nil {
			// An INSERT knows exactly which lines it added.
			checked = f.AddedLines
		}
		broken = append(broken, policyViolations(f.Path, f.Content, checked, existing, wc.Policy)...)
	}
	if len(broken) > 0 {
		return joinViolations(broken)
	}
	return nil
}

func checkOne(f GeneratedFile, wc WriteContext) error {
	// An INSERT must have been applied to its file (ResolveInsert) before it can be judged.
	if f.Insert && !f.Resolved {
		return fmt.Errorf("%s: %w", f.Path, errInsertUnresolved)
	}
	guard := WriteGuard
	if f.Insert {
		guard = WriteGuardInsert
	}
	if err := guard(wc.Role, f.Path, writeSize(f), wc.Guard); err != nil {
		return err
	}
	if wc.Role == RoleSpec && isCaseSpec(f.Path, wc.Guard) {
		switch {
		case wc.SpecPath != "" && f.Path != wc.SpecPath:
			return fmt.Errorf("%s: the case spec is already at %s and stays there: return it at that path", f.Path, wc.SpecPath)
		case wc.SpecPath == "" && wc.Policy != nil && strings.HasPrefix(f.Path, "tests/web/") && strings.Count(f.Path, "/") == 3:
			return fmt.Errorf("%s: put the web spec in the feature folder that mirrors its page object (src/web/<app>/pages/<feature>/): %s", f.Path, caseSpecPathHint(wc.Guard))
		}
	}
	c := f.Content
	if strings.TrimSpace(c) == "" {
		return fmt.Errorf("%s: the file is empty", f.Path)
	}
	if !utf8.ValidString(c) || strings.IndexByte(c, 0) >= 0 {
		return fmt.Errorf("%s: not valid UTF-8 text", f.Path)
	}
	var old []byte
	existed := false
	if f.Insert {
		// An INSERT extends the file as it is now (it may already carry this job's earlier lines).
		old, existed = []byte(f.Base), true
	} else if wc.Original != nil {
		old, existed = wc.Original(f.Path)
	}
	// fixture: a protected-floor file the spec role may extend (InsertOnlyFiles); it keeps its own
	// conditions under INSERT too (served in full, contract imports only).
	fixture := insertOnly(wc.Role, f.Path, wc.Guard.Protected)
	ins := f.Insert || fixture
	if ins && !existed {
		return fmt.Errorf("%s does not exist: an insert-only file may only be extended", f.Path)
	}
	if f.Insert {
		atPrepare := false
		if wc.Original != nil {
			_, atPrepare = wc.Original(f.Path)
		}
		switch {
		case fixture && !wc.ServedFull[f.Path]:
			// The floor exception was granted on a full read; INSERT does not lift it.
			return fmt.Errorf("%s exists: NEED it (served in full) before you extend it", f.Path)
		case wc.Role == RoleSpec && atPrepare && !fixture:
			// The spec role extends only what this job created (shared helpers are other specs' code).
			return fmt.Errorf("%s exists: the spec role may only modify files this job created", f.Path)
		case !atPrepare && len(c) > MaxWriteFileBytes:
			// A file this job created stays within the per-file limit, as if written with FILE:.
			return fmt.Errorf("%w: %s would grow to %d bytes, over %d KiB: a file this job created stays at most %d KiB; move the new code into a new file beside it", ErrSplitRequired, f.Path, len(c), MaxWriteFileBytes>>10, MaxWriteFileBytes>>10)
		}
	}
	// An INSERT needs neither a full read nor a small file: it cannot change an existing line, and
	// its anchors prove the role saw where it inserts. Only a FILE rewrite gets these checks.
	if existed && !f.Insert {
		switch {
		case wc.Role == RoleSpec && !wc.Created[f.Path] && !ins:
			return fmt.Errorf("%s exists: the spec role may only modify files this job created", f.Path)
		case len(old) > MaxWriteFileBytes:
			return fmt.Errorf("%s is larger than %d KiB and read-only", f.Path, MaxWriteFileBytes>>10)
		case !wc.ServedFull[f.Path]:
			return fmt.Errorf("%s exists: NEED it (served in full) before you modify it", f.Path)
		}
	}
	kind := FileKindOf(f.Path)
	var allowed map[string]bool
	if wc.Imports != nil {
		allowed = wc.Imports(kind, f.Path)
	}
	// An existing file keeps the imports it already has (a registry such as sut-frontend.app.ts
	// legitimately imports @config/env and the credential helpers); the rules apply to what the
	// role adds or changes, like the source rows of CheckSource.
	var existing map[string]bool
	if existed {
		existing = importSet(string(old))
	}
	if ins {
		// Insert-only: no existing line may change or go, and an added import may name only a
		// contract file (@api/rest/..., @api/graphql/..., @data/...); the deny floor still applies.
		if err := OnlyInserted(string(old), c); err != nil {
			return fmt.Errorf("%s: insert-only: %v", f.Path, err)
		}
		// Only the host-fixture exception may add contract imports beyond the per-kind allow-list.
		if fixture {
			allowed = withContractImports(allowed, c)
		}
	}
	if err := CheckImports(f.Path, c, kind, allowed, existing); err != nil {
		return err
	}
	if wc.Role == RoleSpec && isCaseSpec(f.Path, wc.Guard) {
		o := wc.Validate
		o.Code = wc.Guard.Code
		o.Kind = wc.Guard.Kind
		switch {
		case wc.Guard.Lane == LaneWeb:
			o.Kind = "fullstack"
		case IsAPILane(wc.Guard.Lane):
			o.Kind = "be"
		}
		o.UpdatePath = ""
		o.AllowedImports = map[string]bool{"@fixtures": true}
		for k := range allowed {
			o.AllowedImports[k] = true
		}
		for _, s := range ImportSpecs(c) {
			if strings.HasPrefix(s, "@fixtures/") || (isCrypto(s) && safeCryptoImport(c)) {
				o.AllowedImports[s] = true
			}
		}
		if err := Validate(f, o); err != nil {
			return fmt.Errorf("%s: %v", f.Path, err)
		}
	}
	var prev *string
	if existed {
		s := string(old)
		prev = &s
	}
	if f.Insert && f.AddedLines != nil {
		// An INSERT is judged on exactly the lines it added.
		return checkSource(f.Path, c, prev, f.AddedLines, wc.Validate.AllowedHosts)
	}
	return CheckSource(f.Path, c, prev, wc.Validate.AllowedHosts)
}

func isCrypto(spec string) bool { return spec == "node:crypto" || spec == "crypto" }

// checkedLines marks the lines the source rules judge: every line of a new file (old nil), only
// the added or changed ones of an existing file.
func checkedLines(old *string, content string) []bool {
	if old != nil {
		return ChangedLines(*old, content)
	}
	out := make([]bool, strings.Count(content, "\n")+1)
	for i := range out {
		out[i] = true
	}
	return out
}

// OnlyInserted reports an error unless next is old with lines added: every line of old must
// appear in next, in the same order (compared without trailing whitespace).
func OnlyInserted(old, next string) error {
	norm := func(l string) string { return strings.TrimRight(l, " \t\r") }
	oldLines := strings.Split(strings.TrimRight(old, "\n"), "\n")
	nextLines := strings.Split(strings.TrimRight(next, "\n"), "\n")
	j := 0
	for _, l := range nextLines {
		if j < len(oldLines) && norm(l) == norm(oldLines[j]) {
			j++
		}
	}
	if j < len(oldLines) {
		return fmt.Errorf("line %d of the original (%q) was changed or removed; only adding lines is allowed", j+1, Clip(strings.TrimSpace(oldLines[j]), 80))
	}
	return nil
}

// withContractImports returns allowed plus the contract-file imports (@api/rest/...,
// @api/graphql/..., @data/...) of content; allowed is not modified.
func withContractImports(allowed map[string]bool, content string) map[string]bool {
	out := make(map[string]bool, len(allowed))
	for k := range allowed {
		out[k] = true
	}
	for _, s := range ImportSpecs(content) {
		if strings.HasPrefix(s, "@api/rest/") || strings.HasPrefix(s, "@api/graphql/") || strings.HasPrefix(s, "@data/") {
			out[s] = true
		}
	}
	return out
}

// nodeBuiltins are Node's built-in modules (the deny floor refuses them with or without node:).
var nodeBuiltins = map[string]bool{
	"assert": true, "async_hooks": true, "buffer": true, "child_process": true, "cluster": true, "console": true,
	"constants": true, "crypto": true, "dgram": true, "diagnostics_channel": true, "dns": true, "domain": true,
	"events": true, "fs": true, "http": true, "http2": true, "https": true, "inspector": true, "module": true,
	"net": true, "os": true, "path": true, "perf_hooks": true, "process": true, "punycode": true,
	"querystring": true, "readline": true, "repl": true, "stream": true, "string_decoder": true, "sys": true,
	"timers": true, "tls": true, "trace_events": true, "tty": true, "url": true, "util": true, "v8": true,
	"vm": true, "wasi": true, "worker_threads": true, "zlib": true,
}

// ImportDenied applies the import deny floor (§6.3) to one specifier. from is the importing
// file's repo path (used to resolve a relative import; "" for a bare/alias specifier). The floor
// wins over every allow-list.
func ImportDenied(spec, from string) (string, bool) {
	s := strings.TrimSpace(spec)
	if strings.HasPrefix(s, "node:") {
		return "Node built-ins are not allowed", true
	}
	if nodeBuiltins[strings.SplitN(s, "/", 2)[0]] {
		return "Node built-ins are not allowed", true
	}
	target := s // the repo path the specifier resolves to, when known
	switch {
	case strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../"):
		target = path.Join(path.Dir(from), s)
	case strings.HasPrefix(s, "@config/"):
		target = "config/" + strings.TrimPrefix(s, "@config/")
	case strings.HasPrefix(s, "@utils/"):
		target = "src/utils/" + strings.TrimPrefix(s, "@utils/")
	}
	for _, ext := range []string{".ts", ".js", ".mjs", ".cjs"} {
		target = strings.TrimSuffix(target, ext)
	}
	base := path.Base(target)
	switch {
	case s == "@config/env" || strings.HasPrefix(s, "@config/env") ||
		strings.HasPrefix(target, "config/env") || strings.Contains(target, "/config/env"):
		return "env configuration is not allowed", true
	case strings.HasPrefix(base, "credential"):
		return "credential helpers are not allowed", true
	case strings.HasSuffix(target, ".db"):
		return "DB helpers are not allowed", true
	}
	return "", false
}

// importSet is the set of module specifiers imported by src.
func importSet(src string) map[string]bool {
	out := map[string]bool{}
	for _, s := range ImportSpecs(src) {
		out[s] = true
	}
	return out
}

// CheckImports applies §6.3 to one file: the deny floor first (relative imports resolved), then
// the allow-list: @playwright/test, @config/targets, relative paths inside the repo, @fixtures
// (and @fixtures/*) for specs, plus allowed (the caller's per-kind set and extra_imports).
// existing holds the specifiers the file already imported before this write (nil for a new
// file): they are kept as they are and skipped, so only imports the role adds are judged.
func CheckImports(rel, content, kind string, allowed, existing map[string]bool) error {
	for _, spec := range ImportSpecs(content) {
		if existing[spec] {
			continue
		}
		if isCrypto(spec) {
			if safeCryptoImport(content) {
				continue
			}
			return fmt.Errorf("%s: import %q: only { randomUUID, randomInt, randomBytes, createHash } may be imported from node:crypto", rel, spec)
		}
		if why, denied := ImportDenied(spec, rel); denied {
			return fmt.Errorf("%s: import %q: %s", rel, Clip(spec, 80), why)
		}
		switch {
		case spec == "@playwright/test", spec == "@config/targets", allowed[spec]:
		case kind == FileKindSpec && (spec == "@fixtures" || strings.HasPrefix(spec, "@fixtures/")):
		case strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../"):
			if strings.HasPrefix(path.Join(path.Dir(rel), spec), "..") {
				return fmt.Errorf("%s: import %q leaves the repo", rel, Clip(spec, 80))
			}
		default:
			return fmt.Errorf("%s: import %q is not allowed (no such shared file, or not one this role may use)", rel, Clip(spec, 80))
		}
	}
	return nil
}

// AllowedImportsFrom collects the bare/alias imports of existing sources (relative ones and
// anything on the deny floor left out): the per-kind allow-list base of §6.3.
func AllowedImportsFrom(srcs ...string) map[string]bool {
	out := map[string]bool{}
	for _, src := range srcs {
		for _, s := range ImportSpecs(src) {
			if strings.HasPrefix(s, ".") {
				continue
			}
			if _, denied := ImportDenied(s, ""); denied {
				continue
			}
			out[s] = true
		}
	}
	return out
}

// Source check rows of §6.4.
var (
	everyFileRows = []struct {
		re  *regexp.Regexp
		why string
	}{
		{regexp.MustCompile(`process\s*\.\s*env\b`), "uses process.env (configuration comes through fixtures and helpers)"},
		{regexp.MustCompile(`\bwaitForTimeout\b`), "uses waitForTimeout"},
		{regexp.MustCompile(`\bsetTimeout\s*\(`), "uses setTimeout"},
		{regexp.MustCompile(`\bforce\s*:\s*true\b`), "uses force: true"},
	}
	webSpecRows = []struct {
		re  *regexp.Regexp
		why string
	}{
		{regexp.MustCompile(`\bpage\s*\.\s*locator\s*\(`), "uses page.locator( in a web spec (use the page objects)"},
		{regexp.MustCompile(`\bpage\s*\.\s*getBy`), "uses page.getBy… in a web spec (use the page objects)"},
		{regexp.MustCompile(`\bpage\s*\.\s*\$\s*\(`), "uses page.$( in a web spec (use the page objects)"},
		{regexp.MustCompile(`\brequest\s*\.\s*(?:get|post|put|patch|delete|fetch)\s*\(`), "calls request.* in a web spec (use the API clients)"},
	}
	// createCallRe is "calls a factory or a create* client method": x.create(…), x.createFoo(…),
	// or anything named *factory*/*Factory* being called or dereferenced.
	createCallRe  = regexp.MustCompile(`\.\s*create(?:[A-Z_]\w*)?\s*\(|\b\w*[Ff]actory\w*\s*[.(]`)
	cleanupAddRe  = regexp.MustCompile(`\bcleanup\s*\.\s*add\s*\(`)
	poExpectRe    = regexp.MustCompile(`\bexpect\s*(?:\.\s*\w+\s*)?\(`)
	poXPathRe     = regexp.MustCompile("xpath=|['\"`]//")
	poPositionRe  = regexp.MustCompile(`\.\s*nth\s*\(|\.\s*first\s*\(\s*\)|\.\s*last\s*\(\s*\)`)
	whyCommentRe  = regexp.MustCompile(`//\s*why:`)
	expectLoadedR = regexp.MustCompile(`\bexpectLoaded\b[^{;]*?\{`)
)

// testSkipRe is skipRe outside tests/: only the runner's own skips (test.skip, test.describe.only,
// testInfo.fail, test.info().slow), not a property that happens to be called skip or fail.
var testSkipRe = regexp.MustCompile(`\b(?:test|it|describe|testInfo)\b[\w.()\s]*\.\s*(?:only|skip|fixme|fail|slow)\b`)

// CheckSource applies §6.4 to one file: the v1 forbidden patterns, the dynamic-import rule, the
// literal-host rule (when allowedHosts is non-nil) and the rows of the §6.4 table. All of them
// judge the whole file when old is nil (a new file) and otherwise only what touches a line the
// role added or changed (ChangedLines): what an existing file already holds never refuses a
// write. A file that already runs processes gets checkProcessUse on top. The cleanup rule
// triggers on a create/factory call in a checked line and is satisfied by a cleanup.add( anywhere
// in the file.
func CheckSource(rel, content string, old *string, allowedHosts []string) error {
	return checkSource(rel, content, old, checkedLines(old, content), allowedHosts)
}

// Write markers refused in the added lines of a *.db.ts file (§6.4).
var (
	// dbWriteRe matches the harness's guarded write helper, also when imported under an alias.
	dbWriteRe = regexp.MustCompile(`\bdbWrite\b`)
	// sqlWriteRe matches the opening words of a DML or DDL statement, also across lines.
	sqlWriteRe = regexp.MustCompile(`(?i)\b(INSERT\s+(IGNORE\s+)?INTO|REPLACE\s+INTO|DELETE\s+FROM|UPDATE\s+[\w.` + "`" + `]+\s+(\w+\s+)?SET|TRUNCATE\s+TABLE|(DROP|ALTER|CREATE)\s+TABLE)\b`)
)

// checkSource is CheckSource with the judged lines given (checked, indexed like
// strings.Split(content, "\n")).
func checkSource(rel, content string, old *string, checked []bool, allowedHosts []string) error {
	for _, fb := range forbidden {
		if matchesChecked(fb.re, content, checked) {
			return fmt.Errorf("%s: the file %s", rel, fb.why)
		}
	}
	if old != nil {
		if err := checkProcessUse(rel, content, *old, checked); err != nil {
			return err
		}
	}
	// A DB helper only reads: what the role adds must neither call the write harness nor carry DML/DDL.
	if strings.HasSuffix(rel, ".db.ts") && (matchesChecked(dbWriteRe, content, checked) || matchesChecked(sqlWriteRe, content, checked)) {
		return fmt.Errorf("%s: a DB helper is read-only: use dbSelect with SELECT, never dbWrite or a write statement", rel)
	}
	if matchesChecked(dynImportRe, content, checked) {
		return fmt.Errorf("%s: dynamic import and require are not allowed", rel)
	}
	if allowedHosts != nil {
		hosts := map[string]bool{}
		for _, h := range allowedHosts {
			hosts[strings.ToLower(h)] = true
		}
		for _, m := range hostRe.FindAllStringSubmatchIndex(content, -1) {
			if h := content[m[2]:m[3]]; !hosts[strings.ToLower(h)] && anyLine(content, m[0], m[1], checked) {
				return fmt.Errorf("%s: the file names the host %q, which is not the product's staging host", rel, Clip(h, 60))
			}
		}
	}
	lines := strings.Split(content, "\n")
	kind := FileKindOf(rel)
	webSpec := strings.HasPrefix(rel, "tests/web/")
	var inLoaded []bool
	if kind == FileKindPageObject {
		inLoaded = expectLoadedLines(content)
	}
	for i, l := range lines {
		if !checked[i] {
			continue
		}
		at := fmt.Sprintf("%s:%d", rel, i+1)
		if testSkipRe.MatchString(l) || (kind == FileKindSpec && skipRe.MatchString(l)) {
			return fmt.Errorf("%s: uses .only/.skip/.fixme/.fail/.slow", at)
		}
		for _, row := range everyFileRows {
			if row.re.MatchString(l) {
				return fmt.Errorf("%s: %s", at, row.why)
			}
		}
		switch kind {
		case FileKindSpec:
			if webSpec {
				for _, row := range webSpecRows {
					if row.re.MatchString(l) {
						return fmt.Errorf("%s: %s", at, row.why)
					}
				}
			}
			if createCallRe.MatchString(l) && !cleanupAddRe.MatchString(content) {
				return fmt.Errorf("%s: creates data without registering cleanup.add(...)", at)
			}
		case FileKindPageObject:
			if poExpectRe.MatchString(l) && !inLoaded[i] {
				return fmt.Errorf("%s: expect( is allowed only inside expectLoaded", at)
			}
			if poXPathRe.MatchString(l) {
				return fmt.Errorf("%s: XPath selectors are not allowed", at)
			}
			if poPositionRe.MatchString(l) && !whyCommentRe.MatchString(l) && (i == 0 || !whyCommentRe.MatchString(lines[i-1])) {
				return fmt.Errorf("%s: .nth()/.first()/.last() needs a // why: comment on the same or the previous line", at)
			}
		}
	}
	return nil
}

// ChangedLines marks the lines of next that the role added or changed relative to old. The diff
// is a multiset line match, not an LCS: a line of next counts as unchanged while old still has an
// unused identical line (compared without trailing whitespace), anywhere in the file. So moved
// lines count as unchanged, and an added copy of an existing line counts as added only once old's
// copies are used up. This is deliberately simple and errs towards checking a line: every
// line whose text is new is checked.
func ChangedLines(old, next string) []bool {
	pool := map[string]int{}
	for _, l := range strings.Split(old, "\n") {
		pool[strings.TrimRight(l, " \t\r")]++
	}
	lines := strings.Split(next, "\n")
	out := make([]bool, len(lines))
	for i, l := range lines {
		k := strings.TrimRight(l, " \t\r")
		if pool[k] > 0 {
			pool[k]--
			continue
		}
		out[i] = true
	}
	return out
}

// expectLoadedLines marks the lines inside the body of every method or property named
// expectLoaded (the braces after the name, matched while skipping strings and comments).
func expectLoadedLines(src string) []bool {
	lines := strings.Split(src, "\n")
	in := make([]bool, len(lines))
	lineAt := func(off int) int { return strings.Count(src[:off], "\n") }
	for _, loc := range expectLoadedR.FindAllStringIndex(src, -1) {
		open := loc[1] - 1
		end := matchBrace(src, open)
		if end < 0 {
			end = len(src) - 1
		}
		for l := lineAt(open); l <= lineAt(end) && l < len(in); l++ {
			in[l] = true
		}
	}
	return in
}

// matchBrace returns the offset of the brace closing the one at open, skipping string literals,
// template literals (without nested ${…} parsing) and comments; -1 when unbalanced.
func matchBrace(src string, open int) int {
	depth := 0
	for i := open; i < len(src); i++ {
		switch c := src[i]; c {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		case '\'', '"', '`':
			for i++; i < len(src) && src[i] != c; i++ {
				if src[i] == '\\' {
					i++
				}
			}
		case '/':
			if i+1 < len(src) && src[i+1] == '/' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
			} else if i+1 < len(src) && src[i+1] == '*' {
				j := strings.Index(src[i+2:], "*/")
				if j < 0 {
					return -1
				}
				i += j + 3
			}
		}
	}
	return -1
}

// SortedPaths returns the keys of a path set, sorted (for events and payloads).
func SortedPaths(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
