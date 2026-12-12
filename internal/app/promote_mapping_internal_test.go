package app

import (
	"reflect"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/domain"
)

// TestPromoteWriteForIsTheSharedMapping: the CLI's write inputs carry exactly
// the record domain.BuildProposalRecord builds, the mapping the server's
// promotion route uses.
func TestPromoteWriteForIsTheSharedMapping(t *testing.T) {
	proposal := domain.Proposal{
		ID: "prop-1", ProjectID: "demo", Rule: domain.ProposalRuleMemory, Confidence: 0.5,
		ConnectionID: "c", ExternalID: "e", Title: "Title", Body: "Body",
		Sections: []domain.ProposalSection{{Heading: "Context", Body: "Ctx"}, {Heading: "Evidence", Body: "Ev"}, {Heading: "Result", Body: "Res"}},
	}
	opts := PromoteOptions{AllowProtected: true, AllowDuplicate: true}
	for _, kind := range []domain.ProposalKind{domain.ProposalDecision, domain.ProposalAttempt, domain.ProposalNote, domain.ProposalIdea} {
		t.Run(string(kind), func(t *testing.T) {
			want, ok := domain.BuildProposalRecord(proposal, kind, domain.DecisionAccepted, "Title")
			got := promoteWriteFor(proposal, kind, domain.DecisionAccepted, "Title", opts)
			switch {
			case !ok:
				if got.decision != nil || got.attempt != nil || got.note != nil {
					t.Fatalf("idea produced a write %+v", got)
				}
			case kind == domain.ProposalDecision:
				d, in := want.Decision, got.decision
				if in == nil || in.Title != d.Title || in.Status != d.Status || in.Context != d.Context ||
					len(in.Evidence) != len(d.Evidence) || in.Evidence[0] != d.Evidence[0] || !reflect.DeepEqual(in.Source, d.Source) ||
					in.Provenance != d.Provenance || !in.AllowProtected || !in.AllowDuplicate {
					t.Fatalf("decision input %+v, want %+v", in, d)
				}
			case kind == domain.ProposalAttempt:
				a, in := want.Attempt, got.attempt
				if in == nil || in.Title != a.Title || in.Hypothesis != a.Hypothesis || in.Result != a.Result ||
					in.Reason != a.Reason || !reflect.DeepEqual(in.Source, a.Source) || in.Provenance != a.Provenance {
					t.Fatalf("attempt input %+v, want %+v", in, a)
				}
			default:
				n, in := want.Note, got.note
				if in == nil || in.Title != n.Title || in.Body != n.Body || !reflect.DeepEqual(in.Source, n.Source) || in.Provenance != n.Provenance {
					t.Fatalf("note input %+v, want %+v", in, n)
				}
			}
		})
	}
	if proposalRecordKind("note_0123456789abcdef01234567", domain.ProposalDecision) != domain.ProposalNote {
		t.Fatal("a server note id is not recognised")
	}
}
