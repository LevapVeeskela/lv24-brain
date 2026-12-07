package recipes

import (
	"context"
	"strings"

	"github.com/levapveeskela/lv24-brain/internal/app/dataset"
	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// attempt-diagnosis (spec S6 §4): input is what was tried and the hypothesis
// of an attempt, output its result and the reason it failed.

const (
	attemptDiagnosisName    = "attempt-diagnosis"
	attemptDiagnosisVersion = 1

	attemptSystem      = "You are an engineering reviewer. Given an approach that was tried and its hypothesis, say what happened and why."
	attemptInstruction = "Diagnose the outcome of this attempt."
	labelTried         = "Tried:"
	labelHypothesis    = "Hypothesis:"
	labelResult        = "Result:"
	labelReason        = "Reason:"
)

// Skip reasons of attempt-diagnosis (SkipPairOnly is shared).
const (
	SkipNoHypothesis = "no_hypothesis"
	SkipNoOutcome    = "no_outcome"
)

type attemptDiagnosis struct{}

func init() { register(attemptDiagnosis{}) }

func (attemptDiagnosis) Name() string               { return attemptDiagnosisName }
func (attemptDiagnosis) Version() int               { return attemptDiagnosisVersion }
func (attemptDiagnosis) Shape() domain.DatasetShape { return domain.DatasetShapeInstruction }

func (attemptDiagnosis) Info() dataset.RecipeInfo {
	return dataset.RecipeInfo{
		Summary: "One attempt: the user turn holds what was tried and the hypothesis, the answer gives the result and the reason.",
		Labels: []string{
			"input: the attempt title (what was tried) and its hypothesis",
			"output: the result and the reason, each when the attempt records it",
			"meta.project: the project id of the attempt (written by the chat format only)",
		},
		Limits: []string{
			"Sources are attempts with a hypothesis and at least one of result or reason.",
			"Skipped and counted: pair_only (a superseded attempt), no_hypothesis, no_outcome (neither result nor reason).",
			"Version 1.",
		},
	}
}

func (attemptDiagnosis) Build(ctx context.Context, snap *dataset.Snapshot, emit dataset.Emit) error {
	for _, a := range snap.Attempts {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref := dataset.RefAttempt(a)
		if reason := attemptSkipReason(snap, a); reason != "" {
			snap.Skip(reason)
			continue
		}
		err := emit(domain.DatasetExample{
			Sources:     []domain.DatasetSourceRef{ref},
			System:      attemptSystem,
			Instruction: attemptInstruction,
			Input:       attemptApproach(a),
			Output:      attemptOutcome(a),
			Meta:        map[string]string{metaProject: a.ProjectID},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func attemptSkipReason(snap *dataset.Snapshot, a domain.Attempt) string {
	switch {
	case snap.PairOnly(dataset.RefAttempt(a)):
		return SkipPairOnly
	case strings.TrimSpace(a.Hypothesis) == "":
		return SkipNoHypothesis
	case strings.TrimSpace(a.Result) == "" && strings.TrimSpace(a.Reason) == "":
		return SkipNoOutcome
	default:
		return ""
	}
}

// attemptApproach renders what was tried and the hypothesis.
func attemptApproach(a domain.Attempt) string {
	var parts []string
	if title := strings.TrimSpace(a.Title); title != "" {
		parts = append(parts, labelTried+" "+title)
	}
	if h := strings.TrimSpace(a.Hypothesis); h != "" {
		parts = append(parts, labelHypothesis+" "+h)
	}
	return strings.Join(parts, "\n")
}

// attemptOutcome renders the result and the reason.
func attemptOutcome(a domain.Attempt) string {
	var parts []string
	if r := strings.TrimSpace(a.Result); r != "" {
		parts = append(parts, labelResult+" "+r)
	}
	if r := strings.TrimSpace(a.Reason); r != "" {
		parts = append(parts, labelReason+" "+r)
	}
	return strings.Join(parts, "\n")
}
