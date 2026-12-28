package caseauto

// INSERT replies (CASE_AUTOMATION_AGENT.md §6.5): a role extends an existing file by sending only
// the lines it adds, each block anchored on lines it copies from the file, instead of the whole
// file. The backend applies the blocks to the file as it is now, so the size limits of §6.2 count
// the added lines only and a file of any size (up to the read cap) can grow; OnlyInserted then
// proves that no existing line changed or went.
//
// Reply shape (one or more hunks in the fenced block of an "INSERT: <path>" marker):
//
//	INSERT: src/api/graphql/sut-backend/encounter/encounter.kit.ts
//	```ts
//	<<<<<<< AFTER
//	  /** The doses given today for one request. */
//	=======
//	  async giveAll(patient, doses) { ... }
//	>>>>>>> INSERT
//	```
//
// The new lines go right before the anchor's first line when the hunk opens with "<<<<<<< BEFORE",
// right after its last line with "<<<<<<< AFTER".

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// INSERT limits (§6.5).
const (
	// MaxInsertHunks is the most hunks one INSERT block may carry.
	MaxInsertHunks = 8
	// MaxAnchorLines is the most lines one anchor may have.
	MaxAnchorLines = 20
	// MaxInsertBaseBytes is the largest file an INSERT may extend (the read protocol's file cap).
	MaxInsertBaseBytes = 512 << 10
)

// Hunk delimiter lines (compared without surrounding whitespace).
const (
	hunkAfter  = "<<<<<<< AFTER"
	hunkBefore = "<<<<<<< BEFORE"
	hunkMid    = "======="
	hunkEnd    = ">>>>>>> INSERT"
)

// InsertHunk is one anchored insertion of an INSERT block.
type InsertHunk struct {
	// Before is true for "<<<<<<< BEFORE" (insert before the anchor), false for AFTER.
	Before bool
	// Anchor holds the consecutive lines of the file the new lines attach to.
	Anchor []string
	// Lines are the lines to insert.
	Lines []string
}

// ParseInsertHunks reads the hunks of one INSERT block body. Text outside the hunks must be blank,
// every hunk needs a non-blank anchor of at most MaxAnchorLines lines and at least one new line.
func ParseInsertHunks(path, body string) ([]InsertHunk, error) {
	// The parser walks the body line by line through three states.
	const (
		outside = iota // between hunks: only blank lines
		anchor         // after the opening line: anchor lines up to "======="
		insert         // after "=======": new lines up to ">>>>>>> INSERT"
	)
	label := "INSERT: " + Clip(path, 120)
	state := outside
	var out []InsertHunk
	var cur InsertHunk
	for i, l := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		switch state {
		case outside:
			// Open a hunk, or skip a blank line; anything else is stray text.
			switch t {
			case hunkAfter, hunkBefore:
				cur = InsertHunk{Before: t == hunkBefore}
				state = anchor
			case "":
			default:
				return nil, fmt.Errorf("%s: line %d is outside a hunk: every block is %q, the anchor lines, %q, the new lines, %q", label, i+1, hunkAfter, hunkMid, hunkEnd)
			}
		case anchor:
			// Collect anchor lines until the middle delimiter.
			if t == hunkMid {
				state = insert
				continue
			}
			if t == hunkAfter || t == hunkBefore || t == hunkEnd {
				return nil, fmt.Errorf("%s: hunk %d has no %q line after its anchor", label, len(out)+1, hunkMid)
			}
			cur.Anchor = append(cur.Anchor, l)
		case insert:
			// Collect the new lines until the closing delimiter.
			if t == hunkEnd {
				if err := checkHunk(label, len(out)+1, cur); err != nil {
					return nil, err
				}
				out = append(out, cur)
				state = outside
				continue
			}
			if t == hunkAfter || t == hunkBefore || t == hunkMid {
				return nil, fmt.Errorf("%s: hunk %d is not closed with %q", label, len(out)+1, hunkEnd)
			}
			cur.Lines = append(cur.Lines, l)
		}
	}
	// A body that ends inside a hunk is refused.
	if state != outside {
		return nil, fmt.Errorf("%s: hunk %d is not closed with %q", label, len(out)+1, hunkEnd)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: the block holds no hunk", label)
	}
	if len(out) > MaxInsertHunks {
		return nil, fmt.Errorf("%s: at most %d hunks per file (got %d)", label, MaxInsertHunks, len(out))
	}
	return out, nil
}

