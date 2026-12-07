package dataset_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
	"github.com/levapveeskela/lv24-brain/internal/scrub"
)

// fakeToken is an obviously fake provider token shape, split so no scanner
// takes the source file for a leak.
var fakeToken = "ghp_" + strings.Repeat("FAKE", 9) + "0000"

func qualitySource() *fakeSource {
	src := &fakeSource{projects: []domain.Project{project("alpha")}}
	for _, id := range []string{"d1", "d2", "d3", "d4"} {
		src.decisions = append(src.decisions, decision("alpha", id, "title "+id, "context "+id, domain.DecisionAccepted))
	}
	old := decision("alpha", "d0", "old title", "old context", domain.DecisionSuperseded)
	old.Validity.SupersededBy = "d1"
	src.decisions = append(src.decisions, old)
	return src
}

func src(id string) []domain.DatasetSourceRef {
	return []domain.DatasetSourceRef{{Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: id}}
}

func instr(id, instruction, output string) domain.DatasetExample {
	return domain.DatasetExample{Sources: src(id), Instruction: instruction, Output: output}
}

const longText = "the cache layer keeps every hot record in memory and evicts the coldest one first under pressure"

func TestQualityRules(t *testing.T) {
	near := instr("d2", "Explain the cache.", strings.ToUpper(longText)+"!!")
	heavy := instr("d1", "Explain the cache.", longText)
	heavy.Weight = 5
	tests := []struct {
		name     string
		examples []domain.DatasetExample
		opts     dataset.BuildOptions
		rule     string
		rejected int
		kept     int
		keptID   string
	}{
		{"too short", []domain.DatasetExample{instr("d1", "Explain.", "ok")}, dataset.BuildOptions{}, dataset.RuleTooShort, 1, 0, ""},
		{"long enough", []domain.DatasetExample{instr("d1", "Explain.", "okay")}, dataset.BuildOptions{}, dataset.RuleTooShort, 0, 1, ""},
		{"empty required field", []domain.DatasetExample{instr("d1", "   ", "an answer")}, dataset.BuildOptions{}, dataset.RuleTooShort, 1, 0, ""},
		{"too long", []domain.DatasetExample{instr("d1", "Explain.", strings.Repeat("x", 21))},
			dataset.BuildOptions{Quality: dataset.Quality{MaxFieldRunes: 20}}, dataset.RuleTooLong, 1, 0, ""},
		{"at the maximum", []domain.DatasetExample{instr("d1", "Explain.", strings.Repeat("x", 20))},
			dataset.BuildOptions{Quality: dataset.Quality{MaxFieldRunes: 20}}, dataset.RuleTooLong, 0, 1, ""},
		{"exact duplicate keeps the heavier", []domain.DatasetExample{instr("d2", "Explain the cache.", longText), heavy},
			dataset.BuildOptions{}, dataset.RuleDuplicate, 1, 1, idOf(heavy)},
		{"different content", []domain.DatasetExample{instr("d1", "Explain the cache.", longText), instr("d2", "Explain the queue.", "a queue holds jobs until a worker takes them")},
			dataset.BuildOptions{}, dataset.RuleDuplicate, 0, 2, ""},
		{"near duplicate keeps the heavier", []domain.DatasetExample{near, heavy},
			dataset.BuildOptions{}, dataset.RuleNearDuplicate, 1, 1, idOf(heavy)},
		{"near duplicate detection off", []domain.DatasetExample{near, heavy},
			dataset.BuildOptions{Quality: dataset.Quality{NearDuplicateDistance: -1}}, dataset.RuleNearDuplicate, 0, 2, ""},
		{"strict refuses a credential", []domain.DatasetExample{instr("d1", "Which token?", "use "+fakeToken)},
			dataset.BuildOptions{Scrub: scrub.Options{Strict: true}}, dataset.RuleScrubRefused, 1, 0, ""},
		{"default replaces a credential", []domain.DatasetExample{instr("d1", "Which token?", "use "+fakeToken)},
			dataset.BuildOptions{}, dataset.RuleScrubRefused, 0, 1, ""},
		{"pair-only record as primary", []domain.DatasetExample{instr("d0", "Old?", "the old answer")},
			dataset.BuildOptions{}, dataset.RulePairOnlySource, 1, 0, ""},
		{"pair-only record as rejected side", []domain.DatasetExample{{
			Sources: []domain.DatasetSourceRef{src("d1")[0], {Kind: domain.DatasetKindDecision, ProjectID: "alpha", ID: "d0", Role: domain.DatasetSourceRejected}},
			Prompt:  "Which approach?", Chosen: "the new one", Rejected: "the old one"}},
			dataset.BuildOptions{}, dataset.RulePairOnlySource, 0, 1, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			shape := domain.DatasetShapeInstruction
			if tt.examples[0].Prompt != "" {
				shape = domain.DatasetShapePreference
			}
			recipe := listRecipe(shape, tt.examples...)
			tt.opts.KeepRejected = true

			// Act
			out, res := build(t, qualitySource(), recipe, tt.opts)

			// Assert
			c := res.Manifest.Counts
			if got := c.RejectedByRule[tt.rule]; got != tt.rejected {
				t.Fatalf("rejected by %s = %d, want %d (all %v)", tt.rule, got, tt.rejected, c.RejectedByRule)
			}
			if c.Examples != tt.kept {
				t.Fatalf("kept = %d, want %d", c.Examples, tt.kept)
			}
			if tt.keptID != "" {
				all := string(out.files[dataset.PathTrain]) + string(out.files[dataset.PathValidation])
				if !strings.Contains(all, tt.keptID) {
					t.Fatalf("the heavier example %s was not kept", tt.keptID)
				}
			}
			rejected := string(out.files[dataset.PathRejected])
			if tt.rejected > 0 && !strings.Contains(rejected, `"rule":"`+tt.rule+`"`) {
				t.Fatalf("rejected.jsonl lacks the rule: %s", rejected)
			}
			if strings.Contains(rejected+out.all(), fakeToken) {
				t.Fatal("a credential reached the output")
			}
		})
	}
}

