package mergedriver

import (
	"errors"
	"sort"
	"strings"
)

// ErrTextConflict reports overlapping edits of the same lines: the driver
// exits non-zero and git records an ordinary conflict.
var ErrTextConflict = errors.New("mergedriver: both sides changed the same lines")

// maxLineDiffCells bounds the LCS table of one line diff (after the common
// prefix and suffix are cut). A larger change is reported as a conflict
// instead of spending unbounded memory.
const maxLineDiffCells = 4 << 20

// lineHunk replaces base lines [start, end) with lines.
type lineHunk struct {
	start, end int
	lines      []string
}

// MergeLines is a three-way merge of text by lines (diff3): edits of
// different lines from both sides are combined; the same edit on both sides
// is taken once; overlapping different edits are ErrTextConflict.
func MergeLines(base, ours, theirs string) (string, error) {
	switch {
	case ours == theirs, theirs == base:
		return ours, nil
	case ours == base:
		return theirs, nil
	}
	baseLines, oursLines, theirsLines := splitLines(base), splitLines(ours), splitLines(theirs)
	oursHunks, err := lineDiff(baseLines, oursLines)
	if err != nil {
		return "", err
	}
	theirsHunks, err := lineDiff(baseLines, theirsLines)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	cursor := 0
	i, j := 0, 0
	for i < len(oursHunks) || j < len(theirsHunks) {
		// Take the next hunk and every hunk of either side overlapping the
		// growing region.
		var group []lineHunk
		var fromOurs, fromTheirs []lineHunk
		start, end := 0, 0
		take := func(h lineHunk, ours bool) {
			if len(group) == 0 {
				start, end = h.start, h.end
			}
			start, end = min(start, h.start), max(end, h.end)
			group = append(group, h)
			if ours {
				fromOurs = append(fromOurs, h)
			} else {
				fromTheirs = append(fromTheirs, h)
			}
		}
		if j >= len(theirsHunks) || (i < len(oursHunks) && oursHunks[i].start <= theirsHunks[j].start) {
			take(oursHunks[i], true)
			i++
		} else {
			take(theirsHunks[j], false)
			j++
		}
		for {
			switch {
			case i < len(oursHunks) && hunkTouches(oursHunks[i], start, end):
				take(oursHunks[i], true)
				i++
				continue
			case j < len(theirsHunks) && hunkTouches(theirsHunks[j], start, end):
				take(theirsHunks[j], false)
				j++
				continue
			}
			break
		}
		for _, line := range baseLines[cursor:start] {
			out.WriteString(line)
		}
		cursor = end
		switch {
		case len(fromTheirs) == 0:
			out.WriteString(applyHunks(baseLines, start, end, fromOurs))
		case len(fromOurs) == 0:
			out.WriteString(applyHunks(baseLines, start, end, fromTheirs))
		default:
			oursText := applyHunks(baseLines, start, end, fromOurs)
			if oursText != applyHunks(baseLines, start, end, fromTheirs) {
				return "", ErrTextConflict
			}
			out.WriteString(oursText)
		}
	}
	for _, line := range baseLines[cursor:] {
		out.WriteString(line)
	}
	return out.String(), nil
}

// hunkTouches reports whether a hunk overlaps the region [start, end) or
// inserts at one of its edges, where the order of the two edits would be a
// guess.
func hunkTouches(h lineHunk, start, end int) bool {
	if h.start < end && start < h.end {
		return true
	}
	return h.start == end || h.end == start || (h.start == h.end && h.start >= start && h.start <= end)
}

// applyHunks renders base[start:end) with the hunks of one side applied.
func applyHunks(base []string, start, end int, hunks []lineHunk) string {
	sort.Slice(hunks, func(a, b int) bool { return hunks[a].start < hunks[b].start })
	var out strings.Builder
	cursor := start
	for _, h := range hunks {
		for _, line := range base[cursor:h.start] {
			out.WriteString(line)
		}
		for _, line := range h.lines {
			out.WriteString(line)
		}
		cursor = h.end
	}
	for _, line := range base[cursor:end] {
		out.WriteString(line)
	}
	return out.String()
}

// splitLines keeps each line's newline, so joining restores the text.
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.SplitAfter(text, "\n")
}

// lineDiff lists the hunks that turn base into side, from a longest common
// subsequence of lines over the region between the common prefix and suffix.
func lineDiff(base, side []string) ([]lineHunk, error) {
	prefix := 0
	for prefix < len(base) && prefix < len(side) && base[prefix] == side[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(base)-prefix && suffix < len(side)-prefix &&
		base[len(base)-1-suffix] == side[len(side)-1-suffix] {
		suffix++
	}
	a, b := base[prefix:len(base)-suffix], side[prefix:len(side)-suffix]
	if len(a) == 0 && len(b) == 0 {
		return nil, nil
	}
	if (len(a)+1)*(len(b)+1) > maxLineDiffCells {
		return nil, ErrTextConflict
	}
	// lcs[x][y] is the LCS length of a[x:] and b[y:].
	lcs := make([][]int, len(a)+1)
	for x := range lcs {
		lcs[x] = make([]int, len(b)+1)
	}
	for x := len(a) - 1; x >= 0; x-- {
		for y := len(b) - 1; y >= 0; y-- {
			if a[x] == b[y] {
				lcs[x][y] = lcs[x+1][y+1] + 1
			} else {
				lcs[x][y] = max(lcs[x+1][y], lcs[x][y+1])
			}
		}
	}
	var hunks []lineHunk
	var open *lineHunk
	flush := func() {
		if open != nil {
			hunks = append(hunks, *open)
			open = nil
		}
	}
	x, y := 0, 0
	for x < len(a) || y < len(b) {
		switch {
		case x < len(a) && y < len(b) && a[x] == b[y]:
			flush()
			x++
			y++
		case y < len(b) && (x == len(a) || lcs[x][y+1] >= lcs[x+1][y]):
			if open == nil {
				open = &lineHunk{start: prefix + x, end: prefix + x}
			}
			open.lines = append(open.lines, b[y])
			y++
		default:
			if open == nil {
				open = &lineHunk{start: prefix + x, end: prefix + x}
			}
			open.end = prefix + x + 1
			x++
		}
	}
	flush()
	return hunks, nil
}
