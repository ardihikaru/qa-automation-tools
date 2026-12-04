package knowledge

// Catalog editing, pure part (docs/designs/CATALOG_EDITING.md): one change to the module catalogue
// (docs/modules/<Part>-*.md) rendered into its part file. A module is a "### A01 — Name" heading
// with a feature table; a sub-module exists only as the Sub-module cell of its features; a feature
// is one table row. The edited table is re-aligned the way prettier aligns markdown tables (the repo
// runs prettier on docs/modules). The result is parsed with the real parser and refused unless it
// adds no Problem and changes exactly the requested entities (the round-trip gate). Git, the job
// and the routes live in internal/api/knowledge_catalog_edit.go.

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Catalog edit kinds.
const (
	EditModuleCreate    = "module_create"
	EditModuleUpdate    = "module_update"
	EditSubmoduleCreate = "submodule_create"
	EditSubmoduleUpdate = "submodule_update"
	EditFeatureCreate   = "feature_create"
	EditFeatureUpdate   = "feature_update"
	EditFeatureStatus   = "feature_status"
)

// EditKinds lists every kind, for validation.
var EditKinds = []string{EditModuleCreate, EditModuleUpdate, EditSubmoduleCreate, EditSubmoduleUpdate, EditFeatureCreate, EditFeatureUpdate, EditFeatureStatus,
	EditStoryUpdate, EditTestCaseUpdate}

// ReleaseEmoji is the marker the catalogue writes before each release status token (its Legend).
var ReleaseEmoji = map[string]string{"PROD": "🟢", "DEV-DONE": "🔵", "IN-PROGRESS": "🟡", "NOT-STARTED": "⚪", "UNKNOWN": "❔"}

// datedStatuses must carry a "Status as of" date; the others carry "—".
var datedStatuses = []string{"PROD", "DEV-DONE"}

var (
	devPeriodRe = regexp.MustCompile(`^\d{4}-(?:0[1-9]|1[0-2])(?:\.\.\d{4}-(?:0[1-9]|1[0-2]))?$`)
	prodSinceRe = regexp.MustCompile(`^(?:\d{4}-(?:0[1-9]|1[0-2])(?:\.\.\d{4}-(?:0[1-9]|1[0-2]))?|<\d{4}-(?:0[1-9]|1[0-2])|\?)$`)
	dateRe      = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	featCountRe = regexp.MustCompile(`(_Features:_ )\d+`)
	partCodeRe  = regexp.MustCompile(`^[A-D]$`)
	moduleRe    = regexp.MustCompile(`^[A-D]\d{2}$`)
	featureRe   = regexp.MustCompile(`^[A-D]\d{2}\.\d{2,3}(?:\.\d{2})?$`)
)

// FeatureFields are the hand-written columns of a feature row. Dates follow the status rule
// (ApplyStatusRule); the generated columns (Epics … Automated) are never written here.
type FeatureFields struct {
	Submodule  string `json:"submodule"`
	Name       string `json:"name"`
	RepoEntry  string `json:"repo_entry"`
	Status     string `json:"status"`
	StatusAsOf string `json:"status_as_of"`
	ProdSince  string `json:"prod_since"`
	DevPeriod  string `json:"dev_period"`
	Evidence   string `json:"evidence"`
	Notes      string `json:"notes"`
}

// CatalogEdit is one requested change.
type CatalogEdit struct {
	Kind string
	// PartCode: module_create.
	PartCode string
	// ModuleCode: submodule_create, feature_create.
	ModuleCode string
	// Code: the module (module_update), sub-module (submodule_update) or feature (feature_update,
	// feature_status) being changed.
	Code string
	// Name: the module name (module_*) or the sub-module name (submodule_*).
	Name string
	// Feature: feature_create and feature_update (all fields), submodule_create (its first feature),
	// feature_status (Status only).
	Feature FeatureFields
	// Story: story_update (Code is the story). Case: test_case_update (Code is the case).
	Story *StoryFields
	Case  *CaseFields
	// Taken: codes used before (removed rows in the database) that a new code must skip.
	Taken []string
	// Now: the clock of the status rule (WIB dates).
	Now time.Time
}

// CatalogEditResult is the rendered file and what changed.
type CatalogEditResult struct {
	File       string
	Content    []byte
	EntityType string
	// Code: the code of the entity, after the change (a renamed sub-module has a new code).
	Code string
	// OldCode: the code before a sub-module rename.
	OldCode string
	Before  map[string]string
	After   map[string]string
}

