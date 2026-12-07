package scrub

import (
	"fmt"
	"io"
	"maps"
	"sort"
	"strings"
)

// ReportVersion is the version of the report shape.
const ReportVersion = 1

// Report counts what a run replaced. It never carries matched text: only
// detector kinds, sections (a record kind or a recipe) and field names.
type Report struct {
	Version int  `json:"version"`
	Strict  bool `json:"strict"`
	// Examples is how many examples were scrubbed, Changed how many of the
	// kept ones had at least one replacement, Dropped how many strict mode
	// refused.
	Examples int `json:"examples"`
	Changed  int `json:"changed"`
	Dropped  int `json:"dropped"`
	// Replacements is the sum of Detectors: what was replaced in kept
	// examples.
	Replacements int `json:"replacements"`
	// Detectors has every kind, zero included, so the shape is stable. It
	// counts kept examples only.
	Detectors map[Kind]int `json:"detectors"`
	// DroppedMatches and DroppedDetectors count the matches found in the
	// examples strict mode dropped; none of that text was written anywhere.
	DroppedMatches   int          `json:"droppedMatches"`
	DroppedDetectors map[Kind]int `json:"droppedDetectors,omitempty"`
	// RemappedIDs is set by a caller that also replaces identifiers (the
	// export remaps record ids whose slug repeats a title).
	RemappedIDs int                      `json:"remappedIds"`
	Sections    map[string]SectionReport `json:"sections"`
}

// SectionReport is the share of one section. Its maps hold non-zero counts
// only; Fields counts replacements per field name in kept examples.
type SectionReport struct {
	Examples         int            `json:"examples"`
	Changed          int            `json:"changed"`
	Dropped          int            `json:"dropped"`
	Detectors        map[Kind]int   `json:"detectors,omitempty"`
	DroppedDetectors map[Kind]int   `json:"droppedDetectors,omitempty"`
	Fields           map[string]int `json:"fields,omitempty"`
}

func newReport(strict bool) Report {
	detectors := make(map[Kind]int, len(Kinds()))
	for _, kind := range Kinds() {
		detectors[kind] = 0
	}
	return Report{Version: ReportVersion, Strict: strict, Detectors: detectors, Sections: map[string]SectionReport{}}
}

// add folds one finished example into the report.
func (r *Report) add(section string, counts map[Kind]int, fields map[string]int, dropped bool) {
	sec := r.Sections[section]
	r.Examples++
	sec.Examples++
	total := 0
	for _, n := range counts {
		total += n
	}
	if dropped {
		r.Dropped++
		sec.Dropped++
		r.DroppedMatches += total
		r.DroppedDetectors = addCounts(r.DroppedDetectors, counts)
		sec.DroppedDetectors = addCounts(sec.DroppedDetectors, counts)
		r.Sections[section] = sec
		return
	}
	r.Replacements += total
	addCounts(r.Detectors, counts)
	sec.Detectors = addCounts(sec.Detectors, counts)
	for field, n := range fields {
		if n == 0 {
			continue
		}
		if sec.Fields == nil {
			sec.Fields = map[string]int{}
		}
		sec.Fields[field] += n
	}
	if total > 0 {
		r.Changed++
		sec.Changed++
	}
	r.Sections[section] = sec
}

// addCounts adds the non-zero counts to dst, creating it when needed.
func addCounts(dst, counts map[Kind]int) map[Kind]int {
	for kind, n := range counts {
		if n == 0 {
			continue
		}
		if dst == nil {
			dst = map[Kind]int{}
		}
		dst[kind] += n
	}
	return dst
}

func (r Report) clone() Report {
	out := r
	out.Detectors = maps.Clone(r.Detectors)
	out.DroppedDetectors = maps.Clone(r.DroppedDetectors)
	out.Sections = make(map[string]SectionReport, len(r.Sections))
	for name, sec := range r.Sections {
		sec.Detectors = maps.Clone(sec.Detectors)
		sec.DroppedDetectors = maps.Clone(sec.DroppedDetectors)
		sec.Fields = maps.Clone(sec.Fields)
		out.Sections[name] = sec
	}
	return out
}

// WriteText prints the report for people. unit names an example ("lines").
// Sections and fields are sorted, so the output is deterministic.
func (r Report) WriteText(w io.Writer, unit string) error {
	mode := "replace"
	if r.Strict {
		mode = "strict"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "scrub (%s): %d replacements in %d of %d %s; %d dropped (%d matches)",
		mode, r.Replacements, r.Changed, r.Examples, unit, r.Dropped, r.DroppedMatches)
	if r.RemappedIDs > 0 {
		fmt.Fprintf(&b, "; %d ids remapped", r.RemappedIDs)
	}
	b.WriteString("\n")
	for _, kind := range Kinds() {
		if n := r.Detectors[kind]; n > 0 {
			fmt.Fprintf(&b, "  %-10s %d\n", kind, n)
		}
	}
	names := make([]string, 0, len(r.Sections))
	for name := range r.Sections {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		sec := r.Sections[name]
		if sec.Changed == 0 && sec.Dropped == 0 {
			continue
		}
		fmt.Fprintf(&b, "  %s: %d of %d changed, %d dropped%s\n", name, sec.Changed, sec.Examples, sec.Dropped, fieldList(sec.Fields))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func fieldList(fields map[string]int) string {
	if len(fields) == 0 {
		return ""
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = fmt.Sprintf("%s %d", name, fields[name])
	}
	return " (" + strings.Join(parts, ", ") + ")"
}
