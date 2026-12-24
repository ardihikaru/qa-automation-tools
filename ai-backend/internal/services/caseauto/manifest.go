package caseauto

// The v2 opt-in manifest `.qa-tool/case-agent.json` of the automation repo
// (CASE_AUTOMATION_AGENT.md §4). It is trusted, reviewed configuration bounded by built-in floors
// it cannot lower: ParseManifest reads it strictly and Manifest.Check enforces every §4 rule.
// Nothing here is used by the v1 machine.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
)

// ManifestPath is where the manifest lives in the automation repo.
const ManifestPath = ".qa-tool/case-agent.json"

// RepoAutomation is the manifest repo key of the automation repo; RepoStandards the key of the
// standards repo, which never has a read root.
const (
	RepoAutomation = "automation"
	RepoStandards  = "standards"
)

// Roles of the v2 machine.
const (
	RoleSlice    = "slice"
	RoleReviewer = "reviewer"
	// RoleSpecReviewer reviews the spec against the coding policy (specreview.go).
	RoleSpecReviewer = "spec-reviewer"
	RoleSpec         = "spec"
)

// Repeat bounds and defaults (§4, §7.2 run).
const (
	MaxRepeatEach     = 3
	DefaultRepeatWeb  = 3
	DefaultRepeatAPI  = 1
	maxManifestBytes  = 64 << 10
	maxManifestPath   = 300
	maxManifestList   = 64
	maxSectionPrefixN = 32
)

// Manifest is `.qa-tool/case-agent.json`.
type Manifest struct {
	Version      int               `json:"version"`
	Repos        map[string]string `json:"repos"`
	ReadRoots    []ManifestRoot    `json:"read_roots"`
	ReadFiles    []string          `json:"read_files"`
	Roles        ManifestRoles     `json:"roles"`
	Always       []AlwaysEntry     `json:"always"`
	AppMap       string            `json:"app_map"`
	Protected    []string          `json:"protected"`
	ExtraImports ExtraImports      `json:"extra_imports"`
	PRTemplate   string            `json:"pr_template"`
	RepeatEach   RepeatEach        `json:"repeat_each"`
	// CodingPolicy names the coding policy index ("<repo>:<path>.json", policy.go). "" = none: no
	// role gets a policy block and the spec is not reviewed.
	CodingPolicy string `json:"coding_policy,omitempty"`
	// API is the API/GraphQL pipeline (the automation repo's docs/api-e2e-pipeline.md): the
	// prompts and always files of its contract slice, contract reviewer and spec roles. Absent =
	// an API case runs the spec role alone with the top-level prompts (no contract phase).
	API *ManifestPipeline `json:"api,omitempty"`
}

// ManifestPipeline is the role prompts and always files of one pipeline (manifest.api).
type ManifestPipeline struct {
	Roles  ManifestRoles `json:"roles"`
	Always []AlwaysEntry `json:"always"`
}

// ManifestRoot is one read root: a directory of a repo, pinned at the SHA of Branch (default:
// the repo's default branch). The automation repo is read from the job's worktree, so its roots
// take no branch.
type ManifestRoot struct {
	Repo   string `json:"repo"`
	Dir    string `json:"dir"`
	Branch string `json:"branch,omitempty"`
}

// ManifestRoles holds the prompt files of the three roles.
type ManifestRoles struct {
	Slice    *RolePrompt `json:"slice"`
	Reviewer *RolePrompt `json:"reviewer"`
	Spec     *RolePrompt `json:"spec"`
}

// RolePrompt lists a role's prompt files (repo-qualified paths), in order.
type RolePrompt struct {
	Prompt []string `json:"prompt"`
}

// AlwaysEntry is a file served to roles with their first prompt. Sections maps a role to the
// heading prefixes it gets (ExtractSections); a role absent from a non-nil Sections gets nothing
// of the file, and a nil Sections serves the file whole to every role.
type AlwaysEntry struct {
	File     string              `json:"file"`
	Sections map[string][]string `json:"sections,omitempty"`
}