// ApplyStatusRule fills the dates of f from its status (the catalogue's Legend), in WIB:
// PROD and DEV-DONE carry "Status as of" (today when the status changed or when bump is set),
// others carry none; only PROD carries "Prod since" (this month when empty).
func ApplyStatusRule(f *FeatureFields, prevStatus string, bump bool, now time.Time) {
	today := now.In(wib).Format("2006-01-02")
	if contains(datedStatuses, f.Status) {
		if bump || f.Status != prevStatus || !dateRe.MatchString(f.StatusAsOf) {
			f.StatusAsOf = today
		}
	} else {
		f.StatusAsOf = ""
	}
	if f.Status == "PROD" {
		if strings.TrimSpace(f.ProdSince) == "" {
			f.ProdSince = now.In(wib).Format("2006-01")
		}
	} else {
		f.ProdSince = ""
	}
}

// cellText validates one hand-written cell: one line, no pipe (the repo's checker splits cells on
// every '|'), at most max runes. Empty is allowed unless required.
func cellText(field, v string, required bool, max int) (string, error) {
	v = strings.TrimSpace(v)
	switch {
	case required && v == "":
		return "", gatef("%s is required", field)
	case strings.ContainsAny(v, "|\r\n"):
		return "", gatef("%s must be one line without '|'", field)
	case len([]rune(v)) > max:
		return "", gatef("%s is at most %d characters", field, max)
	case v == "—":
		return "", nil
	}
	if _, err := EncodeCell(v); err != nil {
		return "", gatef("%s: %v", field, err)
	}
	return v, nil
}

func (f *FeatureFields) validate() error {
	var err error
	if f.Submodule, err = cellText("sub-module", f.Submodule, false, 120); err != nil {
		return err
	}
	if f.Name, err = cellText("feature name", f.Name, true, 300); err != nil {
		return err
	}
	if f.RepoEntry, err = cellText("repo / entry point", f.RepoEntry, false, 200); err != nil {
		return err
	}
	if f.Evidence, err = cellText("evidence", f.Evidence, false, 500); err != nil {
		return err
	}
	if f.Notes, err = cellText("notes", f.Notes, false, 1000); err != nil {
		return err
	}
	if !contains(ReleaseStatuses, f.Status) {
		return gatef("status must be one of %s", strings.Join(ReleaseStatuses, ", "))
	}
	f.DevPeriod = strings.TrimSpace(f.DevPeriod)
	if f.DevPeriod == "—" {
		f.DevPeriod = ""
	}
	if f.DevPeriod != "" && !devPeriodRe.MatchString(f.DevPeriod) {
		return gatef("development period must be YYYY-MM or YYYY-MM..YYYY-MM")
	}
	f.ProdSince = strings.TrimSpace(f.ProdSince)
	if f.ProdSince == "—" {
		f.ProdSince = ""
	}
	if f.ProdSince != "" && !prodSinceRe.MatchString(f.ProdSince) {
		return gatef("prod since must be YYYY-MM, YYYY-MM..YYYY-MM, <YYYY-MM or ?")
	}
	return nil
}

// fieldsOf turns a parsed feature into its hand-written fields (the sub-module by name).
func fieldsOf(f Feature, subName string) FeatureFields {
	return FeatureFields{Submodule: subName, Name: f.Name, RepoEntry: f.RepoEntry, Status: f.ReleaseStatus, StatusAsOf: f.StatusAsOf,
		ProdSince: f.ProdSince, DevPeriod: f.DevPeriod, Evidence: f.Evidence, Notes: f.Notes}
}

func (f FeatureFields) asMap() map[string]string {
	return map[string]string{"submodule": f.Submodule, "name": f.Name, "repo_entry": f.RepoEntry, "status": f.Status, "status_as_of": f.StatusAsOf,
		"prod_since": f.ProdSince, "dev_period": f.DevPeriod, "evidence": f.Evidence, "notes": f.Notes}
}

// ---------------------------------------------------------------- tables

// mdTable is one markdown table of a file: the line range and its cells.
type mdTable struct {
	start, end int // lines[start] is the header; lines[end-1] the last row
	header     []string
	align      []string
	rows       [][]string
}