// checkHunk refuses an empty or oversized anchor and a hunk that adds nothing.
func checkHunk(label string, n int, h InsertHunk) error {
	// The anchor must say where: at least one non-blank line.
	blank := true
	for _, l := range h.Anchor {
		if strings.TrimSpace(l) != "" {
			blank = false
			break
		}
	}
	switch {
	case blank:
		return fmt.Errorf("%s: hunk %d needs at least one non-blank anchor line copied from the file", label, n)
	case len(h.Anchor) > MaxAnchorLines:
		return fmt.Errorf("%s: hunk %d has %d anchor lines; at most %d", label, n, len(h.Anchor), MaxAnchorLines)
	case len(h.Lines) == 0:
		return fmt.Errorf("%s: hunk %d inserts no line", label, n)
	}
	return nil
}

// ApplyInserts returns base with every hunk applied. Each anchor must occur exactly once in base
// (lines compared without trailing whitespace) and no two hunks may insert at the same place.
// Anchors are matched against base, not against the result of earlier hunks.
func ApplyInserts(path, base string, hunks []InsertHunk) (string, error) {
	out, _, err := applyInserts(path, base, hunks)
	return out, err
}

// applyInserts is ApplyInserts that also returns the added-line mask of the result, indexed like
// strings.Split(result, "\n"): true exactly for the lines the hunks inserted. Unlike the multiset
// ChangedLines, it never confuses an inserted copy of an existing line ("}", a blank line) with
// the original. The final newline of base is kept, and on a CRLF file the inserted lines get
// "\r\n" too.
func applyInserts(path, base string, hunks []InsertHunk) (string, []bool, error) {
	label := "INSERT: " + Clip(path, 120)
	if len(base) > MaxInsertBaseBytes {
		return "", nil, fmt.Errorf("%s: the file is larger than %d KiB", label, MaxInsertBaseBytes>>10)
	}
	// Work on the lines without the phantom element after a final newline, so an anchor can never
	// match "the line after the last one".
	trailing := strings.HasSuffix(base, "\n")
	lines := strings.Split(strings.TrimSuffix(base, "\n"), "\n")
	// A CRLF file keeps its line ending on the inserted lines ("\r" stays at the end of each line).
	crlf := strings.Contains(base, "\r\n")
	// at is the index of the base line the new lines go after (-1 = before the first line).
	type placed struct {
		at    int
		lines []string
	}
	var ps []placed
	used := map[int]int{}
	for i, h := range hunks {
		start, err := findAnchor(lines, h.Anchor)
		if err != nil {
			return "", nil, fmt.Errorf("%s: hunk %d: %v", label, i+1, err)
		}
		// AFTER attaches below the anchor's last line, BEFORE above its first line.
		at := start + len(h.Anchor) - 1
		if h.Before {
			at = start - 1
		}
		if prev, dup := used[at]; dup {
			return "", nil, fmt.Errorf("%s: hunks %d and %d insert at the same place; merge them into one hunk", label, prev, i+1)
		}
		used[at] = i + 1
		add := make([]string, len(h.Lines))
		for k, l := range h.Lines {
			add[k] = strings.TrimRight(l, "\r")
			if crlf {
				add[k] += "\r"
			}
		}
		ps = append(ps, placed{at: at, lines: add})
	}
	// Apply bottom-up so that the indexes of the remaining hunks stay valid; the mask moves along.
	sort.Slice(ps, func(a, b int) bool { return ps[a].at > ps[b].at })
	mask := make([]bool, len(lines))
	for _, p := range ps {
		next := make([]string, 0, len(lines)+len(p.lines))
		next = append(next, lines[:p.at+1]...)
		next = append(next, p.lines...)
		next = append(next, lines[p.at+1:]...)
		nm := make([]bool, 0, len(next))
		nm = append(nm, mask[:p.at+1]...)
		for range p.lines {
			nm = append(nm, true)
		}
		nm = append(nm, mask[p.at+1:]...)
		lines, mask = next, nm
	}
	out := strings.Join(lines, "\n")
	if trailing {
		// Restore the final newline; its phantom element is never an added line.
		out += "\n"
		mask = append(mask, false)
	}
	return out, mask, nil
}

