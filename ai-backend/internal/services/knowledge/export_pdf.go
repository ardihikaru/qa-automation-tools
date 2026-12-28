package knowledge

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-pdf/fpdf"
)

// PDF layout (approximate, see the spec): A4 portrait, 9 pt Helvetica, 14 mm margins (182 mm).
const (
	pdfMargin   = 14.0
	pdfUsable   = 182.0
	pdfBottom   = 16.0
	pdfLineH    = 4.2
	pdfHeadH    = 7.0 // one line of a section heading
	pdfRowPad   = 1.6
	pdfNameMax  = 60
	pdfPageH    = 297.0
	pdfTealR    = 0x00
	pdfTealG    = 0x7E
	pdfTealB    = 0x82
	pdfApproxFN = "\"tercatat\" = tanggal QA tool mencatat status ini, bukan tanggal rilis (lihat kolom Prod sejak); ~ = perkiraan (dari backfill, sebelum pelacakan perubahan status dimulai)"
)

// cp1252Extra are the characters of 0x80-0x9F in cp1252 that fpdf's core-font translator supports.
const cp1252Extra = "€‚ƒ„…†‡ˆ‰Š‹ŒŽ‘’“”•–—˜™š›œžŸ"

// pdfSymbols spells common symbols outside cp1252 in characters the core fonts have.
var pdfSymbols = strings.NewReplacer(
	"→", "->", "←", "<-", "↔", "<->", "⇒", "=>", "⇔", "<=>",
	"≤", "<=", "≥", ">=", "≠", "!=", "≈", "~", "−", "-",
	"\u2010", "-", "\u2011", "-", // hyphen, non-breaking hyphen
	"\u2009", " ", "\u202f", " ", "\u200b", "", // thin, narrow no-break and zero-width space
)

