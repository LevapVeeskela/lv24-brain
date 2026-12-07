package dataset

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// scrubbers holds the scrubber of the build's own mode and a strict one for
// examples whose sources force strict mode (Consent.StrictSubjects). Both see
// the same names; their reports are merged.
type scrubbers struct {
	normal *scrub.Scrubber
	strict *scrub.Scrubber
	mode   bool
}

func newScrubbers(opts scrub.Options) *scrubbers {
	mode := opts.Strict
	opts.Strict = true
	strict := scrub.New(opts)
	if mode {
		return &scrubbers{normal: strict, strict: strict, mode: true}
	}
	opts.Strict = false
	return &scrubbers{normal: scrub.New(opts), strict: strict}
}

func (s *scrubbers) pick(strict bool) *scrub.Scrubber {
	if strict {
		return s.strict
	}
	return s.normal
}

// report merges the two reports. Strict is the build's own mode.
func (s *scrubbers) report() scrub.Report {
	out := s.normal.Report()
	if s.strict != s.normal {
		out = mergeReports(out, s.strict.Report())
	}
	out.Strict = s.mode
	return out
}

func mergeReports(a, b scrub.Report) scrub.Report {
	a.Examples += b.Examples
	a.Changed += b.Changed
	a.Dropped += b.Dropped
	a.Replacements += b.Replacements
	a.DroppedMatches += b.DroppedMatches
	a.RemappedIDs += b.RemappedIDs
	a.Detectors = addKinds(a.Detectors, b.Detectors)
	a.DroppedDetectors = addKinds(a.DroppedDetectors, b.DroppedDetectors)
	if a.Sections == nil {
		a.Sections = map[string]scrub.SectionReport{}
	}
	for name, sb := range b.Sections {
		sa := a.Sections[name]
		sa.Examples += sb.Examples
		sa.Changed += sb.Changed
		sa.Dropped += sb.Dropped
		sa.Detectors = addKinds(sa.Detectors, sb.Detectors)
		sa.DroppedDetectors = addKinds(sa.DroppedDetectors, sb.DroppedDetectors)
		for field, n := range sb.Fields {
			if sa.Fields == nil {
				sa.Fields = map[string]int{}
			}
			sa.Fields[field] += n
		}
		a.Sections[name] = sa
	}
	return a
}

func addKinds(dst, src map[scrub.Kind]int) map[scrub.Kind]int {
	for kind, n := range src {
		if dst == nil {
			dst = map[scrub.Kind]int{}
		}
		dst[kind] += n
	}
	return dst
}

// scrubExample normalises line endings and scrubs every text of one example
// as one scrub example, so a value gets the same placeholder in every field
// (spec S6 §6). The section of the report is the recipe name. refused is true
// when strict mode found a credential: the caller drops the example and
// writes none of its text. Sources, variant and group keys are not text of
// the dataset and are left alone (the files carry ids and group hashes only).
// Meta keys were checked to be static identifiers before.
func scrubExample(s *scrub.Scrubber, recipe string, ex domain.DatasetExample) (domain.DatasetExample, bool) {
	sx := s.Begin(recipe)
	sx.Reserve(rawJSON(ex))
	text := func(field, value string) string { return sx.String(field, normalizeNewlines(value)) }
	out := ex
	out.System = text("system", ex.System)
	out.Instruction = text("instruction", ex.Instruction)
	out.Input = text("input", ex.Input)
	out.Output = text("output", ex.Output)
	if ex.Messages != nil {
		out.Messages = make([]domain.DatasetMessage, len(ex.Messages))
		for i, m := range ex.Messages {
			out.Messages[i] = domain.DatasetMessage{Role: m.Role, Content: text("messages", m.Content)}
		}
	}
	out.Prompt = text("prompt", ex.Prompt)
	out.Chosen = text("chosen", ex.Chosen)
	out.Rejected = text("rejected", ex.Rejected)
	out.Query = text("query", ex.Query)
	out.Positive = text("positive", ex.Positive)
	if ex.Negatives != nil {
		out.Negatives = make([]string, len(ex.Negatives))
		for i, n := range ex.Negatives {
			out.Negatives[i] = text("negatives", n)
		}
	}
	if ex.Meta != nil {
		out.Meta = make(map[string]string, len(ex.Meta))
		for _, key := range slices.Sorted(maps.Keys(ex.Meta)) {
			out.Meta[key] = text("meta."+key, ex.Meta[key])
		}
	}
	if err := sx.End(); err != nil {
		return domain.DatasetExample{}, true
	}
	return out, false
}

// rawJSON renders a value without HTML escaping, for Reserve.
func rawJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return ""
	}
	return b.String()
}

// jsonRaw embeds an already rendered line in another JSON value.
func jsonRaw(line []byte) json.RawMessage {
	return json.RawMessage(bytes.TrimSpace(line))
}