// ExtraImports adds bare/alias imports to the allow-list of a file kind (§6.3). The "helper"
// kind (src/api, src/data) is accepted in addition to the two kinds the §4 example shows.
type ExtraImports struct {
	PageObject []string `json:"page_object"`
	Spec       []string `json:"spec"`
	Helper     []string `json:"helper"`
}

// RepeatEach is the case_run repeat count per level; nil = default (web 3, api 1).
type RepeatEach struct {
	Web *int `json:"web"`
	API *int `json:"api"`
}

// RepoPath is a repo-qualified path "<key>:<path>".
type RepoPath struct {
	Repo string
	Path string
}

func (rp RepoPath) String() string { return rp.Repo + ":" + rp.Path }

var repoKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// ParseRepoPath parses "<key>:<path>". The key must look like a manifest repo key and the path
// must be repo-relative and clean (CleanRel). It does not check that the key exists.
func ParseRepoPath(s string) (RepoPath, error) {
	i := strings.IndexByte(s, ':')
	if i <= 0 {
		return RepoPath{}, fmt.Errorf("%q is not a <repo>:<path> path", Clip(s, 80))
	}
	rp := RepoPath{Repo: s[:i], Path: s[i+1:]}
	if !repoKeyRe.MatchString(rp.Repo) {
		return RepoPath{}, fmt.Errorf("%q: invalid repo key", Clip(s, 80))
	}
	if err := CleanRel(rp.Path, false); err != nil {
		return RepoPath{}, fmt.Errorf("%q: %v", Clip(s, 80), err)
	}
	return rp, nil
}

// CleanRel checks that p is a clean repo-relative path: not empty, not absolute, no "..", no
// backslash or NUL, at most 300 bytes. allowDot accepts "." (the repo root).
func CleanRel(p string, allowDot bool) error {
	switch {
	case p == "":
		return errors.New("empty path")
	case p == ".":
		if allowDot {
			return nil
		}
		return errors.New("the path must name a file")
	case len(p) > maxManifestPath:
		return errors.New("path too long")
	case strings.HasPrefix(p, "/"):
		return errors.New("the path must be repo-relative")
	case strings.ContainsAny(p, "\\\x00"):
		return errors.New("the path holds a backslash or NUL")
	case path.Clean(p) != p:
		return errors.New("the path is not clean")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return errors.New("the path holds ..")
		}
	}
	return nil
}

// ParseManifest reads the manifest strictly: unknown fields and trailing data are rejected and
// the version must be 1. It does not apply the product-dependent rules; call Check for those.
func ParseManifest(data []byte) (*Manifest, error) {
	if len(data) > maxManifestBytes {
		return nil, errors.New("manifest larger than 64 KiB")
	}
	var m Manifest
	if err := decodeStrict(data, &m); err != nil {
		return nil, fmt.Errorf("manifest: %v", err)
	}
	if m.Version != 1 {
		return nil, fmt.Errorf("manifest: unsupported version %d (want 1)", m.Version)
	}
	return &m, nil
}

// decodeStrict decodes exactly one JSON value into v, rejecting unknown fields and trailing data.
func decodeStrict(data []byte, v interface{}) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after the JSON value")
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err == nil {
		return errors.New("trailing data after the JSON value")
	}
	return nil
}

// RolePrompts returns the prompt list of role (nil for an unknown role).
func (m *Manifest) RolePrompts(role string) []string {
	var rp *RolePrompt
	switch role {
	case RoleSlice:
		rp = m.Roles.Slice
	case RoleReviewer:
		rp = m.Roles.Reviewer
	case RoleSpec:
		rp = m.Roles.Spec
	}
	if rp == nil {
		return nil
	}
	return rp.Prompt
}

// ForAPI returns the manifest an API-path job uses: a copy whose roles and always files are
// manifest.api's. Without manifest.api it returns m itself.
func (m *Manifest) ForAPI() *Manifest {
	if m.API == nil {
		return m
	}
	c := *m
	c.Roles = m.API.Roles
	c.Always = m.API.Always
	c.API = nil
	return &c
}

// RepeatFor returns the case_run repeat count for a web (web=true) or API case.
func (m *Manifest) RepeatFor(web bool) int {
	if web {
		if m.RepeatEach.Web != nil {
			return *m.RepeatEach.Web
		}
		return DefaultRepeatWeb
	}
	if m.RepeatEach.API != nil {
		return *m.RepeatEach.API
	}
	return DefaultRepeatAPI
}