// splitRow splits a table row into its raw cells (trimmed, escapes kept): a '|' after an odd run of
// backslashes is part of the cell, as in GFM and prettier.
func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	var parts []string
	var cur strings.Builder
	run := 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '\\':
			run++
			cur.WriteByte(c)
		case c == '|' && run%2 == 0:
			parts = append(parts, cur.String())
			cur.Reset()
			run = 0
		default:
			run = 0
			cur.WriteByte(c)
		}
	}
	parts = append(parts, cur.String())
	if len(parts) < 3 {
		return nil
	}
	out := parts[1 : len(parts)-1]
	for i := range out {
		out[i] = strings.TrimSpace(out[i])
	}
	return out
}

// readTable reads the table whose header is lines[start].
func readTable(lines []string, start int) (*mdTable, error) {
	if start+1 >= len(lines) || !tableSepRe.MatchString(lines[start+1]) {
		return nil, gatef("no table at line %d", start+1)
	}
	t := &mdTable{start: start, header: splitRow(lines[start])}
	for _, c := range splitRow(lines[start+1]) {
		switch {
		case strings.HasPrefix(c, ":") && strings.HasSuffix(c, ":"):
			t.align = append(t.align, "center")
		case strings.HasSuffix(c, ":"):
			t.align = append(t.align, "right")
		default:
			t.align = append(t.align, "left")
		}
	}
	i := start + 2
	for ; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
		t.rows = append(t.rows, splitRow(lines[i]))
	}
	t.end = i
	return t, nil
}

// col returns the index of a header (case-insensitive), or -1.
func (t *mdTable) col(name string) int {
	for i, h := range t.header {
		if strings.EqualFold(strings.TrimSpace(h), name) {
			return i
		}
	}
	return -1
}

// runeWidth is the display width prettier gives a rune (string-width): 2 for wide East Asian
// characters and emoji, 0 for joiners and variation selectors, 1 otherwise.
func runeWidth(r rune) int {
	switch {
	case r == 0x200D || (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0x300 && r <= 0x36F):
		return 0
	case r >= 0x1F300 && r <= 0x1FAFF, r >= 0x1100 && r <= 0x115F, r >= 0x2E80 && r <= 0xA4CF, r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF, r >= 0xFE30 && r <= 0xFE4F, r >= 0xFF00 && r <= 0xFF60, r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	case r == 0x26AA || r == 0x26AB || r == 0x2753 || r == 0x2754 || r == 0x2755 || r == 0x2757 || r == 0x2705 || r == 0x274C ||
		r == 0x274E || r == 0x2B50 || r == 0x2B55 || r == 0x23F3 || r == 0x231B || r == 0x26A1 || r == 0x26BD || r == 0x2795 || r == 0x2796:
		return 2
	}
	return 1
}

func strWidth(s string) int {
	n := 0
	for _, r := range s {
		n += runeWidth(r)
	}
	return n
}

// format renders the table aligned like prettier: every column as wide as its widest cell (at
// least 3), cells padded per the column's alignment, the separator in dashes.
func (t *mdTable) format() []string {
	n := len(t.header)
	w := make([]int, n)
	all := append([][]string{t.header}, t.rows...)
	for _, r := range all {
		for i := 0; i < n && i < len(r); i++ {
			if x := strWidth(r[i]); x > w[i] {
				w[i] = x
			}
		}
	}
	for i := range w {
		if w[i] < 3 {
			w[i] = 3
		}
	}
	pad := func(s string, i int) string {
		gap := w[i] - strWidth(s)
		al := "left"
		if i < len(t.align) {
			al = t.align[i]
		}
		switch al {
		case "right":
			return strings.Repeat(" ", gap) + s
		case "center":
			l := gap / 2
			return strings.Repeat(" ", l) + s + strings.Repeat(" ", gap-l)
		}
		return s + strings.Repeat(" ", gap)
	}
	line := func(r []string) string {
		// A row shorter than the header stays short (prettier does not add cells).
		m := n
		if len(r) > 0 && len(r) < n {
			m = len(r)
		}
		cells := make([]string, m)
		for i := 0; i < m; i++ {
			v := ""
			if i < len(r) {
				v = r[i]
			}
			cells[i] = pad(v, i)
		}
		return "| " + strings.Join(cells, " | ") + " |"
	}
	out := []string{line(t.header)}
	sep := make([]string, n)
	for i := 0; i < n; i++ {
		al := "left"
		if i < len(t.align) {
			al = t.align[i]
		}
		switch al {
		case "right":
			sep[i] = strings.Repeat("-", w[i]-1) + ":"
		case "center":
			sep[i] = ":" + strings.Repeat("-", w[i]-2) + ":"
		default:
			sep[i] = strings.Repeat("-", w[i])
		}
	}
	out = append(out, "| "+strings.Join(sep, " | ")+" |")
	for _, r := range t.rows {
		out = append(out, line(r))
	}
	return out
}

