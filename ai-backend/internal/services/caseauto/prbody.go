package caseauto

// The pull request body of a v2 job (CASE_AUTO_PR.md §3.4). A template of the automation repo
// (manifest pr_template) that contains slots is filled; one without slots is put above the default
// body, as before. The filled texts are in Bahasa Indonesia, the language of the pull requests of
// the automation repos.

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// maxPRBody is below GitHub's 65,536 characters.
const maxPRBody = 60000

var slotRe = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)

// fillTemplate replaces every {{slot}} of tpl in one pass (a value is never scanned for slots).
// unknown lists the slots it has no value for; they become empty.
func fillTemplate(tpl string, slots map[string]string) (out string, unknown []string) {
	seen := map[string]bool{}
	out = slotRe.ReplaceAllStringFunc(tpl, func(s string) string {
		k := slotRe.FindStringSubmatch(s)[1]
		val, ok := slots[k]
		if !ok && !seen[k] {
			seen[k] = true
			unknown = append(unknown, k)
		}
		return val
	})
	return out, unknown
}

func bullets(items []string) string {
	var b strings.Builder
	for _, s := range items {
		if s = strings.Join(strings.Fields(s), " "); s != "" {
			b.WriteString("- " + s + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func orNone(s string) string {
	if strings.TrimSpace(s) == "" {
		return "Tidak ada."
	}
	return s
}

// slots are the values of the PR template. Each states only what this job recorded.
func (v *v2) slots(ap *Approval) map[string]string {
	job := v.job
	var files []string
	deleted := map[string]bool{}
	for _, p := range v.deletedPaths() {
		deleted[p] = true
	}
	for _, f := range v.files {
		if deleted[f.Path] {
			continue
		}
		state := "baru"
		if _, existed := v.original(f.Path); existed {
			state = "diubah"
		}
		what := "spec / helper"
		if f.Role == RoleSlice {
			what = "contract layer"
			if v.web {
				what = "page object"
			}
		}
		files = append(files, fmt.Sprintf("`%s` (%s, %s)", f.Path, state, what))
	}
	listed := map[string]bool{v.epicFile: true}
	for _, f := range v.files {
		listed[f.Path] = true
	}
	var earlier []string
	for p, added := range v.inherited {
		if listed[p] || deleted[p] {
			continue
		}
		state := "diubah"
		if added {
			state = "baru"
		}
		earlier = append(earlier, "`"+p+"` ("+state+", dari job sebelumnya di pull request ini)")
	}
	sort.Strings(earlier)
	files = append(files, earlier...)
	for _, p := range v.deletedPaths() {
		files = append(files, "`"+p+"` (dihapus)")
	}
	if v.epicFile != "" {
		files = append(files, "`"+v.epicFile+"` (baris katalog menjadi automated)")
	}
	return map[string]string{
		"case_code": job.Case.Code, "product": job.ProductName, "scenario": strings.TrimSpace(Clip(job.Case.Scenario, 3000)),
		"story": orNone(strings.TrimSpace(job.Case.StoryCode + " " + firstLine(job.Case.StoryText))), "level": job.Case.Level, "lane": v.laneName(),
		"job_url": job.JobURL, "files": bullets(files), "spec_path": v.specPath(), "catalog_file": orNone(v.epicFile),
		"checks": v.checksText(), "evidence": v.evidenceBlock(), "policy": v.policyText(), "review": v.reviewText(ap),
		"reviewer_notes": orNone(bullets(v.reviewerNotes())), "assumptions": orNone(bullets(v.assumptions())),
		"not_verified": bullets(v.notVerified(ap)),
	}
}

func (v *v2) laneName() string {
	if v.lane == "" {
		return "api"
	}
	return v.lane
}

func (v *v2) checksText() string {
	if v.checkRec == nil {
		return "Tidak ada hasil static check yang tercatat."
	}
	res := "tidak ada error baru"
	if !v.checkRec.OK {
		res = fmt.Sprintf("%d error baru", len(v.checkRec.NewErrors))
	}
	s := fmt.Sprintf("- Static check QA tools (%s) pada %d file yang ditulis job: %s.", strings.Join(v.checkRec.Checks, ", "), len(v.checkRec.Files), res)
	if n := len(v.baselineRec.Typecheck); n > 0 {
		s += fmt.Sprintf(" %d error typecheck sudah ada sebelum job dan tidak dihitung.", n)
	}
	if v.epicFile != "" {
		s += "\n- Pemeriksaan katalog test (`" + v.epicFile + "`): lulus."
	}
	return s
}

func (v *v2) policyText() string {
	if v.policy == nil {
		return "Manifest tidak menetapkan coding policy untuk job ini."
	}
	return fmt.Sprintf("`%s` (`%s`) pada commit `%s`, %d aturan aktif.", v.policyRec.Repo, v.policyRec.Path, v.policyRec.SHA, v.policyRec.Rules)
}

func (v *v2) reviewText(ap *Approval) string {
	var out []string
	line := func(what, status string, changes, findings int) {
		out = append(out, fmt.Sprintf("%s: %s, %d putaran perbaikan, %d catatan pada review terakhir (review otomatis oleh AI)", what, status, changes, findings))
	}
	if r := v.reviewRec; r != nil {
		what := "Review contract layer"
		if v.web {
			what = "Review page object"
		}
		line(what, r.Status, r.Changes, r.FindingsCount)
	}
	if r := v.specRev; r != nil {
		line("Review spec terhadap coding policy", r.Status, r.Changes, r.FindingsCount)
	}
	if ap != nil && ap.Source != SourceAutoPR {
		out = append(out, "Disetujui di QA tools"+byText(ap))
	}
	if len(out) == 0 {
		return "Belum ada review."
	}
	return bullets(out)
}

func (v *v2) reviewerNotes() []string {
	var out []string
	add := func(fs []Finding) {
		for _, f := range fs {
			id := f.Policy
			if id == "" {
				id = "tanpa id policy"
			}
			out = append(out, fmt.Sprintf("`%s:%d` [%s] %s: %s", f.File, f.Line, id, Clip(f.Rule, 200), Clip(f.Fix, 400)))
		}
	}
	if v.review != nil {
		add(v.review.Findings)
	}
	if v.specRev != nil {
		add(v.specRev.Findings)
	}
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

func (v *v2) assumptions() []string {
	if n := len(v.handoffs); n > 0 {
		var out []string
		for _, a := range v.handoffs[n-1].Assumptions {
			out = append(out, Clip(a, 400))
		}
		return out
	}
	return nil
}

// notVerified is the honest list of what this job did not do.
func (v *v2) notVerified(ap *Approval) []string {
	out := []string{
		"Run dengan `TEST_ENV=local` dan jumlah worker default belum dilakukan; bukti di atas adalah run ke staging dengan `--workers=1`.",
		"`npm run check` lengkap belum dijalankan; yang dijalankan hanya static check yang tercantum di atas.",
		"Sisa data (residue) setelah run tidak diperiksa secara terpisah.",
	}
	if v.verdict == nil || !v.verdict.Pass || v.verdict.RepeatEach < 3 {
		n := 0
		if v.verdict != nil && v.verdict.Pass {
			n = v.verdict.RepeatEach
		}
		out = append(out, fmt.Sprintf("Lulus 3 kali berturut-turut belum terbukti (yang tercatat: %d kali).", n))
	}
	var changed []string
	for _, f := range v.files {
		if _, existed := v.original(f.Path); existed {
			changed = append(changed, "`"+f.Path+"`")
		}
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		out = append(out, "Spec lain yang memakai file yang diubah tidak dijalankan ulang: "+strings.Join(changed, ", ")+".")
	}
	if v.m.AutoPR {
		out = append(out, "Setelah run, branch ini di-rebase ke branch utama terbaru bila tertinggal; test tidak dijalankan ulang sesudahnya.")
	}
	if ap == nil || ap.Source == SourceAutoPR {
		out = append(out, "Belum ada orang yang me-review pull request ini.")
	}
	return out
}

func (v *v2) prBody(ap *Approval) string {
	job := v.job
	var b strings.Builder
	if p := v.man.PRTemplatePath(); p != "" {
		t, err := v.m.Repo.ReadFile(v.ws, p)
		switch {
		case err != nil:
			v.ev(context.Background(), "warn", StepPR, "the PR template "+p+" could not be read; using the default body")
		case slotRe.Match(t):
			body, unknown := fillTemplate(string(t), v.slots(ap))
			if len(unknown) > 0 {
				v.ev(context.Background(), "warn", StepPR, "the PR template "+p+" has unknown slots, left empty: "+strings.Join(unknown, ", "))
			}
			return Clip(v.m.Redact.Redact(body), maxPRBody)
		default:
			b.WriteString(strings.TrimRight(Clip(string(t), 8000), "\n") + "\n\n---\n\n")
		}
	}
	fmt.Fprintf(&b, "Automates **%s** (product %s), following the automation repo's E2E SOP (page object or contract slice, independent review, spec, static check, run, catalog).\n\n%s\n\n",
		job.Case.Code, job.ProductName, Clip(job.Case.Scenario, 1500))
	b.WriteString(v.cardText(v.card("")))
	if v.policy != nil {
		fmt.Fprintf(&b, "coding policy: %s %s at %s\n", v.policyRec.Repo, v.policyRec.Path, v.policyRec.SHA)
	}
	fmt.Fprintf(&b, "\nApproved%s.\nJob: %s\n\n### Evidence\n\n%s\n\n### Not verified\n\n%s\n\n%s Not auto-merged: a person merges it.",
		byText(ap), job.JobURL, v.evidenceBlock(), bullets(v.notVerified(ap)), reviewNote(ap))
	return Clip(v.m.Redact.Redact(b.String()), maxPRBody)
}