// mergeMask carries an earlier added-line mask of base (nil = none) over to next, the result of
// inserting lines into base: next's inserted lines (added) stay true, every other line of next is
// a line of base, in order, and keeps base's value.
func mergeMask(prev, added []bool) []bool {
	if prev == nil {
		return added
	}
	out := make([]bool, len(added))
	j := 0
	for i, a := range added {
		if a {
			out[i] = true
			continue
		}
		if j < len(prev) {
			out[i] = prev[j]
		}
		j++
	}
	return out
}

// findAnchor returns the index of the only place where anchor occurs in lines.
func findAnchor(lines, anchor []string) (int, error) {
	norm := func(l string) string { return strings.TrimRight(l, " \t\r") }
	found, n := -1, 0
	for i := 0; i+len(anchor) <= len(lines); i++ {
		match := true
		for j, a := range anchor {
			if norm(lines[i+j]) != norm(a) {
				match = false
				break
			}
		}
		if match {
			found = i
			n++
		}
	}
	switch {
	case n == 0:
		return 0, fmt.Errorf("the anchor (%q…) is not in the file as it is now; copy the lines exactly (NEED the range again)", Clip(strings.TrimSpace(firstNonBlank(anchor)), 80))
	case n > 1:
		return 0, fmt.Errorf("the anchor (%q…) occurs %d times; add lines around it until it is unique", Clip(strings.TrimSpace(firstNonBlank(anchor)), 80), n)
	}
	return found, nil
}

// firstNonBlank returns the first non-blank line of ls ("" when none).
func firstNonBlank(ls []string) string {
	for _, l := range ls {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// errInsertUnresolved marks an INSERT file that reached the checks before ResolveInsert ran.
var errInsertUnresolved = errors.New("an INSERT block was not applied to its file")

// ResolveInsert applies f's hunks to base (the file as it is now) and fills Base, Content and
// Added. f must be an INSERT file (f.Insert).
func ResolveInsert(f *GeneratedFile, base string) error {
	content, mask, err := applyInserts(f.Path, base, f.Hunks)
	if err != nil {
		return err
	}
	f.Base, f.Content, f.Added, f.AddedLines, f.Resolved = base, content, len(content)-len(base), mask, true
	return nil
}

// writeSize is what the size limits of §6.2 count for f: the added bytes of an INSERT file,
// the whole content otherwise.
func writeSize(f GeneratedFile) int {
	if f.Insert {
		return f.Added
	}
	return len(f.Content)
}

// insertContextLines is how many unchanged lines InsertExcerpt shows around each added run.
const insertContextLines = 6

// InsertExcerpt shows what a job added to an extended file: every added line marked "+", with
// insertContextLines unchanged lines around it, each prefixed with its line number in cur, and
// "…" where unchanged lines were left out. It is what a reviewer needs when the whole file is
// too large to serve (a clipped file would hide lines added past the clip). mask is the exact
// added-line mask of cur (indexed like strings.Split(cur, "\n")); nil falls back to the multiset
// ChangedLines(base, cur), which may mark a copy of an existing line on the wrong side.
func InsertExcerpt(base, cur string, mask []bool) string {
	added := mask
	if added == nil || len(added) != len(strings.Split(cur, "\n")) {
		added = ChangedLines(base, cur)
	}
	lines := strings.Split(strings.TrimSuffix(cur, "\n"), "\n")
	// Mark every line to show: the added ones and their context.
	show := make([]bool, len(lines))
	for i := range lines {
		if i < len(added) && added[i] {
			for j := i - insertContextLines; j <= i+insertContextLines; j++ {
				if j >= 0 && j < len(lines) {
					show[j] = true
				}
			}
		}
	}
	var b strings.Builder
	gap := false
	for i, l := range lines {
		if !show[i] {
			gap = true
			continue
		}
		// One "…" line stands for every run of left-out lines (also before the first shown line).
		if gap {
			b.WriteString("…\n")
		}
		gap = false
		mark := " "
		if i < len(added) && added[i] {
			mark = "+"
		}
		fmt.Fprintf(&b, "%d%s| %s\n", i+1, mark, strings.TrimRight(l, "\r"))
	}
	// Left-out lines after the last shown line get their "…" too.
	if gap {
		b.WriteString("…\n")
	}
	return b.String()
}
