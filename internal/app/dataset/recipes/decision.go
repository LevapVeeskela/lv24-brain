package recipes

import (
	"context"
	"strings"
	"unicode"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// decision-rationale (spec S6 §4): input is the context of an accepted
// decision and its alternatives, output the choice with its consequences.

const (
	decisionRationaleName    = "decision-rationale"
	decisionRationaleVersion = 1

	decisionSystem      = "You are an engineering lead. Given the context of a technical decision and the alternatives, state the decision and its consequences."
	decisionInstruction = "Make the decision for this context."
	labelContext        = "Context:"
	labelAlternatives   = "Alternatives:"
	labelDecision       = "Decision:"
	labelConsequences   = "Consequences:"
	listBullet          = "- "

	// A decision title is a recognisable choice when it has minChoiceWords
	// words holding a letter or digit, or one word of minChoiceRunes letters
	// and digits, or minUnspacedRunes letters of a script written without
	// spaces (Han, Hiragana, Katakana, Thai, Lao, Khmer, Myanmar).
	minChoiceWords   = 2
	minChoiceRunes   = 8
	minUnspacedRunes = 4
)

// Skip reasons of decision-rationale (manifest counts.skipped).
const (
	SkipPairOnly  = "pair_only"
	SkipNoContext = "no_context"
	SkipNoChoice  = "no_choice"
)

// Meta keys shared by the recipes.
const (
	metaProject = "project"
	metaKind    = "kind"
)

type decisionRationale struct{}

func init() { register(decisionRationale{}) }

func (decisionRationale) Name() string               { return decisionRationaleName }
func (decisionRationale) Version() int               { return decisionRationaleVersion }
func (decisionRationale) Shape() domain.DatasetShape { return domain.DatasetShapeInstruction }

func (decisionRationale) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{
		Summary: "One accepted decision: the user turn holds its context and alternatives, the answer states the decision and its consequences.",
		Labels: []string{
			"input: the decision context and the alternatives that were considered",
			"output: the decision title as the choice, then the consequences when the decision lists any",
			"meta.project: the project id of the decision (written by the chat format only)",
		},
		Limits: []string{
			"Sources are accepted decisions with a non-empty context (proposed ones too with --include-proposed); superseded and rejected decisions appear only in preference-pairs.",
			"Skipped and counted: pair_only (superseded or rejected), no_context, no_choice. A title is a choice with two words holding a letter or digit, one word of 8 or more letters and digits, or 4 letters of a script written without spaces (Han, Kana, Thai, Lao, Khmer, Myanmar).",
			"A decision records no separate reasons field: the reasons live in the context, so the answer does not restate them.",
			"Version 1.",
		},
	}
}

func (r decisionRationale) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	for _, d := range snap.Decisions {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := dataset.RefDecision(d)
		if reason := decisionSkipReason(snap, d); reason != "" {
			snap.Skip(reason)
			continue
		}
		err := emit(domain.DatasetExample{
			Sources:     []domain.DatasetSourceRef{ref},
			System:      decisionSystem,
			Instruction: decisionInstruction,
			Input:       decisionPrompt(d),
			Output:      decisionAnswer(d),
			Meta:        map[string]string{metaProject: d.ProjectID},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func decisionSkipReason(snap *dataset.Snapshot, d domain.Decision) string {
	switch {
	case snap.PairOnly(dataset.RefDecision(d)):
		return SkipPairOnly
	case strings.TrimSpace(d.Context) == "":
		return SkipNoContext
	case !recognisableChoice(d.Title):
		return SkipNoChoice
	default:
		return ""
	}
}

// recognisableChoice reports whether a decision title states a choice (see
// minChoiceWords).
func recognisableChoice(title string) bool {
	words, longest, unspaced := 0, 0, 0
	for _, w := range strings.Fields(title) {
		runes := 0
		for _, r := range w {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				runes++
			}
			if unspacedScript(r) {
				unspaced++
			}
		}
		if runes > 0 {
			words++
		}
		longest = max(longest, runes)
	}
	return words >= minChoiceWords || longest >= minChoiceRunes || unspaced >= minUnspacedRunes
}

// unspacedScript reports a letter of a script written without spaces
// between words.
func unspacedScript(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// decisionPrompt renders the context and the alternatives of a decision.
func decisionPrompt(d domain.Decision) string {
	var b strings.Builder
	b.WriteString(labelContext + "\n" + strings.TrimSpace(d.Context))
	if alts := nonEmpty(d.Alternatives); len(alts) > 0 {
		b.WriteString("\n\n" + labelAlternatives + "\n" + bulletList(alts))
	}
	return b.String()
}

// decisionAnswer renders the choice of a decision and its consequences.
func decisionAnswer(d domain.Decision) string {
	out := labelDecision + " " + strings.TrimSpace(d.Title)
	if cons := nonEmpty(d.Consequences); len(cons) > 0 {
		out += "\n\n" + labelConsequences + "\n" + bulletList(cons)
	}
	return out
}

func bulletList(items []string) string {
	lines := make([]string, len(items))
	for i, item := range items {
		lines[i] = listBullet + item
	}
	return strings.Join(lines, "\n")
}

// nonEmpty returns the trimmed non-empty values, in order.
func nonEmpty(values []string) []string {
	var out []string
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}
