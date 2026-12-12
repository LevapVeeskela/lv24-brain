package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func promotionTableProposal(rule string) Proposal {
	return Proposal{
		ID: "prop-1", ProjectID: "demo", Kind: ProposalDecision, Rule: rule, Confidence: 0.75,
		ConnectionID: "gh-example", ExternalID: "example/repo#1",
		Title: "Adopt retries", Body: "Excerpt of the source.",
		Sections: []ProposalSection{
			{Heading: "Context", Body: "Retries hide outages."},
			{Heading: "hypothesis", Body: "Retries help."},
			{Heading: "Result", Body: "They did not."},
			{Heading: "Reason", Body: "Load doubled."},
			{Heading: "Evidence", Body: "Issue thread."},
			{Heading: "Empty", Body: "  "},
		},
		Citations: []ProposalCitation{{ItemKey: "issue:1", URL: "https://example.test/1", ObservedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}},
	}
}

func TestBuildProposalRecordMapsEveryKind(t *testing.T) {
	proposal := promotionTableProposal("closed-issue")
	source := &SourceRef{
		ProjectID: "demo", ConnectionID: "gh-example", ExternalID: "example/repo#1", ProposalID: "prop-1",
		Confidence: 0.75, ItemKey: "issue:1", URL: "https://example.test/1",
		ObservedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	reviewed := Provenance{Origin: OriginConnector, Reviewed: true, Trust: TrustStated}
	cases := []struct {
		name string
		kind ProposalKind
		want ProposalRecord
	}{
		{"decision", ProposalDecision, ProposalRecord{Kind: ProposalDecision, Decision: &Decision{
			ProjectID: "demo", Title: "T", Status: DecisionAccepted, Context: "Retries hide outages.",
			Evidence: []string{"Issue thread."}, Source: source, Provenance: reviewed,
		}}},
		{"attempt", ProposalAttempt, ProposalRecord{Kind: ProposalAttempt, Attempt: &Attempt{
			ProjectID: "demo", Title: "T", Hypothesis: "Retries help.", Result: "They did not.",
			Reason: "Load doubled.\n\nIssue thread.", Source: source, Provenance: reviewed,
		}}},
		{"note", ProposalNote, ProposalRecord{Kind: ProposalNote, Note: &Note{
			ProjectID: "demo", Title: "T", Source: source, Provenance: reviewed,
			Body: "Excerpt of the source.\n\n## Context\n\nRetries hide outages.\n\n## hypothesis\n\nRetries help.\n\n## Result\n\nThey did not.\n\n## Reason\n\nLoad doubled.\n\n## Evidence\n\nIssue thread.",
		}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := BuildProposalRecord(proposal, tc.kind, DecisionAccepted, "T")
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v (ok %v)\nwant %+v", got, ok, tc.want)
			}
		})
	}
	if _, ok := BuildProposalRecord(proposal, ProposalIdea, "", "T"); ok {
		t.Fatal("an idea maps to a record")
	}
}

func TestBuildProposalRecordFallbacks(t *testing.T) {
	bare := Proposal{ProjectID: "demo", Title: "Only a title", Rule: ProposalRuleMemory}
	decision, _ := BuildProposalRecord(bare, ProposalDecision, DecisionProposed, bare.Title)
	attempt, _ := BuildProposalRecord(bare, ProposalAttempt, "", bare.Title)
	note, _ := BuildProposalRecord(bare, ProposalNote, "", bare.Title)
	if decision.Decision.Context != "Only a title" || decision.Decision.Evidence != nil {
		t.Fatalf("decision fallback = %+v", decision.Decision)
	}
	if attempt.Attempt.Hypothesis != "Only a title" || attempt.Attempt.Reason != "" {
		t.Fatalf("attempt fallback = %+v", attempt.Attempt)
	}
	if note.Note.Body != "Only a title" {
		t.Fatalf("note fallback body = %q", note.Note.Body)
	}
	// A memory import stays unreviewed whatever the kind.
	for _, prov := range []Provenance{decision.Decision.Provenance, attempt.Attempt.Provenance, note.Note.Provenance} {
		if prov != (Provenance{Origin: OriginImport, Reviewed: false, Trust: TrustStated}) || !prov.Quarantined() {
			t.Fatalf("memory provenance = %+v", prov)
		}
	}
}

func TestRecordKindOfIDKnowsLocalAndServerIDs(t *testing.T) {
	cases := map[string]ProposalKind{
		"decision-20261201-abc":             ProposalDecision,
		"decision_0123456789abcdef01234567": ProposalDecision,
		"attempt_0123456789abcdef01234567":  ProposalAttempt,
		"note-x":                            ProposalNote,
		"note_0123":                         ProposalNote,
		"idea-1":                            ProposalIdea,
		"notes-1":                           ProposalAttempt,
		"":                                  ProposalAttempt,
	}
	for id, want := range cases {
		if got := RecordKindOfID(id, ProposalAttempt); got != want {
			t.Errorf("RecordKindOfID(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestProposalFreshness(t *testing.T) {
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	fresh := Proposal{Kind: ProposalNote, UpdatedAt: now.Add(-24 * time.Hour)}
	old := Proposal{Kind: ProposalNote, CreatedAt: now.Add(-20 * 24 * time.Hour)}
	marked := Proposal{Kind: ProposalNote, UpdatedAt: now, Status: ProposalStale}
	oldIdea := Proposal{Kind: ProposalIdea, CreatedAt: now.Add(-100 * 24 * time.Hour)}
	markedIdea := Proposal{Kind: ProposalIdea, Status: ProposalStale}
	if stale, _ := ProposalFreshness(fresh, now); stale {
		t.Fatal("a fresh proposal is stale")
	}
	if stale, reason := ProposalFreshness(old, now); !stale || !strings.Contains(reason, "20 days") {
		t.Fatalf("old proposal = %v %q", stale, reason)
	}
	if stale, reason := ProposalFreshness(marked, now); !stale || reason != "marked stale" {
		t.Fatalf("marked proposal = %v %q", stale, reason)
	}
	if stale, _ := ProposalFreshness(oldIdea, now); stale {
		t.Fatal("an idea ages out")
	}
	if stale, _ := ProposalFreshness(markedIdea, now); !stale {
		t.Fatal("an idea marked stale is fresh")
	}
}