// ExtraImportsFor returns manifest.extra_imports for a file kind (FileKind*).
func (m *Manifest) ExtraImportsFor(kind string) []string {
	switch kind {
	case FileKindPageObject:
		return m.ExtraImports.PageObject
	case FileKindSpec:
		return m.ExtraImports.Spec
	case FileKindHelper:
		return m.ExtraImports.Helper
	}
	return nil
}

// PRTemplatePath returns the automation-repo path of the PR template ("" = none). The manifest
// may give it as "automation:<path>" or as a plain path.
func (m *Manifest) PRTemplatePath() string {
	return strings.TrimPrefix(m.PRTemplate, RepoAutomation+":")
}

// ReadFilePaths returns the parsed read_files entries (call after Check).
func (m *Manifest) ReadFilePaths() []RepoPath {
	out := make([]RepoPath, 0, len(m.ReadFiles))
	for _, f := range m.ReadFiles {
		if rp, err := ParseRepoPath(f); err == nil {
			out = append(out, rp)
		}
	}
	return out
}

// Check enforces every §4 rule against the job's product. productRepos are the names of the
// product's repos (cloned in the pool and verified; the caller filters); automationRepo is the
// product's automation repo. The first violation is returned; the manifest is never repaired.
func (m *Manifest) Check(productRepos []string, automationRepo string) error {
	if m == nil {
		return errors.New("manifest: missing")
	}
	if m.Version != 1 {
		return fmt.Errorf("manifest: unsupported version %d (want 1)", m.Version)
	}
	known := map[string]bool{}
	for _, r := range productRepos {
		known[r] = true
	}
	// repos
	if len(m.Repos) == 0 {
		return errors.New("manifest: repos is empty")
	}
	auto, ok := m.Repos[RepoAutomation]
	if !ok {
		return errors.New(`manifest: repos has no "automation" key`)
	}
	if auto != automationRepo {
		return fmt.Errorf("manifest: repos.automation is %q, not the product's automation repo", Clip(auto, 80))
	}
	seen := map[string]string{}
	for k, v := range m.Repos {
		if !repoKeyRe.MatchString(k) {
			return fmt.Errorf("manifest: invalid repo key %q", Clip(k, 40))
		}
		if !known[v] {
			return fmt.Errorf("manifest: repos.%s %q is not a repo of this product", k, Clip(v, 80))
		}
		if other, dup := seen[v]; dup {
			return fmt.Errorf("manifest: repos.%s and repos.%s name the same repo", other, k)
		}
		seen[v] = k
	}
	repoOK := func(k string) bool { _, ok := m.Repos[k]; return ok }

	// read_roots
	if len(m.ReadRoots) > maxManifestList {
		return errors.New("manifest: too many read_roots")
	}
	branches := map[string]string{}
	for i, r := range m.ReadRoots {
		switch {
		case !repoOK(r.Repo):
			return fmt.Errorf("manifest: read_roots[%d].repo %q is not a key of repos", i, Clip(r.Repo, 40))
		case r.Repo == RepoStandards:
			return errors.New("manifest: the standards repo has no read root; list its files in read_files")
		case r.Repo == RepoAutomation && r.Branch != "":
			return errors.New("manifest: the automation repo is read from the job's worktree; its read root takes no branch")
		}
		if err := CleanRel(r.Dir, true); err != nil {
			return fmt.Errorf("manifest: read_roots[%d].dir: %v", i, err)
		}
		if why, denied := DeniedPath(r.Dir); denied {
			return fmt.Errorf("manifest: read_roots[%d].dir: %s", i, why)
		}
		if b, dup := branches[r.Repo]; dup && b != r.Branch {
			return fmt.Errorf("manifest: read roots of %s name different branches", r.Repo)
		}
		branches[r.Repo] = r.Branch
	}

	// read_files
	if len(m.ReadFiles) > maxManifestList {
		return errors.New("manifest: too many read_files")
	}
	readFiles := map[string]bool{}
	for i, f := range m.ReadFiles {
		rp, err := m.checkRepoPath(f)
		if err != nil {
			return fmt.Errorf("manifest: read_files[%d]: %v", i, err)
		}
		readFiles[rp.String()] = true
	}
	// A prompt/always/app_map path must be a read_files entry or an automation-repo path.
	readable := func(field, s string) error {
		rp, err := m.checkRepoPath(s)
		if err != nil {
			return fmt.Errorf("manifest: %s: %v", field, err)
		}
		if rp.Repo != RepoAutomation && !readFiles[rp.String()] {
			return fmt.Errorf("manifest: %s %q is neither in read_files nor in the automation repo", field, Clip(s, 120))
		}
		return nil
	}

	if err := m.checkRolesAlways("", m.Roles, m.Always, readable); err != nil {
		return err
	}
	if m.API != nil {
		if err := m.checkRolesAlways("api.", m.API.Roles, m.API.Always, readable); err != nil {
			return err
		}
	}

	// app_map
	if m.AppMap != "" {
		if err := readable("app_map", m.AppMap); err != nil {
			return err
		}
	}

	// coding_policy (its repo is pinned like every other; the field itself makes the file readable
	// by the backend, not by a role)
	if m.CodingPolicy != "" {
		rp, err := m.checkRepoPath(m.CodingPolicy)
		if err != nil {
			return fmt.Errorf("manifest: coding_policy: %v", err)
		}
		if !strings.HasSuffix(rp.Path, ".json") {
			return errors.New("manifest: coding_policy must name the policy repo's JSON index")
		}
	}

	// protected
	if len(m.Protected) > maxManifestList {
		return errors.New("manifest: too many protected entries")
	}
	for i, p := range m.Protected {
		if _, err := compileGlob(p); err != nil {
			return fmt.Errorf("manifest: protected[%d]: %v", i, err)
		}
	}

	// extra_imports
	for kind, list := range map[string][]string{FileKindPageObject: m.ExtraImports.PageObject, FileKindSpec: m.ExtraImports.Spec, FileKindHelper: m.ExtraImports.Helper} {
		if len(list) > maxManifestList {
			return fmt.Errorf("manifest: extra_imports.%s has too many entries", kind)
		}
		for _, s := range list {
			if s == "" || strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") || strings.ContainsAny(s, " \t\r\n'\"") {
				return fmt.Errorf("manifest: extra_imports.%s: %q must be a bare or alias module", kind, Clip(s, 80))
			}
			if why, denied := ImportDenied(s, ""); denied {
				return fmt.Errorf("manifest: extra_imports.%s cannot name %q: %s", kind, Clip(s, 80), why)
			}
		}
	}

	// pr_template
	if m.PRTemplate != "" {
		p := m.PRTemplate
		if strings.Contains(p, ":") {
			rp, err := m.checkRepoPath(p)
			if err != nil {
				return fmt.Errorf("manifest: pr_template: %v", err)
			}
			if rp.Repo != RepoAutomation {
				return errors.New("manifest: pr_template must be an automation repo path")
			}
		} else if err := CleanRel(p, false); err != nil {
			return fmt.Errorf("manifest: pr_template: %v", err)
		}
	}

	// repeat_each
	for name, v := range map[string]*int{"web": m.RepeatEach.Web, "api": m.RepeatEach.API} {
		if v != nil && (*v < 1 || *v > MaxRepeatEach) {
			return fmt.Errorf("manifest: repeat_each.%s must be 1..%d", name, MaxRepeatEach)
		}
	}
	return nil
}

