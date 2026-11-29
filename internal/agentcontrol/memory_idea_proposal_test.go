package agentcontrol

import (
	"context"
	"strings"
	"testing"

	"github.com/levapveeskela/lv24-brain/internal/adapters/localapi"
	"github.com/levapveeskela/lv24-brain/internal/app"
)

// TestMemoryServiceServesIdeaProposals proves the existing proposal routes
// list, show, accept and reject a kind=idea proposal with the unchanged shape.
func TestMemoryServiceServesIdeaProposals(t *testing.T) {
	fixture := newMemoryFixture(t)
	ctx := context.Background()
	accepted, err := fixture.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Dark theme", Due: "2026-12-03", Priority: "high"})
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := fixture.app.ProposeIdea(ctx, app.IdeaProposalInput{ProjectID: "demo", Title: "Light theme"})
	if err != nil {
		t.Fatal(err)
	}

	page, err := fixture.service.ListProposals(ctx, localapi.ProposalQuery{ProjectID: "demo", Kind: "idea", Limit: 10, IncludeBody: true})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("idea proposal page = %+v, %v", page, err)
	}
	for _, item := range page.Items {
		if item.Kind != "idea" || item.ConnectionID != "agent" || item.SourceStale || item.SourceOrphan || item.LocalOnly {
			t.Fatalf("idea proposal row = %+v", item)
		}
	}
	detail, err := fixture.service.ProposalDetail(ctx, localapi.ProposalDetailQuery{ProjectID: "demo", ID: accepted.Proposal.ID, MaxTokens: 500})
	if err != nil || detail.Kind != "idea" || !strings.Contains(detail.Body, "Due:\n2026-12-03") {
		t.Fatalf("detail = %+v, %v", detail, err)
	}

	outcome, err := fixture.service.Promote(ctx, localapi.ProposalDecision{ProjectID: "demo", ProposalID: accepted.Proposal.ID})
	if err != nil || outcome.RecordKind != "idea" || !strings.HasPrefix(outcome.RecordID, "idea-") || outcome.ProposalStatus != "promoted" {
		t.Fatalf("accept = %+v, %v", outcome, err)
	}
	dismissed, err := fixture.service.Promote(ctx, localapi.ProposalDecision{ProjectID: "demo", ProposalID: rejected.Proposal.ID, Dismiss: true})
	if err != nil || !dismissed.Dismissed || dismissed.RecordID != "" || dismissed.ProposalStatus != "dismissed" {
		t.Fatalf("reject = %+v, %v", dismissed, err)
	}
	ideas, err := fixture.app.ListIdeas(ctx, app.IdeaListOptions{ProjectID: "demo"})
	if err != nil || len(ideas.Ideas) != 1 || ideas.Ideas[0].ID != outcome.RecordID {
		t.Fatalf("ideas = %+v, %v", ideas, err)
	}
}