// ---------------------------------------------------------------- module sections

type section struct {
	head, end int // lines[head] is "### A01 — Name"; the section runs to end (exclusive)
	table     *mdTable
}

func findSection(lines []string, module string) (*section, error) {
	head := -1
	for i, l := range lines {
		if m := moduleHeadRe.FindStringSubmatch(l); m != nil && m[1] == module {
			head = i
			break
		}
	}
	if head < 0 {
		return nil, gatef("module %s has no heading in the catalogue", module)
	}
	s := &section{head: head, end: len(lines)}
	for i := head + 1; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "#") || (strings.HasPrefix(lines[i], `<a id="`) && i+2 < len(lines) && moduleHeadRe.MatchString(lines[i+2])) {
			s.end = i
			break
		}
	}
	for i := head + 1; i < s.end; i++ {
		if strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
			t, err := readTable(lines, i)
			if err != nil {
				return nil, err
			}
			s.table = t
			break
		}
	}
	return s, nil
}

// rowCode returns the feature code of a table row ("" for none).
func rowCode(r []string) string {
	if len(r) == 0 {
		return ""
	}
	if m := featureIDRe.FindStringSubmatch(r[0]); m != nil {
		return m[1]
	}
	return ""
}

func featureAnchor(code string) string {
	return `<a id="f-` + strings.ToLower(strings.ReplaceAll(code, ".", "-")) + `"></a>` + code
}

// setRow writes f into row r of table t by header name (columns the table lacks are skipped).
func (t *mdTable) setRow(r []string, f FeatureFields) []string {
	for len(r) < len(t.header) {
		r = append(r, "")
	}
	dash := func(s string) string {
		if s == "" {
			return "—"
		}
		return s
	}
	set := func(name, v string) {
		if i := t.col(name); i >= 0 {
			r[i] = v
		}
	}
	set("Sub-module", f.Submodule)
	set("Feature", f.Name)
	set("Repo / entry point", f.RepoEntry)
	set("Status", ReleaseEmoji[f.Status]+" `"+f.Status+"`")
	set("Status as of", dash(f.StatusAsOf))
	set("Prod since", dash(f.ProdSince))
	set("Periode pelaksanaan", dash(f.DevPeriod))
	set("Evidence", f.Evidence)
	set("Notes", f.Notes)
	return r
}

// nextCode returns prefix + the next free number (width digits) after every code in used.
func nextCode(prefix string, width int, used []string) string {
	max := 0
	for _, c := range used {
		if !strings.HasPrefix(c, prefix) {
			continue
		}
		rest := strings.TrimPrefix(c, prefix)
		if i := strings.IndexByte(rest, '.'); i >= 0 {
			rest = rest[:i]
		}
		if n, err := strconv.Atoi(rest); err == nil && n > max {
			max = n
		}
	}
	return fmt.Sprintf("%s%0*d", prefix, width, max+1)
}

// ---------------------------------------------------------------- render