// checkRolesAlways checks one pipeline's roles (every role needs a readable prompt) and always
// entries (readable files, known roles, heading prefixes). prefix names the field ("" or "api.").
func (m *Manifest) checkRolesAlways(prefix string, roles ManifestRoles, always []AlwaysEntry, readable func(field, s string) error) error {
	view := Manifest{Roles: roles}
	// roles
	for _, role := range []string{RoleSlice, RoleReviewer, RoleSpec} {
		ps := view.RolePrompts(role)
		if len(ps) == 0 {
			return fmt.Errorf("manifest: "+prefix+"roles.%s needs at least one prompt path", role)
		}
		if len(ps) > maxManifestList {
			return fmt.Errorf("manifest: "+prefix+"roles.%s has too many prompt paths", role)
		}
		for i, p := range ps {
			if err := readable(fmt.Sprintf(prefix+"roles.%s.prompt[%d]", role, i), p); err != nil {
				return err
			}
		}
	}

	// always
	if len(always) > maxManifestList {
		return fmt.Errorf("manifest: too many %salways entries", prefix)
	}
	for i, a := range always {
		if err := readable(fmt.Sprintf(prefix+"always[%d].file", i), a.File); err != nil {
			return err
		}
		for role, prefixes := range a.Sections {
			if role != RoleSlice && role != RoleReviewer && role != RoleSpec {
				return fmt.Errorf("manifest: "+prefix+"always[%d].sections names an unknown role %q", i, Clip(role, 40))
			}
			if len(prefixes) == 0 || len(prefixes) > maxSectionPrefixN {
				return fmt.Errorf("manifest: "+prefix+"always[%d].sections.%s must list 1..%d heading prefixes", i, role, maxSectionPrefixN)
			}
			for _, p := range prefixes {
				if !strings.HasPrefix(p, "#") || strings.TrimSpace(p) != p || strings.ContainsAny(p, "\r\n") {
					return fmt.Errorf("manifest: "+prefix+"always[%d].sections.%s: %q is not a heading prefix", i, role, Clip(p, 40))
				}
			}
		}
	}

	return nil
}