// pdfSafe spells the symbols of pdfSymbols out and replaces every other character outside cp1252
// (and control characters) with '?' or a space, so the translator never meets a rune it cannot
// encode.
func pdfSafe(s string) string {
	var b strings.Builder
	for _, r := range pdfSymbols.Replace(s) {
		switch {
		case r == '\t' || r == '\n' || r == '\r':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7F:
			b.WriteByte('?')
		case r < 0x80, r >= 0xA0 && r <= 0xFF, strings.ContainsRune(cp1252Extra, r):
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

func clipRunesN(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func hexRGB(h string) (int, int, int) {
	v, _ := strconv.ParseUint(h, 16, 32)
	return int(v >> 16 & 0xFF), int(v >> 8 & 0xFF), int(v & 0xFF)
}

type pdfDoc struct {
	p       *fpdf.Fpdf
	tr      func(string) string
	snap    *ChecklistSnapshot
	withUpd bool
	toc     map[string]int // pass 2: page numbers recorded in pass 1
	pages   map[string]int // recorded in this pass
	links   map[string]int // contents entry -> internal link, by the same keys as pages
	header  string
	date    string
}

func (d *pdfDoc) t(s string) string { return d.tr(pdfSafe(s)) }

func (d *pdfDoc) text(h string) { r, g, b := hexRGB(h); d.p.SetTextColor(r, g, b) }
func (d *pdfDoc) teal()         { d.p.SetTextColor(pdfTealR, pdfTealG, pdfTealB) }

// renderPDF renders twice: pass 1 records the page of each part and module, pass 2 prints them in
// the table of contents. The contents table has a fixed number of lines, so the layout is the same.
func renderPDF(snap *ChecklistSnapshot, withLastUpdate bool) ([]byte, error) {
	_, pages, err := buildPDF(snap, withLastUpdate, nil)
	if err != nil {
		return nil, err
	}
	b, _, err := buildPDF(snap, withLastUpdate, pages)
	return b, err
}

func buildPDF(snap *ChecklistSnapshot, withUpd bool, toc map[string]int) ([]byte, map[string]int, error) {
	p := fpdf.New("P", "mm", "A4", "")
	d := &pdfDoc{p: p, tr: p.UnicodeTranslatorFromDescriptor(""), snap: snap, withUpd: withUpd, toc: toc, pages: map[string]int{}, links: map[string]int{}}
	name := clipRunesN(snap.ProductName, pdfNameMax)
	d.header = d.t(name + " — Checklist Katalog Modul")
	if !snap.SyncedAt.IsZero() {
		d.date = dateID(snap.SyncedAt)
	}

	// Deterministic output: fixed creation date, no compression.
	created := snap.SyncedAt
	if created.IsZero() {
		created = time.Unix(0, 0).UTC()
	}
	p.SetCreationDate(created)
	p.SetModificationDate(created)
	p.SetCompression(false)
	p.SetCatalogSort(true)
	p.SetTitle(d.t(name+" — Checklist Katalog Modul"), false)
	p.SetCreator("qa-automation", false)
	p.SetProducer("qa-automation (go-pdf/fpdf)", false)
	p.SetMargins(pdfMargin, 16, pdfMargin)
	p.SetAutoPageBreak(false, pdfBottom)
	p.AliasNbPages("{nb}")
	p.SetHeaderFunc(func() {
		p.SetFont("Helvetica", "", 8)
		p.SetTextColor(107, 114, 128)
		p.SetXY(pdfMargin, 7)
		p.CellFormat(pdfUsable-40, 4, d.header, "", 0, "L", false, 0, "")
		p.CellFormat(40, 4, d.date, "", 0, "R", false, 0, "")
		p.SetDrawColor(pdfTealR, pdfTealG, pdfTealB)
		p.SetLineWidth(0.3)
		p.Line(pdfMargin, 12, pdfMargin+pdfUsable, 12)
		p.SetY(16)
	})
	p.SetFooterFunc(func() {
		p.SetY(-11)
		p.SetFont("Helvetica", "", 8)
		p.SetTextColor(107, 114, 128)
		p.CellFormat(0, 4, d.t(fmt.Sprintf("Halaman %d dari {nb}", p.PageNo())), "", 0, "C", false, 0, "")
	})

	p.AddPage()
	d.title()
	d.legend()
	d.progress()
	d.totals()
	if !snap.Filter.HideTOC {
		d.contents()
	}
	for _, part := range snap.Parts {
		d.partSection(part)
	}
	var buf bytes.Buffer
	if err := p.Output(&buf); err != nil {
		return nil, nil, err
	}
	return buf.Bytes(), d.pages, nil
}

func (d *pdfDoc) title() {
	p := d.p
	d.teal()
	p.SetFont("Helvetica", "B", 20)
	d.lines(clipRunesN(d.snap.ProductName, pdfNameMax), 10)
	p.SetFont("Helvetica", "B", 14)
	p.CellFormat(pdfUsable, 8, "Checklist Katalog Modul", "", 1, "L", false, 0, "")
	p.SetFont("Helvetica", "", 9)
	p.SetTextColor(107, 114, 128)
	sub := fmt.Sprintf("%d fitur dalam %d modul", d.snap.FeatureCount(), d.moduleCount())
	if d.date != "" {
		sub += ", katalog disinkronkan " + d.date
	}
	if sha := d.snap.CommitSHA; len(sha) >= 7 {
		sub += " (commit " + sha[:7] + ")"
	}
	p.CellFormat(pdfUsable, 6, d.t(sub), "", 1, "L", false, 0, "")
	if s := scopeText(d.snap); s != "" {
		p.SetFont("Helvetica", "B", 9)
		d.teal()
		p.MultiCell(pdfUsable, 5, d.t(s), "", "L", false)
	}
	p.Ln(4)
}

func (d *pdfDoc) moduleCount() int {
	n := 0
	for _, p := range d.snap.Parts {
		n += len(p.Modules)
	}
	return n
}

func (d *pdfDoc) heading(s string) {
	p := d.p
	d.teal()
	p.SetFont("Helvetica", "B", 12)
	d.lines(s, pdfHeadH)
	p.SetTextColor(0, 0, 0)
	p.SetFont("Helvetica", "", 9)
}

// lines prints s in the current font, wrapped to the page width, h mm per line.
func (d *pdfDoc) lines(s string, h float64) {
	for _, l := range d.split(s, pdfUsable-2) {
		d.p.CellFormat(pdfUsable, h, l, "", 1, "L", false, 0, "")
	}
}

// headingH is the height heading(s) takes; it leaves the heading font set.
func (d *pdfDoc) headingH(s string) float64 {
	d.p.SetFont("Helvetica", "B", 12)
	return pdfHeadH * float64(len(d.split(s, pdfUsable-2)))
}

func (d *pdfDoc) legend() {
	p := d.p
	// A one-status export has no status columns: the legend is noise there (the notes below stay).
	if cols := d.snap.statusColumns(); len(cols) > 0 {
		d.heading("Legenda Status")
		for _, st := range cols {
			d.text(statusColors[st])
			p.SetFont("Helvetica", "B", 9)
			p.CellFormat(34, pdfLineH, st, "", 0, "L", false, 0, "")
		}
		p.Ln(pdfLineH + 1)
	}
	p.SetTextColor(0, 0, 0)
	p.SetFont("Helvetica", "", 8)
	if !d.snap.Filter.HideCheck {
		p.CellFormat(pdfUsable, pdfLineH, d.t("Kolom Cek dikosongkan untuk dicentang manual saat pengecekan."), "", 1, "L", false, 0, "")
	}
	if d.withUpd {
		d.lines(pdfApproxFN, pdfLineH)
	}
	p.Ln(3)
	p.SetFont("Helvetica", "", 9)
}

// ensure starts a new page when h mm do not fit above the bottom margin; it returns true if it did.
func (d *pdfDoc) ensure(h float64) bool {
	if d.p.GetY()+h > pdfPageH-pdfBottom {
		d.p.AddPage()
		return true
	}
	return false
}

func (d *pdfDoc) tableHead(labels []string, widths []float64) {
	p := d.p
	p.SetFillColor(pdfTealR, pdfTealG, pdfTealB)
	p.SetTextColor(255, 255, 255)
	p.SetDrawColor(pdfTealR, pdfTealG, pdfTealB)
	for i, l := range labels {
		al := "L"
		p.SetFont("Helvetica", "B", 9)
		if i > 0 && len(labels) > 3 && widths[i] < 25 {
			al = "C"
			p.SetFont("Helvetica", "B", 7) // narrow numeric columns: statuses must fit
		} else if p.GetStringWidth(d.t(l)) > widths[i]-2 {
			p.SetFont("Helvetica", "B", 7) // a long label ("Periode pelaksanaan") shrinks rather than being cut
		}
		p.CellFormat(widths[i], 6, d.t(l), "1", 0, al, true, 0, "")
	}
	p.Ln(-1)
	p.SetTextColor(0, 0, 0)
	p.SetFont("Helvetica", "", 9)
	p.SetDrawColor(180, 186, 192)
}

// summaryTable prints one row per item (label, module count or -1, feature rows) plus an optional total.
type sumRow struct {
	label string
	mods  int // -1: no module column value
	rows  []ChecklistRow
	pct   []int // whole-catalogue status counts behind the percentage columns (progress only)
}

func (d *pdfDoc) summaryTable(first string, withMods bool, rows []sumRow, total, withPct bool) {
	p := d.p
	labels := []string{first}
	widths := []float64{60}
	if withMods {
		labels = append(labels, "Modul")
		widths = append(widths, 14)
	} else {
		widths[0] = 74
	}
	labels = append(labels, "Fitur")
	widths = append(widths, 16)
	cols := d.snap.statusColumns()
	var pctW []float64
	if withPct {
		pctW = []float64{14, 18}
		if len(cols) > 0 { // the name and the counts make room for the percentages
			widths = []float64{36, 11, 11}
		}
	}
	if len(cols) == 0 {
		widths[0] += pdfUsable - sumF(widths) - sumF(pctW) // one-status export: no status columns, the name takes the room
	}
	rest := 0.0
	if len(cols) > 0 {
		rest = (pdfUsable - sumF(widths) - sumF(pctW)) / float64(len(cols))
		if len(cols) < len(ReleaseStatuses) && rest > 20 { // a few statuses: the name takes the room
			rest = 20
			widths[0] = pdfUsable - sumF(widths[1:]) - sumF(pctW) - rest*float64(len(cols))
		}
	}
	for _, st := range cols {
		labels = append(labels, st)
		widths = append(widths, rest)
	}
	if withPct {
		labels = append(labels, "% PROD", "% Non-PROD")
		widths = append(widths, pctW...)
	}
	head := func() { d.tableHead(labels, widths) }
	d.ensure(6 + pdfLineH + 2)
	head()
	var all []ChecklistRow
	mods := 0
	line := func(r sumRow, bold bool) {
		st := ""
		if bold {
			st = "B"
		}
		p.SetFont("Helvetica", st, 8)
		name := d.split(r.label, widths[0]-2) // a long name wraps, it is never cut
		h := float64(len(name))*pdfLineH + 1
		if d.ensure(h) {
			head()
			p.SetFont("Helvetica", st, 8)
		}
		x, y := p.GetXY()
		p.Rect(x, y, widths[0], h, "D")
		for k, l := range name {
			p.SetXY(x, y+0.5+float64(k)*pdfLineH)
			p.CellFormat(widths[0], pdfLineH, l, "", 0, "L", false, 0, "")
		}
		p.SetXY(x+widths[0], y)
		i := 1
		if withMods {
			p.CellFormat(widths[i], h, strconv.Itoa(r.mods), "1", 0, "C", false, 0, "")
			i++
		}
		p.CellFormat(widths[i], h, strconv.Itoa(len(r.rows)), "1", 0, "C", false, 0, "")
		i++
		for k, n := range statusCountsFor(r.rows, cols) {
			if n > 0 {
				d.text(statusColors[cols[k]])
			}
			p.CellFormat(widths[i+k], h, strconv.Itoa(n), "1", 0, "C", false, 0, "")
			p.SetTextColor(0, 0, 0)
		}
		if withPct {
			prod, non := splitText(r.pct)
			for k, s := range []string{prod, non} {
				p.CellFormat(pctW[k], h, d.t(s), "1", 0, "C", false, 0, "")
			}
		}
		p.Ln(-1)
	}
	for _, r := range rows {
		line(r, false)
		all = append(all, r.rows...)
		mods += max(r.mods, 0)
	}
	if total {
		line(sumRow{label: "Total", mods: mods, rows: all, pct: progressTotal(d.snap.Progress)}, true)
	}
	p.SetFont("Helvetica", "", 9)
	p.Ln(4)
}

func sumF(v []float64) float64 {
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t
}

func partRows(p ChecklistPart) []ChecklistRow {
	var rs []ChecklistRow
	for _, m := range p.Modules {
		rs = append(rs, m.Rows...)
	}
	return rs
}

func (d *pdfDoc) totals() {
	d.heading("Ringkasan Total")
	var rows []sumRow
	if !d.snap.Filter.ShowProgress {
		for _, p := range d.snap.Parts {
			rows = append(rows, sumRow{label: p.Code + " — " + p.Name, mods: len(p.Modules), rows: partRows(p)})
		}
		d.summaryTable("Bagian", true, rows, true, false)
		return
	}
	// Every part is listed, also one without a selected row, so the Total matches the overall block.
	shown := map[string]ChecklistPart{}
	for _, p := range d.snap.Parts {
		shown[p.Code] = p
	}
	for _, pr := range d.snap.Progress {
		p := shown[pr.Code]
		rows = append(rows, sumRow{label: pr.Code + " — " + pr.Name, mods: len(p.Modules), rows: partRows(p), pct: pr.Counts})
	}
	d.summaryTable("Bagian", true, rows, true, true)
}

// progress prints the PROD / Non-PROD split of the whole catalogue.
func (d *pdfDoc) progress() {
	if d.snap.Filter.ShowProgress {
		d.progressBlock("Progres Keseluruhan", progressTotal(d.snap.Progress),
			"Persentase dihitung dari seluruh katalog, bukan hanya fitur yang tercantum di dokumen ini.")
	}
}

// partProgress prints the same split for one part.
func (d *pdfDoc) partProgress(code string) {
	for _, pr := range d.snap.Progress {
		if pr.Code == code {
			d.progressBlock("Progres Bagian "+code, pr.Counts,
				"Persentase dihitung dari seluruh fitur bagian ini di katalog, bukan hanya yang tercantum di dokumen ini.")
		}
	}
}

// progressBlock prints a two-colour bar, one line per side and the Non-PROD breakdown; the note
// is for a filtered export only.
func (d *pdfDoc) progressBlock(title string, counts []int, note string) {
	p := d.p
	const barH = 5.0
	prod, non := prodSplit(counts)
	total := prod + non
	d.ensure(7 + barH + 4*(pdfLineH+1) + 6)
	d.heading(title)
	y := p.GetY()
	r, g, b := hexRGB("D1D5DB")
	p.SetFillColor(r, g, b)
	p.Rect(pdfMargin, y, pdfUsable, barH, "F")
	if prod > 0 {
		r, g, b = hexRGB(statusColors["PROD"])
		p.SetFillColor(r, g, b)
		p.Rect(pdfMargin, y, pdfUsable*float64(prod)/float64(total), barH, "F")
	}
	p.SetY(y + barH + 1.5)
	prodPct, nonPct := splitText(counts)
	p.SetFont("Helvetica", "B", 10)
	d.text(statusColors["PROD"])
	p.CellFormat(pdfUsable/2, pdfLineH+1, d.t(fmt.Sprintf("PROD: %d fitur (%s)", prod, prodPct)), "", 0, "L", false, 0, "")
	d.text("4B5563")
	p.CellFormat(pdfUsable/2, pdfLineH+1, d.t(fmt.Sprintf("Non-PROD: %d fitur (%s)", non, nonPct)), "", 1, "R", false, 0, "")
	var parts []string
	for i, st := range ReleaseStatuses {
		if st == "PROD" || total == 0 || st == "UNKNOWN" && counts[i] == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %d (%s)", st, counts[i], permilleText(permille(counts[i], total))))
	}
	p.SetFont("Helvetica", "", 8)
	if len(parts) > 0 {
		p.CellFormat(pdfUsable, pdfLineH, d.t("Rincian Non-PROD: "+strings.Join(parts, ", ")), "", 1, "L", false, 0, "")
	}
	if d.snap.Filter.statuses() != nil {
		p.CellFormat(pdfUsable, pdfLineH, d.t(note), "", 1, "L", false, 0, "")
	}
	p.SetTextColor(0, 0, 0)
	p.SetFont("Helvetica", "", 9)
	p.Ln(4)
}

func (d *pdfDoc) contents() {
	p := d.p
	d.ensure(40)
	d.heading("Daftar Isi")
	line := func(label string, key string, bold bool) {
		st := ""
		if bold {
			st = "B"
		}
		p.SetFont("Helvetica", st, 9)
		page := ""
		if n, ok := d.toc[key]; ok {
			page = strconv.Itoa(n)
		}
		indent := 0.0
		if !bold {
			indent = 6
		}
		// Label and page number link to the section, whose position partSection and moduleTable set.
		link := p.AddLink()
		d.links[key] = link
		w := pdfUsable - indent - 16
		text := d.split(label, w-2)
		d.ensure(float64(len(text)) * (pdfLineH + 0.6))
		p.SetFont("Helvetica", st, 9)
		p.SetTextColor(0, 0, 0)
		for i, l := range text {
			num := ""
			if i == len(text)-1 {
				num = page
			}
			p.SetX(pdfMargin + indent)
			p.CellFormat(w, pdfLineH+0.6, l, "", 0, "L", false, link, "")
			p.CellFormat(16, pdfLineH+0.6, num, "", 1, "R", false, link, "")
		}
	}
	for _, part := range d.snap.Parts {
		line(part.Code+" — "+part.Name, "p:"+part.Code, true)
		for _, m := range part.Modules {
			line(m.Code+" — "+m.Name, "m:"+m.Code, false)
		}
	}
	p.SetFont("Helvetica", "", 9)
}

// anchor records the current position as the target of a contents entry.
func (d *pdfDoc) anchor(key string) {
	d.pages[key] = d.p.PageNo()
	if l, ok := d.links[key]; ok {
		d.p.SetLink(l, d.p.GetY(), d.p.PageNo())
	}
}

func (d *pdfDoc) partSection(part ChecklistPart) {
	p := d.p
	p.AddPage()
	d.anchor("p:" + part.Code)
	d.heading("Bagian " + part.Code + " — " + part.Name)
	d.partProgress(part.Code)
	var rows []sumRow
	for _, m := range part.Modules {
		rows = append(rows, sumRow{label: m.Code + " — " + m.Name, mods: -1, rows: m.Rows})
	}
	d.summaryTable("Modul", false, rows, false, false)
	for _, m := range part.Modules {
		d.moduleTable(m)
	}
}

// Module table widths (sum 182 mm). Prod sejak fits "Des 2025–Jan 2026" at 8 pt; the Periode
// pelaksanaan column takes its room from Sub-modul and Fitur.
var (
	modWidthsCek      = []float64{18, 32, 60, 28, 30, 14}
	modWidthsNoCek    = []float64{18, 32, 74, 28, 30}
	modWidthsDevCek   = []float64{18, 25, 45, 26, 28, 28, 12}
	modWidthsDevNoCek = []float64{18, 25, 57, 26, 28, 28}
)

func (d *pdfDoc) moduleTable(m ChecklistModule) {
	p := d.p
	dev, cek := d.snap.Filter.ShowDevPeriod, !d.snap.Filter.HideCheck
	labels := []string{"ID", "Sub-modul", "Fitur", "Status", "Prod sejak"}
	var modWidths []float64
	switch {
	case dev && cek:
		modWidths = modWidthsDevCek
	case dev:
		modWidths = modWidthsDevNoCek
	case cek:
		modWidths = modWidthsCek
	default:
		modWidths = modWidthsNoCek
	}
	if dev {
		labels = append(labels, "Periode pelaksanaan")
	}
	if cek {
		labels = append(labels, "Cek")
	}
	// Heading, the table header and at least one row stay together.
	title := m.Code + " — " + m.Name
	d.ensure(d.headingH(title) + 6 + pdfLineH*2 + pdfRowPad)
	d.anchor("m:" + m.Code)
	d.heading(title)
	if dev {
		if r := devPeriodRollup(m.Rows); r != "" {
			p.SetFont("Helvetica", "", 8)
			p.SetTextColor(107, 114, 128)
			p.CellFormat(pdfUsable, pdfLineH, d.t("Periode pelaksanaan modul: "+prodSinceText(r)), "", 1, "L", false, 0, "")
			p.SetTextColor(0, 0, 0)
		}
	}
	d.tableHead(labels, modWidths)
	for _, r := range m.Rows {
		p.SetFont("Helvetica", "", 9)
		sub := d.split(r.Submodule, modWidths[1]-2)
		feat := d.split(r.Feature, modWidths[2]-2)
		lines := max(len(sub), len(feat), 1)
		h := float64(lines)*pdfLineH + pdfRowPad
		if d.withUpd && showsStatusDate(r) {
			h = max(h, 2*pdfLineH+pdfRowPad)
		}
		if d.ensure(h) {
			d.tableHead(labels, modWidths)
		}
		x, y := pdfMargin, p.GetY()
		xs := x
		for _, w := range modWidths {
			p.Rect(xs, y, w, h, "D")
			xs += w
		}
		p.SetFont("Helvetica", "", 9)
		p.SetTextColor(0, 0, 0)
		p.SetXY(x, y+pdfRowPad/2)
		p.CellFormat(modWidths[0], pdfLineH, d.t(r.ID), "", 0, "L", false, 0, "")
		for i, l := range sub {
			p.SetXY(x+modWidths[0]+1, y+pdfRowPad/2+float64(i)*pdfLineH)
			p.CellFormat(modWidths[1]-2, pdfLineH, l, "", 0, "L", false, 0, "")
		}
		for i, l := range feat {
			p.SetXY(x+modWidths[0]+modWidths[1]+1, y+pdfRowPad/2+float64(i)*pdfLineH)
			p.CellFormat(modWidths[2]-2, pdfLineH, l, "", 0, "L", false, 0, "")
		}
		sx := x + modWidths[0] + modWidths[1] + modWidths[2]
		d.text(statusColor(r.Status))
		p.SetFont("Helvetica", "B", 9)
		p.SetXY(sx+1, y+pdfRowPad/2)
		p.CellFormat(modWidths[3]-2, pdfLineH, d.t(r.Status), "", 0, "L", false, 0, "")
		if d.withUpd && showsStatusDate(r) {
			p.SetFont("Helvetica", "", 7)
			p.SetTextColor(107, 114, 128)
			p.SetXY(sx+1, y+pdfRowPad/2+pdfLineH)
			p.CellFormat(modWidths[3]-2, pdfLineH, d.sinceText(r), "", 0, "L", false, 0, "")
		}
		p.SetTextColor(0, 0, 0)
		p.SetFont("Helvetica", "", 8)
		p.SetXY(sx+modWidths[3]+1, y+pdfRowPad/2)
		p.CellFormat(modWidths[4]-2, pdfLineH, d.fit(rowProdSince(r), modWidths[4]-2), "", 0, "L", false, 0, "")
		nx := sx + modWidths[3] + modWidths[4] // left edge of the column after Prod sejak
		if dev {
			p.SetFont("Helvetica", "", 7) // "Jul 2024–Apr 2025" fits 26 mm at 7 pt
			p.SetXY(nx+1, y+pdfRowPad/2)
			p.CellFormat(modWidths[5]-2, pdfLineH, d.fit(prodSinceText(r.DevPeriod), modWidths[5]-2), "", 0, "L", false, 0, "")
			nx += modWidths[5]
		}
		if cek {
			// Empty check square, centred in the Cek column.
			cx := nx + (modWidths[len(modWidths)-1]-3.6)/2
			p.SetDrawColor(60, 60, 60)
			p.Rect(cx, y+(h-3.6)/2, 3.6, 3.6, "D")
			p.SetDrawColor(180, 186, 192)
		}
		p.SetY(y + h)
	}
	p.Ln(5)
}

// fit cuts text to w mm in the current font, ending with an ellipsis when it was cut.
func (d *pdfDoc) fit(s string, w float64) string {
	r := []rune(pdfSafe(s))
	if d.p.GetStringWidth(d.tr(string(r))) <= w {
		return d.tr(string(r))
	}
	for len(r) > 1 {
		r = r[:len(r)-1]
		if d.p.GetStringWidth(d.tr(string(r)+"...")) <= w {
			break
		}
	}
	return d.tr(string(r) + "...")
}

// split wraps text to w mm in the current font. The text is already encoded to cp1252 bytes, which
// fpdf's SplitText cannot index (it works on runes), so this wraps by words with GetStringWidth and
// breaks a word longer than the line byte by byte.
func (d *pdfDoc) split(s string, w float64) []string {
	s = d.t(s)
	var lines []string
	cur := ""
	fits := func(x string) bool { return d.p.GetStringWidth(x) <= w }
	for _, word := range strings.Fields(s) {
		for !fits(word) {
			// longest prefix that fits (at least one byte)
			n := 1
			for n < len(word) && fits(word[:n+1]) {
				n++
			}
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			lines = append(lines, word[:n])
			word = word[n:]
		}
		switch {
		case cur == "":
			cur = word
		case fits(cur + " " + word):
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
	}
	if cur != "" || len(lines) == 0 {
		lines = append(lines, cur)
	}
	return lines
}

func (d *pdfDoc) sinceText(r ChecklistRow) string {
	switch {
	case r.StatusSince == nil:
		return d.t("tercatat —")
	case r.DateSource == DateSourceBackfill:
		return d.t("tercatat ~" + dateID(*r.StatusSince))
	}
	return d.t("tercatat " + dateID(*r.StatusSince))
}

// showsStatusDate reports whether the PDF prints the "tercatat" (status recorded) date under a row's
// status. A PROD row with a known Prod since period does not: its go-live is in the Prod sejak
// column, and a second, unrelated date there reads as the release date.
func showsStatusDate(r ChecklistRow) bool {
	if r.Status != "PROD" {
		return true
	}
	t := prodSinceText(r.ProdSince)
	return t == "" || t == "?"
}