// RenderCatalogEdit applies e to the catalogue in files (the docs tree: path to bytes) and returns
// the one changed file, after the round-trip gate.
func RenderCatalogEdit(files map[string][]byte, e CatalogEdit) (*CatalogEditResult, error) {
	if !contains(EditKinds, e.Kind) {
		return nil, gatef("unknown edit kind %q", e.Kind)
	}
	if e.Now.IsZero() {
		e.Now = time.Now()
	}
	if e.Kind == EditStoryUpdate || e.Kind == EditTestCaseUpdate {
		return renderTestCatalogEdit(files, e)
	}
	cat := testCatalog{}
	before, probsBefore, err := cat.Parse(files)
	if err != nil {
		return nil, gatef("the catalogue does not parse: %v", err)
	}
	mods := map[string]Module{}
	for _, m := range before.Modules {
		mods[m.Code] = m
	}
	feats := map[string]Feature{}
	for _, f := range before.Features {
		feats[f.Code] = f
	}
	subs := map[string]Submodule{}
	for _, s := range before.Submodules {
		subs[s.Code] = s
	}
	subName := func(code string) string {
		if code == "" {
			return ""
		}
		return subs[code].Name
	}

	res := &CatalogEditResult{}
	var file, module string
	switch e.Kind {
	case EditModuleCreate:
		if !partCodeRe.MatchString(e.PartCode) {
			return nil, gatef("part must be one of A, B, C, D")
		}
		for f := range files {
			if m := partFileRe.FindStringSubmatch(f); m != nil && m[1] == e.PartCode {
				file = f
			}
		}
		if file == "" {
			return nil, gatef("part %s has no file in docs/modules", e.PartCode)
		}
	case EditModuleUpdate:
		m, ok := mods[e.Code]
		if !ok {
			return nil, gatef("module %s is not in the catalogue", e.Code)
		}
		file, module = m.SourceFile, m.Code
	case EditSubmoduleCreate, EditFeatureCreate:
		m, ok := mods[e.ModuleCode]
		if !ok {
			return nil, gatef("module %s is not in the catalogue", e.ModuleCode)
		}
		file, module = m.SourceFile, m.Code
	case EditSubmoduleUpdate:
		s, ok := subs[e.Code]
		if !ok {
			return nil, gatef("sub-module %s is not in the catalogue", e.Code)
		}
		module = s.ModuleCode
		file = mods[module].SourceFile
	case EditFeatureUpdate, EditFeatureStatus:
		f, ok := feats[e.Code]
		if !ok {
			return nil, gatef("feature %s is not in the catalogue", e.Code)
		}
		file, module = f.SourceFile, f.ModuleCode
	}

	raw := string(files[file])
	lines := strings.Split(raw, "\n")
	wantMods := cloneMap(mods)
	wantFeats := cloneMap(feats)

	switch e.Kind {
	case EditModuleCreate:
		name, err := cellText("module name", e.Name, true, 200)
		if err != nil {
			return nil, err
		}
		var used []string
		for c := range mods {
			used = append(used, c)
		}
		used = append(used, e.Taken...)
		code := nextCode(e.PartCode, 2, used)
		if !moduleRe.MatchString(code) {
			return nil, gatef("part %s has no free module codes", e.PartCode)
		}
		// The table header comes from the file's first module table (same columns).
		var hdr *mdTable
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "| ID") {
				if t, err := readTable(lines, i); err == nil {
					hdr = &mdTable{header: t.header, align: t.align}
					break
				}
			}
		}
		if hdr == nil {
			return nil, gatef("%s has no module table to copy the columns from", file)
		}
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		block := []string{"", `<a id="` + strings.ToLower(code) + `"></a>`, "", "### " + code + " — " + name, "", "_Features:_ 0", ""}
		block = append(block, hdr.format()...)
		lines = append(lines, block...)
		lines = append(lines, "")
		res.EntityType, res.Code = TypeModule, code
		res.Before, res.After = map[string]string{}, map[string]string{"name": name, "part": e.PartCode}
		wantMods[code] = Module{Code: code, PartCode: e.PartCode, Name: name, SourceFile: file}

	case EditModuleUpdate:
		name, err := cellText("module name", e.Name, true, 200)
		if err != nil {
			return nil, err
		}
		sec, err := findSection(lines, module)
		if err != nil {
			return nil, err
		}
		old := mods[module].Name
		lines[sec.head] = "### " + module + " — " + name
		res.EntityType, res.Code = TypeModule, module
		res.Before, res.After = map[string]string{"name": old}, map[string]string{"name": name}
		m := wantMods[module]
		m.Name = name
		wantMods[module] = m

	case EditSubmoduleUpdate:
		name, err := cellText("sub-module name", e.Name, true, 120)
		if err != nil {
			return nil, err
		}
		sec, err := findSection(lines, module)
		if err != nil {
			return nil, err
		}
		if sec.table == nil {
			return nil, gatef("module %s has no feature table", module)
		}
		si := sec.table.col("Sub-module")
		if si < 0 {
			return nil, gatef("module %s has no Sub-module column", module)
		}
		old := subs[e.Code].Name
		newCode := submoduleCode(module, name)
		if newCode != e.Code {
			if _, clash := subs[newCode]; clash {
				return nil, gatef("module %s already has a sub-module named %q", module, name)
			}
		}
		n := 0
		for i, r := range sec.table.rows {
			fc := rowCode(r)
			if fc == "" || si >= len(r) || submoduleCode(module, r[si]) != e.Code {
				continue
			}
			sec.table.rows[i][si] = name
			f := wantFeats[fc]
			f.SubmoduleCode = newCode
			wantFeats[fc] = f
			n++
		}
		if n == 0 {
			return nil, gatef("sub-module %s has no feature rows", e.Code)
		}
		lines = splice(lines, sec.table.start, sec.table.end, sec.table.format())
		res.EntityType, res.Code, res.OldCode = TypeSubmodule, newCode, e.Code
		res.Before, res.After = map[string]string{"name": old, "code": e.Code}, map[string]string{"name": name, "code": newCode}

	case EditSubmoduleCreate, EditFeatureCreate:
		f := e.Feature
		if e.Kind == EditSubmoduleCreate {
			f.Submodule = e.Name
			if strings.TrimSpace(f.Submodule) == "" {
				return nil, gatef("sub-module name is required")
			}
			if _, clash := subs[submoduleCode(module, strings.TrimSpace(f.Submodule))]; clash {
				return nil, gatef("module %s already has a sub-module named %q", module, strings.TrimSpace(f.Submodule))
			}
		}
		if err := f.validate(); err != nil {
			return nil, err
		}
		ApplyStatusRule(&f, "", false, e.Now)
		sec, err := findSection(lines, module)
		if err != nil {
			return nil, err
		}
		if sec.table == nil {
			return nil, gatef("module %s has no feature table", module)
		}
		var used []string
		for c := range feats {
			used = append(used, c)
		}
		used = append(used, e.Taken...)
		code := nextCode(module+".", 2, used)
		row := sec.table.setRow(make([]string, len(sec.table.header)), f)
		row[0] = featureAnchor(code)
		sec.table.rows = append(sec.table.rows, row)
		lines = splice(lines, sec.table.start, sec.table.end, sec.table.format())
		lines = setFeatureCount(lines, module, len(sec.table.rows))
		subCode := ""
		if f.Submodule != "" {
			subCode = submoduleCode(module, f.Submodule)
		}
		wantFeats[code] = Feature{Code: code, ModuleCode: module, SubmoduleCode: subCode, Name: f.Name, RepoEntry: f.RepoEntry, ReleaseStatus: f.Status,
			StatusAsOf: f.StatusAsOf, ProdSince: f.ProdSince, DevPeriod: f.DevPeriod, Evidence: f.Evidence, Notes: f.Notes, SourceFile: file}
		res.EntityType, res.Code = TypeFeature, code
		if e.Kind == EditSubmoduleCreate {
			res.EntityType, res.Code = TypeSubmodule, subCode
		}
		res.Before, res.After = map[string]string{}, f.asMap()
		res.After["feature_code"] = code

	case EditFeatureUpdate, EditFeatureStatus:
		cur := feats[e.Code]
		prev := fieldsOf(cur, subName(cur.SubmoduleCode))
		f := e.Feature
		bump := false
		if e.Kind == EditFeatureStatus {
			status := f.Status
			f = prev
			f.Status = status
			bump = true
		}
		if err := f.validate(); err != nil {
			return nil, err
		}
		if e.Kind == EditFeatureUpdate && f.Status == prev.Status {
			f.StatusAsOf = prev.StatusAsOf
		}
		ApplyStatusRule(&f, prev.Status, bump, e.Now)
		sec, err := findSection(lines, module)
		if err != nil {
			return nil, err
		}
		if sec.table == nil {
			return nil, gatef("module %s has no feature table", module)
		}
		found := false
		for i, r := range sec.table.rows {
			if rowCode(r) == e.Code {
				sec.table.rows[i] = sec.table.setRow(r, f)
				found = true
			}
		}
		if !found {
			return nil, gatef("feature %s has no row in %s", e.Code, file)
		}
		lines = splice(lines, sec.table.start, sec.table.end, sec.table.format())
		subCode := ""
		if f.Submodule != "" {
			subCode = submoduleCode(module, f.Submodule)
			// The parser keys a sub-module by its name in lower case; keep the existing spelling.
		}
		w := wantFeats[e.Code]
		w.SubmoduleCode, w.Name, w.RepoEntry, w.ReleaseStatus, w.StatusAsOf = subCode, f.Name, f.RepoEntry, f.Status, f.StatusAsOf
		w.ProdSince, w.DevPeriod, w.Evidence, w.Notes = f.ProdSince, f.DevPeriod, f.Evidence, f.Notes
		// A table without "Prod since"/"Periode pelaksanaan" cannot hold them.
		if sec.table.col("Prod since") < 0 {
			w.ProdSince = ""
		}
		if sec.table.col("Periode pelaksanaan") < 0 {
			w.DevPeriod = ""
		}
		wantFeats[e.Code] = w
		res.EntityType, res.Code = TypeFeature, e.Code
		res.Before, res.After = prev.asMap(), f.asMap()
	}
	if e.Kind == EditSubmoduleCreate || e.Kind == EditFeatureCreate {
		// Same as above for a new row in an older table layout.
		w := wantFeats[res.After["feature_code"]]
		sec, _ := findSection(lines, module)
		if sec != nil && sec.table != nil {
			if sec.table.col("Prod since") < 0 {
				w.ProdSince = ""
			}
			if sec.table.col("Periode pelaksanaan") < 0 {
				w.DevPeriod = ""
			}
		}
		wantFeats[res.After["feature_code"]] = w
	}

	out := strings.Join(lines, "\n")
	if out == raw {
		return nil, gatef("nothing changed")
	}
	next := make(map[string][]byte, len(files))
	for k, v := range files {
		next[k] = v
	}
	next[file] = []byte(out)
	after, probsAfter, err := cat.Parse(next)
	if err != nil {
		return nil, gatef("the edited catalogue does not parse: %v", err)
	}
	if err := catalogGate(before, after, probsBefore, probsAfter, wantMods, wantFeats); err != nil {
		return nil, err
	}
	res.File, res.Content = file, []byte(out)
	return res, nil
}