func idOf(ex domain.DatasetExample) string {
	return domain.DatasetExampleID("test-list", ex.Variant, ex.Sources)
}

func TestRefusedExampleWritesNoText(t *testing.T) {
	// Arrange
	recipe := listRecipe(domain.DatasetShapeInstruction, instr("d1", "Which token for alice@example.com?", "use "+fakeToken))

	// Act
	out, res := build(t, qualitySource(), recipe, dataset.BuildOptions{KeepRejected: true, Scrub: scrub.Options{Strict: true}})

	// Assert
	if res.ScrubReport.Dropped != 1 {
		t.Fatalf("scrub report dropped = %d", res.ScrubReport.Dropped)
	}
	if strings.Contains(out.all(), "Which token") {
		t.Fatal("text of a refused example was written")
	}
}

func TestRecipeContract(t *testing.T) {
	tests := []struct {
		name     string
		shape    domain.DatasetShape
		examples []domain.DatasetExample
	}{
		{"no source", domain.DatasetShapeInstruction, []domain.DatasetExample{{Instruction: "q", Output: "answer"}}},
		{"source outside the snapshot", domain.DatasetShapeInstruction, []domain.DatasetExample{instr("missing", "question", "answer")}},
		{"unknown role", domain.DatasetShapeInstruction, []domain.DatasetExample{{
			Sources: []domain.DatasetSourceRef{{Kind: "decision", ProjectID: "alpha", ID: "d1", Role: "chosen"}}, Instruction: "q", Output: "answer"}}},
		{"fields of another shape", domain.DatasetShapeInstruction, []domain.DatasetExample{{
			Sources: src("d1"), Instruction: "question", Output: "answer", Prompt: "p"}}},
		{"same id twice", domain.DatasetShapeInstruction, []domain.DatasetExample{instr("d1", "question", "answer"), instr("d1", "other", "answer two")}},
		{"conversation without assistant", domain.DatasetShapeConversation, []domain.DatasetExample{{
			Sources: src("d1"), Messages: []domain.DatasetMessage{{Role: "user", Content: "hello there"}}}}},
		{"system turn not first", domain.DatasetShapeConversation, []domain.DatasetExample{{
			Sources: src("d1"), Messages: []domain.DatasetMessage{{Role: "user", Content: "hello"}, {Role: "system", Content: "x"}, {Role: "assistant", Content: "hi"}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recipe := listRecipe(tt.shape, tt.examples...)
			_, err := dataset.Build(context.Background(), qualitySource(), registry(t, recipe), newMemDir(),
				dataset.BuildOptions{Recipe: recipe.Name(), Consent: allowAll()})
			var re *dataset.RecipeError
			if !errors.As(err, &re) || !errors.Is(err, dataset.ErrRecipeContract) {
				t.Fatalf("err = %v, want a RecipeError", err)
			}
		})
	}
}