// checkRepoPath parses s and checks that its key is a manifest repo and that the path is not on
// the deny list.
func (m *Manifest) checkRepoPath(s string) (RepoPath, error) {
	rp, err := ParseRepoPath(s)
	if err != nil {
		return RepoPath{}, err
	}
	if _, ok := m.Repos[rp.Repo]; !ok {
		return RepoPath{}, fmt.Errorf("%q: %q is not a key of repos", Clip(s, 80), rp.Repo)
	}
	if why, denied := DeniedPath(rp.Path); denied {
		return RepoPath{}, fmt.Errorf("%q: %s", Clip(s, 80), why)
	}
	return rp, nil
}

var (
	mdHeadingRe = regexp.MustCompile(`^(#{1,6})(?:[ \t]|$)`)
	mdFenceRe   = regexp.MustCompile("^[ \t]{0,3}(```+|~~~+)")
)

// ExtractSections returns, for each heading prefix in order, every section whose heading line
// starts with the prefix: from that heading up to the next heading of the same or a higher level
// (fewer or equal '#'). Headings inside fenced code blocks are ignored. A section already
// included (because an earlier prefix's section contains it) is not repeated. A prefix that
// matches no heading is an error: the SOP changed and the manifest must follow.
func ExtractSections(markdown string, prefixes []string) (string, error) {
	lines := strings.Split(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n")
	type heading struct{ line, level int }
	var hs []heading
	fence := ""
	for i, l := range lines {
		if fm := mdFenceRe.FindStringSubmatch(l); fm != nil {
			mark := fm[1][:3]
			switch {
			case fence == "":
				fence = mark
			case fence == mark && strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), mark[:1])) == "":
				fence = ""
			}
			continue
		}
		if fence != "" {
			continue
		}
		if hm := mdHeadingRe.FindStringSubmatch(l); hm != nil {
			hs = append(hs, heading{i, len(hm[1])})
		}
	}
	covered := make([]bool, len(lines))
	var parts []string
	for _, p := range prefixes {
		found := false
		for hi, h := range hs {
			if !strings.HasPrefix(strings.TrimRight(lines[h.line], " \t"), p) {
				continue
			}
			found = true
			if covered[h.line] {
				continue
			}
			end := len(lines)
			for _, nx := range hs[hi+1:] {
				if nx.level <= h.level {
					end = nx.line
					break
				}
			}
			for j := h.line; j < end; j++ {
				covered[j] = true
			}
			parts = append(parts, strings.TrimRight(strings.Join(lines[h.line:end], "\n"), "\n"))
		}
		if !found {
			return "", fmt.Errorf("no heading starts with %q", p)
		}
	}
	return strings.Join(parts, "\n\n"), nil
}