func cloneMap[K comparable, V any](m map[K]V) map[K]V {
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func splice(lines []string, from, to int, with []string) []string {
	out := append([]string{}, lines[:from]...)
	out = append(out, with...)
	return append(out, lines[to:]...)
}

// setFeatureCount rewrites "_Features:_ N" between the module heading and its table.
func setFeatureCount(lines []string, module string, n int) []string {
	sec, err := findSection(lines, module)
	if err != nil {
		return lines
	}
	stop := sec.end
	if sec.table != nil {
		stop = sec.table.start
	}
	for i := sec.head + 1; i < stop; i++ {
		if featCountRe.MatchString(lines[i]) {
			lines[i] = featCountRe.ReplaceAllString(lines[i], "${1}"+strconv.Itoa(n))
		}
	}
	return lines
}

// catalogGate refuses unless the edit added no Problem and the parts, modules and features equal
// the wanted ones (source lines ignored). Sub-modules are derived from the features.
func catalogGate(before, after *Snapshot, pb, pa []Problem, wantMods map[string]Module, wantFeats map[string]Feature) error {
	count := func(ps []Problem) map[string]int {
		m := map[string]int{}
		for _, p := range ps {
			m[p.File+"\x00"+p.Msg]++
		}
		return m
	}
	cb, ca := count(pb), count(pa)
	var added []string
	for k, n := range ca {
		if n > cb[k] {
			added = append(added, strings.ReplaceAll(k, "\x00", ": "))
		}
	}
	if len(added) > 0 {
		sort.Strings(added)
		return gatef("the edit adds catalogue problems: %s", strings.Join(added, "; "))
	}
	if !reflect.DeepEqual(before.Parts, after.Parts) {
		return gatef("the edit changes a part")
	}
	gotMods := map[string]Module{}
	for _, m := range after.Modules {
		m.SourceLine = 0
		gotMods[m.Code] = m
	}
	for k, m := range wantMods {
		m.SourceLine = 0
		wantMods[k] = m
	}
	if !reflect.DeepEqual(gotMods, wantMods) {
		return gatef("the edited modules differ from the request")
	}
	gotFeats := map[string]Feature{}
	for _, f := range after.Features {
		f.SourceLine = 0
		gotFeats[f.Code] = f
	}
	for k, f := range wantFeats {
		f.SourceLine = 0
		wantFeats[k] = f
	}
	if !reflect.DeepEqual(gotFeats, wantFeats) {
		for k, w := range wantFeats {
			if g, ok := gotFeats[k]; !ok || !reflect.DeepEqual(g, w) {
				return gatef("feature %s reads back as %+v, want %+v", k, g, w)
			}
		}
		return gatef("the edit changes features it should not")
	}
	return nil
}
